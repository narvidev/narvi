//go:build integration

package sessionactor

import (
	"context"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/loopguard"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// This file proves, for the counts of technical plan §51.4 the actor owes
// from inside a transaction, what TestTurnEnd_NotCountedUntilItsTransaction
// Commits proves for a turn's end: a transaction that fails at its commit
// counts nothing, and the one that commits counts once.

// TestBreakerEscalation_NotCountedUntilItsTransactionCommits: the end of a
// step whose fix has already run its bound escalates the run, in the
// transaction that ends the turn.
func TestBreakerEscalation_NotCountedUntilItsTransactionCommits(t *testing.T) {
	ctx := context.Background()
	rig := newStepRig(ctx, t, stepRigOptions{})
	if _, err := rig.pool.Exec(ctx, `
INSERT INTO workflow_step_runs (workflow_run_id, step_definition_id, status)
SELECT $1, $2, 'completed' FROM generate_series(1, $3::int)`, rig.runID, rig.fixStepID, loopguard.DefaultMaxAttempts); err != nil {
		t.Fatalf("run the fix step to its bound: %v", err)
	}
	rig.postOutcome(ctx, t, "needs_fix", "the audit found a fixable problem")
	inLane := metrictest.Attrs{"lane": "request"}
	before := metrictest.SumFrom(t, otelReader, "workflow_breaker_escalations_total", inLane)

	allow := refuseTurnEndCommits(ctx, t, rig.pool, rig.turnID)
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	if got := rig.runStatus(ctx, t); got != sqlcgen.WorkflowRunStatusRunning {
		t.Fatalf("run status after the failed commit = %s, want still running", got)
	}
	if got := metrictest.SumFrom(t, otelReader, "workflow_breaker_escalations_total", inLane) - before; got != 0 {
		t.Errorf("workflow_breaker_escalations_total moved by %d for an escalation that never committed, want 0", got)
	}

	allow()
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	if got := rig.runStatus(ctx, t); got != sqlcgen.WorkflowRunStatusNeedsReview {
		t.Fatalf("run status once the end can commit = %s, want needs_review", got)
	}
	if got := metrictest.SumFrom(t, otelReader, "workflow_breaker_escalations_total", inLane) - before; got != 1 {
		t.Errorf("workflow_breaker_escalations_total moved by %d in all, want 1", got)
	}
}

// TestCapabilityRefusal_NotCountedUntilItsTransactionCommits: a spawn the
// provider cannot honor ends the session's turn in the transaction that
// refuses it.
func TestCapabilityRefusal_NotCountedUntilItsTransactionCommits(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSessionWithEnvironment(ctx, t, pool, createTestEnvironmentWithDocker(ctx, t, pool))
	turns := narvipg.NewTurnStore(pool)
	queued := createPendingTurn(ctx, t, turns, sessionID, "do the thing")
	r := newDispatchTestRegistry(t, ctx, pool, &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "never-called"}}, nil)
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	docker := metrictest.Attrs{"capability": "docker"}
	before := metrictest.SumFrom(t, otelReader, "sandbox_capability_refused_total", docker)

	allow := refuseTurnEndCommits(ctx, t, pool, queued.ID)
	for _, tc := range []struct {
		when       string
		wantStatus sqlcgen.TurnStatus
		want       int64
	}{
		{"the refusal's commit fails", sqlcgen.TurnStatusPending, 0},
		{"the refusal commits", sqlcgen.TurnStatusFailed, 1},
	} {
		settle(ctx, t, a)
		if got, err := turns.Get(ctx, queued.ID); err != nil || got.Status != tc.wantStatus {
			t.Fatalf("when %s, the turn is %s (err %v), want %s", tc.when, got.Status, err, tc.wantStatus)
		}
		if got := metrictest.SumFrom(t, otelReader, "sandbox_capability_refused_total", docker) - before; got != tc.want {
			t.Errorf("when %s, sandbox_capability_refused_total has moved by %d, want %d", tc.when, got, tc.want)
		}
		allow()
	}
}
