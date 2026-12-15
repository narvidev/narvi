package addedmodel_test

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// passedAt is a probe that passed at pin, keeping kept.
func passedAt(pin string, kept ...string) addedmodel.Probe {
	return addedmodel.Probe{State: addedmodel.ProbePassed, QueuedFor: pin, RuntimeVersion: pin, Kept: kept}
}

// endedAt is a finished probe in state at pin, at finished.
func endedAt(state addedmodel.ProbeState, pin string, finished time.Time) addedmodel.Probe {
	return addedmodel.Probe{State: state, QueuedFor: pin, RuntimeVersion: pin, FinishedAt: finished}
}

// TestProbeTransitions: every edge of the probe machine, and every pair
// it forbids.
func TestProbeTransitions(t *testing.T) {
	t.Parallel()
	states := []addedmodel.ProbeState{addedmodel.ProbeQueued, addedmodel.ProbeRunning, addedmodel.ProbePassed,
		addedmodel.ProbeFailed, addedmodel.ProbeInconclusive, addedmodel.ProbeSuperseded}
	triggers := []addedmodel.ProbeTrigger{addedmodel.ProbeStart, addedmodel.ProbePass, addedmodel.ProbeFail,
		addedmodel.ProbeEndInconclusive, addedmodel.ProbeSupersede}
	edges := map[addedmodel.ProbeState]map[addedmodel.ProbeTrigger]addedmodel.ProbeState{
		addedmodel.ProbeQueued: {addedmodel.ProbeStart: addedmodel.ProbeRunning, addedmodel.ProbeSupersede: addedmodel.ProbeSuperseded},
		addedmodel.ProbeRunning: {
			addedmodel.ProbePass: addedmodel.ProbePassed, addedmodel.ProbeFail: addedmodel.ProbeFailed,
			addedmodel.ProbeEndInconclusive: addedmodel.ProbeInconclusive, addedmodel.ProbeSupersede: addedmodel.ProbeSuperseded,
		},
	}
	for _, from := range states {
		for _, trigger := range triggers {
			want, edge := edges[from][trigger]
			got, err := addedmodel.ProbeTransition(from, trigger)
			switch {
			case edge && (err != nil || got != want):
				t.Errorf("%s on %s = (%s, %v), want %s", trigger, from, got, err, want)
			case !edge && err == nil:
				t.Errorf("%s on %s = %s, want refused: not an edge", trigger, from, got)
			}
		}
	}
	for _, s := range states {
		if s.IsOpen() != (s == addedmodel.ProbeQueued || s == addedmodel.ProbeRunning) {
			t.Errorf("%s.IsOpen() = %v", s, s.IsOpen())
		}
	}
}

func TestProbeCauses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cause     addedmodel.ProbeCause
		automatic bool
	}{
		{addedmodel.CauseAdded, false}, {addedmodel.CauseEdited, false}, {addedmodel.CauseRequested, false},
		{addedmodel.CauseRuntimeChanged, true}, {addedmodel.CauseRetry, true},
	} {
		if tc.cause.Automatic() != tc.automatic {
			t.Errorf("%s.Automatic() = %v, want %v", tc.cause, !tc.automatic, tc.automatic)
		}
	}
	if addedmodel.CauseForRevision(1) != addedmodel.CauseAdded || addedmodel.CauseForRevision(2) != addedmodel.CauseEdited {
		t.Fatal("CauseForRevision: want added at revision 1, edited after")
	}
}

func TestProbeEfforts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		declared []string
		def      string
		want     []string
	}{
		{[]string{"medium"}, "medium", []string{"medium"}},
		{[]string{"low", "medium", "high"}, "medium", []string{"medium", "low", "high"}},
		{[]string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}, "max", []string{"max", "off", "minimal", "low", "medium", "high", "xhigh"}},
		{[]string{"low", "high"}, "low", []string{"low", "high"}},
	} {
		if got := addedmodel.ProbeEfforts(tc.declared, tc.def); !slices.Equal(got, tc.want) {
			t.Errorf("ProbeEfforts(%v, %s) = %v, want %v", tc.declared, tc.def, got, tc.want)
		}
	}
}

// TestTurnVerdict covers every fact combination decision 15 reads.
func TestTurnVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		f    addedmodel.TurnFacts
		want addedmodel.Verdict
	}{
		{"completed priced", addedmodel.TurnFacts{Status: "completed", PricedSteps: 1}, addedmodel.VerdictPassed},
		{"first completed priced with a tool call", addedmodel.TurnFacts{First: true, Status: "completed", PricedSteps: 2, ToolCallSucceeded: true}, addedmodel.VerdictPassed},
		{"first completed priced without a tool call", addedmodel.TurnFacts{First: true, Status: "completed", PricedSteps: 2}, addedmodel.VerdictNoToolCall},
		{"completed unpriced only", addedmodel.TurnFacts{Status: "completed", UnpricedSteps: 2}, addedmodel.VerdictUnpriced},
		{"first completed unpriced only, tool call or not", addedmodel.TurnFacts{First: true, Status: "completed", UnpricedSteps: 1}, addedmodel.VerdictUnpriced},
		{"completed with no step", addedmodel.TurnFacts{Status: "completed"}, addedmodel.VerdictInconclusive},
		{"failed with a provider diagnostic", addedmodel.TurnFacts{Status: "failed", ProviderDiagnostic: true}, addedmodel.VerdictRefused},
		{"failed, model refused", addedmodel.TurnFacts{Status: "failed", Refusal: addedmodel.RefusalModelRefused}, addedmodel.VerdictRefused},
		{"failed, effort not applied", addedmodel.TurnFacts{Status: "failed", Refusal: addedmodel.RefusalEffortNotApplied}, addedmodel.VerdictRefused},
		{"failed, priced steps but a diagnostic", addedmodel.TurnFacts{Status: "failed", PricedSteps: 1, ProviderDiagnostic: true}, addedmodel.VerdictRefused},
		{"failed with nothing typed", addedmodel.TurnFacts{Status: "failed", PricedSteps: 1}, addedmodel.VerdictInconclusive},
		{"failed with a refusal value not named", addedmodel.TurnFacts{Status: "failed", Refusal: "later_value"}, addedmodel.VerdictInconclusive},
		{"cancelled", addedmodel.TurnFacts{Status: "cancelled", PricedSteps: 1}, addedmodel.VerdictInconclusive},
		{"still processing", addedmodel.TurnFacts{Status: "processing", PricedSteps: 1}, addedmodel.VerdictInconclusive},
		{"pending", addedmodel.TurnFacts{Status: "pending"}, addedmodel.VerdictInconclusive},
	} {
		if got := addedmodel.TurnVerdict(tc.f); got != tc.want {
			t.Errorf("%s: TurnVerdict = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// TestTurnVerdict_UnpricedBesidePricedPasses: a priced model's message
// that never finished is recorded unpriced (step148-pr3 5.4); beside a
// priced step it does not make the turn unpriced.
func TestTurnVerdict_UnpricedBesidePricedPasses(t *testing.T) {
	t.Parallel()
	for _, f := range []addedmodel.TurnFacts{
		{Status: "completed", PricedSteps: 1, UnpricedSteps: 3},
		{First: true, Status: "completed", PricedSteps: 1, UnpricedSteps: 1, ToolCallSucceeded: true},
	} {
		if got := addedmodel.TurnVerdict(f); got != addedmodel.VerdictPassed {
			t.Errorf("TurnVerdict(%+v) = %s, want passed", f, got)
		}
	}
}

// probeTurn is a probe turn at effort, at pin "p1" on pi.
func probeTurn(effort string, f addedmodel.TurnFacts) addedmodel.ProbeTurn {
	if f.RuntimeVersion == "" {
		f.RuntimeName, f.RuntimeVersion = "pi", "p1"
	}
	return addedmodel.ProbeTurn{Effort: effort, Facts: f}
}

var (
	passedTurn       = addedmodel.TurnFacts{Status: "completed", PricedSteps: 1, ToolCallSucceeded: true}
	passedNoToolTurn = addedmodel.TurnFacts{Status: "completed", PricedSteps: 1}
	unpricedTurn     = addedmodel.TurnFacts{Status: "completed", UnpricedSteps: 1}
	modelRefused     = addedmodel.TurnFacts{Status: "failed", Refusal: addedmodel.RefusalModelRefused}
	effortRefused    = addedmodel.TurnFacts{Status: "failed", Refusal: addedmodel.RefusalEffortNotApplied}
	diagnosedTurn    = addedmodel.TurnFacts{Status: "failed", ProviderDiagnostic: true}
	cancelledTurn    = addedmodel.TurnFacts{Status: "cancelled"}
)

// TestProbeVerdict covers decision 16 over the probe's turns.
func TestProbeVerdict(t *testing.T) {
	t.Parallel()
	declared := []string{"low", "medium", "high"}
	for _, tc := range []struct {
		name        string
		turns       []addedmodel.ProbeTurn
		wantState   addedmodel.ProbeState
		wantReason  string
		wantKept    []string
		wantRemoved map[string]addedmodel.Verdict
	}{
		{name: "every turn passed",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", passedTurn), probeTurn("low", passedNoToolTurn), probeTurn("high", passedNoToolTurn)},
			wantState: addedmodel.ProbePassed, wantKept: []string{"low", "medium", "high"}, wantRemoved: map[string]addedmodel.Verdict{}},
		{name: "a refused effort is removed, the rest kept",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", passedTurn), probeTurn("low", passedNoToolTurn), probeTurn("high", effortRefused)},
			wantState: addedmodel.ProbePassed, wantKept: []string{"low", "medium"}, wantRemoved: map[string]addedmodel.Verdict{"high": addedmodel.VerdictRefused}},
		{name: "an unpriced effort is removed",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", passedTurn), probeTurn("low", unpricedTurn), probeTurn("high", passedNoToolTurn)},
			wantState: addedmodel.ProbePassed, wantKept: []string{"medium", "high"}, wantRemoved: map[string]addedmodel.Verdict{"low": addedmodel.VerdictUnpriced}},
		{name: "the default refused: passes without it (default removed)",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", effortRefused), probeTurn("low", passedNoToolTurn), probeTurn("high", passedNoToolTurn)},
			wantState: addedmodel.ProbePassed, wantKept: []string{"low", "high"}, wantRemoved: map[string]addedmodel.Verdict{"medium": addedmodel.VerdictRefused}},
		{name: "the first turn's model refused fails it",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", modelRefused), probeTurn("low", passedNoToolTurn), probeTurn("high", passedNoToolTurn)},
			wantState: addedmodel.ProbeFailed, wantReason: "refused"},
		{name: "a provider error on every turn",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", diagnosedTurn), probeTurn("low", diagnosedTurn), probeTurn("high", diagnosedTurn)},
			wantState: addedmodel.ProbeFailed, wantReason: "refused"},
		{name: "no priced step anywhere",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", unpricedTurn), probeTurn("low", unpricedTurn), probeTurn("high", unpricedTurn)},
			wantState: addedmodel.ProbeFailed, wantReason: "unpriced"},
		{name: "no tool call on the first turn",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", passedNoToolTurn), probeTurn("low", passedNoToolTurn), probeTurn("high", passedNoToolTurn)},
			wantState: addedmodel.ProbeFailed, wantReason: "no_tool_call"},
		{name: "an inconclusive turn makes it inconclusive and removes nothing",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", passedTurn), probeTurn("low", cancelledTurn), probeTurn("high", passedNoToolTurn)},
			wantState: addedmodel.ProbeInconclusive, wantReason: addedmodel.ReasonTurnInconclusive},
		{name: "a missing turn",
			turns:     []addedmodel.ProbeTurn{probeTurn("medium", passedTurn), probeTurn("low", passedNoToolTurn)},
			wantState: addedmodel.ProbeInconclusive, wantReason: addedmodel.ReasonTurnInconclusive},
		{name: "a turn with no runtime version",
			turns: []addedmodel.ProbeTurn{probeTurn("medium", passedTurn), probeTurn("low", passedNoToolTurn),
				{Effort: "high", Facts: passedNoToolTurn}},
			wantState: addedmodel.ProbeFailed, wantReason: addedmodel.ReasonNoRuntimeVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := addedmodel.ProbeVerdict(tc.turns, declared, "medium")
			if got.State != tc.wantState || got.Reason != tc.wantReason {
				t.Fatalf("ProbeVerdict = (%s, %q), want (%s, %q)", got.State, got.Reason, tc.wantState, tc.wantReason)
			}
			if !slices.Equal(got.Kept, tc.wantKept) || !maps.Equal(got.Removed, tc.wantRemoved) {
				t.Fatalf("kept %v removed %v, want %v %v", got.Kept, got.Removed, tc.wantKept, tc.wantRemoved)
			}
			if got.State == addedmodel.ProbePassed && (got.RuntimeName != "pi" || got.RuntimeVersion != "p1") {
				t.Fatalf("runtime %s %s, want the turns' pi p1", got.RuntimeName, got.RuntimeVersion)
			}
		})
	}
}

// TestProbeVerdict_MixedVersionsInconclusive: a probe whose turns ran on
// two pins proved neither.
func TestProbeVerdict_MixedVersionsInconclusive(t *testing.T) {
	t.Parallel()
	other := passedNoToolTurn
	other.RuntimeName, other.RuntimeVersion = "pi", "p2"
	got := addedmodel.ProbeVerdict([]addedmodel.ProbeTurn{probeTurn("medium", passedTurn), probeTurn("high", other)}, []string{"medium", "high"}, "medium")
	if got.State != addedmodel.ProbeInconclusive || got.Reason != addedmodel.ReasonMixedRuntimeVersions || got.RuntimeVersion != "" {
		t.Fatalf("ProbeVerdict = %+v, want inconclusive, mixed_runtime_versions, no version", got)
	}
}

// TestStatus_Probes: every probe-derived reason alone, and each adjacent
// pair in precedence, at pin p1.
func TestStatus_Probes(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	queued := addedmodel.Probe{State: addedmodel.ProbeQueued, QueuedFor: "p1"}
	running := addedmodel.Probe{State: addedmodel.ProbeRunning, QueuedFor: "p1"}
	failed := endedAt(addedmodel.ProbeFailed, "p1", t0)
	inconclusive := endedAt(addedmodel.ProbeInconclusive, "p1", t0)
	noVersionFailed := addedmodel.Probe{State: addedmodel.ProbeFailed, QueuedFor: "p1", Reason: "no_deployment_credential"}
	for _, tc := range []struct {
		name   string
		row    addedmodel.Row
		probes []addedmodel.Probe
		want   addedmodel.Reason
	}{
		{"no probe", inBand(), nil, addedmodel.ReasonProbePending},
		{"queued", inBand(), []addedmodel.Probe{queued}, addedmodel.ReasonProbePending},
		{"running", inBand(), []addedmodel.Probe{running}, addedmodel.ReasonProbeRunning},
		{"failed", inBand(), []addedmodel.Probe{failed}, addedmodel.ReasonProbeFailed},
		{"failed before any turn, at the pin it was queued for", inBand(), []addedmodel.Probe{noVersionFailed}, addedmodel.ReasonProbeFailed},
		{"inconclusive once: a retry is due", inBand(), []addedmodel.Probe{inconclusive}, addedmodel.ReasonProbePending},
		{"inconclusive up to the cap", inBand(), []addedmodel.Probe{inconclusive, inconclusive, inconclusive}, addedmodel.ReasonProbeInconclusive},
		{"inconclusive up to the cap but a pass in between", inBand(), []addedmodel.Probe{inconclusive, passedAt("p1", "medium"), inconclusive, inconclusive}, addedmodel.ReasonProbePending},
		{"passed without the default", inBand(), []addedmodel.Probe{passedAt("p1", "low", "high")}, addedmodel.ReasonDefaultRemoved},
		{"passed at another pin only", inBand(), []addedmodel.Probe{passedAt("p0", "medium")}, addedmodel.ReasonRuntimeChanged},
		{"failed at another pin only", inBand(), []addedmodel.Probe{endedAt(addedmodel.ProbeFailed, "p0", t0)}, addedmodel.ReasonProbePending},
		{"runtime changed over probe pending: a probe queued at another pin", inBand(), []addedmodel.Probe{passedAt("p0", "medium"), {State: addedmodel.ProbeQueued, QueuedFor: "p0"}}, addedmodel.ReasonRuntimeChanged},
		{"the latest at this pin decides: failed after a pass", inBand(), []addedmodel.Probe{passedAt("p1", "medium"), failed}, addedmodel.ReasonProbeFailed},
		{"the latest at this pin decides: running after a pass", inBand(), []addedmodel.Probe{passedAt("p1", "medium"), running}, addedmodel.ReasonProbeRunning},
		{"the latest at this pin decides: a pass after a failure", inBand(), []addedmodel.Probe{failed, passedAt("p1", "medium")}, ""},
		{"awaiting confirmation over a passed probe", outOfBand(), []addedmodel.Probe{passedAt("p1", "medium")}, addedmodel.ReasonAwaitingConfirmation},
		{"retired over a passed probe", func() addedmodel.Row { r := inBand(); r.Retired = true; return r }(), []addedmodel.Probe{passedAt("p1", "medium")}, addedmodel.ReasonRetired},
		{"a superseded probe is never read", inBand(), []addedmodel.Probe{{State: addedmodel.ProbeSuperseded, QueuedFor: "p1"}}, addedmodel.ReasonProbePending},
		// A finished probe is at the pin its turns ran on, not the one that
		// queued it: queued at p1, run at p0, it serves p0 alone.
		{"queued at this pin, run at another: runtime changed", inBand(), []addedmodel.Probe{{State: addedmodel.ProbePassed, QueuedFor: "p1", RuntimeVersion: "p0", Kept: []string{"medium"}}}, addedmodel.ReasonRuntimeChanged},
		{"queued at another pin, run at this one: active", inBand(), []addedmodel.Probe{{State: addedmodel.ProbePassed, QueuedFor: "p0", RuntimeVersion: "p1", Kept: []string{"medium"}}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			active, reason := addedmodel.Status(addedmodel.StatusInput{Row: tc.row, Generated: fixture, Pin: "p1", Probes: tc.probes, MaxInconclusive: 3})
			if active != (tc.want == "") || reason != tc.want {
				t.Fatalf("Status = (%v, %q), want (%v, %q)", active, reason, tc.want == "", tc.want)
			}
		})
	}
}

// TestStatus_RuntimeChangedUntilProbedAtThisPin: the exit's first half. A
// probe passed at p0 serves at p0; at p1 the same row reads runtime
// changed until a probe at p1 passes. Keyed without the pin, the p0 pass
// would serve at p1.
func TestStatus_RuntimeChangedUntilProbedAtThisPin(t *testing.T) {
	t.Parallel()
	in := addedmodel.StatusInput{Row: inBand(), Generated: fixture, Pin: "p0", Probes: []addedmodel.Probe{passedAt("p0", "medium")}, MaxInconclusive: 3}
	if active, reason := addedmodel.Status(in); !active {
		t.Fatalf("at p0: (%v, %s), want active", active, reason)
	}
	in.Pin = "p1"
	if active, reason := addedmodel.Status(in); active || reason != addedmodel.ReasonRuntimeChanged {
		t.Fatalf("at p1: (%v, %s), want runtime_changed", active, reason)
	}
	in.Probes = append(in.Probes, addedmodel.Probe{State: addedmodel.ProbeRunning, QueuedFor: "p1"})
	if active, reason := addedmodel.Status(in); active || reason != addedmodel.ReasonProbeRunning {
		t.Fatalf("at p1 with its probe running: (%v, %s), want probe_running", active, reason)
	}
	in.Probes[1] = passedAt("p1", "medium")
	if active, reason := addedmodel.Status(in); !active {
		t.Fatalf("at p1 once probed there: (%v, %s), want active", active, reason)
	}
	in.Pin = "p0"
	if active, _ := addedmodel.Status(in); !active {
		t.Fatal("at p0 after p1's probe: inactive, want the old pin still served by its own probe")
	}
}

// TestAutomaticProbe: the runner queues runtime_changed at once and a
// retry after an inconclusive probe, under the cap, and nothing else.
func TestAutomaticProbe(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	inconclusive := endedAt(addedmodel.ProbeInconclusive, "p1", t0)
	for _, tc := range []struct {
		name      string
		row       addedmodel.Row
		probes    []addedmodel.Probe
		wantCause addedmodel.ProbeCause
		wantAfter time.Time
	}{
		{name: "passed at another pin", row: inBand(), probes: []addedmodel.Probe{passedAt("p0", "medium")}, wantCause: addedmodel.CauseRuntimeChanged},
		{name: "inconclusive once", row: inBand(), probes: []addedmodel.Probe{inconclusive}, wantCause: addedmodel.CauseRetry, wantAfter: t0},
		{name: "inconclusive twice", row: inBand(), probes: []addedmodel.Probe{inconclusive, inconclusive}, wantCause: addedmodel.CauseRetry, wantAfter: t0},
		{name: "inconclusive up to the cap", row: inBand(), probes: []addedmodel.Probe{inconclusive, inconclusive, inconclusive}},
		{name: "no probe at all: the write queues it", row: inBand()},
		{name: "queued", row: inBand(), probes: []addedmodel.Probe{{State: addedmodel.ProbeQueued, QueuedFor: "p1"}}},
		{name: "failed", row: inBand(), probes: []addedmodel.Probe{endedAt(addedmodel.ProbeFailed, "p1", t0)}},
		{name: "active", row: inBand(), probes: []addedmodel.Probe{passedAt("p1", "medium")}},
		{name: "awaiting confirmation, though another pin passed", row: outOfBand(), probes: []addedmodel.Probe{passedAt("p0", "medium")}},
		{name: "retired, though another pin passed", row: func() addedmodel.Row { r := inBand(); r.Retired = true; return r }(), probes: []addedmodel.Probe{passedAt("p0", "medium")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cause, after, ok := addedmodel.AutomaticProbe(addedmodel.StatusInput{Row: tc.row, Generated: fixture, Pin: "p1", Probes: tc.probes, MaxInconclusive: 3})
			if ok != (tc.wantCause != "") || cause != tc.wantCause || !after.Equal(tc.wantAfter) {
				t.Fatalf("AutomaticProbe = (%q, %v, %v), want (%q, %v)", cause, after, ok, tc.wantCause, tc.wantAfter)
			}
		})
	}
}

// TestServing: an active row serves the efforts its latest probe at the
// pin kept, in pi's order, bounded by its declared efforts; an inactive
// one serves none and says why.
func TestServing(t *testing.T) {
	t.Parallel()
	declared := []string{"low", "medium", "high", "xhigh"}
	for _, tc := range []struct {
		name        string
		row         addedmodel.Row
		probes      []addedmodel.Probe
		wantEfforts []string
		wantReason  addedmodel.Reason
	}{
		{"active: the kept efforts in pi's order", inBand(), []addedmodel.Probe{passedAt("p1", "xhigh", "medium", "low")}, []string{"low", "medium", "xhigh"}, ""},
		{"active: a kept effort no longer declared is not served", inBand(), []addedmodel.Probe{passedAt("p1", "medium", "max")}, []string{"medium"}, ""},
		{"active: the latest pass at this pin, not an earlier one", inBand(), []addedmodel.Probe{passedAt("p1", "low", "medium", "high"), passedAt("p1", "medium")}, []string{"medium"}, ""},
		{"active: a pass at another pin is not read", inBand(), []addedmodel.Probe{passedAt("p0", "low", "medium"), passedAt("p1", "medium", "high")}, []string{"medium", "high"}, ""},
		{"runtime changed: nothing served", inBand(), []addedmodel.Probe{passedAt("p0", "medium")}, nil, addedmodel.ReasonRuntimeChanged},
		{"default removed: nothing served", inBand(), []addedmodel.Probe{passedAt("p1", "low")}, nil, addedmodel.ReasonDefaultRemoved},
		{"awaiting confirmation: nothing served", outOfBand(), []addedmodel.Probe{passedAt("p1", "medium")}, nil, addedmodel.ReasonAwaitingConfirmation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			efforts, active, reason := addedmodel.Serving(addedmodel.StatusInput{Row: tc.row, Generated: fixture, Pin: "p1", Probes: tc.probes, MaxInconclusive: 3}, declared)
			if active != (tc.wantReason == "") || reason != tc.wantReason || !slices.Equal(efforts, tc.wantEfforts) {
				t.Fatalf("Serving = %v, %v, %q; want %v, %q", efforts, active, reason, tc.wantEfforts, tc.wantReason)
			}
		})
	}
}
