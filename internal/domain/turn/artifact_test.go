package turn_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/turn"
)

// artifactEvidenceCells enumerates every combination of the twelve
// evidence dimensions.
func artifactEvidenceCells() []turn.ArtifactEvidence {
	const dims = 12
	cells := make([]turn.ArtifactEvidence, 0, 1<<dims)
	for mask := 0; mask < 1<<dims; mask++ {
		bit := func(i int) bool { return mask&(1<<i) != 0 }
		cells = append(cells, turn.ArtifactEvidence{
			AgentCompleted:    bit(0),
			Readable:          bit(1),
			ReviewSession:     bit(2),
			WholeAttempt:      bit(3),
			Narrowed:          bit(4),
			VerdictPosted:     bit(5),
			StepMandated:      bit(6),
			StepOutcomePosted: bit(7),
			IsReminder:        bit(8),
			OtherTurnOpen:     bit(9),
			StopStanding:      bit(10),
			Frozen:            bit(11),
		})
	}
	return cells
}

// artifactRule is one listed region of the evidence space and the decision
// it owes; the first rule a cell matches wins.
type artifactRule struct {
	name  string
	match func(e turn.ArtifactEvidence) bool
	want  turn.ArtifactDecisionKind
}

func verdictOwed(e turn.ArtifactEvidence) bool {
	return e.ReviewSession && e.WholeAttempt && !e.VerdictPosted
}

func stepOutcomeOwed(e turn.ArtifactEvidence) bool {
	return e.StepMandated && !e.StepOutcomePosted
}

var artifactRules = []artifactRule{
	{"a failed, cancelled or timed-out end is never decided", func(e turn.ArtifactEvidence) bool { return !e.AgentCompleted }, turn.ArtifactNone},
	{"unreadable evidence keeps the agent's end", func(e turn.ArtifactEvidence) bool { return !e.Readable }, turn.ArtifactNone},
	{"a narrowed request with no answer and no mandate", func(e turn.ArtifactEvidence) bool {
		return !verdictOwed(e) && !stepOutcomeOwed(e) && e.Narrowed && !e.VerdictPosted
	}, turn.ArtifactNoAnswer},
	{"nothing mandated is missing", func(e turn.ArtifactEvidence) bool { return !verdictOwed(e) && !stepOutcomeOwed(e) }, turn.ArtifactNone},
	{"a follow-up's second miss", func(e turn.ArtifactEvidence) bool { return e.IsReminder }, turn.ArtifactBackstop},
	{"another turn is open", func(e turn.ArtifactEvidence) bool { return e.OtherTurnOpen }, turn.ArtifactBackstop},
	{"a stop stands", func(e turn.ArtifactEvidence) bool { return e.StopStanding }, turn.ArtifactBackstop},
	{"autonomy is frozen", func(e turn.ArtifactEvidence) bool { return e.Frozen }, turn.ArtifactBackstop},
	{"a first miss with nothing in the way", func(e turn.ArtifactEvidence) bool {
		return !e.IsReminder && !e.OtherTurnOpen && !e.StopStanding && !e.Frozen
	}, turn.ArtifactRemind},
}

// TestDecideArtifactEnd_Exhaustive checks every cell of the evidence space
// against the listed rules, and fails on any cell no rule lists.
func TestDecideArtifactEnd_Exhaustive(t *testing.T) {
	t.Parallel()
	for _, e := range artifactEvidenceCells() {
		var rule *artifactRule
		for i := range artifactRules {
			if artifactRules[i].match(e) {
				rule = &artifactRules[i]
				break
			}
		}
		if rule == nil {
			t.Fatalf("evidence %+v matches no listed rule", e)
		}
		got := turn.DecideArtifactEnd(e)
		if got.Kind != rule.want {
			t.Errorf("DecideArtifactEnd(%+v).Kind = %q, want %q (%s)", e, got.Kind, rule.want, rule.name)
		}
		var wantMissing []turn.Artifact
		if rule.want == turn.ArtifactRemind || rule.want == turn.ArtifactBackstop {
			if verdictOwed(e) {
				wantMissing = append(wantMissing, turn.ArtifactVerdict)
			}
			if stepOutcomeOwed(e) {
				wantMissing = append(wantMissing, turn.ArtifactStepOutcome)
			}
		}
		if !reflect.DeepEqual(got.Missing, wantMissing) {
			t.Errorf("DecideArtifactEnd(%+v).Missing = %v, want %v (%s)", e, got.Missing, wantMissing, rule.name)
		}
		// The no-answer reply is owed whenever a narrowed turn completed
		// without an answer, whatever else is decided.
		wantUnanswered := e.AgentCompleted && e.Readable && e.Narrowed && !e.VerdictPosted
		if got.Unanswered != wantUnanswered {
			t.Errorf("DecideArtifactEnd(%+v).Unanswered = %v, want %v (%s)", e, got.Unanswered, wantUnanswered, rule.name)
		}
		// One recorded value: a mandated artifact on a failed turn, the
		// verdict first; the answer on a turn that stays completed.
		var wantRecorded turn.Artifact
		switch {
		case rule.want == turn.ArtifactBackstop:
			wantRecorded = wantMissing[0]
		case rule.want == turn.ArtifactNoAnswer, rule.want == turn.ArtifactRemind && wantUnanswered:
			wantRecorded = turn.ArtifactAnswer
		}
		if r := got.Recorded(); r != wantRecorded {
			t.Errorf("DecideArtifactEnd(%+v).Recorded() = %q, want %q (%s)", e, r, wantRecorded, rule.name)
		}
	}
}

// TestDecideArtifactEnd_Scenarios names the cases the row spells out.
func TestDecideArtifactEnd_Scenarios(t *testing.T) {
	t.Parallel()
	whole := turn.ArtifactEvidence{AgentCompleted: true, Readable: true, ReviewSession: true, WholeAttempt: true}
	with := func(f func(*turn.ArtifactEvidence)) turn.ArtifactEvidence {
		e := whole
		f(&e)
		return e
	}
	narrowedStep := turn.ArtifactEvidence{AgentCompleted: true, Readable: true, ReviewSession: true, Narrowed: true, StepMandated: true}
	withNarrowed := func(f func(*turn.ArtifactEvidence)) turn.ArtifactEvidence {
		e := narrowedStep
		f(&e)
		return e
	}
	for _, tc := range []struct {
		name         string
		e            turn.ArtifactEvidence
		want         turn.ArtifactDecisionKind
		wantRecorded turn.Artifact
	}{
		{"a whole review with no verdict is reminded", whole, turn.ArtifactRemind, ""},
		{"a whole review with its verdict ends as reported", with(func(e *turn.ArtifactEvidence) { e.VerdictPosted = true }), turn.ArtifactNone, ""},
		{"a failed review is never reminded", with(func(e *turn.ArtifactEvidence) { e.AgentCompleted = false }), turn.ArtifactNone, ""},
		{"a follow-up that misses again is backstopped", with(func(e *turn.ArtifactEvidence) { e.IsReminder = true }), turn.ArtifactBackstop, turn.ArtifactVerdict},
		{"a follow-up that posts ends as reported", with(func(e *turn.ArtifactEvidence) { e.IsReminder, e.VerdictPosted = true, true }), turn.ArtifactNone, ""},
		{"a person's queued turn drops the reminder", with(func(e *turn.ArtifactEvidence) { e.OtherTurnOpen = true }), turn.ArtifactBackstop, turn.ArtifactVerdict},
		{"a standing stop drops the reminder", with(func(e *turn.ArtifactEvidence) { e.StopStanding = true }), turn.ArtifactBackstop, turn.ArtifactVerdict},
		{"the freeze drops the reminder", with(func(e *turn.ArtifactEvidence) { e.Frozen = true }), turn.ArtifactBackstop, turn.ArtifactVerdict},
		{"unreadable evidence never fails a turn", with(func(e *turn.ArtifactEvidence) { e.Readable = false }), turn.ArtifactNone, ""},
		{"a narrowed request with no answer fails nothing", turn.ArtifactEvidence{AgentCompleted: true, Readable: true, ReviewSession: true, Narrowed: true}, turn.ArtifactNoAnswer, turn.ArtifactAnswer},
		{"a narrowed request that answered ends as reported", turn.ArtifactEvidence{AgentCompleted: true, Readable: true, ReviewSession: true, Narrowed: true, VerdictPosted: true}, turn.ArtifactNone, ""},
		{"a turn outside a review session owes nothing", turn.ArtifactEvidence{AgentCompleted: true, Readable: true, WholeAttempt: true}, turn.ArtifactNone, ""},
		{"an unmandated step owes nothing", turn.ArtifactEvidence{AgentCompleted: true, Readable: true}, turn.ArtifactNone, ""},
		{"a mandated step with no outcome is reminded", turn.ArtifactEvidence{AgentCompleted: true, Readable: true, StepMandated: true}, turn.ArtifactRemind, ""},
		{"both missing records the verdict", with(func(e *turn.ArtifactEvidence) { e.StepMandated, e.IsReminder = true, true }), turn.ArtifactBackstop, turn.ArtifactVerdict},
		{"a step outcome alone is recorded as such", turn.ArtifactEvidence{AgentCompleted: true, Readable: true, StepMandated: true, IsReminder: true}, turn.ArtifactBackstop, turn.ArtifactStepOutcome},
		{"a narrowed turn of a mandated step with neither is reminded, recording the answer", narrowedStep, turn.ArtifactRemind, turn.ArtifactAnswer},
		{"a narrowed turn of a mandated step whose reminder is dropped records the step outcome", withNarrowed(func(e *turn.ArtifactEvidence) { e.OtherTurnOpen = true }), turn.ArtifactBackstop, turn.ArtifactStepOutcome},
		{"a narrowed turn of a mandated step that answered is reminded, recording nothing", withNarrowed(func(e *turn.ArtifactEvidence) { e.VerdictPosted = true }), turn.ArtifactRemind, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := turn.DecideArtifactEnd(tc.e)
			if got.Kind != tc.want {
				t.Errorf("Kind = %q, want %q", got.Kind, tc.want)
			}
			if r := got.Recorded(); r != tc.wantRecorded {
				t.Errorf("Recorded() = %q, want %q", r, tc.wantRecorded)
			}
		})
	}
}

// TestIsNarrowedRequest_Exhaustive: only a mention on an existing review
// session -- a head, no attempt, no trigger, no reminder, no composition
// pass -- is narrowed.
func TestIsNarrowedRequest_Exhaustive(t *testing.T) {
	t.Parallel()
	for mask := 0; mask < 1<<6; mask++ {
		bit := func(i int) bool { return mask&(1<<i) != 0 }
		f := turn.NarrowedRequestFacts{
			ReviewSession:     bit(0),
			IsReviewAttempt:   bit(1),
			HasReviewHead:     bit(2),
			HasRequestTrigger: bit(3),
			IsReminder:        bit(4),
			CompositionPass:   bit(5),
		}
		want := mask == 1|1<<2
		if got := turn.IsNarrowedRequest(f); got != want {
			t.Errorf("IsNarrowedRequest(%+v) = %v, want %v", f, got, want)
		}
	}
}

// TestIsCompositionPass_Exhaustive: only a review session's turn with a
// head and the composition prompt, no attempt, no recorded trigger and no
// follow-up is the release composition pass, and no turn is both it and a
// narrowed request.
func TestIsCompositionPass_Exhaustive(t *testing.T) {
	t.Parallel()
	for mask := 0; mask < 1<<6; mask++ {
		bit := func(i int) bool { return mask&(1<<i) != 0 }
		f := turn.NarrowedRequestFacts{
			ReviewSession:     bit(0),
			IsReviewAttempt:   bit(1),
			HasReviewHead:     bit(2),
			HasRequestTrigger: bit(3),
			IsReminder:        bit(4),
			CompositionPass:   bit(5),
		}
		want := mask == 1|1<<2|1<<5
		if got := turn.IsCompositionPass(f); got != want {
			t.Errorf("IsCompositionPass(%+v) = %v, want %v", f, got, want)
		}
		if turn.IsCompositionPass(f) && turn.IsNarrowedRequest(f) {
			t.Errorf("%+v reads as both the composition pass and a narrowed request", f)
		}
	}
}

// TestMissingArtifactWarning names each artifact and what it means for the
// turn: a broken mandate fails it, a missing answer does not.
func TestMissingArtifactWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		artifact turn.Artifact
		want     []string
		failed   bool
	}{
		{turn.ArtifactVerdict, []string{"review verdict"}, true},
		{turn.ArtifactStepOutcome, []string{"outcome its workflow step requires", "step is blocked"}, true},
		{turn.ArtifactAnswer, []string{"answer", "no answer was produced"}, false},
		{turn.Artifact("a_later_artifact"), []string{"required to produce"}, true},
	} {
		text := turn.MissingArtifactWarning(tc.artifact)
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("MissingArtifactWarning(%q) = %q, want it to contain %q", tc.artifact, text, w)
			}
		}
		if got := strings.Contains(text, "marked failed"); got != tc.failed {
			t.Errorf("MissingArtifactWarning(%q) says marked failed = %v, want %v", tc.artifact, got, tc.failed)
		}
	}
}
