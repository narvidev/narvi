package evalbench_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/domain/evalscore"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/evalbench"
)

// liveHead is the commit a test's live run names.
var liveHead = strings.Repeat("c", 40)

// liveBlock is a valid live block for a set whose runs cover every case.
func liveBlock() *evalbench.LiveRun {
	return &evalbench.LiveRun{RunID: 1, RunAttempt: 1, Workflow: evalbench.LiveWorkflow, HeadSHA: liveHead,
		Ceiling: 10_000_000, NotMeasured: []evalbench.NotMeasuredCase{}}
}

// liveBlockJSON is liveBlock as set.json writes it.
const liveBlockJSON = `{"runId":1,"runAttempt":1,"workflow":"eval-live","headSha":"cccccccccccccccccccccccccccccccccccccccc","ceilingUSD":"10.000000","spentUSD":"0.000000","spentAfterStopUSD":"0.000000","stopped":"","notMeasured":[]}`

// step is one step_finish a fake runtime reports.
type step struct {
	input, output int
	usd           *float64
}

func priced(v float64) step { return step{input: 100, output: 100, usd: &v} }

// fakeCase scripts what the fake executor does for one case.
type fakeCase struct {
	// steps are charged in order, from a goroutine, as a runtime's event
	// stream would charge them.
	steps []step
	// waitForEnd makes the runtime keep running after its steps until
	// the item's context ends (bounded by fakeRunCap); afterEnd are the
	// steps still in flight then.
	waitForEnd bool
	afterEnd   []step
	verdict    []byte
	passes     []evalbench.PassOutput
	err        error
	// errCtx returns the item's context's error as the executor's.
	errCtx bool
	// notStarted reports no model step even when steps were charged.
	notStarted bool
	// onStart runs when the case starts.
	onStart func()
}

// fakeRunCap bounds how long a fake case waits for its context: a test
// whose context is never cancelled fails on what the fake recorded
// instead of hanging.
const fakeRunCap = 3 * time.Second

// fakeExecutor stands in for a runtime's executor: no key, no network.
type fakeExecutor struct {
	runtime      string
	preflightErr error
	preflight    func(evalbench.CurrentValues) error
	secrets      [][]byte
	cases        map[string]fakeCase

	mu         sync.Mutex
	preflights int
	executed   []string
	endedWith  map[string]error
	items      map[string]evalbench.LiveItem
}

func (f *fakeExecutor) Runtime() string { return f.runtime }

func (f *fakeExecutor) Preflight(cur evalbench.CurrentValues) error {
	f.mu.Lock()
	f.preflights++
	f.mu.Unlock()
	if f.preflight != nil {
		return f.preflight(cur)
	}
	return f.preflightErr
}

func (f *fakeExecutor) Secrets() [][]byte { return f.secrets }

func (f *fakeExecutor) Execute(ctx context.Context, item evalbench.LiveItem, meter evalbench.StepMeter) (evalbench.Execution, error) {
	id := item.Case.ID
	f.mu.Lock()
	f.executed = append(f.executed, id)
	if f.items == nil {
		f.items = map[string]evalbench.LiveItem{}
	}
	f.items[id] = item
	f.mu.Unlock()
	fc := f.cases[id]
	if fc.onStart != nil {
		fc.onStart()
	}
	var g errgroup.Group
	g.Go(func() error {
		for _, s := range fc.steps {
			meter.Charge(s.input, s.output, s.usd)
		}
		if !fc.waitForEnd {
			return nil
		}
		timer := time.NewTimer(fakeRunCap)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		for _, s := range fc.afterEnd {
			meter.Charge(s.input, s.output, s.usd)
		}
		return nil
	})
	_ = g.Wait()
	f.mu.Lock()
	if f.endedWith == nil {
		f.endedWith = map[string]error{}
	}
	f.endedWith[id] = ctx.Err()
	f.mu.Unlock()
	err := fc.err
	if fc.errCtx {
		err = ctx.Err()
	}
	return evalbench.Execution{Verdict: fc.verdict, Passes: fc.passes, Started: len(fc.steps) > 0 && !fc.notStarted}, err
}

var _ evalbench.Executor = (*fakeExecutor)(nil)

// caseJSON is validCase under another id: a light review case whose
// defect a valid payload with trueFinding finds.
func caseJSON(id string) string {
	return strings.Replace(validCase, `"id": "a-case"`, `"id": "`+id+`"`, 1)
}

// liveBench builds a bench under a temporary root with the cases ids, the
// default target (every field named, runtime opencode) and no recorded
// set, and returns its layout and the directory a run writes.
func liveBench(t *testing.T, targetJSON string, ids ...string) (evalbench.Layout, string) {
	t.Helper()
	root := t.TempDir()
	schema, err := os.ReadFile(repoLayout.CaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	ph, err := json.Marshal(evalbench.PromptHashes{Prompts: benchPrompts, Combined: evalbench.CombinePromptHashes(benchPrompts)})
	if err != nil {
		t.Fatal(err)
	}
	if targetJSON == "" {
		targetJSON = target(t, nil)
	}
	files := map[string]string{"evals/case.schema.json": string(schema), "evals/target.json": targetJSON, "evals/prompt-hashes.json": string(ph)}
	for _, id := range ids {
		files["evals/cases/"+id+".json"] = caseJSON(id)
	}
	writeFiles(t, root, files)
	return evalbench.Layout{Root: root}, filepath.Join(root, "out")
}

func liveOptions(l evalbench.Layout, out, ceiling string, ex *fakeExecutor) evalbench.LiveOptions {
	return evalbench.LiveOptions{
		Layout: l, CeilingUSD: ceiling, Out: out, Executors: []evalbench.Executor{ex},
		Run:         &evalbench.LiveRunID{ID: 42, Attempt: 1, HeadSHA: liveHead},
		RunDeadline: time.Minute, CaseDeadline: time.Minute,
	}
}

// readSetJSON reads the set a run wrote, as JSON.
func readSetJSON(t *testing.T, out string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(out, "recorded", "set.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func notMeasured(l *evalbench.LiveRun) map[string]evallive.Reason {
	out := map[string]evallive.Reason{}
	for _, nm := range l.NotMeasured {
		out[nm.CaseID] = nm.Reason
	}
	return out
}

// liveNotes is the live block's notes, by case id.
func liveNotes(l *evalbench.LiveRun) map[string]string {
	out := map[string]string{}
	for _, nm := range l.NotMeasured {
		if nm.Note != "" {
			out[nm.CaseID] = nm.Note
		}
	}
	return out
}

func outcomes(res evalbench.Result) map[string]evalscore.Outcome {
	out := map[string]evalscore.Outcome{}
	for _, cs := range res.Summary.PerCase {
		out[cs.CaseID] = cs.Outcome
	}
	return out
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s exists (stat error %v); a refused run creates nothing", path, err)
	}
}

// TestRunLive_RefusesTheCeilingBeforeAnything: a missing, empty, zero,
// over-maximum or malformed ceiling, and every other refusal of the
// request, comes before any executor call and before the run's directory
// exists; only the preflight's own refusal, and an existing directory,
// come after the preflight ran.
func TestRunLive_RefusesTheCeilingBeforeAnything(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ceiling       string
		edit          func(*evalbench.LiveOptions, *fakeExecutor)
		target        string
		precreate     bool
		wantErr       error
		wantText      string
		wantPreflight int
	}{
		{name: "no ceiling", ceiling: "", wantErr: evallive.ErrCeilingMissing},
		{name: "zero", ceiling: "0", wantErr: evallive.ErrCeilingZero},
		{name: "zero with decimals", ceiling: "0.000000", wantErr: evallive.ErrCeilingZero},
		{name: "over the maximum", ceiling: "25.000001", wantErr: evallive.ErrCeilingAboveMax},
		{name: "far over the maximum", ceiling: "250", wantErr: evallive.ErrCeilingAboveMax},
		{name: "negative", ceiling: "-1", wantErr: evallive.ErrCeilingMalformed},
		{name: "an exponent", ceiling: "1e1", wantErr: evallive.ErrCeilingMalformed},
		{name: "a ceiling refused even with every other field wrong", ceiling: "26", target: `{`, wantErr: evallive.ErrCeilingAboveMax,
			edit: func(o *evalbench.LiveOptions, _ *fakeExecutor) {
				o.Cases = []string{"nope"}
				o.Executors = nil
				o.Out = ""
			}},
		{name: "a run id of zero", ceiling: "10", wantText: "positive run id",
			edit: func(o *evalbench.LiveOptions, _ *fakeExecutor) { o.Run.ID = 0 }},
		{name: "a short head", ceiling: "10", wantText: "full commit id",
			edit: func(o *evalbench.LiveOptions, _ *fakeExecutor) { o.Run.HeadSHA = "abc" }},
		{name: "no output directory", ceiling: "10", wantText: "directory it writes",
			edit: func(o *evalbench.LiveOptions, _ *fakeExecutor) { o.Out = "" }},
		{name: "no case deadline", ceiling: "10", wantText: "deadline",
			edit: func(o *evalbench.LiveOptions, _ *fakeExecutor) { o.CaseDeadline = 0 }},
		{name: "an unknown case", ceiling: "10", wantText: `"nope", which is no case`,
			edit: func(o *evalbench.LiveOptions, _ *fakeExecutor) { o.Cases = []string{"a1-case", "nope"} }},
		{name: "a case named twice", ceiling: "10", wantText: "twice",
			edit: func(o *evalbench.LiveOptions, _ *fakeExecutor) { o.Cases = []string{"a1-case", "a1-case"} }},
		{name: "an unnamed target", ceiling: "10", target: "unnamed", wantText: "does not name its light.model"},
		{name: "no executor for the runtime", ceiling: "10", wantText: "no live executor for runtime opencode in this build",
			edit: func(_ *evalbench.LiveOptions, ex *fakeExecutor) { ex.runtime = "pi" }},
		{name: "the preflight refuses", ceiling: "10", wantText: "refuses the run: not today", wantPreflight: 1,
			edit: func(_ *evalbench.LiveOptions, ex *fakeExecutor) { ex.preflightErr = errors.New("not today") }},
		{name: "the directory exists", ceiling: "10", precreate: true, wantText: "already exists", wantPreflight: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targetJSON := tc.target
			switch targetJSON {
			case "unnamed":
				targetJSON = target(t, func(d map[string]any) { d["light"].(map[string]any)["model"] = nil })
			case `{`:
				// A target that does not parse: the ceiling is refused first.
			}
			l, out := liveBench(t, targetJSON, "a1-case", "a2-case")
			ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{"a1-case": {steps: []step{priced(0.1)}}}}
			opts := liveOptions(l, out, tc.ceiling, ex)
			if tc.edit != nil {
				tc.edit(&opts, ex)
			}
			if tc.precreate {
				if err := os.Mkdir(out, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			res, err := evalbench.RunLive(context.Background(), opts)
			switch {
			case err == nil:
				t.Fatal("RunLive accepted the run")
			case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
				t.Fatalf("RunLive error = %v, want %v", err, tc.wantErr)
			case tc.wantText != "" && !strings.Contains(err.Error(), tc.wantText):
				t.Fatalf("RunLive error = %v, want one containing %q", err, tc.wantText)
			}
			if ex.preflights != tc.wantPreflight || len(ex.executed) != 0 || res.Report != "" {
				t.Errorf("preflight called %d times, execute %d times, report %q; want %d, 0 and none", ex.preflights, len(ex.executed), res.Report, tc.wantPreflight)
			}
			if tc.precreate {
				if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
					t.Errorf("the existing directory now holds %v (%v)", entries, err)
				}
				return
			}
			if opts.Out != "" {
				assertAbsent(t, opts.Out)
			}
		})
	}
}

// TestRunLive_StopsAtTheCeiling: cases run one at a time in case-id order;
// the step that brings the spend to the ceiling or above cancels the case
// in flight, which reads not measured (ceiling); no later case starts and
// each reads not_reached; a step still in flight after the cancel is
// counted apart.
func TestRunLive_StopsAtTheCeiling(t *testing.T) {
	t.Run("above the ceiling", func(t *testing.T) {
		l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case", "a4-case")
		ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
			"a1-case": {steps: []step{priced(0.4), priced(0.4)}, verdict: validPayload(trueFinding)},
			"a2-case": {steps: []step{priced(0.4)}, waitForEnd: true, afterEnd: []step{priced(0.4)}, verdict: validPayload(trueFinding)},
			"a3-case": {steps: []step{priced(0.4)}, verdict: validPayload(trueFinding)},
		}}
		res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"a1-case", "a2-case"}; !reflect.DeepEqual(ex.executed, want) {
			t.Fatalf("executed %v, want %v", ex.executed, want)
		}
		if !errors.Is(ex.endedWith["a2-case"], context.Canceled) {
			t.Errorf("the case in flight at the stop ended with %v, want its context cancelled", ex.endedWith["a2-case"])
		}
		live := res.Result.Live
		if live.Spent != 1_200_000 || live.SpentAfterStop != 400_000 || live.Stopped != evallive.ReasonCeiling {
			t.Errorf("spent %d, after the stop %d, stopped %q; want 1200000, 400000, ceiling", live.Spent, live.SpentAfterStop, live.Stopped)
		}
		want := map[string]evallive.Reason{"a2-case": evallive.ReasonCeiling, "a3-case": evallive.ReasonNotReached, "a4-case": evallive.ReasonNotReached}
		if got := notMeasured(live); !reflect.DeepEqual(got, want) {
			t.Errorf("not measured %v, want %v", got, want)
		}
		block := readSetJSON(t, out)["live"].(map[string]any)
		if block["spentUSD"] != "1.200000" || block["spentAfterStopUSD"] != "0.400000" || block["ceilingUSD"] != "1.000000" || block["stopped"] != "ceiling" {
			t.Errorf("live block %v", block)
		}
		wantOutcomes := map[string]evalscore.Outcome{"a1-case": evalscore.OutcomeAccepted, "a2-case": evalscore.OutcomeNotRun,
			"a3-case": evalscore.OutcomeNotRun, "a4-case": evalscore.OutcomeNotRun}
		if got := outcomes(res.Result); !reflect.DeepEqual(got, wantOutcomes) {
			t.Errorf("outcomes %v, want %v", got, wantOutcomes)
		}
	})
	t.Run("exactly at the ceiling", func(t *testing.T) {
		l, out := liveBench(t, "", "a1-case", "a2-case")
		ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
			"a1-case": {steps: []step{priced(0.5), priced(0.5)}, waitForEnd: true, verdict: validPayload(trueFinding)},
			"a2-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
		}}
		res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"a1-case"}; !reflect.DeepEqual(ex.executed, want) {
			t.Fatalf("executed %v, want %v: no case starts once the spend equals the ceiling", ex.executed, want)
		}
		live := res.Result.Live
		want := map[string]evallive.Reason{"a1-case": evallive.ReasonCeiling, "a2-case": evallive.ReasonNotReached}
		if got := notMeasured(live); !reflect.DeepEqual(got, want) || live.Spent != 1_000_000 || live.Stopped != evallive.ReasonCeiling {
			t.Errorf("not measured %v, spent %d, stopped %q; want %v, 1000000, ceiling", got, live.Spent, live.Stopped, want)
		}
	})
}

// TestRunLive_StopsOnAnUnpricedStep: a step that spent tokens with no
// price stops the run at once: the meter can no longer prove the ceiling
// held.
func TestRunLive_StopsOnAnUnpricedStep(t *testing.T) {
	zero := 0.0
	for _, tc := range []struct {
		name string
		step step
	}{
		{"no cost", step{input: 50, output: 10}},
		{"a cost of zero", step{input: 50, output: 10, usd: &zero}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case")
			ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
				"a1-case": {steps: []step{priced(0.3)}, verdict: validPayload(trueFinding)},
				"a2-case": {steps: []step{priced(0.1), tc.step}, waitForEnd: true, afterEnd: []step{priced(0.2)}, verdict: validPayload(trueFinding)},
				"a3-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
			}}
			res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "10", ex))
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"a1-case", "a2-case"}; !reflect.DeepEqual(ex.executed, want) {
				t.Fatalf("executed %v, want %v", ex.executed, want)
			}
			if !errors.Is(ex.endedWith["a2-case"], context.Canceled) {
				t.Errorf("the case in flight ended with %v, want its context cancelled", ex.endedWith["a2-case"])
			}
			live := res.Result.Live
			want := map[string]evallive.Reason{"a2-case": evallive.ReasonUnpriced, "a3-case": evallive.ReasonNotReached}
			if got := notMeasured(live); !reflect.DeepEqual(got, want) || live.Stopped != evallive.ReasonUnpriced ||
				live.Spent != 400_000 || live.SpentAfterStop != 200_000 {
				t.Errorf("not measured %v, stopped %q, spent %d, after %d; want %v, unpriced, 400000, 200000", got, live.Stopped, live.Spent, live.SpentAfterStop, want)
			}
			if !strings.Contains(res.Report, "on an unpriced step") {
				t.Errorf("the report does not say the run stopped on an unpriced step:\n%s", res.Report)
			}
		})
	}
}

// pricedAndUnpriced returns a model the runtime's catalogue prices and
// one it lists without a price, read off the catalogue itself.
func pricedAndUnpriced(t *testing.T, runtime string) (string, string) {
	t.Helper()
	var p, u string
	switch runtime {
	case "opencode":
		for _, prov := range modelcatalog.Catalog() {
			for _, m := range prov.Models {
				switch {
				case m.Cost.Input > 0 && m.Cost.Output > 0 && p == "":
					p = prov.ID + "/" + m.ID
				case m.Cost.Input == 0 && m.Cost.Output == 0 && u == "":
					u = prov.ID + "/" + m.ID
				}
			}
		}
	case "pi":
		for _, prov := range modelcatalog.PiCatalog().Providers {
			for _, m := range prov.Models {
				switch {
				case m.Cost != nil && p == "":
					p = prov.ID + "/" + m.ID
				case m.Cost == nil && u == "":
					u = prov.ID + "/" + m.ID
				}
			}
		}
	}
	if p == "" || u == "" {
		t.Fatalf("the %s catalogue holds no priced model (%q) or no unpriced one (%q)", runtime, p, u)
	}
	return p, u
}

// TestRequirePricedTarget: every model the target names is priced in its
// runtime's catalogue, or the run is refused; the counter-reviewer "none"
// names no model.
func TestRequirePricedTarget(t *testing.T) {
	for _, runtime := range []string{"opencode", "pi"} {
		pricedModel, unpricedModel := pricedAndUnpriced(t, runtime)
		values := func(light, deep, counter string) evalbench.CurrentValues {
			return evalbench.CurrentValues{Stamp: evalscore.Stamp{RuntimeName: runtime, LightModel: light, DeepModel: deep, CounterReviewerModel: counter}}
		}
		for _, tc := range []struct {
			name    string
			cur     evalbench.CurrentValues
			wantErr string
		}{
			{name: "every model priced", cur: values(pricedModel, pricedModel, pricedModel)},
			{name: "no counter-reviewer", cur: values(pricedModel, pricedModel, evalbench.NoCounterReviewer)},
			{name: "an unpriced light model", cur: values(unpricedModel, pricedModel, pricedModel), wantErr: unpricedModel},
			{name: "an unknown deep model", cur: values(pricedModel, "acme/no-such-model", pricedModel), wantErr: "acme/no-such-model"},
			{name: "an unknown counter-reviewer", cur: values(pricedModel, pricedModel, "acme/other"), wantErr: "acme/other"},
		} {
			t.Run(runtime+"/"+tc.name, func(t *testing.T) {
				err := evalbench.RequirePricedTarget(tc.cur)
				if tc.wantErr == "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("RequirePricedTarget = %v, want a refusal naming %q", err, tc.wantErr)
				}
			})
		}
	}
	if err := evalbench.RequirePricedTarget(evalbench.CurrentValues{Stamp: evalscore.Stamp{RuntimeName: "other"}}); err == nil {
		t.Error("a runtime with no catalogue passed")
	}
}

// TestRunLive_RefusesAnUnpricedTargetModel: an executor's preflight
// refuses a target naming a model its runtime's catalogue does not price,
// before any case runs and before the directory exists.
func TestRunLive_RefusesAnUnpricedTargetModel(t *testing.T) {
	pricedModel, unpricedModel := pricedAndUnpriced(t, "opencode")
	for _, tc := range []struct {
		name    string
		light   string
		wantErr bool
	}{
		{"priced", pricedModel, false},
		{"unpriced", unpricedModel, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			targetJSON := target(t, func(d map[string]any) {
				d["light"].(map[string]any)["model"] = tc.light
				d["deep"].(map[string]any)["model"] = pricedModel
				d["deep"].(map[string]any)["counterReviewerModel"] = evalbench.NoCounterReviewer
			})
			l, out := liveBench(t, targetJSON, "a1-case")
			ex := &fakeExecutor{runtime: "opencode", preflight: evalbench.RequirePricedTarget,
				cases: map[string]fakeCase{"a1-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)}}}
			_, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
			if !tc.wantErr {
				if err != nil || len(ex.executed) != 1 {
					t.Fatalf("RunLive = %v, executed %v; want the run", err, ex.executed)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), unpricedModel) || len(ex.executed) != 0 {
				t.Fatalf("RunLive = %v, executed %v; want a refusal naming %s before any case", err, ex.executed, unpricedModel)
			}
			assertAbsent(t, out)
		})
	}
}

// TestRunLive_DeadlineIsNoVerdict: a case's turn runs under the case
// deadline (production's TurnDeadline); one that started and reaches it
// is the reviewer's failure, measured, never "not measured": with no
// verdict posted it reads no_verdict, even when the executor returns the
// context's error, and the run goes on. A turn that reaches it with no
// model step never ran the reviewer: not measured (executor_failed).
func TestRunLive_DeadlineIsNoVerdict(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case", "a4-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
		"a1-case": {steps: []step{priced(0.1)}, waitForEnd: true},
		"a2-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
		"a3-case": {steps: []step{priced(0.1)}, waitForEnd: true, errCtx: true},
		"a4-case": {waitForEnd: true, errCtx: true},
	}}
	opts := liveOptions(l, out, "1", ex)
	opts.CaseDeadline = 100 * time.Millisecond
	res, err := evalbench.RunLive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a1-case", "a3-case", "a4-case"} {
		if !errors.Is(ex.endedWith[id], context.DeadlineExceeded) {
			t.Fatalf("%s ended with %v, want its deadline", id, ex.endedWith[id])
		}
	}
	want := map[string]evalscore.Outcome{"a1-case": evalscore.OutcomeNoVerdict, "a2-case": evalscore.OutcomeAccepted,
		"a3-case": evalscore.OutcomeNoVerdict, "a4-case": evalscore.OutcomeNotRun}
	if got := outcomes(res.Result); !reflect.DeepEqual(got, want) {
		t.Errorf("outcomes %v, want %v", got, want)
	}
	wantNotMeasured := map[string]evallive.Reason{"a4-case": evallive.ReasonExecutorFailed}
	if got := notMeasured(res.Result.Live); !reflect.DeepEqual(got, wantNotMeasured) || res.Result.Live.Stopped != "" {
		t.Errorf("not measured %v, stopped %q; want %v, none", got, res.Result.Live.Stopped, wantNotMeasured)
	}
	if got := liveNotes(res.Result.Live)["a4-case"]; got != "no model step before the case deadline" {
		t.Errorf("a4-case's note %q", got)
	}
	for _, line := range []string{"- `a1-case`: measured with what it posted; its turn reached the case deadline",
		"- `a3-case`: measured with what it posted; its turn reached the case deadline"} {
		if !strings.Contains(res.Report, line) {
			t.Errorf("the report lacks %q:\n%s", line, res.Report)
		}
	}
}

// TestRunLive_RunDeadlinePassesBetweenCases: a run whose deadline passes
// after a case ended and before the next starts reads stopped at its
// deadline, the cases it never started not measured (run_deadline), and
// the set it writes says so.
func TestRunLive_RunDeadlinePassesBetweenCases(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
		"a1-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
		"a2-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
	}}
	opts := liveOptions(l, out, "1", ex)
	opts.RunDeadline = 300 * time.Millisecond
	opts = evalbench.WithBeforeItem(opts, func(runCtx context.Context, id string) {
		if id != "a2-case" {
			return
		}
		timer := time.NewTimer(fakeRunCap)
		defer timer.Stop()
		select {
		case <-runCtx.Done():
		case <-timer.C:
		}
	})
	res, err := evalbench.RunLive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a1-case"}; !reflect.DeepEqual(ex.executed, want) {
		t.Fatalf("executed %v, want %v", ex.executed, want)
	}
	live := res.Result.Live
	want := map[string]evallive.Reason{"a2-case": evallive.ReasonRunDeadline, "a3-case": evallive.ReasonRunDeadline}
	if got := notMeasured(live); !reflect.DeepEqual(got, want) || live.Stopped != evallive.ReasonRunDeadline {
		t.Errorf("not measured %v, stopped %q; want %v, run_deadline", got, live.Stopped, want)
	}
	if got := outcomes(res.Result)["a1-case"]; got != evalscore.OutcomeAccepted {
		t.Errorf("a1-case reads %v, want accepted", got)
	}
	if block := readSetJSON(t, out)["live"].(map[string]any); block["stopped"] != "run_deadline" {
		t.Errorf("live block %v", block)
	}
}

// TestRunLive_RunDeadlineStopsTheRun: past the run's deadline no case
// starts; the case it cuts and every later one read not measured
// (run_deadline), and the run reads stopped at its deadline.
func TestRunLive_RunDeadlineStopsTheRun(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
		"a1-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
		"a2-case": {steps: []step{priced(0.1)}, waitForEnd: true, verdict: validPayload(trueFinding)},
	}}
	opts := liveOptions(l, out, "1", ex)
	opts.RunDeadline = 200 * time.Millisecond
	res, err := evalbench.RunLive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	live := res.Result.Live
	want := map[string]evallive.Reason{"a2-case": evallive.ReasonRunDeadline, "a3-case": evallive.ReasonRunDeadline}
	if got := notMeasured(live); !reflect.DeepEqual(got, want) || live.Stopped != evallive.ReasonRunDeadline || live.SpentAfterStop != 0 {
		t.Errorf("not measured %v, stopped %q, after %d; want %v, run_deadline, 0", got, live.Stopped, live.SpentAfterStop, want)
	}
	if want := []string{"a1-case", "a2-case"}; !reflect.DeepEqual(ex.executed, want) {
		t.Errorf("executed %v, want %v", ex.executed, want)
	}
}

// TestRunLive_ExecutorFailure: a case did not start when no model step
// was charged for it and the executor says none happened; it reads not
// measured (executor_failed), with or without an error, and the run goes
// on. A step the frame charged starts the case whatever the executor
// says. An executor error after the first step with no verdict posted is
// a failure of the bench, not of the reviewer: not measured
// (executor_failed); with a verdict posted, the case is measured with it.
// A head holding the runtime's own configuration is not run
// (runtime_config). The set's live block carries each such case's note.
func TestRunLive_ExecutorFailure(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case", "a4-case", "a5-case", "a6-case", "a7-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
		"a1-case": {err: errors.New("opencode serve did not boot")},
		"a2-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
		"a3-case": {steps: []step{priced(0.1)}, err: errors.New("the event stream broke")},
		"a4-case": {err: errors.Join(errors.New("opencode.json at the head"), evalbench.ErrRuntimeConfig)},
		"a5-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding), err: errors.New("the recorder fell over")},
		"a6-case": {},
		"a7-case": {steps: []step{priced(0.1)}, notStarted: true, verdict: validPayload(trueFinding)},
	}}
	res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
	if err != nil {
		t.Fatal(err)
	}
	if len(ex.executed) != 7 {
		t.Fatalf("executed %v, want every case", ex.executed)
	}
	want := map[string]evallive.Reason{"a1-case": evallive.ReasonExecutorFailed, "a3-case": evallive.ReasonExecutorFailed,
		"a4-case": evallive.ReasonRuntimeConfig, "a6-case": evallive.ReasonExecutorFailed}
	if got := notMeasured(res.Result.Live); !reflect.DeepEqual(got, want) {
		t.Errorf("not measured %v, want %v", got, want)
	}
	wantOutcomes := map[string]evalscore.Outcome{"a1-case": evalscore.OutcomeNotRun, "a2-case": evalscore.OutcomeAccepted,
		"a3-case": evalscore.OutcomeNotRun, "a4-case": evalscore.OutcomeNotRun, "a5-case": evalscore.OutcomeAccepted,
		"a6-case": evalscore.OutcomeNotRun, "a7-case": evalscore.OutcomeAccepted}
	if got := outcomes(res.Result); !reflect.DeepEqual(got, wantOutcomes) {
		t.Errorf("outcomes %v, want %v", got, wantOutcomes)
	}
	wantNotes := map[string]string{
		"a1-case": "before its first model step: opencode serve did not boot",
		"a3-case": "after its first model step, with no verdict posted: the event stream broke",
		"a4-case": "opencode.json at the head\n" + evalbench.ErrRuntimeConfig.Error(),
		"a6-case": "the executor ended the case with no model step",
	}
	if got := liveNotes(res.Result.Live); !reflect.DeepEqual(got, wantNotes) {
		t.Errorf("notes %q, want %q", got, wantNotes)
	}
	var written []any
	for _, nm := range readSetJSON(t, out)["live"].(map[string]any)["notMeasured"].([]any) {
		written = append(written, nm.(map[string]any)["note"])
	}
	if want := []any{wantNotes["a1-case"], wantNotes["a3-case"], wantNotes["a4-case"], wantNotes["a6-case"]}; !reflect.DeepEqual(written, want) {
		t.Errorf("the set's notes %q, want %q", written, want)
	}
	for _, text := range []string{
		"| `a3-case` | executor failed: a failure of the bench, not of the reviewer (after its first model step, with no verdict posted: the event stream broke) |",
		"- `a5-case`: measured with the verdict it posted; the executor failed after it: the recorder fell over",
	} {
		if !strings.Contains(res.Report, text) {
			t.Errorf("the report lacks %q:\n%s", text, res.Report)
		}
	}
}

// TestRunLive_ExecutorFailedOnEveryCase: a run fails, after writing its
// set and its report, when every case it executed failed in the executor
// (executor_failed, before or after a first step): the bench failed, not
// the reviewer. A run that measured a case, stopped one at its ceiling,
// or left one to its tree's own runtime configuration does not fail.
func TestRunLive_ExecutorFailedOnEveryCase(t *testing.T) {
	bootFailed := fakeCase{err: errors.New("opencode serve did not boot")}
	streamBroke := fakeCase{steps: []step{priced(0.1)}, err: errors.New("the event stream broke")}
	measured := fakeCase{steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)}
	runtimeConfig := fakeCase{err: errors.Join(errors.New("opencode.json at the head"), evalbench.ErrRuntimeConfig)}
	for _, tc := range []struct {
		name    string
		ceiling string
		cases   map[string]fakeCase
		wantErr bool
	}{
		{name: "every case failed, before or after a step", ceiling: "1", cases: map[string]fakeCase{"a1-case": bootFailed, "a2-case": streamBroke, "a3-case": {}}, wantErr: true},
		{name: "one case measured", ceiling: "1", cases: map[string]fakeCase{"a1-case": bootFailed, "a2-case": measured, "a3-case": streamBroke}},
		{name: "one case's tree holds its runtime's configuration", ceiling: "1", cases: map[string]fakeCase{"a1-case": bootFailed, "a2-case": runtimeConfig, "a3-case": bootFailed}},
		{name: "every case's tree holds its runtime's configuration", ceiling: "1", cases: map[string]fakeCase{"a1-case": runtimeConfig, "a2-case": runtimeConfig, "a3-case": runtimeConfig}},
		{name: "a case stopped at the ceiling", ceiling: "0.1", cases: map[string]fakeCase{"a1-case": bootFailed, "a2-case": streamBroke, "a3-case": measured}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case")
			ex := &fakeExecutor{runtime: "opencode", cases: tc.cases}
			res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, tc.ceiling, ex))
			if got := errors.Is(err, evalbench.ErrExecutorFailedEveryCase); got != tc.wantErr || (err != nil && !tc.wantErr) {
				t.Fatalf("RunLive = %v; want ErrExecutorFailedEveryCase: %v", err, tc.wantErr)
			}
			if !res.SetWritten {
				t.Fatal("the set was not written")
			}
			if _, err := os.Stat(filepath.Join(out, "report.md")); err != nil {
				t.Fatalf("the report was not written: %v", err)
			}
		})
	}
}

// TestRunLive_ALongNoteIsCut: an executor's error longer than a note
// holds is cut to MaxLiveNote characters, and the set still writes.
func TestRunLive_ALongNoteIsCut(t *testing.T) {
	l, out := liveBench(t, "", "a1-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{"a1-case": {err: errors.New(strings.Repeat("é", 2*evalbench.MaxLiveNote))}}}
	res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
	// Its one case failed in the executor, which fails the run once the
	// set is written.
	if !errors.Is(err, evalbench.ErrExecutorFailedEveryCase) || !res.SetWritten {
		t.Fatalf("RunLive = %v, set written %v; want %v after the set", err, res.SetWritten, evalbench.ErrExecutorFailedEveryCase)
	}
	note := liveNotes(res.Result.Live)["a1-case"]
	if n := utf8.RuneCountInString(note); n != evalbench.MaxLiveNote || !strings.HasSuffix(note, "...") {
		t.Errorf("note of %d characters, want %d ending in ...: %q", n, evalbench.MaxLiveNote, note)
	}
}

// TestRunLive_UnnamedTargetRefused: a target leaving any model or effort
// null is refused before the executor is asked anything.
func TestRunLive_UnnamedTargetRefused(t *testing.T) {
	for _, field := range [][2]string{{"light", "model"}, {"light", "effort"}, {"deep", "model"}, {"deep", "effort"}, {"deep", "counterReviewerModel"}} {
		t.Run(field[0]+"."+field[1], func(t *testing.T) {
			l, out := liveBench(t, target(t, func(d map[string]any) { d[field[0]].(map[string]any)[field[1]] = nil }), "a1-case")
			ex := &fakeExecutor{runtime: "opencode"}
			_, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
			if err == nil || !strings.Contains(err.Error(), field[0]+"."+field[1]) || ex.preflights != 0 || len(ex.executed) != 0 {
				t.Fatalf("RunLive = %v, preflight %d, executed %v; want a refusal naming %s.%s before the executor", err, ex.preflights, ex.executed, field[0], field[1])
			}
			assertAbsent(t, out)
		})
	}
}

// TestRunLive_CasesFilter: -cases runs exactly the cases it names; every
// other case reads not measured (not_selected).
func TestRunLive_CasesFilter(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
		"a2-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
	}}
	opts := liveOptions(l, out, "1", ex)
	opts.Cases = []string{"a2-case"}
	res, err := evalbench.RunLive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a2-case"}; !reflect.DeepEqual(ex.executed, want) {
		t.Fatalf("executed %v, want %v", ex.executed, want)
	}
	want := map[string]evallive.Reason{"a1-case": evallive.ReasonNotSelected, "a3-case": evallive.ReasonNotSelected}
	if got := notMeasured(res.Result.Live); !reflect.DeepEqual(got, want) {
		t.Errorf("not measured %v, want %v", got, want)
	}
}

// TestRunLive_WritesASetRecordedModeReplays: the set a live run writes is
// the next recorded set: recorded mode loads it and measures it under the
// same stamp, case by case, the stopped and unreached cases reading
// not_run; the report is the same bytes on disk and returned.
func TestRunLive_WritesASetRecordedModeReplays(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
		"a1-case": {steps: []step{priced(0.6)}, verdict: validPayload(trueFinding), passes: []evalbench.PassOutput{{Name: "fact-check", Output: "kept all"}}},
		"a2-case": {steps: []step{priced(0.6)}, verdict: validPayload(trueFinding)},
	}}
	live, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
	if err != nil {
		t.Fatal(err)
	}
	if !live.SetWritten {
		t.Fatal("the run wrote no set")
	}
	onDisk, err := os.ReadFile(filepath.Join(out, "report.md"))
	if err != nil || string(onDisk) != live.Report || !strings.HasPrefix(live.Report, "# Review bench: live run") {
		t.Fatalf("report.md (%v) differs from the report returned, or is not a live run's:\n%s", err, live.Report)
	}
	item := ex.items["a1-case"]
	if item.Depth != reviewtriage.DepthLight || item.Model != "small" || item.Effort != "default" || item.CounterReviewer != "" || item.Arm != "" || item.Index != 0 {
		t.Errorf("a1-case's item %+v; want light, small, default, no counter-reviewer, arm \"\", index 0", item)
	}

	if err := os.Rename(filepath.Join(out, "recorded"), l.Recorded()); err != nil {
		t.Fatal(err)
	}
	res, err := evalbench.RunRecorded(evalbench.Options{Layout: l})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.NotMeasured) != 0 || res.SetSource != evalbench.SourceLive {
		t.Fatalf("recorded mode reads the set as not measuring: %v", res.NotMeasured)
	}
	want := map[string]evalscore.Outcome{"a1-case": evalscore.OutcomeAccepted, "a2-case": evalscore.OutcomeNotRun, "a3-case": evalscore.OutcomeNotRun}
	if got := outcomes(res); !reflect.DeepEqual(got, want) {
		t.Errorf("outcomes %v, want %v", got, want)
	}
	if res.Live == nil || res.Live.RunID != 42 || res.Live.HeadSHA != liveHead {
		t.Fatalf("recorded mode lost the live block: %+v", res.Live)
	}
	report := res.Markdown()
	for _, text := range []string{"# Review bench: recorded run", "## The live run that produced the set", "`eval-live` run 42, attempt 1", "| `a2-case` | ceiling: in flight when the run reached its ceiling |", "| `a3-case` | not reached"} {
		if !strings.Contains(report, text) {
			t.Errorf("the recorded report lacks %q:\n%s", text, report)
		}
	}
	if got := res.Replays[0].Passes; got != 1 {
		t.Errorf("a1-case replayed %d passes, want 1", got)
	}
}

// TestRunLive_LocalRunWritesTheReportOnly: without a workflow run named,
// the run writes no set a person could commit as live, only the report.
func TestRunLive_LocalRunWritesTheReportOnly(t *testing.T) {
	l, out := liveBench(t, "", "a1-case")
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{"a1-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)}}}
	opts := liveOptions(l, out, "1", ex)
	opts.Run = nil
	res, err := evalbench.RunLive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, filepath.Join(out, "recorded"))
	if res.SetWritten || !strings.Contains(res.Report, "no set was written") || !strings.Contains(res.Report, "| Run | local, no workflow run named |") {
		t.Errorf("set written %v; report:\n%s", res.SetWritten, res.Report)
	}
	if got := outcomes(res.Result); got["a1-case"] != evalscore.OutcomeAccepted {
		t.Errorf("outcomes %v, want a1-case accepted", got)
	}
	if _, err := os.Stat(filepath.Join(out, "report.md")); err != nil {
		t.Error(err)
	}
}

// testKey is the credential the credential tests plant; escapedKey is the
// same bytes as a JSON string escapes them.
const (
	testKey    = "sk-test-0123456789abcdef"
	escapedKey = `\u0073k-test-0123456789abcdef`
)

// assertNoKey fails on any file under dir that holds key, as written or
// decoded from JSON, and returns how many files it read.
func assertNoKey(t *testing.T, dir, key string) int {
	t.Helper()
	var read int
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		var decoded any
		if json.Unmarshal(raw, &decoded) == nil {
			if again, err := json.Marshal(decoded); err == nil && bytes.Contains(again, []byte(key)) {
				t.Errorf("%s holds the credential once decoded", path)
			}
		}
		if bytes.Contains(raw, []byte(key)) {
			t.Errorf("%s holds the credential", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return read
}

// TestRunLive_CredentialInAnOutputIsDropped: an output holding a
// credential's bytes (a verdict, a pass's name or output, an executor's
// error), as written or escaped in a JSON string, drops every output of
// its case, which reads not measured (credential); nothing written holds
// the credential, and the run fails after writing the set and the report.
func TestRunLive_CredentialInAnOutputIsDropped(t *testing.T) {
	finding := func(description string) []byte {
		return validPayload(`{"severity":"high","filePath":"a/b.go","line":5,"description":"` + description + `","source":"primary","defectClass":"error_path","repairScope":"local"}`)
	}
	l, out := liveBench(t, "", "a1-case", "a2-case", "a3-case", "a4-case", "a5-case", "a6-case", "a7-case", "a8-case")
	ex := &fakeExecutor{runtime: "opencode", secrets: [][]byte{nil, []byte(testKey)}, cases: map[string]fakeCase{
		"a1-case": {steps: []step{priced(0.1)}, verdict: finding(testKey)},
		"a2-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding), passes: []evalbench.PassOutput{{Name: "fact-check", Output: "env: " + testKey}}},
		"a3-case": {err: errors.New("boot failed with " + testKey)},
		"a4-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)},
		"a5-case": {steps: []step{priced(0.1)}, verdict: finding(escapedKey)},
		"a6-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding), passes: []evalbench.PassOutput{{Name: testKey, Output: "kept all"}}},
		"a7-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding), passes: []evalbench.PassOutput{{Name: "fact-check", Output: `{"kept":["` + escapedKey + `"]}`}}},
		"a8-case": {steps: []step{priced(0.1)}, verdict: []byte(`{"verdict":"` + escapedKey + `","verdict":"approve"}`)},
	}}
	res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
	if !errors.Is(err, evalbench.ErrCredentialInOutput) {
		t.Fatalf("RunLive = %v, want %v", err, evalbench.ErrCredentialInOutput)
	}
	want := map[string]evallive.Reason{}
	for _, id := range []string{"a1-case", "a2-case", "a3-case", "a5-case", "a6-case", "a7-case", "a8-case"} {
		want[id] = evallive.ReasonCredential
	}
	if got := notMeasured(res.Result.Live); !reflect.DeepEqual(got, want) {
		t.Errorf("not measured %v, want %v", got, want)
	}
	if got := liveNotes(res.Result.Live); len(got) != 0 {
		t.Errorf("a case that leaked kept a note: %q", got)
	}
	if got := outcomes(res.Result); got["a4-case"] != evalscore.OutcomeAccepted {
		t.Errorf("outcomes %v, want a4-case measured", got)
	}
	if written := assertNoKey(t, out, testKey); written < 4 || !res.SetWritten || strings.Contains(res.Report, testKey) {
		t.Errorf("%d files written, set written %v; want the set and the report, the report without the credential", written, res.SetWritten)
	}
}

// TestRunLive_CredentialInAStoppedCaseFailsTheRun: a credential in the
// outputs of the case in flight when the run stopped (its ceiling, an
// unpriced step, its deadline) fails the run too; the case reads the
// stop's reason, and nothing written holds the credential.
func TestRunLive_CredentialInAStoppedCaseFailsTheRun(t *testing.T) {
	leaky := fakeCase{waitForEnd: true, verdict: validPayload(`{"severity":"high","filePath":"a/b.go","line":5,"description":"` + testKey + `","source":"primary","defectClass":"error_path","repairScope":"local"}`),
		err: errors.New("stopped with " + testKey)}
	for _, tc := range []struct {
		name  string
		steps []step
		edit  func(*evalbench.LiveOptions)
		want  evallive.Reason
	}{
		{name: "ceiling", steps: []step{priced(1)}, want: evallive.ReasonCeiling},
		{name: "unpriced", steps: []step{{input: 5, output: 5}}, want: evallive.ReasonUnpriced},
		{name: "run deadline", steps: []step{priced(0.1)}, want: evallive.ReasonRunDeadline,
			edit: func(o *evalbench.LiveOptions) { o.RunDeadline = 100 * time.Millisecond }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, out := liveBench(t, "", "a1-case")
			fc := leaky
			fc.steps = tc.steps
			ex := &fakeExecutor{runtime: "opencode", secrets: [][]byte{[]byte(testKey)}, cases: map[string]fakeCase{"a1-case": fc}}
			opts := liveOptions(l, out, "1", ex)
			if tc.edit != nil {
				tc.edit(&opts)
			}
			res, err := evalbench.RunLive(context.Background(), opts)
			if !errors.Is(err, evalbench.ErrCredentialInOutput) {
				t.Fatalf("RunLive = %v, want %v", err, evalbench.ErrCredentialInOutput)
			}
			if got := notMeasured(res.Result.Live); got["a1-case"] != tc.want || res.Result.Live.Stopped != tc.want {
				t.Errorf("not measured %v, stopped %q; want a1-case %s", got, res.Result.Live.Stopped, tc.want)
			}
			assertNoKey(t, out, testKey)
		})
	}
}

// TestRunLive_CredentialInTheReportWritesNothing: the report is rendered
// and scanned before anything is written; one holding a credential (here
// the head the run names, standing in for one) writes neither the set nor
// the report.
func TestRunLive_CredentialInTheReportWritesNothing(t *testing.T) {
	l, out := liveBench(t, "", "a1-case")
	ex := &fakeExecutor{runtime: "opencode", secrets: [][]byte{[]byte(liveHead)},
		cases: map[string]fakeCase{"a1-case": {steps: []step{priced(0.1)}, verdict: validPayload(trueFinding)}}}
	res, err := evalbench.RunLive(context.Background(), liveOptions(l, out, "1", ex))
	if err == nil || !strings.Contains(err.Error(), "report held a credential") || res.Report != "" {
		t.Fatalf("RunLive = %v, report %q; want the report refused", err, res.Report)
	}
	assertAbsent(t, filepath.Join(out, "recorded"))
	assertAbsent(t, filepath.Join(out, "report.md"))
}

// concurrentExecutor charges one case's steps from several goroutines at
// once, as a runtime's sub-tasks do, and counts the decisions it got.
type concurrentExecutor struct {
	goroutines, steps int
	usd               float64

	mu        sync.Mutex
	continues int
	stops     int
	endedWith error
}

func (c *concurrentExecutor) Runtime() string                         { return "opencode" }
func (c *concurrentExecutor) Preflight(evalbench.CurrentValues) error { return nil }
func (c *concurrentExecutor) Secrets() [][]byte                       { return nil }

func (c *concurrentExecutor) Execute(ctx context.Context, _ evalbench.LiveItem, meter evalbench.StepMeter) (evalbench.Execution, error) {
	start := make(chan struct{})
	var g errgroup.Group
	for range c.goroutines {
		g.Go(func() error {
			<-start
			for range c.steps {
				usd := c.usd
				d := meter.Charge(10, 10, &usd)
				c.mu.Lock()
				if d == evallive.Continue {
					c.continues++
				} else {
					c.stops++
				}
				c.mu.Unlock()
			}
			return nil
		})
	}
	close(start)
	_ = g.Wait()
	c.endedWith = ctx.Err()
	return evalbench.Execution{Started: true}, nil
}

// TestRunLive_ConcurrentCharges: steps charged from several goroutines at
// once cross the ceiling exactly once: the meter lets through exactly the
// steps below it, the one that reaches it stops the run, and every later
// one is counted apart, so spent plus spent after the stop is all that was
// charged.
func TestRunLive_ConcurrentCharges(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case")
	ex := &concurrentExecutor{goroutines: 8, steps: 50, usd: 0.01}
	opts := liveOptions(l, out, "1", nil)
	opts.Executors = []evalbench.Executor{ex}
	res, err := evalbench.RunLive(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	live := res.Result.Live
	const total, ceiling = 8 * 50 * 10_000, 1_000_000
	if live.Spent != ceiling || live.Spent+live.SpentAfterStop != total || live.Stopped != evallive.ReasonCeiling {
		t.Errorf("spent %d, after the stop %d, stopped %q; want %d, %d in all, ceiling", live.Spent, live.SpentAfterStop, live.Stopped, ceiling, total)
	}
	if ex.continues != ceiling/10_000-1 || ex.stops != 8*50-ex.continues {
		t.Errorf("%d charges went on and %d stopped; want %d and %d: one crossing", ex.continues, ex.stops, ceiling/10_000-1, 8*50-(ceiling/10_000-1))
	}
	if !errors.Is(ex.endedWith, context.Canceled) {
		t.Errorf("the case ended with %v, want its context cancelled by the stop", ex.endedWith)
	}
	want := map[string]evallive.Reason{"a1-case": evallive.ReasonCeiling, "a2-case": evallive.ReasonNotReached}
	if got := notMeasured(live); !reflect.DeepEqual(got, want) {
		t.Errorf("not measured %v, want %v", got, want)
	}
}

// TestRunLive_InterruptedWritesNoSet: a run whose own context ends (the
// process interrupted) returns that error and writes no set.
func TestRunLive_InterruptedWritesNoSet(t *testing.T) {
	l, out := liveBench(t, "", "a1-case", "a2-case")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ex := &fakeExecutor{runtime: "opencode", cases: map[string]fakeCase{
		"a1-case": {steps: []step{priced(0.1)}, waitForEnd: true, verdict: validPayload(trueFinding), onStart: cancel},
	}}
	_, err := evalbench.RunLive(ctx, liveOptions(l, out, "1", ex))
	if !errors.Is(err, context.Canceled) || !errors.Is(ex.endedWith["a1-case"], context.Canceled) {
		t.Fatalf("RunLive = %v, a1-case ended with %v; want the interruption", err, ex.endedWith["a1-case"])
	}
	if want := []string{"a1-case"}; !reflect.DeepEqual(ex.executed, want) {
		t.Errorf("executed %v, want %v", ex.executed, want)
	}
	assertAbsent(t, filepath.Join(out, "recorded"))
	assertAbsent(t, filepath.Join(out, "report.md"))
}

// TestRecordedSet_LiveBlock: a live set's live block round-trips; it is
// required on a live set and refused on a seed; a case listed twice, or
// both run and listed, is refused, and so is every field out of its
// form; a live set leaving a case of the bench in neither its runs nor
// its block is refused when produced.
func TestRecordedSet_LiveBlock(t *testing.T) {
	c := mustCase(t, validCase)
	other := mustCase(t, caseJSON("b-case"))
	run := runAt(c, currentValues.Stamp, reviewtriage.DepthLight, validPayload(trueFinding))
	block := func(edit func(*evalbench.LiveRun)) *evalbench.LiveRun {
		l := liveBlock()
		l.Spent, l.SpentAfterStop, l.Stopped = 10_400_000, 300_000, evallive.ReasonCeiling
		l.NotMeasured = []evalbench.NotMeasuredCase{{CaseID: "z-case", Reason: evallive.ReasonNotReached}, {CaseID: "b-case", Reason: evallive.ReasonCeiling},
			{CaseID: "e-case", Reason: evallive.ReasonExecutorFailed, Note: "before its first model step: opencode serve did not boot"}}
		if edit != nil {
			edit(l)
		}
		return l
	}
	set := func(source string, l *evalbench.LiveRun) evalbench.RecordedSet {
		return evalbench.RecordedSet{Source: source, Stamp: currentValues.Stamp, Runs: []evalbench.RecordedRun{run}, Live: l}
	}

	t.Run("round trip", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "set")
		written := set(evalbench.SourceLive, block(nil))
		if err := evalbench.WriteRecordedSet(dir, written); err != nil {
			t.Fatal(err)
		}
		loaded, err := evalbench.LoadRecordedSet(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := block(func(l *evalbench.LiveRun) {
			sort.Slice(l.NotMeasured, func(i, j int) bool { return l.NotMeasured[i].CaseID < l.NotMeasured[j].CaseID })
		})
		if !reflect.DeepEqual(loaded.Live, want) {
			t.Fatalf("loaded live block %+v, want %+v", loaded.Live, want)
		}
	})
	for _, tc := range []struct {
		name    string
		set     evalbench.RecordedSet
		wantErr string
	}{
		{"a seed with a live block", set(evalbench.SourceSeed, block(nil)), "seed set carries a live block"},
		{"a live set without one", set(evalbench.SourceLive, nil), "carries no live block"},
		{"a case listed twice", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.NotMeasured = append(l.NotMeasured, evalbench.NotMeasuredCase{CaseID: "b-case", Reason: evallive.ReasonNotReached})
		})), "twice"},
		{"a case run and listed", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.NotMeasured = append(l.NotMeasured, evalbench.NotMeasuredCase{CaseID: c.ID, Reason: evallive.ReasonCredential})
		})), "both in the set's runs"},
		{"an unknown reason", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.NotMeasured[0].Reason = "skipped" })), "no reason"},
		{"a malformed case id", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.NotMeasured[0].CaseID = "Z case" })), "no case id"},
		{"run id zero", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.RunID = 0 })), "positive"},
		{"attempt zero", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.RunAttempt = 0 })), "positive"},
		{"another workflow", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.Workflow = "ci" })), "workflow"},
		{"a short head", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.HeadSHA = "abc" })), "full commit id"},
		{"a ceiling above the maximum", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.Ceiling = 30_000_000 })), "above the maximum"},
		{"a zero ceiling", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.Ceiling = 0; l.Stopped = evallive.ReasonUnpriced })), "zero"},
		{"a stop that ends no run", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.Stopped = evallive.ReasonNotReached })), "stopped"},
		{"not stopped but at the ceiling", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.Stopped, l.SpentAfterStop, l.Spent = "", 0, l.Ceiling
		})), "did not stop"},
		{"stopped at the ceiling below it", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.Spent = l.Ceiling - 1 })), "stopped at its ceiling"},
		{"spent after no stop", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.Stopped, l.Spent = "", 1 })), "never made"},
		{"spent after a deadline", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) { l.Stopped = evallive.ReasonRunDeadline })), "never made"},
		{"a case stopped at the ceiling in a run that did not stop", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.Stopped, l.Spent, l.SpentAfterStop = "", 1, 0
		})), `not measured for "ceiling", but the run's stop is ""`},
		{"a case cut by the deadline in a run that did not stop", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.Stopped, l.Spent, l.SpentAfterStop = "", 1, 0
			l.NotMeasured = []evalbench.NotMeasuredCase{{CaseID: "b-case", Reason: evallive.ReasonRunDeadline}}
		})), `not measured for "run_deadline", but the run's stop is ""`},
		{"an unpriced case under a ceiling stop", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.NotMeasured = append(l.NotMeasured, evalbench.NotMeasuredCase{CaseID: "u-case", Reason: evallive.ReasonUnpriced})
		})), `not measured for "unpriced", but the run's stop is "ceiling"`},
		{"a stop with no case of its reason", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.NotMeasured = []evalbench.NotMeasuredCase{{CaseID: "z-case", Reason: evallive.ReasonNotReached}}
		})), `stopped for "ceiling" but lists no case`},
		{"a deadline stop with no case of its reason", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.Stopped, l.SpentAfterStop, l.Spent = evallive.ReasonRunDeadline, 0, 1
			l.NotMeasured = []evalbench.NotMeasuredCase{{CaseID: "z-case", Reason: evallive.ReasonNotReached}}
		})), `stopped for "run_deadline" but lists no case`},
		{"a note over the most a note holds", set(evalbench.SourceLive, block(func(l *evalbench.LiveRun) {
			l.NotMeasured[2].Note = strings.Repeat("é", evalbench.MaxLiveNote+1)
		})), "longer than 500 characters"},
	} {
		t.Run("write and load refuse "+tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "set")
			if err := evalbench.WriteRecordedSet(dir, tc.set); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("WriteRecordedSet = %v, want a refusal containing %q", err, tc.wantErr)
			}
			assertAbsent(t, dir)
			// Load refuses it too: write the valid set, then replace its
			// set.json with the refused one's.
			good := set(evalbench.SourceLive, block(nil))
			if err := evalbench.WriteRecordedSet(dir, good); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "set.json"))
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			doc["source"] = tc.set.Source
			if tc.set.Live == nil {
				delete(doc, "live")
			} else {
				nm := []any{}
				for _, c := range tc.set.Live.NotMeasured {
					m := map[string]any{"caseId": c.CaseID, "reason": string(c.Reason)}
					if c.Note != "" {
						m["note"] = c.Note
					}
					nm = append(nm, m)
				}
				doc["live"] = map[string]any{"runId": tc.set.Live.RunID, "runAttempt": tc.set.Live.RunAttempt, "workflow": tc.set.Live.Workflow,
					"headSha": tc.set.Live.HeadSHA, "ceilingUSD": evallive.FormatUSD(tc.set.Live.Ceiling), "spentUSD": evallive.FormatUSD(tc.set.Live.Spent),
					"spentAfterStopUSD": evallive.FormatUSD(tc.set.Live.SpentAfterStop), "stopped": string(tc.set.Live.Stopped), "notMeasured": nm}
			}
			edited, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			writeFiles(t, dir, map[string]string{"set.json": string(edited)})
			if _, err := evalbench.LoadRecordedSet(dir); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("LoadRecordedSet = %v, want a refusal containing %q", err, tc.wantErr)
			}
		})
	}
	t.Run("load refuses a block out of its form", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			edit func(map[string]any)
		}{
			{"an amount with two decimals", func(l map[string]any) { l["spentUSD"] = "10.40" }},
			{"a ceiling as a number", func(l map[string]any) { l["ceilingUSD"] = 10 }},
			{"no stopped", func(l map[string]any) { delete(l, "stopped") }},
			{"no notMeasured", func(l map[string]any) { delete(l, "notMeasured") }},
			{"a null notMeasured", func(l map[string]any) { l["notMeasured"] = nil }},
			{"another field", func(l map[string]any) { l["costUSD"] = "1.000000" }},
			{"an empty note", func(l map[string]any) { l["notMeasured"].([]any)[0].(map[string]any)["note"] = "" }},
			{"a note that is not text", func(l map[string]any) { l["notMeasured"].([]any)[0].(map[string]any)["note"] = 7 }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "set")
				if err := evalbench.WriteRecordedSet(dir, set(evalbench.SourceLive, block(nil))); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(filepath.Join(dir, "set.json"))
				if err != nil {
					t.Fatal(err)
				}
				var doc map[string]any
				if err := json.Unmarshal(raw, &doc); err != nil {
					t.Fatal(err)
				}
				tc.edit(doc["live"].(map[string]any))
				edited, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				writeFiles(t, dir, map[string]string{"set.json": string(edited)})
				if _, err := evalbench.LoadRecordedSet(dir); err == nil {
					t.Error("LoadRecordedSet accepted it")
				}
			})
		}
	})
	t.Run("every case of the bench is accounted for", func(t *testing.T) {
		s := set(evalbench.SourceLive, block(nil))
		if err := evalbench.CheckLiveCoverage(s, []evalbench.Case{c, other}); err != nil {
			t.Errorf("a set accounting for every case: %v", err)
		}
		missing := mustCase(t, caseJSON("m-case"))
		if err := evalbench.CheckLiveCoverage(s, []evalbench.Case{c, other, missing}); err == nil || !strings.Contains(err.Error(), "m-case") {
			t.Errorf("CheckLiveCoverage = %v, want a refusal naming m-case", err)
		}
		if err := evalbench.CheckLiveCoverage(set(evalbench.SourceSeed, nil), []evalbench.Case{c}); err == nil {
			t.Error("a set with no live block passed")
		}
	})
}
