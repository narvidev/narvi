//go:build integration

package workflowengine_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/workflowengine"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/domain/workflow"
)

// This file is the workflow engine's half of technical plan §40.3's
// no-progress budget: the engine's own advance is an automatic producer,
// refused past the budget and escalated with the reason's own text, while a
// person's revision is a person's act, never refused by it.

// noProgressDeps is the engine's deps on pool, every store unbound.
func noProgressDeps(pool *pgxpool.Pool, origin sessionguard.Origin) workflowengine.Deps {
	return workflowengine.Deps{
		Workflows:           postgres.NewWorkflowStore(pool),
		Turns:               postgres.NewTurnStore(pool),
		SlackThreadSessions: postgres.NewSlackThreadSessionStore(pool),
		LinearAgentSessions: postgres.NewLinearAgentSessionStore(pool),
		GitHubPRSessions:    postgres.NewGitHubPRSessionStore(pool),
		Outbox:              postgres.NewOutboxStore(pool, false),
		Origin:              origin,
	}
}

// noProgressRun starts an audit step on a Slack-origin session with no cap
// whose turn cost the owner's $50 since the session's window opened: the
// session is past its no-progress budget, and under no cap.
func noProgressRun(ctx context.Context, t *testing.T, pool *pgxpool.Pool, thread string, deps workflowengine.Deps) (sqlcgen.Session, auditFixLoopDef, pgtype.UUID, pgtype.UUID, pgtype.UUID) {
	t.Helper()
	session, err := postgres.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{
		SpawnSource: sqlcgen.SessionSpawnSourceSlack,
		Repos:       []byte(`[{"url": "https://github.com/acme/workflow-no-progress.git"}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := postgres.NewSlackThreadSessionStore(pool).Claim(ctx, "C-GUARD", thread, session.ID); err != nil || !ok {
		t.Fatalf("claim slack thread: %v %v", ok, err)
	}
	def := seedAuditFixLoopDefinition(t, ctx, pool)
	runID, auditStepRunID, auditTurnID := startRawRun(t, ctx, deps.Turns, deps.Workflows, session, def)
	if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_at = now(), cost_usd = 50 WHERE id = $1`, auditTurnID); err != nil {
		t.Fatal(err)
	}
	return session, def, runID, auditStepRunID, auditTurnID
}

// TestWorkflowAdvance_NoProgress_EscalatesWithTheReasonsText: the engine's
// advance past a step that took the session past its no-progress budget is
// refused before the next step run exists, and the run escalates to
// needs_review with one notice naming the budget, not the cap, whose remedy
// is a person's new turn at once -- and carrying the guard's own text; the
// crossing's warning is recorded, and no separate guard notice is sent.
func TestWorkflowAdvance_NoProgress_EscalatesWithTheReasonsText(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	deps := noProgressDeps(pool, 0)
	session, _, runID, auditStepRunID, auditTurnID := noProgressRun(ctx, t, pool, "3333.0001", deps)
	inTx(t, ctx, pool, deps, func(deps workflowengine.Deps) {
		completeWithOutcome(t, ctx, deps, session, auditStepRunID, auditTurnID, "needs_fix")
	})

	runRow, err := postgres.NewWorkflowStore(pool).GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if string(runRow.Status) != "needs_review" {
		t.Fatalf("run status = %q, want needs_review", runRow.Status)
	}
	if n := countWhere(ctx, t, pool, `SELECT count(*) FROM workflow_step_runs WHERE workflow_run_id = $1`, runID); n != 1 {
		t.Fatalf("step runs = %d, want the audit step's alone", n)
	}
	if n := countWhere(ctx, t, pool, `SELECT count(*) FROM turns WHERE session_id = $1`, session.ID); n != 1 {
		t.Fatalf("turns = %d, want the audit turn alone", n)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = 'slack_workflow_decision'`, session.ID).Scan(&payload); err != nil {
		t.Fatalf("the escalation notice: %v", err)
	}
	var notice struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		"This workflow run (" + runID.String() + ") now needs your review: the session ran its budget of work with no observable progress, so the run's next step was not started.",
		"The run will not resume on its own: send the session a new turn to go on.",
		"This session now takes new turns only from a person's own act",
	} {
		if !strings.Contains(notice.Text, part) {
			t.Errorf("escalation notice %q does not say %q", notice.Text, part)
		}
	}
	for _, wrong := range []string{"spend cap", "raise"} {
		if strings.Contains(notice.Text, wrong) {
			t.Errorf("escalation notice %q says %q: the cap is not what stopped the run", notice.Text, wrong)
		}
	}
	if n := countWhere(ctx, t, pool, `SELECT count(*) FROM outbox WHERE session_id = $1 AND kind = 'slack_session_guard'`, session.ID); n != 0 {
		t.Fatalf("guard notices = %d, want none: the escalation carries the one notice", n)
	}
	if n := countWhere(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload->>'message' LIKE 'This session now takes new turns only from a person''s own act%'`, session.ID); n != 1 {
		t.Fatalf("no-progress warnings = %d, want the crossing's one", n)
	}
}

// TestDispatchSameStepRevision_NoProgress_APersonsRevisionIsAdmitted: a
// person's revision of a step is a person's act, never refused by the
// no-progress budget: past it, the revision's attempt is created, and the
// person's act opens the session's new window.
func TestDispatchSameStepRevision_NoProgress_APersonsRevisionIsAdmitted(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	deps := noProgressDeps(pool, sessionguard.OriginPerson)
	session, def, runID, auditStepRunID, auditTurnID := noProgressRun(ctx, t, pool, "3333.0002", deps)
	if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'completed', completed_at = now() WHERE id = $1`, auditTurnID); err != nil {
		t.Fatal(err)
	}
	// The attempt a person decides is finished before the revision, as
	// the decide endpoint finishes it.
	if _, err := deps.Workflows.FinishStepRun(ctx, auditStepRunID, "completed", "ok"); err != nil {
		t.Fatal(err)
	}
	loaded, err := workflowengine.LoadDefinition(ctx, deps.Workflows, def.definitionID)
	if err != nil {
		t.Fatal(err)
	}
	var step workflow.StepDefinition
	for _, s := range loaded.Steps {
		if s.ID == workflow.ID(def.auditStepID.String()) {
			step = s
		}
	}
	var revisionErr error
	var turnID pgtype.UUID
	inTx(t, ctx, pool, deps, func(deps workflowengine.Deps) {
		turnID, revisionErr = workflowengine.DispatchSameStepRevision(ctx, deps, runID, step, "try again", session)
	})
	if revisionErr != nil || !turnID.Valid {
		t.Fatalf("a person's revision past the budget = %v (turn %v), want admitted", revisionErr, turnID.Valid)
	}
	if n := countWhere(ctx, t, pool, `SELECT count(*) FROM turns WHERE id = $1`, turnID); n != 1 {
		t.Fatalf("the revision's attempt: %d rows, want it created", n)
	}
	var kind string
	if err := pool.QueryRow(ctx, `SELECT progress_observed_kind FROM sessions WHERE id = $1`, session.ID).Scan(&kind); err != nil || kind != string(sessionguard.ProgressPersonResumed) {
		t.Fatalf("mark kind %q (%v), want person_resumed: the person's act opened a new window", kind, err)
	}
}
