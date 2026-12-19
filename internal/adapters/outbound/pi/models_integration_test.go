//go:build integration

package pi

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// addedTestModel is the id of the model the real-binary tests add: one pi's
// generated catalogue does not list, which the fake answers for as for any.
const addedTestModel = "claude-next-test"

// declared is addedTestModel offered at levels, defaulting to def, priced
// input and output per million tokens.
func declared(levels []string, def string, input, output float64) sandboxws.ModelsFileEntry {
	efforts := make([]sandboxws.ModelsFileEntryEffortsElem, len(levels))
	for i, l := range levels {
		efforts[i] = sandboxws.ModelsFileEntryEffortsElem(l)
	}
	return sandboxws.ModelsFileEntry{
		Provider: sandboxws.ModelsFileEntryProviderAnthropic, Id: addedTestModel, Name: "Claude Next (test)",
		Efforts: efforts, DefaultLevel: sandboxws.ModelsFileEntryDefaultLevel(def), ContextWindow: 200_000,
		Cost: sandboxws.ModelsFileEntryCost{Input: input, Output: output, CacheRead: input / 10, CacheWrite: input * 1.25},
	}
}

// onAdded is cmd on addedTestModel at effort ("" for none), declaring
// models.
func onAdded(cmd sandboxws.Prompt, effort string, models ...sandboxws.ModelsFileEntry) sandboxws.Prompt {
	model := "anthropic/" + addedTestModel
	cmd.Model = &model
	if effort != "" {
		cmd.Effort = sandboxws.PromptEffort(&effort)
	}
	cmd.Models = models
	return cmd
}

// usdFor is pi-ai's cost of u at input and output per million tokens,
// with no cache tokens.
func usdFor(u pitest.Usage, input, output float64) float64 {
	return float64(u.Input)*input/1e6 + float64(u.Output)*output/1e6
}

// checkPriced fails unless the turn completed and its every step is
// priced at want.
func checkPriced(t *testing.T, name string, res turnResult, want float64) {
	t.Helper()
	if res.err != nil {
		t.Fatalf("%s: %v", name, res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("%s: outcome %s (%v), refusal %v", name, ec.Outcome, derefString(ec.Reason), deref(ec.Refusal))
	}
	steps := res.stepFinishes()
	if len(steps) == 0 {
		t.Fatalf("%s: no step_finish", name)
	}
	for _, sf := range steps {
		if sf.Cost.Usd == nil || *sf.Cost.Usd <= 0 || math.Abs(*sf.Cost.Usd-want) > 1e-9 {
			t.Errorf("%s: step %s costs %v, want %v: the declared prices times the fake's tokens", name, sf.StepId, sf.Cost.Usd, want)
		}
	}
}

func derefString(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// TestRealPi_AddedModelTurnIsPriced: a turn on a model pi's generated
// catalogue does not list, declared with its prices and naming no effort,
// runs on the pinned pi at the entry's default level, reaches the
// provider's own endpoint through the entry's API, and every step is
// priced at the entry's prices times the tokens the provider reported.
func TestRealPi_AddedModelTurnIsPriced(t *testing.T) {
	u := pitest.Usage{Input: 120_000, Output: 3_000}
	r := newRig(t, func(int, pitest.Request) []map[string]any {
		return pitest.MessageEventsUsing(u, "end_turn", pitest.TextBlock(0, "PRICED"))
	})
	res := r.turn(context.Background(), onAdded(prompt("price me", nil), "", declared([]string{"low", "high"}, "high", 3, 15)))
	checkPriced(t, "the added model's turn", res, usdFor(u, 3, 15))
	reqs := r.fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("the fake received %d requests, want 1", len(reqs))
	}
	if !strings.HasSuffix(reqs[0].Path, "/v1/messages") || reqs[0].Body["model"] != addedTestModel {
		t.Errorf("the request went to %s for model %v, want the Messages endpoint for %s", reqs[0].Path, reqs[0].Body["model"], addedTestModel)
	}
}

// TestRealPi_HiddenLevelIsRefused: a level the entry does not offer, one
// pi offers by default (medium) or one it offers only when mapped (xhigh),
// is not applied: the turn ends failed with refusal effort_not_applied
// before any request; a level it offers, xhigh included, applies. The
// adapter refuses such a level before pi starts (the effort rule run in
// the sandbox); the log says which refused it.
func TestRealPi_HiddenLevelIsRefused(t *testing.T) {
	r := newRig(t, nil)
	for _, tc := range []struct {
		name   string
		levels []string
		effort string
		ok     bool
	}{
		{"medium, hidden between kept levels", []string{"low", "high"}, "medium", false},
		{"xhigh, not kept", []string{"low", "high"}, "xhigh", false},
		{"off, not kept", []string{"low", "high"}, "off", false},
		{"high, kept", []string{"low", "high"}, "high", true},
		{"xhigh, kept", []string{"low", "high", "xhigh"}, "xhigh", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(r.fake.Requests())
			res := r.turn(context.Background(), onAdded(prompt("level", nil), tc.effort, declared(tc.levels, tc.levels[0], 3, 15)))
			if res.err != nil {
				t.Fatal(res.err)
			}
			ec := res.complete(t)
			sent := len(r.fake.Requests()) - before
			if tc.ok {
				if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted || ec.Refusal != nil || sent != 1 {
					t.Errorf("outcome %s (%v), refusal %v, %d requests; want completed with one request", ec.Outcome, derefString(ec.Reason), deref(ec.Refusal), sent)
				}
				return
			}
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Refusal == nil || *ec.Refusal != sandboxws.ExecutionCompleteRefusalEffortNotApplied || sent != 0 {
				t.Fatalf("outcome %s (%v), refusal %v, %d requests; want failed, effort_not_applied, none sent", ec.Outcome, derefString(ec.Reason), deref(ec.Refusal), sent)
			}
			how := "pi moved it to another level and reported success"
			switch reason := derefString(ec.Reason); {
			case strings.Contains(reason, "does not serve the effort"):
				how = "the adapter refused it before pi started"
			case strings.Contains(reason, "refused set_thinking_level"):
				how = "pi refused set_thinking_level"
			}
			t.Logf("hidden level %s: %s (%s)", tc.effort, how, derefString(ec.Reason))
		})
	}
}

// TestRealPi_DefaultLevelChangeApplies: a turn naming no effort runs at
// the default level its own models declare. A set that changes only an
// entry's default level makes the same models file, yet restarts pi, so
// the second turn reaches the provider at the new default: the same
// thinking a turn naming that level sends, not the first turn's.
func TestRealPi_DefaultLevelChangeApplies(t *testing.T) {
	r := newRig(t, nil)
	levels := []string{"low", "high"}
	var thinking []any
	var conv *string
	for _, step := range []struct {
		name, effort, def string
	}{
		{"default high, no effort", "", "high"},
		{"default low, no effort", "", "low"},
		{"default low, low named", "low", "low"},
	} {
		res := r.turn(context.Background(), onAdded(prompt(step.name, conv), step.effort, declared(levels, step.def, 3, 15)))
		if res.err != nil {
			t.Fatal(res.err)
		}
		if conv == nil {
			conv = &res.conversationID
		}
		if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: outcome %s (%v), refusal %v", step.name, ec.Outcome, derefString(ec.Reason), deref(ec.Refusal))
		}
		reqs := r.fake.Requests()
		thinking = append(thinking, reqs[len(reqs)-1].Body["thinking"])
	}
	if got := r.adapter.Stats().Spawns; got != 2 {
		t.Errorf("%d processes, want 2: a changed default level needs a new pi, a named level the same one", got)
	}
	if thinking[0] == nil || reflect.DeepEqual(thinking[0], thinking[1]) || !reflect.DeepEqual(thinking[1], thinking[2]) {
		t.Errorf("thinking sent %v, %v, %v; want the second turn at low as the third, not at high as the first", thinking[0], thinking[1], thinking[2])
	}
}

// TestRealPi_UnknownModelRefusalIsTyped: a model neither pi's catalogue
// nor the turn's models declare ends the turn failed with refusal
// model_refused, whether pi refused it (an effort named) or the adapter
// did before asking pi (none named); nothing reaches the provider.
func TestRealPi_UnknownModelRefusalIsTyped(t *testing.T) {
	r := newRig(t, nil)
	for _, tc := range []struct {
		name   string
		effort string
		models []sandboxws.ModelsFileEntry
	}{
		{"an effort named, no models", "high", nil},
		{"no effort named, no models", "", nil},
		{"an effort named, another model declared", "high", []sandboxws.ModelsFileEntry{declared([]string{"high"}, "high", 3, 15)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := prompt("unknown", nil)
			model := "anthropic/claude-not-declared"
			cmd.Model = &model
			if tc.effort != "" {
				cmd.Effort = sandboxws.PromptEffort(&tc.effort)
			}
			cmd.Models = tc.models
			res := r.turn(context.Background(), cmd)
			if res.err != nil {
				t.Fatal(res.err)
			}
			ec := res.complete(t)
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Refusal == nil || *ec.Refusal != sandboxws.ExecutionCompleteRefusalModelRefused {
				t.Errorf("outcome %s (%v), refusal %v; want failed, model_refused", ec.Outcome, derefString(ec.Reason), deref(ec.Refusal))
			}
		})
	}
	if n := len(r.fake.Requests()); n != 0 {
		t.Errorf("the fake received %d requests, want none", n)
	}
}

// TestRealPi_ModelsChangeKeepsTheSession: a turn declaring the added model
// at new prices restarts pi on the same session, as a key rotation does:
// its request carries the first turn's history and its steps are priced
// at the new prices; a turn declaring none restarts it again, on a model
// the catalogue lists.
func TestRealPi_ModelsChangeKeepsTheSession(t *testing.T) {
	u := pitest.Usage{Input: 1000, Output: 100}
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		return pitest.MessageEventsUsing(u, "end_turn", pitest.TextBlock(0, fmt.Sprintf("REPLY-%d", n)))
	})
	first := r.turn(context.Background(), onAdded(prompt("TURN-ONE", nil), "", declared([]string{"low", "high"}, "high", 3, 15)))
	checkPriced(t, "turn one", first, usdFor(u, 3, 15))
	conv := first.conversationID
	second := r.turn(context.Background(), onAdded(prompt("TURN-TWO", &conv), "", declared([]string{"low", "high"}, "high", 6, 30)))
	checkPriced(t, "turn two, at new prices", second, usdFor(u, 6, 30))
	if got := r.adapter.Stats().Spawns; got != 2 {
		t.Errorf("%d processes after the prices changed, want 2: the new models file needs a new pi", got)
	}
	third := r.turn(context.Background(), prompt("TURN-THREE", &conv))
	if third.err != nil {
		t.Fatal(third.err)
	}
	if ec := third.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("turn three: outcome %s (%v)", ec.Outcome, derefString(ec.Reason))
	}
	if got := r.adapter.Stats().Spawns; got != 3 {
		t.Errorf("%d processes after the models were dropped, want 3", got)
	}
	reqs := r.fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	for i, want := range []string{"TURN-ONE", "REPLY-0", "TURN-TWO", "REPLY-1"} {
		req := reqs[1+i/2]
		if !strings.Contains(req.MessagesText(), want) {
			t.Errorf("request %d lacks %q of the session's history:\n%s", 2+i/2, want, req.MessagesText())
		}
	}
	if got := r.adapter.Stats().Resolutions[Resumed]; got != 2 {
		t.Errorf("resolutions %v, want both restarts resumed on the session", r.adapter.Stats().Resolutions)
	}
}
