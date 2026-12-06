package sessionactor

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/domain/workflow"
)

// TestArtifactReminderPrompt: the one follow-up asks for exactly what is
// missing (technical plan §36.2) -- the verdict alone at the reminded
// attempt's depth, the step outcome alone on the session's endpoint, or
// both in one turn, the verdict first.
func TestArtifactReminderPrompt(t *testing.T) {
	t.Parallel()
	const sessionID = "2d4c6e8a-1b3d-4f5a-8c7e-9a0b1c2d3e4f"
	for _, tc := range []struct {
		name    string
		missing []turn.Artifact
		deep    bool
		want    string
	}{
		{"the verdict", []turn.Artifact{turn.ArtifactVerdict}, false, review.RenderVerdictReminderPrompt(false)},
		{"the verdict, deep", []turn.Artifact{turn.ArtifactVerdict}, true, review.RenderVerdictReminderPrompt(true)},
		{"the step outcome", []turn.Artifact{turn.ArtifactStepOutcome}, false, workflow.RenderStepOutcomeReminderPrompt(sessionID)},
		{"both", []turn.Artifact{turn.ArtifactVerdict, turn.ArtifactStepOutcome}, true,
			review.RenderVerdictReminderPrompt(true) + workflow.RenderStepOutcomeReminderAddendum(sessionID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := artifactReminderPrompt(tc.missing, tc.deep, sessionID); got != tc.want {
				t.Errorf("artifactReminderPrompt(%v, %v) =\n%s\nwant\n%s", tc.missing, tc.deep, got, tc.want)
			}
		})
	}
}

// TestArtifactContract: a decision is counted under the first artifact it
// found missing, verdict first; with nothing missing, under what the turn
// owed -- an answer, a verdict, a step outcome.
func TestArtifactContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		evidence turn.ArtifactEvidence
		decision turn.ArtifactDecision
		want     turn.Artifact
	}{
		{"both missing", turn.ArtifactEvidence{ReviewSession: true, WholeAttempt: true, StepMandated: true},
			turn.ArtifactDecision{Kind: turn.ArtifactRemind, Missing: []turn.Artifact{turn.ArtifactVerdict, turn.ArtifactStepOutcome}}, turn.ArtifactVerdict},
		{"the step outcome missing", turn.ArtifactEvidence{StepMandated: true},
			turn.ArtifactDecision{Kind: turn.ArtifactBackstop, Missing: []turn.Artifact{turn.ArtifactStepOutcome}}, turn.ArtifactStepOutcome},
		{"a narrowed request", turn.ArtifactEvidence{ReviewSession: true, Narrowed: true}, turn.ArtifactDecision{Kind: turn.ArtifactNoAnswer}, turn.ArtifactAnswer},
		{"a reviewed attempt", turn.ArtifactEvidence{ReviewSession: true, WholeAttempt: true, VerdictPosted: true}, turn.ArtifactDecision{Kind: turn.ArtifactNone}, turn.ArtifactVerdict},
		{"a reported step", turn.ArtifactEvidence{StepMandated: true, StepOutcomePosted: true}, turn.ArtifactDecision{Kind: turn.ArtifactNone}, turn.ArtifactStepOutcome},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := artifactContract(tc.evidence, tc.decision); got != string(tc.want) {
				t.Errorf("artifactContract = %q, want %q", got, tc.want)
			}
		})
	}
}
