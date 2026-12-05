//go:build integration

package automation_test

import (
	"context"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestReconcile_ATurnFailedForItsMissingArtifactIsAFailedRun: technical
// plan §36.2's backstop reaches automation accounting through the turn's
// status alone -- a run whose turn was failed for the artifact it was
// mandated to emit (turns.missing_artifact set, the agent itself having
// completed) is a failed run, counted as a strike, and three in a row
// auto-pause the automation.
func TestReconcile_ATurnFailedForItsMissingArtifactIsAFailedRun(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	auto, targets := f.createAutomation(t, "missing artifact", 1)

	for i, want := range []sqlcgen.AutomationStatus{sqlcgen.AutomationStatusActive, sqlcgen.AutomationStatusActive, sqlcgen.AutomationStatusPaused} {
		inv := f.createInvocation(t, auto.ID, targets)
		if err := f.engine.PumpOnce(ctx); err != nil {
			t.Fatalf("PumpOnce: %v", err)
		}
		runs := f.listRunsForInvocation(t, inv.ID)
		if len(runs) != 1 {
			t.Fatalf("got %d runs, want 1", len(runs))
		}
		f.setTurnStatus(t, runs[0], sqlcgen.TurnStatusFailed)
		if _, err := f.pool.Exec(ctx, `UPDATE turns SET missing_artifact = 'step_outcome' WHERE session_id = $1`, runs[0].SessionID); err != nil {
			t.Fatalf("record the missing artifact: %v", err)
		}
		if err := f.engine.ReconcileOnce(ctx); err != nil {
			t.Fatalf("ReconcileOnce: %v", err)
		}
		gotRun, err := f.runs.Get(ctx, runs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotRun.Status != sqlcgen.AutomationRunStatusFailed {
			t.Fatalf("run %d status = %s, want failed", i+1, gotRun.Status)
		}
		gotAuto, err := f.automations.Get(ctx, auto.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotAuto.ConsecutiveFailures != int32(i+1) || gotAuto.Status != want {
			t.Fatalf("after run %d: consecutive_failures = %d, status = %s; want %d, %s", i+1, gotAuto.ConsecutiveFailures, gotAuto.Status, i+1, want)
		}
	}
}
