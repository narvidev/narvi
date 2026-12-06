//go:build integration

package workflowengine_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/workflowengine"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/domain/workflow"
)

// This file proves the workflow engine's half of technical plan §36.2's
// step-outcome mandate against real Postgres: a mandated step's dispatched
// attempt carries the step-outcome tool's block; a turn the backstop
// reminded leaves its attempt running; and the follow-up's end -- a posted
// outcome, a second miss, a refusal, a withdrawal -- finishes the reminded
// turn's attempt through the attribution GetLiveStepRunByTurnID resolves.

// mandatedAuditDef bundles the ids seedMandatedAuditDefinition creates.
type mandatedAuditDef struct {
	definitionID pgtype.UUID
	auditStepID  pgtype.UUID
	fixStepID    pgtype.UUID
}

// seedMandatedAuditDefinition inserts a custom, unbound definition: an
// "audit" step (order 1) whose definition requires an outcome report, and a
// "fix" step (order 2) that does not, with Edge{audit, needs_fix, fix} and
// no blocked edge, so a blocked audit escalates. An ok would reach fix too,
// by order: the tests read the attempt's recorded outcome to tell a posted
// needs_fix from it.
func seedMandatedAuditDefinition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name string) mandatedAuditDef {
	t.Helper()
	var def mandatedAuditDef
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('request', $1, false, 1) RETURNING id`, name).
		Scan(&def.definitionID); err != nil {
		t.Fatalf("insert the definition: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, requires_outcome) VALUES ($1, 1, 'agent', 'Audit: {{prompt}}', true) RETURNING id`, def.definitionID).
		Scan(&def.auditStepID); err != nil {
		t.Fatalf("insert the audit step: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template) VALUES ($1, 2, 'agent', 'Fix: {{prompt}}') RETURNING id`, def.definitionID).
		Scan(&def.fixStepID); err != nil {
		t.Fatalf("insert the fix step: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workflow_edges (workflow_definition_id, from_step_id, to_step_id, on_status) VALUES ($1, $2, $3, 'needs_fix')`,
		def.definitionID, def.auditStepID, def.fixStepID); err != nil {
		t.Fatalf("insert the audit->fix needs_fix edge: %v", err)
	}
	return def
}

// remindedAttempt starts a run of def on session with the audit step's
// attempt attached to a completed turn R, and inserts the follow-up F that
// reminds R, processing, as the session actor's backstop would.
func remindedAttempt(t *testing.T, ctx context.Context, turns *postgres.TurnStore, workflows *postgres.WorkflowStore, session sqlcgen.Session, def mandatedAuditDef) (runID, stepRunID, reminded, followUp pgtype.UUID) {
	t.Helper()
	run, err := workflows.CreateRun(ctx, session.ID, "request", def.definitionID, 1)
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	stepRun, err := workflows.CreateStepRun(ctx, run.ID, def.auditStepID)
	if err != nil {
		t.Fatalf("create the audit attempt: %v", err)
	}
	r, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted, Prompt: strPtr("Audit: the change")})
	if err != nil {
		t.Fatalf("create the reminded turn: %v", err)
	}
	if err := workflows.AttachTurn(ctx, stepRun.ID, r.ID); err != nil {
		t.Fatalf("attach the reminded turn: %v", err)
	}
	f, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusProcessing, Prompt: strPtr("report the outcome"), ReminderOf: r.ID})
	if err != nil {
		t.Fatalf("create the follow-up: %v", err)
	}
	return run.ID, stepRun.ID, r.ID, f.ID
}

func strPtr(s string) *string { return &s }

// TestStepOutcomeMandate_ReminderHoldsTheAttempt: the reminded turn's own
// completion leaves its attempt running; the follow-up's end finishes it --
// a posted outcome wins and advances on its own edge, a second miss
// finishes it failed and blocked, and a refused or withdrawn follow-up
// escalates or cancels the run exactly as the reminded turn's would.
func TestStepOutcomeMandate_ReminderHoldsTheAttempt(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessions := postgres.NewSessionStore(pool)
	turns := postgres.NewTurnStore(pool)
	workflows := postgres.NewWorkflowStore(pool)
	deps := testDeps(pool, turns, workflows)

	for i, tc := range []struct {
		name string
		// post is the outcome the follow-up posts onto the attempt, "" for none.
		post string
		// end ends the follow-up through the engine.
		end            func(deps workflowengine.Deps, session sqlcgen.Session, followUp pgtype.UUID)
		wantStepStatus string
		wantOutcome    string
		wantRunStatus  sqlcgen.WorkflowRunStatus
		// wantFixAttempt says whether the posted needs_fix edge dispatched fix.
		wantFixAttempt bool
	}{
		{"the follow-up posts needs_fix", "needs_fix", func(deps workflowengine.Deps, session sqlcgen.Session, f pgtype.UUID) {
			workflowengine.OnTurnCompleted(ctx, deps, session, f, turn.TriggerComplete)
		}, "completed", "needs_fix", sqlcgen.WorkflowRunStatusRunning, true},
		{"the follow-up misses too", "", func(deps workflowengine.Deps, session sqlcgen.Session, f pgtype.UUID) {
			// The backstop's recorded end for a follow-up that missed.
			workflowengine.OnTurnCompleted(ctx, deps, session, f, turn.TriggerFail)
		}, "failed", "blocked", sqlcgen.WorkflowRunStatusNeedsReview, false},
		{"the follow-up is refused", "", func(deps workflowengine.Deps, session sqlcgen.Session, f pgtype.UUID) {
			workflowengine.OnTurnRefused(ctx, deps, session, f, "its model needs a personal provider link")
		}, "failed", "blocked", sqlcgen.WorkflowRunStatusNeedsReview, false},
		{"the follow-up is withdrawn", "", func(deps workflowengine.Deps, _ sqlcgen.Session, f pgtype.UUID) {
			workflowengine.OnTurnWithdrawn(ctx, deps.Workflows, f)
		}, "cancelled", "blocked", sqlcgen.WorkflowRunStatusCancelled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := newSession(t, ctx, sessions)
			def := seedMandatedAuditDefinition(t, ctx, pool, "test-mandated-audit-"+string(rune('a'+i)))
			runID, stepRunID, reminded, followUp := remindedAttempt(t, ctx, turns, workflows, session, def)

			inTx(t, ctx, pool, deps, func(deps workflowengine.Deps) {
				workflowengine.OnTurnCompleted(ctx, deps, session, reminded, turn.TriggerComplete)
			})
			stepStatus, outcome := stepRunState(t, ctx, pool, stepRunID)
			if stepStatus != "running" || outcome != "" {
				t.Fatalf("after the reminded turn's end the attempt is %s with outcome %q, want running with none: the follow-up is open", stepStatus, outcome)
			}
			if run, err := workflows.GetRun(ctx, runID); err != nil || run.Status != sqlcgen.WorkflowRunStatusRunning {
				t.Fatalf("run %v (%v), want running", run.Status, err)
			}

			if tc.post != "" {
				if n, err := workflows.SetStepRunOutcome(ctx, stepRunID, tc.post, "the audit found a fixable problem", nil); err != nil || n != 1 {
					t.Fatalf("post the outcome onto the reminded turn's attempt: %d rows, %v", n, err)
				}
			}
			inTx(t, ctx, pool, deps, func(deps workflowengine.Deps) { tc.end(deps, session, followUp) })

			stepStatus, outcome = stepRunState(t, ctx, pool, stepRunID)
			if stepStatus != tc.wantStepStatus || outcome != tc.wantOutcome {
				t.Errorf("the attempt is %s with outcome %q, want %s with %q", stepStatus, outcome, tc.wantStepStatus, tc.wantOutcome)
			}
			run, err := workflows.GetRun(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Status != tc.wantRunStatus {
				t.Errorf("run status = %s, want %s", run.Status, tc.wantRunStatus)
			}
			var fixAttempts int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM workflow_step_runs WHERE workflow_run_id = $1 AND step_definition_id = $2 AND turn_id IS NOT NULL`, runID, def.fixStepID).Scan(&fixAttempts); err != nil {
				t.Fatal(err)
			}
			if got := fixAttempts == 1; got != tc.wantFixAttempt {
				t.Errorf("dispatched fix attempts = %d, want the needs_fix edge taken: %v", fixAttempts, tc.wantFixAttempt)
			}
		})
	}
}

// TestStepOutcomeMandate_AdvanceCarriesTheToolBlock: an advance to a step
// that requires an outcome report dispatches its turn with the step-outcome
// tool's block after the rendered template; an advance to one that does
// not dispatches the template alone.
func TestStepOutcomeMandate_AdvanceCarriesTheToolBlock(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessions := postgres.NewSessionStore(pool)
	turns := postgres.NewTurnStore(pool)
	workflows := postgres.NewWorkflowStore(pool)
	deps := testDeps(pool, turns, workflows)

	for _, tc := range []struct {
		name      string
		mandated  bool
		wantBlock bool
	}{
		{"to a mandated step", true, true},
		{"to an unmandated step", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := newSession(t, ctx, sessions)
			var defID, firstID, secondID pgtype.UUID
			if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('request', $1, false, 1) RETURNING id`, "test-advance-"+tc.name).Scan(&defID); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template) VALUES ($1, 1, 'agent', '{{prompt}}') RETURNING id`, defID).Scan(&firstID); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, requires_outcome) VALUES ($1, 2, 'agent', 'Check: {{prompt}}', $2) RETURNING id`, defID, tc.mandated).Scan(&secondID); err != nil {
				t.Fatal(err)
			}
			run, err := workflows.CreateRun(ctx, session.ID, "request", defID, 1)
			if err != nil {
				t.Fatal(err)
			}
			first, err := workflows.CreateStepRun(ctx, run.ID, firstID)
			if err != nil {
				t.Fatal(err)
			}
			done, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted})
			if err != nil {
				t.Fatal(err)
			}
			if err := workflows.AttachTurn(ctx, first.ID, done.ID); err != nil {
				t.Fatal(err)
			}
			inTx(t, ctx, pool, deps, func(deps workflowengine.Deps) {
				completeWithOutcome(t, ctx, deps, session, first.ID, done.ID, "ok")
			})

			var prompt string
			if err := pool.QueryRow(ctx, `SELECT t.prompt FROM workflow_step_runs sr JOIN turns t ON t.id = sr.turn_id WHERE sr.workflow_run_id = $1 AND sr.step_definition_id = $2`, run.ID, secondID).Scan(&prompt); err != nil {
				t.Fatalf("read the advanced attempt's turn: %v", err)
			}
			want := "Check: test outcome: ok"
			if tc.wantBlock {
				want += workflow.RenderStepOutcomeToolBlock(session.ID.String())
			}
			if prompt != want {
				t.Errorf("advanced turn's prompt = %q, want %q", prompt, want)
			}
			if got := strings.Contains(prompt, workflow.StepOutcomeToolMarker); got != tc.wantBlock {
				t.Errorf("prompt carries the tool block: %v, want %v", got, tc.wantBlock)
			}
		})
	}
}

// stepRunState reads a step run's status and posted or derived outcome, ""
// for none.
func stepRunState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, stepRunID pgtype.UUID) (status, outcome string) {
	t.Helper()
	var o *string
	if err := pool.QueryRow(ctx, `SELECT status::text, outcome_status::text FROM workflow_step_runs WHERE id = $1`, stepRunID).Scan(&status, &o); err != nil {
		t.Fatalf("read the step run: %v", err)
	}
	if o != nil {
		outcome = *o
	}
	return status, outcome
}
