package pi

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/piruntime"
)

// addedModel is one model added in Settings, as a prompt carries it.
func addedModel(id string, input float64) sandboxws.ModelsFileEntry {
	return sandboxws.ModelsFileEntry{
		Provider: sandboxws.ModelsFileEntryProviderAnthropic, Id: id,
		Efforts:       []sandboxws.ModelsFileEntryEffortsElem{sandboxws.ModelsFileEntryEffortsElemLow, sandboxws.ModelsFileEntryEffortsElemHigh},
		DefaultLevel:  sandboxws.ModelsFileEntryDefaultLevelHigh,
		ContextWindow: 200_000,
		Cost:          sandboxws.ModelsFileEntryCost{Input: input, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
	}
}

// addedEntry is addedModel as the models file declares it.
func addedEntry(id string, input float64) piruntime.ModelEntry {
	return piruntime.ModelEntry{
		Provider: "anthropic", ID: id, Levels: []string{"low", "high"}, DefaultLevel: "high", ContextWindow: 200_000,
		Prices: piruntime.ModelPrices{Input: input, Output: 15, CacheRead: 0.3, CacheWrite: 3.75},
	}
}

// TestStepCost_DeliveredEntryIsPriced: a step on a model the turn
// declares is priced from pi's own total; the same model undeclared, or
// another one, is not; the generated catalogue still decides for a model
// it lists, whatever the turn declares.
func TestStepCost_DeliveredEntryIsPriced(t *testing.T) {
	u := usage{Input: 1000, Output: 100}
	u.Cost = &struct {
		Total *float64 `json:"total"`
	}{Total: f64(0.0045)}
	declared := []piruntime.ModelEntry{addedEntry("claude-next-2", 3)}
	tests := []struct {
		name            string
		provider, model string
		added           []piruntime.ModelEntry
		unreported      bool
		want            *float64
	}{
		{"a declared model", "anthropic", "claude-next-2", declared, false, f64(0.0045)},
		{"the same model, undeclared", "anthropic", "claude-next-2", nil, false, nil},
		{"another model", "anthropic", "claude-next-3", declared, false, nil},
		{"the same id at another provider", "google", "claude-next-2", declared, false, nil},
		{"a declared model's spend that never ended", "anthropic", "claude-next-2", declared, true, nil},
		{"a generated priced model", "anthropic", "claude-haiku-4-5", declared, false, f64(0.0045)},
		{"a generated unpriced model", "google", "gemma-4-31b-it", []piruntime.ModelEntry{{Provider: "google", ID: "gemma-4-31b-it"}}, false, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := stepCost(u, tc.provider, tc.model, tc.unreported, tc.added)
			switch {
			case tc.want == nil && got.Usd != nil:
				t.Errorf("usd = %v, want null", *got.Usd)
			case tc.want != nil && (got.Usd == nil || *got.Usd != *tc.want):
				t.Errorf("usd = %v, want %v", got.Usd, *tc.want)
			}
		})
	}
}

// TestStartTurn_DeclaredModelIsPriced: the turn's declared model reaches
// its process and the turn's step on it is priced; the same turn with no
// models declares none.
func TestStartTurn_DeclaredModelIsPriced(t *testing.T) {
	end := strings.ReplaceAll(assistantEnd, "claude-haiku-4-5", "claude-next-2")
	r := newFakeRig(t, func(string) []string { return []string{assistantStart, end, settled} })
	cmd := testCmd()
	model := "anthropic/claude-next-2"
	cmd.Model = &model
	cmd.Models = []sandboxws.ModelsFileEntry{addedModel("claude-next-2", 3)}
	events, _, err := r.run(context.Background(), t, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %+v", ec)
	}
	procs := r.procs()
	if len(procs) != 1 || !reflect.DeepEqual(procs[0].cfg.Models, []piruntime.ModelEntry{addedEntry("claude-next-2", 3)}) {
		t.Fatalf("the process declares %+v", procs[0].cfg.Models)
	}
	var usd *float64
	for _, ev := range events {
		if sf, ok := ev.(sandboxws.StepFinish); ok {
			usd = sf.Cost.Usd
		}
	}
	if usd == nil || *usd != 0.01 {
		t.Errorf("the declared model's step costs %v, want pi's total 0.01", usd)
	}
}

// TestStartTurn_ModelsItCannotDeclare: a set ModelsFile refuses fails the
// turn before any process starts, naming why; an entry the generated
// catalogue lists is left out, the catalogue's model serving, and the
// rest is declared.
func TestStartTurn_ModelsItCannotDeclare(t *testing.T) {
	r := newFakeRig(t, okScript)
	cmd := testCmd()
	huge := addedModel("claude-next-2", 3)
	huge.Name = strings.Repeat("n", piruntime.MaxModelsFileBytes)
	for name, models := range map[string][]sandboxws.ModelsFileEntry{
		"an unpriced model":            {addedModel("claude-next-2", 0)},
		"a name too long for the file": {huge},
	} {
		cmd.Models = models
		events, _, err := r.run(context.Background(), t, cmd)
		if err != nil {
			t.Fatal(err)
		}
		ec := lastComplete(t, events)
		if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || !strings.Contains(*ec.Reason, "cannot be declared") || ec.Refusal != nil {
			t.Errorf("a turn with %s ends %+v, want failed naming the models, no refusal", name, ec)
		}
		if n := len(r.procs()); n != 0 {
			t.Errorf("%d processes started for a turn with %s", n, name)
		}
	}

	cmd.Models = []sandboxws.ModelsFileEntry{addedModel("claude-haiku-4-5", 3), addedModel("claude-next-2", 3)}
	events, _, err := r.run(context.Background(), t, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %+v", ec)
	}
	if procs := r.procs(); len(procs) != 1 || !reflect.DeepEqual(procs[0].cfg.Models, []piruntime.ModelEntry{addedEntry("claude-next-2", 3)}) {
		t.Errorf("the process declares %+v, want claude-next-2 alone", procs[0].cfg.Models)
	}
}

// TestStartTurn_ModelsChangeRestartsPi: the same models in another order
// reuse the live process; another set, or none, restarts pi on the same
// session before the turn, as new keys do.
func TestStartTurn_ModelsChangeRestartsPi(t *testing.T) {
	r := newFakeRig(t, okScript)
	a, b := addedModel("claude-next-2", 3), addedModel("claude-next-3", 1)
	// aLow is a with only its default level changed: the models file is
	// the same bytes, the level a turn naming no effort runs at is not.
	aLow := a
	aLow.DefaultLevel = sandboxws.ModelsFileEntryDefaultLevelLow
	steps := []struct {
		name   string
		models []sandboxws.ModelsFileEntry
		procs  int
		// defaultLevel is the last process's default level for a.
		defaultLevel string
	}{
		{"two models", []sandboxws.ModelsFileEntry{a, b}, 1, "high"},
		{"the same two in another order", []sandboxws.ModelsFileEntry{b, a}, 1, "high"},
		{"a price changed", []sandboxws.ModelsFileEntry{a, addedModel("claude-next-3", 2)}, 2, "high"},
		{"one model", []sandboxws.ModelsFileEntry{a}, 3, "high"},
		{"only its default level changed", []sandboxws.ModelsFileEntry{aLow}, 4, "low"},
		{"the same again", []sandboxws.ModelsFileEntry{aLow}, 4, "low"},
		{"none", nil, 5, ""},
		{"none again", nil, 5, ""},
	}
	conv := "conv-models"
	for _, s := range steps {
		cmd := turnCmd(&conv)
		cmd.Models = s.models
		events, _, err := r.run(context.Background(), t, cmd)
		if err != nil {
			t.Fatal(err)
		}
		if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: %+v", s.name, ec)
		}
		procs := r.procs()
		if len(procs) != s.procs {
			t.Fatalf("%s: %d processes, want %d", s.name, len(procs), s.procs)
		}
		last := procs[len(procs)-1]
		if last.cfg.Profile.SessionID != conv {
			t.Errorf("%s: the process runs session %q, want %q", s.name, last.cfg.Profile.SessionID, conv)
		}
		if len(last.cfg.Models) != len(s.models) {
			t.Errorf("%s: the process declares %d models, want %d", s.name, len(last.cfg.Models), len(s.models))
		}
		for _, m := range last.cfg.Models {
			if m.ID == a.Id && m.DefaultLevel != s.defaultLevel {
				t.Errorf("%s: the process runs %s at default level %q, want %q", s.name, m.ID, m.DefaultLevel, s.defaultLevel)
			}
		}
		for _, p := range procs[:len(procs)-1] {
			if !p.isStopped() {
				t.Errorf("%s: a replaced process was not stopped", s.name)
			}
		}
	}
}

// TestStartTurn_SetModelRefusalIsTyped: pi's refusal of the turn's model
// ends it failed with refusal model_refused, of its effort with
// effort_not_applied; a failure that is no refusal of pi's names none.
func TestStartTurn_SetModelRefusalIsTyped(t *testing.T) {
	modelRefused := sandboxws.ExecutionCompleteRefusalModelRefused
	effortNotApplied := sandboxws.ExecutionCompleteRefusalEffortNotApplied
	tests := []struct {
		name string
		err  error
		want *sandboxws.ExecutionCompleteRefusal
	}{
		{"pi refused set_model", fmt.Errorf("%w: %w", piproc.ErrModelRefused, &piproc.RPCError{Command: "set_model", Message: "unknown"}), &modelRefused},
		{"pi refused the level", fmt.Errorf("%w: %w", piproc.ErrEffortNotApplied, &piproc.RPCError{Command: "set_thinking_level", Message: "no"}), &effortNotApplied},
		{"pi's stream ended", piproc.ErrRPCClosed, nil},
		{"a timeout", context.DeadlineExceeded, nil},
		{"pi's bare refusal", &piproc.RPCError{Command: "set_model", Message: "no"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newFakeRig(t, okScript)
			r.edit = func(f *fakeProc) { f.setModelErr = tc.err }
			events, _, err := r.run(context.Background(), t, testCmd())
			if err != nil {
				t.Fatal(err)
			}
			ec := lastComplete(t, events)
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || !strings.Contains(*ec.Reason, "was refused") {
				t.Errorf("outcome %s reason %v, want failed naming the refusal", ec.Outcome, ec.Reason)
			}
			if !reflect.DeepEqual(ec.Refusal, tc.want) {
				t.Errorf("refusal = %v, want %v", deref(ec.Refusal), deref(tc.want))
			}
		})
	}
	if got := refusalOf(errors.New("other")); got != nil {
		t.Errorf("refusalOf(another error) = %v", *got)
	}
}

func deref(r *sandboxws.ExecutionCompleteRefusal) string {
	if r == nil {
		return "<absent>"
	}
	return string(*r)
}

// TestSubAgent_DeclaresTheTurnsModels: a sub-agent of a turn that declares
// models is started with the same models file, and selects the turn's
// added model.
func TestSubAgent_DeclaresTheTurnsModels(t *testing.T) {
	r := newSubRig(t)
	cmd := testCmd()
	model := "anthropic/claude-next-2"
	cmd.Model = &model
	cmd.Models = []sandboxws.ModelsFileEntry{addedModel("claude-next-2", 3)}
	events, _, err := r.run(context.Background(), t, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %+v", ec)
	}
	subs := r.subs()
	if len(subs) != 1 {
		t.Fatalf("%d sub-agents, want 1", len(subs))
	}
	want := []piruntime.ModelEntry{addedEntry("claude-next-2", 3)}
	if !reflect.DeepEqual(subs[0].cfg.Models, want) || !reflect.DeepEqual(r.primary().cfg.Models, want) {
		t.Errorf("the sub-agent declares %+v and the primary %+v, want both %+v", subs[0].cfg.Models, r.primary().cfg.Models, want)
	}
	found := false
	for _, c := range subs[0].calls {
		found = found || strings.HasPrefix(c, "set_model anthropic/claude-next-2@")
	}
	if !found {
		t.Errorf("the sub-agent's calls %v select no claude-next-2", subs[0].calls)
	}
}
