//go:build integration

package sessionactor

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/domain/workflow"
	"github.com/narvidev/narvi/internal/platform"
)

// This file proves technical plan §36.2's step-outcome mandate at a turn's
// end, against real Postgres: a turn of a step whose definition requires an
// outcome report and that completed without one gets one follow-up asking
// for the report alone, its attempt left running; the follow-up's report
// lands on that attempt and routes it, and a follow-up that misses too is
// failed with step_outcome, the step failed and blocked. A step that does
// not require the report is never reminded. A workflow-tracked review
// attempt reminded for its verdict holds its step the same way, and a turn
// owing both gets one follow-up asking for both.

// stepRigOptions shapes a stepRig's session and the step its processing
// turn is the attempt of.
type stepRigOptions struct {
	// unmandated: the step does not require an outcome report.
	unmandated bool
	// review: a pull request's review session, the turn a whole review
	// attempt.
	review bool
	// narrowed: a pull request's review session, the turn a narrowed
	// request -- a mention carrying the head, no attempt, no trigger.
	narrowed bool
}

// stepRig is an artifactRig whose processing turn is the tracked attempt
// of a two-step workflow: "audit" (order 1, requiring an outcome report
// unless unmandated) and "fix" (order 2), with Edge{audit, needs_fix, fix}.
type stepRig struct {
	*artifactRig
	workflows *narvipg.WorkflowStore
	runID     pgtype.UUID
	stepRunID pgtype.UUID
	fixStepID pgtype.UUID
}

func newStepRig(ctx context.Context, t *testing.T, opts stepRigOptions) *stepRig {
	t.Helper()
	pool := newTestPool(t)
	spawn, lane := sqlcgen.SessionSpawnSourceWeb, "request"
	inReview := opts.review || opts.narrowed
	if inReview {
		spawn, lane = sqlcgen.SessionSpawnSourceGithub, "review"
	}
	sessionID := createTestSessionWithSpawnSource(ctx, t, pool, spawn)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if inReview {
		if _, err := pool.Exec(ctx, `INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ($1, 7, $2)`, artifactRigRepo, sessionID); err != nil {
			t.Fatalf("claim the pull request: %v", err)
		}
	}

	var defID, auditID, fixID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ($1, 'test-step-outcome', false, 1) RETURNING id`, lane).Scan(&defID); err != nil {
		t.Fatalf("insert the definition: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, requires_outcome) VALUES ($1, 1, 'agent', 'Audit: {{prompt}}', $2) RETURNING id`,
		defID, !opts.unmandated).Scan(&auditID); err != nil {
		t.Fatalf("insert the audit step: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template) VALUES ($1, 2, 'agent', 'Fix: {{prompt}}') RETURNING id`, defID).Scan(&fixID); err != nil {
		t.Fatalf("insert the fix step: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_edges (workflow_definition_id, from_step_id, to_step_id, on_status) VALUES ($1, $2, $3, 'needs_fix')`, defID, auditID, fixID); err != nil {
		t.Fatalf("insert the needs_fix edge: %v", err)
	}

	turns := narvipg.NewTurnStore(pool)
	params := sqlcgen.CreateTurnParams{
		SessionID:       sessionID,
		Status:          sqlcgen.TurnStatusProcessing,
		IsReviewAttempt: opts.review,
		ModelID:         strPtr("provider/step-model"),
		Effort:          strPtr("medium"),
	}
	if inReview {
		params.ReviewHeadSha = strPtr("cafef00d")
	}
	if opts.narrowed {
		params.Prompt, params.ReviewMode = strPtr("what does finding 2 mean?"), strPtr(string(turn.ReviewModeNarrowed))
	}
	created, err := turns.Create(ctx, params)
	if err != nil {
		t.Fatalf("create the processing turn: %v", err)
	}
	workflows := narvipg.NewWorkflowStore(pool)
	run, err := workflows.CreateRun(ctx, sessionID, lane, defID, 1)
	if err != nil {
		t.Fatalf("create the run: %v", err)
	}
	stepRun, err := workflows.CreateStepRun(ctx, run.ID, auditID)
	if err != nil {
		t.Fatalf("create the audit attempt: %v", err)
	}
	if err := workflows.AttachTurn(ctx, stepRun.ID, created.ID); err != nil {
		t.Fatalf("attach the turn: %v", err)
	}

	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return &stepRig{
		artifactRig: &artifactRig{pool: pool, sessionID: sessionID, turnID: created.ID, actor: a, turns: turns},
		workflows:   workflows, runID: run.ID, stepRunID: stepRun.ID, fixStepID: fixID,
	}
}

// stepRun returns the audit attempt's status and outcome, "" for none.
func (r *stepRig) stepRun(ctx context.Context, t *testing.T) (status, outcome string) {
	t.Helper()
	var o *string
	if err := r.pool.QueryRow(ctx, `SELECT status::text, outcome_status::text FROM workflow_step_runs WHERE id = $1`, r.stepRunID).Scan(&status, &o); err != nil {
		t.Fatalf("read the audit attempt: %v", err)
	}
	if o != nil {
		outcome = *o
	}
	return status, outcome
}

func (r *stepRig) runStatus(ctx context.Context, t *testing.T) sqlcgen.WorkflowRunStatus {
	t.Helper()
	run, err := r.workflows.GetRun(ctx, r.runID)
	if err != nil {
		t.Fatalf("get the run: %v", err)
	}
	return run.Status
}

// fixPrompts lists the prompts of the fix step's dispatched attempts.
func (r *stepRig) fixPrompts(ctx context.Context, t *testing.T) []string {
	t.Helper()
	rows, err := r.pool.Query(ctx, `SELECT t.prompt FROM workflow_step_runs sr JOIN turns t ON t.id = sr.turn_id WHERE sr.workflow_run_id = $1 AND sr.step_definition_id = $2`, r.runID, r.fixStepID)
	if err != nil {
		t.Fatalf("query the fix attempts: %v", err)
	}
	var out []string
	for rows.Next() {
		var p *string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		if p != nil {
			out = append(out, *p)
		}
	}
	rows.Close()
	return out
}

// postOutcome records a step outcome on the audit attempt, as the
// step-outcome tool does.
func (r *stepRig) postOutcome(ctx context.Context, t *testing.T, status, summary string) {
	t.Helper()
	if n, err := r.workflows.SetStepRunOutcome(ctx, r.stepRunID, status, summary, nil); err != nil || n != 1 {
		t.Fatalf("post the step outcome: %d rows, %v", n, err)
	}
}

// TestStepOutcome_MandatedStepWithNoReport_RemindsOnce: the turn stays
// completed, its attempt running; one follow-up asks for the report alone,
// with the turn's model and effort and the session's own step-outcome
// endpoint; a redelivered end creates nothing more.
func TestStepOutcome_MandatedStepWithNoReport_RemindsOnce(t *testing.T) {
	ctx := context.Background()
	rig := newStepRig(ctx, t, stepRigOptions{})
	raw := rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)

	if got := rig.turn(ctx, t, rig.turnID); got.Status != sqlcgen.TurnStatusCompleted || missingOf(got) != "" {
		t.Fatalf("reminded turn %s missing %q, want completed with nothing recorded", got.Status, missingOf(got))
	}
	f := rig.followUps(ctx, t)
	if len(f) != 1 {
		t.Fatalf("follow-ups = %d, want exactly 1", len(f))
	}
	fu := f[0]
	if fu.ReminderOf != rig.turnID || fu.Status != sqlcgen.TurnStatusPending || fu.IsReviewAttempt {
		t.Errorf("follow-up %+v: want pending, reminding the turn, no review attempt", fu)
	}
	if fu.ModelID == nil || *fu.ModelID != "provider/step-model" || fu.Effort == nil || *fu.Effort != "medium" {
		t.Errorf("follow-up model %v effort %v, want the turn's", fu.ModelID, fu.Effort)
	}
	if want := workflow.RenderStepOutcomeReminderPrompt(rig.sessionID.String()); fu.Prompt == nil || *fu.Prompt != want {
		t.Errorf("follow-up prompt is not the step-outcome reminder:\n%v", fu.Prompt)
	}
	if status, outcome := rig.stepRun(ctx, t); status != "running" || outcome != "" {
		t.Errorf("audit attempt %s outcome %q, want running with none while the follow-up is open", status, outcome)
	}
	if got := rig.runStatus(ctx, t); got != sqlcgen.WorkflowRunStatusRunning {
		t.Errorf("run status = %s, want running", got)
	}
	if p := rig.fixPrompts(ctx, t); len(p) != 0 {
		t.Errorf("fix attempts = %d, want none: the step has not ended", len(p))
	}

	rig.send(ctx, t, raw)
	if f := rig.followUps(ctx, t); len(f) != 1 {
		t.Errorf("follow-ups after a redelivered end = %d, want still 1", len(f))
	}
}

// TestStepOutcome_FollowUpSettles: the follow-up's end is the attempt's --
// a posted needs_fix routes on its own edge, its summary the fix step's
// input; a follow-up that misses too is failed with step_outcome, the step
// failed, blocked and escalated; one that fails ends the step the same way.
// The reminded turn is never rewritten.
func TestStepOutcome_FollowUpSettles(t *testing.T) {
	for _, tc := range []struct {
		name        string
		post        bool
		outcome     sandboxws.ExecutionCompleteOutcome
		wantStatus  sqlcgen.TurnStatus
		wantMissing string
		wantStep    string
		wantOutcome string
		wantRun     sqlcgen.WorkflowRunStatus
		wantFix     []string
	}{
		{"the follow-up reports needs_fix", true, sandboxws.ExecutionCompleteOutcomeCompleted,
			sqlcgen.TurnStatusCompleted, "", "completed", "needs_fix", sqlcgen.WorkflowRunStatusRunning, []string{"Fix: the audit found a fixable problem"}},
		{"the follow-up misses too", false, sandboxws.ExecutionCompleteOutcomeCompleted,
			sqlcgen.TurnStatusFailed, "step_outcome", "failed", "blocked", sqlcgen.WorkflowRunStatusNeedsReview, nil},
		{"the follow-up fails", false, sandboxws.ExecutionCompleteOutcomeFailed,
			sqlcgen.TurnStatusFailed, "", "failed", "blocked", sqlcgen.WorkflowRunStatusNeedsReview, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newStepRig(ctx, t, stepRigOptions{})
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
			fu := rig.startFollowUp(ctx, t)
			if tc.post {
				rig.postOutcome(ctx, t, "needs_fix", "the audit found a fixable problem")
			}
			rig.end(ctx, t, tc.outcome)

			got := rig.turn(ctx, t, fu.ID)
			if got.Status != tc.wantStatus || missingOf(got) != tc.wantMissing {
				t.Errorf("follow-up %s missing %q, want %s missing %q", got.Status, missingOf(got), tc.wantStatus, tc.wantMissing)
			}
			if reminded := rig.turn(ctx, t, rig.turnID); reminded.Status != sqlcgen.TurnStatusCompleted || missingOf(reminded) != "" {
				t.Errorf("reminded turn %s missing %q, want completed, never rewritten", reminded.Status, missingOf(reminded))
			}
			if status, outcome := rig.stepRun(ctx, t); status != tc.wantStep || outcome != tc.wantOutcome {
				t.Errorf("audit attempt %s outcome %q, want %s %q", status, outcome, tc.wantStep, tc.wantOutcome)
			}
			if got := rig.runStatus(ctx, t); got != tc.wantRun {
				t.Errorf("run status = %s, want %s", got, tc.wantRun)
			}
			if p := rig.fixPrompts(ctx, t); len(p) != len(tc.wantFix) || (len(p) == 1 && p[0] != tc.wantFix[0]) {
				t.Errorf("fix attempts' prompts = %q, want %q", p, tc.wantFix)
			}
			if f := rig.followUps(ctx, t); len(f) != 1 {
				t.Errorf("follow-ups = %d, want 1: a follow-up is never reminded", len(f))
			}
			wantWarnings := 0
			if tc.wantMissing != "" {
				wantWarnings = 1
			}
			if n := rig.warnings(ctx, t, "without reporting the outcome its workflow step requires"); n != wantWarnings {
				t.Errorf("missing-outcome warnings = %d, want %d", n, wantWarnings)
			}
		})
	}
}

// TestStepOutcome_NoReminderOwed: a step that does not require the report
// is never reminded and advances on the implicit ok; a mandated step whose
// report was posted completes on it. Neither turn records anything missing.
func TestStepOutcome_NoReminderOwed(t *testing.T) {
	for _, tc := range []struct {
		name        string
		opts        stepRigOptions
		post        bool
		wantOutcome string
		wantFix     int
	}{
		{"an unmandated step with no report", stepRigOptions{unmandated: true}, false, "ok", 1},
		{"a mandated step that reported", stepRigOptions{}, true, "needs_fix", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newStepRig(ctx, t, tc.opts)
			if tc.post {
				rig.postOutcome(ctx, t, "needs_fix", "the audit found a fixable problem")
			}
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
			if got := rig.turn(ctx, t, rig.turnID); got.Status != sqlcgen.TurnStatusCompleted || missingOf(got) != "" {
				t.Errorf("turn %s missing %q, want completed with nothing recorded", got.Status, missingOf(got))
			}
			if f := rig.followUps(ctx, t); len(f) != 0 {
				t.Errorf("follow-ups = %d, want none", len(f))
			}
			if status, outcome := rig.stepRun(ctx, t); status != "completed" || outcome != tc.wantOutcome {
				t.Errorf("audit attempt %s outcome %q, want completed %q", status, outcome, tc.wantOutcome)
			}
			if p := rig.fixPrompts(ctx, t); len(p) != tc.wantFix {
				t.Errorf("fix attempts = %d, want %d", len(p), tc.wantFix)
			}
		})
	}
}

// TestStepOutcome_ReminderDropped: a person's turn queued when the
// mandated step's turn completes drops the reminder: the turn is failed
// with step_outcome at once, its step failed and blocked.
func TestStepOutcome_ReminderDropped(t *testing.T) {
	ctx := context.Background()
	rig := newStepRig(ctx, t, stepRigOptions{})
	if _, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: rig.sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("also check the docs")}); err != nil {
		t.Fatal(err)
	}
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	if got := rig.turn(ctx, t, rig.turnID); got.Status != sqlcgen.TurnStatusFailed || missingOf(got) != "step_outcome" {
		t.Errorf("turn %s missing %q, want failed missing step_outcome", got.Status, missingOf(got))
	}
	if f := rig.followUps(ctx, t); len(f) != 0 {
		t.Errorf("follow-ups = %d, want none", len(f))
	}
	if status, outcome := rig.stepRun(ctx, t); status != "failed" || outcome != "blocked" {
		t.Errorf("audit attempt %s outcome %q, want failed blocked", status, outcome)
	}
}

// TestArtifactEnd_RemindedWorkflowReview_HoldsItsStep: a workflow-tracked
// review attempt reminded for its verdict no longer advances its step at
// its own end; the follow-up's verdict ends the step ok and advances it.
func TestArtifactEnd_RemindedWorkflowReview_HoldsItsStep(t *testing.T) {
	ctx := context.Background()
	rig := newStepRig(ctx, t, stepRigOptions{review: true, unmandated: true})
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)

	f := rig.followUps(ctx, t)
	if len(f) != 1 || f[0].Prompt == nil || *f[0].Prompt != review.RenderVerdictReminderPrompt(false) {
		t.Fatalf("follow-ups %+v, want one verdict reminder", f)
	}
	if status, _ := rig.stepRun(ctx, t); status != "running" {
		t.Fatalf("audit attempt %s, want running while the follow-up is open", status)
	}
	if p := rig.fixPrompts(ctx, t); len(p) != 0 {
		t.Fatalf("fix attempts = %d, want none: the reminded review advanced its step at once", len(p))
	}

	rig.startFollowUp(ctx, t)
	rig.postVerdictFor(ctx, t, rig.turnID)
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	if status, outcome := rig.stepRun(ctx, t); status != "completed" || outcome != "ok" {
		t.Errorf("audit attempt %s outcome %q, want completed ok", status, outcome)
	}
	if p := rig.fixPrompts(ctx, t); len(p) != 1 {
		t.Errorf("fix attempts = %d, want 1: the step advances once the follow-up ends", len(p))
	}
}

// TestStepOutcome_BothMissing_OneFollowUpAsksForBoth: a whole review
// attempt of a mandated step that completed with neither the verdict nor
// the report gets one follow-up asking for both; a follow-up that misses
// both is failed with the verdict recorded, the step failed and blocked,
// the attempt's check not assessed with no_verdict.
func TestStepOutcome_BothMissing_OneFollowUpAsksForBoth(t *testing.T) {
	ctx := context.Background()
	rig := newStepRig(ctx, t, stepRigOptions{review: true})
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)

	f := rig.followUps(ctx, t)
	want := review.RenderVerdictReminderPrompt(false) + workflow.RenderStepOutcomeReminderAddendum(rig.sessionID.String())
	if len(f) != 1 || f[0].Prompt == nil || *f[0].Prompt != want {
		t.Fatalf("follow-ups %+v, want one asking for both", f)
	}
	fu := rig.startFollowUp(ctx, t)
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	if got := rig.turn(ctx, t, fu.ID); got.Status != sqlcgen.TurnStatusFailed || missingOf(got) != "verdict" {
		t.Errorf("follow-up %s missing %q, want failed missing verdict", got.Status, missingOf(got))
	}
	if status, outcome := rig.stepRun(ctx, t); status != "failed" || outcome != "blocked" {
		t.Errorf("audit attempt %s outcome %q, want failed blocked", status, outcome)
	}
	assertNotAssessed(t, rig.reviewChecks(ctx, t), rig.turnID, reviewcheck.NotAssessedNoVerdict)
}

// TestStepOutcome_NarrowedRequest_RepliesOnce: a narrowed request that is
// the tracked attempt of a step ends without an answer, and its requester
// is told so exactly once, whatever the step owes -- unmandated (the turn
// records answer), reminded for the step's report (the turn records answer,
// and the follow-up's end, reported or missed, says nothing more), or
// backstopped because a queued turn dropped the reminder (the turn is
// failed for step_outcome). A narrowed request that answered is told
// nothing, though its step's report is still owed.
func TestStepOutcome_NarrowedRequest_RepliesOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts stepRigOptions
		// answered: the request was answered (a verdict attributed to it).
		answered bool
		// queued: a person's turn is queued when the request ends.
		queued bool
		// followUpReports: the follow-up, when there is one, posts the
		// report; otherwise it misses too.
		followUpReports bool
		wantStatus      sqlcgen.TurnStatus
		wantMissing     string
		wantFollowUp    bool
		wantReplies     int
	}{
		{"unmandated", stepRigOptions{narrowed: true, unmandated: true}, false, false, false, sqlcgen.TurnStatusCompleted, "answer", false, 1},
		{"reminded, the follow-up reports", stepRigOptions{narrowed: true}, false, false, true, sqlcgen.TurnStatusCompleted, "answer", true, 1},
		{"reminded, the follow-up misses", stepRigOptions{narrowed: true}, false, false, false, sqlcgen.TurnStatusCompleted, "answer", true, 1},
		{"backstopped, the reminder dropped", stepRigOptions{narrowed: true}, false, true, false, sqlcgen.TurnStatusFailed, "step_outcome", false, 1},
		{"answered, reminded for the report", stepRigOptions{narrowed: true}, true, false, true, sqlcgen.TurnStatusCompleted, "", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newStepRig(ctx, t, tc.opts)
			if tc.answered {
				rig.postVerdictFor(ctx, t, rig.turnID)
			}
			if tc.queued {
				if _, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: rig.sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("and finding 3?")}); err != nil {
					t.Fatal(err)
				}
			}
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)

			got := rig.turn(ctx, t, rig.turnID)
			if got.Status != tc.wantStatus || missingOf(got) != tc.wantMissing {
				t.Errorf("request %s missing %q, want %s missing %q", got.Status, missingOf(got), tc.wantStatus, tc.wantMissing)
			}
			if n := len(rig.verdictComments(ctx, t)); n != tc.wantReplies {
				t.Errorf("no-answer replies after the request's end = %d, want %d", n, tc.wantReplies)
			}
			f := rig.followUps(ctx, t)
			if (len(f) == 1) != tc.wantFollowUp || len(f) > 1 {
				t.Fatalf("follow-ups = %d, want one: %v", len(f), tc.wantFollowUp)
			}
			if !tc.wantFollowUp {
				return
			}
			if f[0].Prompt == nil || *f[0].Prompt != workflow.RenderStepOutcomeReminderPrompt(rig.sessionID.String()) {
				t.Errorf("follow-up prompt is not the step-outcome reminder:\n%v", f[0].Prompt)
			}
			rig.startFollowUp(ctx, t)
			if tc.followUpReports {
				rig.postOutcome(ctx, t, "ok", "answered the question")
			}
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
			if n := len(rig.verdictComments(ctx, t)); n != tc.wantReplies {
				t.Errorf("no-answer replies after the follow-up's end = %d, want still %d", n, tc.wantReplies)
			}
			if reminded := rig.turn(ctx, t, rig.turnID); reminded.Status != tc.wantStatus || missingOf(reminded) != tc.wantMissing {
				t.Errorf("request %s missing %q after the follow-up, want %s missing %q, never rewritten", reminded.Status, missingOf(reminded), tc.wantStatus, tc.wantMissing)
			}
		})
	}
}
