//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestWorkflowStore_StepEvidence_AttributionAndLock: the broken-contract
// backstop's step evidence (technical plan §36.3) resolves a follow-up to
// the reminded turn's running attempt, as GetLiveStepRunByTurnID does, and
// reads whether its step requires a report and whether one was posted. It
// holds the attempt under a lock the step-outcome tool's write waits on,
// and one a foreign key's KEY SHARE check does not (FOR NO KEY UPDATE, not
// FOR UPDATE): a held advance naming the attempt is still written.
func TestWorkflowStore_StepEvidence_AttributionAndLock(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	workflows := narvipg.NewWorkflowStore(pool)
	turns := narvipg.NewTurnStore(pool)

	var defID, stepID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('request', 'step-evidence', false, 1) RETURNING id`).Scan(&defID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, requires_outcome) VALUES ($1, 1, 'agent', '{{prompt}}', true) RETURNING id`, defID).Scan(&stepID); err != nil {
		t.Fatal(err)
	}
	run, err := workflows.CreateRun(ctx, sessionID, "request", defID, 1)
	if err != nil {
		t.Fatal(err)
	}
	stepRun, err := workflows.CreateStepRun(ctx, run.ID, stepID)
	if err != nil {
		t.Fatal(err)
	}
	reminded, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if err := workflows.AttachTurn(ctx, stepRun.ID, reminded.ID); err != nil {
		t.Fatal(err)
	}
	followUp, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReminderOf: reminded.ID})
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		turnID pgtype.UUID
		found  bool
	}{
		{"the attempt's own turn", reminded.ID, true},
		{"its follow-up", followUp.ID, true},
		{"a turn no attempt is attributed to", stranger.ID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := workflows.GetLiveStepRunEvidenceForTurn(ctx, tc.turnID)
			if !tc.found {
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Errorf("evidence = %+v, %v; want pgx.ErrNoRows", got, err)
				}
				return
			}
			if err != nil || got.ID != stepRun.ID || !got.RequiresOutcome || got.OutcomeStatus != nil {
				t.Errorf("evidence = %+v, %v; want the attempt, mandated, nothing posted", got, err)
			}
			byTurn, err := workflows.GetLiveStepRunByTurnID(ctx, tc.turnID)
			if err != nil || byTurn.ID != stepRun.ID {
				t.Errorf("GetLiveStepRunByTurnID = %v, %v; want the same attempt", byTurn.ID, err)
			}
		})
	}

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := workflows.WithTx(holder).GetLiveStepRunEvidenceForTurn(ctx, followUp.ID); err != nil {
		t.Fatalf("read the evidence under its lock: %v", err)
	}

	// waitsOrRuns runs write in a transaction of its own that gives up on a
	// lock after 300 ms, and reports whether it had to give up.
	waitsOrRuns := func(t *testing.T, write func(tx pgx.Tx) error) (blocked bool) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
			t.Fatal(err)
		}
		err = write(tx)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
			return true
		}
		if err != nil {
			t.Fatalf("write: %v", err)
		}
		return false
	}
	if blocked := waitsOrRuns(t, func(tx pgx.Tx) error {
		_, err := workflows.WithTx(tx).SetStepRunOutcome(ctx, stepRun.ID, "ok", "done", nil)
		return err
	}); !blocked {
		t.Error("the step-outcome tool's write ran while the evidence lock was held, want it to wait")
	}
	if blocked := waitsOrRuns(t, func(tx pgx.Tx) error {
		_, err := workflows.WithTx(tx).HoldAdvance(ctx, run.ID, stepRun.ID, sessionID)
		return err
	}); blocked {
		t.Error("a held advance naming the attempt waited on the evidence lock, want its foreign key check to pass it")
	}

	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := workflows.SetStepRunOutcome(ctx, stepRun.ID, "ok", "done", nil); err != nil || n != 1 {
		t.Errorf("the step-outcome write after the lock was released: %d rows, %v; want 1", n, err)
	}
}
