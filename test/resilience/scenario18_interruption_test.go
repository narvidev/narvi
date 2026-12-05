//go:build integration

// Resilience scenario #18, second half (§9.3, docs/IMPLEMENTATION_PLAN.md
// row 140): "deadline mid-turn -> the turn stays Processing (no terminal
// event, no completion, no notification, no fallback verdict) and resumes
// on the replacement."
//
// The same real stack as the first half (scenario18_rotation_test.go):
// a registry with a real wshub commander, the real sandbox WS handler,
// real Postgres, and each gen's agent a real wsbridge.Bridge. Gen 1 is
// seeded ready with an hour of runway and a snapshot recorded, so the turn
// is dispatched to it; its agent holds the prompt. Then gen 1's recorded
// deadline passes and its sandbox stops under the turn: its agent reports
// the stop (the typed key, or an older agent's cancellation text), or goes
// silent. The provider stand-in restores gen 2 from the snapshot, and gen
// 2's agent receives the same turn, with the interrupted-turn context,
// and completes it (technical plan §35.4).
package resilience_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/sandboxagent/wsbridge"
)

const scenario18InterruptionSnapshot = "snap-gen-1-before-the-turn"

// newScenario18InterruptionRig is the first half's rig with gen 1 given an
// hour of runway and a snapshot to restore, and every agent holding its
// prompts.
func newScenario18InterruptionRig(ctx context.Context, t *testing.T) *scenario18Rig {
	t.Helper()
	rig := newScenario18Rig(ctx, t, false)
	rig.hold = true
	if _, err := rig.h.Pool.Exec(ctx, `UPDATE sandboxes SET lifetime_deadline_at = now() + interval '1 hour',
		snapshot_id = $2, snapshot_provenance_id = $2, snapshot_minted_at = now() - interval '30 minutes'
		WHERE session_id = $1`, rig.sessionID, scenario18InterruptionSnapshot); err != nil {
		t.Fatalf("seed gen 1's runway and snapshot: %v", err)
	}
	return rig
}

// interruptMidTurn dispatches a turn to gen 1, waits for gen 1's agent to
// hold it, passes gen 1's deadline, and has stop end gen 1 under it.
func (r *scenario18Rig) interruptMidTurn(ctx context.Context, t *testing.T, stop func(gen1 *rotationAgent, prompt sandboxws.Prompt)) (pgtype.UUID, sqlcgen.Turn, *rotationAgent) {
	t.Helper()
	gen1 := r.startGen1(ctx, t)
	turnID := r.queueTurn(ctx, t)
	waitUntil(t, scenario18Wait, func() bool { return len(gen1.seenPrompts()) == 1 })
	first, err := r.h.Turns.Get(ctx, turnID)
	if err != nil || first.Status != sqlcgen.TurnStatusProcessing || first.DispatchedSandboxGen == nil || *first.DispatchedSandboxGen != 1 {
		t.Fatalf("turn %+v (%v), want processing on gen 1", first.Status, err)
	}
	if _, err := r.h.Pool.Exec(ctx, `UPDATE sandboxes SET lifetime_deadline_at = now() - interval '1 second' WHERE session_id = $1`, r.sessionID); err != nil {
		t.Fatal(err)
	}
	stop(gen1, gen1.seenPrompts()[0])
	return turnID, first, gen1
}

// assertResumedOnTheReplacement checks the second half's exit, gen 2's
// agent holding the re-sent prompt: the turn processing on gen 2 with no
// end stored and no outbox row, one interruption warning, gen 2's prompt
// the same turn with the context, its turn_deadline at the first
// dispatch's bound; then gen 2's completion ends it, once.
func (r *scenario18Rig) assertResumedOnTheReplacement(ctx context.Context, t *testing.T, turnID pgtype.UUID, first sqlcgen.Turn) {
	t.Helper()
	waitUntil(t, scenario18Wait, func() bool { a := r.agent(2); return a != nil && len(a.seenPrompts()) == 1 })
	gen2 := r.agent(2)
	resent := gen2.seenPrompts()[0]
	got, err := r.h.Turns.Get(ctx, turnID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != sqlcgen.TurnStatusProcessing || got.CompletedAt.Valid || got.DispatchedSandboxGen == nil || *got.DispatchedSandboxGen != 2 ||
		got.InterruptedGen == nil || *got.InterruptedGen != 1 {
		t.Fatalf("turn %s on gen %v interrupted on %v, want processing on gen 2, interrupted on gen 1", got.Status, got.DispatchedSandboxGen, got.InterruptedGen)
	}
	if resent.Gen != 2 || got.DispatchedMessageID == nil || resent.MessageId != *got.DispatchedMessageID || resent.MessageId == *first.DispatchedMessageID {
		t.Fatalf("gen 2's prompt %+v, want the same turn under a new messageId", resent)
	}
	if want := turn.PromptWithInterruptionContext(*first.Prompt, turn.InterruptionReasonSandboxLifetime); resent.Text != want {
		t.Fatalf("gen 2's prompt text = %q, want the context, then the prompt", resent.Text)
	}
	var firesAt time.Time
	if err := r.h.Pool.QueryRow(ctx, `SELECT fires_at FROM session_timers WHERE session_id = $1 AND name = $2`, r.sessionID, sessionactor.TimerTurnDeadline).Scan(&firesAt); err != nil {
		t.Fatalf("read turn_deadline: %v", err)
	}
	if want := first.DispatchedAt.Time.Add(r.h.Timeouts.TurnDeadline); !firesAt.Equal(want) {
		t.Fatalf("turn_deadline at %v, want %v: the first dispatch's bound", firesAt, want)
	}
	var ends, warnings, outbox int
	if err := r.h.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM events WHERE session_id = $1 AND type = 'execution_complete'),
		(SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND message_id = $2 AND payload->>'scope' = 'continuity'),
		(SELECT count(*) FROM outbox WHERE session_id = $1)`, r.sessionID, "turn_interrupted:"+turnID.String()+":1").Scan(&ends, &warnings, &outbox); err != nil {
		t.Fatal(err)
	}
	if ends != 0 || warnings != 1 || outbox != 0 {
		t.Fatalf("%d stored ends, %d interruption warnings, %d outbox rows; want no end, one warning, no outbox row", ends, warnings, outbox)
	}
	if _, restores, creates := r.provider.recorded(); len(restores) != 1 || restores[0] != scenario18InterruptionSnapshot || creates != 0 {
		t.Fatalf("provider: restores %v, creates %d; want gen 1's snapshot restored", restores, creates)
	}

	gen2.end(resent, sandboxws.ExecutionComplete{Outcome: sandboxws.ExecutionCompleteOutcomeCompleted})
	waitUntil(t, scenario18Wait, func() bool {
		row, err := r.h.Turns.Get(ctx, turnID)
		return err == nil && row.Status == sqlcgen.TurnStatusCompleted
	})
	var completed, failed int
	if err := r.h.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE payload->>'outcome' = 'completed'), count(*) FILTER (WHERE payload->>'outcome' IS DISTINCT FROM 'completed')
		FROM events WHERE session_id = $1 AND type = 'execution_complete'`, r.sessionID).Scan(&completed, &failed); err != nil {
		t.Fatal(err)
	}
	if completed != 1 || failed != 0 {
		t.Fatalf("%d completed and %d other ends stored, want the completion once", completed, failed)
	}
}

// assertGen1ShutDown checks gen 1 was retired inline: its agent told to
// shut down, its provider object stopped.
func (r *scenario18Rig) assertGen1ShutDown(t *testing.T, gen1 *rotationAgent) {
	t.Helper()
	waitUntil(t, scenario18Wait, func() bool { ended, _ := gen1.endedWith(); return ended })
	if _, err := gen1.endedWith(); !errors.Is(err, wsbridge.ErrShutdownRequested) {
		t.Fatalf("gen 1's agent ended with %v, want the shutdown it was sent", err)
	}
	if stops, _, _ := r.provider.recorded(); len(stops) != 1 || stops[0] != scenario18Gen1Object {
		t.Fatalf("provider stops %v, want gen 1's object once", stops)
	}
}

// TestResilience_Scenario18_DeadlineMidTurn_TypedReason_StaysProcessingAndResumesOnTheReplacement:
// gen 1's agent reports the stop with the typed key.
func TestResilience_Scenario18_DeadlineMidTurn_TypedReason_StaysProcessingAndResumesOnTheReplacement(t *testing.T) {
	ctx := context.Background()
	rig := newScenario18InterruptionRig(ctx, t)
	reason := turn.LegacyInterruptionReason
	key := sandboxws.ExecutionCompleteInterruption("sandbox_stopping")
	turnID, first, gen1 := rig.interruptMidTurn(ctx, t, func(gen1 *rotationAgent, prompt sandboxws.Prompt) {
		gen1.end(prompt, sandboxws.ExecutionComplete{Outcome: sandboxws.ExecutionCompleteOutcomeCancelled, Reason: &reason, Interruption: &key})
	})
	rig.assertResumedOnTheReplacement(ctx, t, turnID, first)
	rig.assertGen1ShutDown(t, gen1)
}

// TestResilience_Scenario18_DeadlineMidTurn_OlderAgentsText_StaysProcessingAndResumesOnTheReplacement:
// gen 1's agent predates the key, and says the stop as its runtime adapter
// always has.
func TestResilience_Scenario18_DeadlineMidTurn_OlderAgentsText_StaysProcessingAndResumesOnTheReplacement(t *testing.T) {
	ctx := context.Background()
	rig := newScenario18InterruptionRig(ctx, t)
	reason := turn.LegacyInterruptionReason
	turnID, first, gen1 := rig.interruptMidTurn(ctx, t, func(gen1 *rotationAgent, prompt sandboxws.Prompt) {
		gen1.end(prompt, sandboxws.ExecutionComplete{Outcome: sandboxws.ExecutionCompleteOutcomeCancelled, Reason: &reason})
	})
	rig.assertResumedOnTheReplacement(ctx, t, turnID, first)
	rig.assertGen1ShutDown(t, gen1)
}

// TestResilience_Scenario18_DeadlineMidTurn_SilentSandbox_StaysProcessingAndResumesOnTheReplacement:
// gen 1's sandbox is killed with no word: its liveness check finds it
// stale, it is suspected, and its terminal grace runs out past its
// deadline.
func TestResilience_Scenario18_DeadlineMidTurn_SilentSandbox_StaysProcessingAndResumesOnTheReplacement(t *testing.T) {
	ctx := context.Background()
	rig := newScenario18InterruptionRig(ctx, t)
	turnID, first, _ := rig.interruptMidTurn(ctx, t, func(gen1 *rotationAgent, _ sandboxws.Prompt) {
		gen1.stop()
		waitUntil(t, scenario18Wait, func() bool { ended, _ := gen1.endedWith(); return ended })
	})
	if _, err := rig.h.Pool.Exec(ctx, `UPDATE sandboxes SET last_seen_at = now() - interval '1 hour' WHERE session_id = $1`, rig.sessionID); err != nil {
		t.Fatal(err)
	}
	rig.fireUntil(ctx, t, sessionactor.TimerLivenessCheck, func(row sqlcgen.Sandbox) bool { return row.Status == sqlcgen.SandboxStatusSuspect })
	rig.fireUntil(ctx, t, sessionactor.TimerTerminalGrace, func(row sqlcgen.Sandbox) bool { return row.Gen == 2 })
	rig.assertResumedOnTheReplacement(ctx, t, turnID, first)
}

// fireUntil brings the session's timer name due and pumps until done
// holds of the sandbox row.
func (r *scenario18Rig) fireUntil(ctx context.Context, t *testing.T, name string, done func(sqlcgen.Sandbox) bool) {
	t.Helper()
	if _, err := r.h.Timers.Upsert(ctx, sqlcgen.UpsertSessionTimerParams{
		SessionID: r.sessionID, Name: name, FiresAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}); err != nil {
		t.Fatalf("bring %s due: %v", name, err)
	}
	waitUntil(t, scenario18Wait, func() bool {
		if err := r.registry.PumpOnce(ctx); err != nil {
			t.Logf("PumpOnce: %v (retrying)", err)
		}
		return done(r.sandbox(ctx, t))
	})
}
