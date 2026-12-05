//go:build integration

// A sandbox that stops under a turn interrupts it, never ends it
// (technical plan §35.4, interruption.go). These tests run the real actor
// on Postgres with the runway rig (runway_integration_test.go): the turn
// is dispatched to gen 1, with an hour of runway, and then gen 1's
// recorded deadline is moved into the past, as the provider's kill finds
// it.
package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/continuity"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// interruptionPrompt is the runway rig's turn text.
const interruptionPrompt = "the turn queued for the sandbox"

// newInterruptionRig is a runway rig whose turn has been dispatched to
// gen 1 and is processing there.
func newInterruptionRig(ctx context.Context, t *testing.T, opts runwayRigOptions) *runwayRig {
	t.Helper()
	rig := newRunwayRig(ctx, t, opts)
	settle(ctx, t, rig.actor)
	prompts := sentPromptsOf(t, rig.commander)
	if len(prompts) != 1 || prompts[0].Gen != 1 {
		t.Fatalf("prompts %+v (commands %v), want the turn dispatched to gen 1", prompts, sentCommandTypes(t, rig.commander))
	}
	if got := rig.turn(ctx, t); got.Status != sqlcgen.TurnStatusProcessing || got.DispatchedSandboxGen == nil || *got.DispatchedSandboxGen != 1 {
		t.Fatalf("turn %s on gen %v, want processing on gen 1", got.Status, got.DispatchedSandboxGen)
	}
	return rig
}

// setRunway moves the live gen's recorded deadline to d from the
// database's now: negative once past.
func (r *runwayRig) setRunway(ctx context.Context, t *testing.T, d time.Duration) {
	t.Helper()
	if _, err := r.pool.Exec(ctx, `UPDATE sandboxes SET lifetime_deadline_at = now() + make_interval(secs => $2::double precision),
		lifetime_deadline_gen = gen WHERE session_id = $1`, r.sessionID, d.Seconds()); err != nil {
		t.Fatalf("move the deadline: %v", err)
	}
}

// interruptedEnd is an execution_complete of gen with outcome, reason
// (null when nil) and, when key is not empty, the interruption key.
func interruptedEnd(gen int, outcome string, reason *string, key string) SandboxEvent {
	id := "ec-" + uuid.NewString()
	reasonJSON := "null"
	if reason != nil {
		b, _ := json.Marshal(*reason)
		reasonJSON = string(b)
	}
	keyJSON := ""
	if key != "" {
		keyJSON = fmt.Sprintf(`,"interruption":%q`, key)
	}
	return SandboxEvent{Type: "execution_complete", Gen: gen, MessageID: id,
		Raw: json.RawMessage(fmt.Sprintf(`{"type":"execution_complete","messageId":%q,"sessionId":"s","gen":%d,"ackId":"execution_complete:%s","outcome":%q,"reason":%s%s}`,
			id, gen, id, outcome, reasonJSON, keyJSON))}
}

// typedEnd is an agent's end reporting its sandbox's stop.
func typedEnd(gen int) SandboxEvent {
	reason := "opencode: turn context canceled before completion"
	return interruptedEnd(gen, "cancelled", &reason, "sandbox_stopping")
}

// storedEnds is the number of execution_complete events stored for the
// session.
func storedEnds(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) int {
	t.Helper()
	return countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'execution_complete'`, sessionID)
}

// interruptionWarningsOf is the session's interruption warnings, each
// checked to carry the continuity scope.
func interruptionWarningsOf(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) []warningRow {
	t.Helper()
	var out []warningRow
	for _, w := range runwaySessionWarnings(ctx, t, pool, sessionID) {
		if strings.HasPrefix(w.messageID, turnInterruptedMessageIDPrefix) {
			out = append(out, w)
		}
	}
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning'
		AND message_id LIKE 'turn_interrupted:%' AND payload->>'scope' IS DISTINCT FROM 'continuity'`, sessionID); n != 0 {
		t.Fatalf("%d interruption warnings without the continuity scope, want none", n)
	}
	return out
}

func sessionOutboxCount(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) int {
	t.Helper()
	return countRows(ctx, t, pool, `SELECT count(*) FROM outbox WHERE session_id = $1`, sessionID)
}

func interruptionCount(ctx context.Context, t *testing.T, source turn.InterruptionSource, reason turn.InterruptionReason) int64 {
	t.Helper()
	return counterByAttrs(ctx, t, "turn_interruption_total", map[string]string{"source": string(source), "reason": string(reason)})
}

func sandboxLostCount(ctx context.Context, t *testing.T, deadline string) int64 {
	t.Helper()
	return counterByAttrs(ctx, t, "turn_sandbox_lost_total", map[string]string{"deadline": deadline})
}

// assertResentWithTheContext checks the turn, still processing, was sent
// again once, to gen, as the same turn: a new messageId, the session's
// conversation id, its turn_deadline at its first dispatch's bound, and
// text the interrupted-turn context for reason, then its prompt.
func assertResentWithTheContext(ctx context.Context, t *testing.T, rig *runwayRig, first sqlcgen.Turn, gen int, reason turn.InterruptionReason, conversation *string) sandboxws.Prompt {
	t.Helper()
	prompts := sentPromptsOf(t, rig.commander)
	if len(prompts) != 2 || prompts[1].Gen != gen {
		t.Fatalf("prompts %+v, want the dispatch to gen 1 and one re-send, to gen %d", prompts, gen)
	}
	for _, p := range prompts[1:] {
		if p.Gen == 1 {
			t.Fatal("the turn was sent again to the gen it was interrupted on")
		}
	}
	resent := prompts[1]
	got := rig.turn(ctx, t)
	if got.ID != first.ID || got.Status != sqlcgen.TurnStatusProcessing || got.DispatchedSandboxGen == nil || int(*got.DispatchedSandboxGen) != gen {
		t.Fatalf("turn %s on gen %v, want the same turn processing on gen %d", got.Status, got.DispatchedSandboxGen, gen)
	}
	if got.DispatchedMessageID == nil || resent.MessageId != *got.DispatchedMessageID || resent.MessageId == *first.DispatchedMessageID {
		t.Fatalf("re-sent messageId %q, recorded %v, first %q: want a new one, recorded", resent.MessageId, got.DispatchedMessageID, *first.DispatchedMessageID)
	}
	if want := turn.PromptWithInterruptionContext(interruptionPrompt, reason); resent.Text != want {
		t.Fatalf("re-sent text = %q, want the context for %s, then the prompt: %q", resent.Text, reason, want)
	}
	if (conversation == nil) != (resent.ConversationId == nil) || (conversation != nil && *conversation != *resent.ConversationId) {
		t.Fatalf("re-sent conversation id %v, want %v", resent.ConversationId, conversation)
	}
	want := first.DispatchedAt.Time.Add(platform.DefaultTimeouts().TurnDeadline)
	if firesAt, ok := turnDeadlineOf(ctx, t, rig.pool, rig.sessionID); !ok || !firesAt.Equal(want) {
		t.Fatalf("turn_deadline at %v (armed %v), want %v: the first dispatch's bound", firesAt, ok, want)
	}
	return resent
}

// TestTurnInterruption_TypedReason_TurnStaysProcessing_GenRetiredInline:
// an agent's end that reports its sandbox's stop -- the typed key on a
// cancelled or a failed end, whatever its reason says, or an older
// agent's cancellation text, compared whole -- is acknowledged and never
// stored. The turn stays processing, with no completion and nothing
// downstream told: no outbox row for a Slack-origin session, no snapshot,
// no push. Gen 1 is retired in the same transaction -- `shutdown` sent,
// its provider object stopped -- and restored, never resumed past its
// deadline, never rotated: no fallback warning, no rotation counted. One
// neutral warning, scope continuity, at gen 1, posted nowhere. Gen 2's
// ready re-sends the same turn, never to gen 1, with the context, within
// its first dispatch's turn_deadline; its own completion then ends it
// once, and only then is the channel told.
func TestTurnInterruption_TypedReason_TurnStaysProcessing_GenRetiredInline(t *testing.T) {
	ctx := context.Background()
	legacy := turn.LegacyInterruptionReason
	elapsed := "deadline exceeded after 3600 seconds (504, timed out)"
	for _, tc := range []struct {
		name   string
		end    func() SandboxEvent
		source turn.InterruptionSource
		// ahead is true when the stop came before gen 1's deadline.
		ahead bool
	}{
		{name: "typed, cancelled", end: func() SandboxEvent { return typedEnd(1) }, source: turn.InterruptionSourceTyped},
		{name: "typed, failed, elapsed seconds in its reason", end: func() SandboxEvent { return interruptedEnd(1, "failed", &elapsed, "sandbox_stopping") },
			source: turn.InterruptionSourceTyped},
		{name: "typed, a value this release does not know", end: func() SandboxEvent { return interruptedEnd(1, "cancelled", nil, "sandbox_evicted") },
			source: turn.InterruptionSourceTyped},
		{name: "OlderAgentsExactText_SameHandling", end: func() SandboxEvent { return interruptedEnd(1, "cancelled", &legacy, "") },
			source: turn.InterruptionSourceLegacyText},
		{name: "typed, before the deadline: stopped by its provider", end: func() SandboxEvent { return typedEnd(1) },
			source: turn.InterruptionSourceTyped, ahead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := newTestPool(t)
			sessionID := createTestSessionWithSpawnSource(ctx, t, pool, sqlcgen.SessionSpawnSourceSlack)
			if _, ok, err := narvipg.NewSlackThreadSessionStore(pool).Claim(ctx, "C140", "1700000000.000140", sessionID); err != nil || !ok {
				t.Fatalf("claim the slack thread: ok=%v err=%v", ok, err)
			}
			conversation := "conv-140"
			if _, err := pool.Exec(ctx, `UPDATE sessions SET opencode_conversation_id = $2 WHERE id = $1`, sessionID, conversation); err != nil {
				t.Fatal(err)
			}
			// A provider that resumes: a resume is ruled out past the
			// deadline; before it, one that resumes would bring back the
			// stopped object, so that row uses one that does not.
			provider := &fakeSpawnProvider{explicitStop: true, resumeSupported: !tc.ahead}
			rig := newInterruptionRig(ctx, t, runwayRigOptions{pool: pool, sessionID: sessionID, provider: provider})
			first := rig.turn(ctx, t)
			reason := turn.InterruptionReasonSandboxLifetime
			if tc.ahead {
				reason = turn.InterruptionReasonSandboxStopped
			} else {
				rig.setRunway(ctx, t, -time.Minute)
			}
			countedBefore := interruptionCount(ctx, t, tc.source, reason)
			fellBackBefore := rotationRestoreCount(ctx, t, rotationOutcomeFellBack) + rotationRestoreCount(ctx, t, rotationOutcomeRotated) + rotationRestoreCount(ctx, t, rotationOutcomeFresh)

			end := tc.end()
			outcome := sendSandboxEvent(ctx, t, rig.actor, end)
			barrier(ctx, t, rig.actor)

			var ack struct {
				AckID string `json:"ackId"`
			}
			_ = json.Unmarshal(end.Raw, &ack)
			if outcome.AckID != ack.AckID || !outcome.Persisted {
				t.Fatalf("outcome %+v, want the frame acknowledged (%q)", outcome, ack.AckID)
			}
			got := rig.turn(ctx, t)
			if got.Status != sqlcgen.TurnStatusProcessing || got.CompletedAt.Valid || got.EndReason != nil {
				t.Fatalf("turn %s, completed %v, end reason %v; want still processing", got.Status, got.CompletedAt.Valid, got.EndReason)
			}
			if got.InterruptedGen == nil || *got.InterruptedGen != 1 || !got.InterruptedAt.Valid || got.InterruptionReason == nil || *got.InterruptionReason != string(reason) {
				t.Fatalf("interruption recorded %v at %v for %v, want gen 1, %s", got.InterruptedGen, got.InterruptedAt.Valid, got.InterruptionReason, reason)
			}
			if n := storedEnds(ctx, t, pool, sessionID); n != 0 {
				t.Fatalf("%d execution_complete stored, want none: an interrupted end is never stored", n)
			}
			if gens := shutdownGens(t, rig.commander); len(gens) != 1 || gens[0] != 1 {
				t.Fatalf("shutdown sent to gens %v, want gen 1 once", gens)
			}
			if stopped := provider.stoppedProviderIDs(); len(stopped) != 1 || stopped[0] != runwayProviderGen1 {
				t.Fatalf("StopSandbox(%v), want %s once", stopped, runwayProviderGen1)
			}
			if n := len(commandsOf(t, rig.commander, "snapshot")) + len(commandsOf(t, rig.commander, "push")); n != 0 {
				t.Fatalf("commands %v, want no snapshot and no push for an interrupted end", sentCommandTypes(t, rig.commander))
			}
			call := rig.waitRestored(t, 1)
			if call.snapshotID != runwayPreviousSnap || call.spec.Gen != 2 || provider.resumeCallCount() != 0 || provider.callCount() != 0 {
				t.Fatalf("restore %q for gen %d, resumes %d, creates %d; want the last snapshot restored for gen 2, nothing resumed or created",
					call.snapshotID, call.spec.Gen, provider.resumeCallCount(), provider.callCount())
			}
			warnings := interruptionWarningsOf(ctx, t, pool, sessionID)
			if len(warnings) != 1 || warnings[0].messageID != turnInterruptedMessageID(first.ID, 1) || warnings[0].gen != 1 ||
				warnings[0].message != turn.InterruptionWarning(reason) {
				t.Fatalf("interruption warnings %+v, want one at gen 1 for %s", warnings, reason)
			}
			if all := runwaySessionWarnings(ctx, t, pool, sessionID); len(all) != 1 {
				t.Fatalf("warnings %+v, want the interruption's alone: no fallback, no lineage notice", all)
			}
			after := rotationRestoreCount(ctx, t, rotationOutcomeFellBack) + rotationRestoreCount(ctx, t, rotationOutcomeRotated) + rotationRestoreCount(ctx, t, rotationOutcomeFresh)
			if after != fellBackBefore {
				t.Fatalf("sandbox_rotation_restore_total moved by %d, want 0: an interruption is no rotation", after-fellBackBefore)
			}
			if n := sessionOutboxCount(ctx, t, pool, sessionID); n != 0 {
				t.Fatalf("%d outbox rows, want none: nothing downstream is told of an interruption", n)
			}
			if got := interruptionCount(ctx, t, tc.source, reason) - countedBefore; got != 1 {
				t.Fatalf("turn_interruption_total{%s,%s} moved by %d, want 1", tc.source, reason, got)
			}
			if n := len(sentPromptsOf(t, rig.commander)); n != 1 {
				t.Fatalf("%d prompts before the replacement was up, want only the first dispatch", n)
			}

			rig.bootGen(ctx, t, 2)
			assertResentWithTheContext(ctx, t, rig, first, 2, reason, &conversation)
			if n := storedEnds(ctx, t, pool, sessionID) + sessionOutboxCount(ctx, t, pool, sessionID); n != 0 {
				t.Fatalf("%d stored ends and outbox rows before the turn's real end, want none", n)
			}

			deliver(ctx, t, rig.actor, completedEvent(2))
			waitUntil(t, 5*time.Second, func() bool { return rig.turn(ctx, t).Status == sqlcgen.TurnStatusCompleted })
			if n := storedEnds(ctx, t, pool, sessionID); n != 1 {
				t.Fatalf("%d execution_complete stored, want the real end once", n)
			}
			if n := sessionOutboxCount(ctx, t, pool, sessionID); n != 1 {
				t.Fatalf("%d outbox rows after the real end, want one", n)
			}
		})
	}
}

// TestTurnInterruption_SilentPastItsDeadline_RecordedAtTheGrace and its
// counterpart before the deadline: a gen declared dead at its terminal
// grace while the turn ran on it records an interruption -- one warning,
// the context on the re-send -- only past its recorded deadline. Before
// it, the loss is ordinary turn recovery: no warning, no context, counted
// with deadline=ahead.
func TestTurnInterruption_SilentPastItsDeadline_RecordedAtTheGrace(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		runway   time.Duration
		deadline string
		recorded bool
		// stopped flags the turn with a person's stop before the grace.
		stopped bool
	}{
		{name: "past its deadline: recorded", runway: -time.Minute, deadline: turn.SilentLossDeadlinePassed, recorded: true},
		{name: "SilentBeforeItsDeadline_OrdinaryRecovery_Counted", runway: 30 * time.Minute, deadline: turn.SilentLossDeadlineAhead},
		{name: "StopFlagged_NotRecorded", runway: -time.Minute, deadline: turn.SilentLossDeadlinePassed, stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newInterruptionRig(ctx, t, runwayRigOptions{})
			first := rig.turn(ctx, t)
			rig.setRunway(ctx, t, tc.runway)
			if tc.stopped {
				if _, err := rig.pool.Exec(ctx, `UPDATE turns SET stop_requested_at = now() WHERE id = $1`, rig.turnID); err != nil {
					t.Fatal(err)
				}
			}
			lostBefore := sandboxLostCount(ctx, t, tc.deadline)
			silentBefore := interruptionCount(ctx, t, turn.InterruptionSourceSilent, turn.InterruptionReasonSandboxLifetime)
			if _, err := rig.pool.Exec(ctx, `UPDATE sandboxes SET status = 'suspect', pre_suspect_status = 'ready' WHERE session_id = $1`, rig.sessionID); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(ctx, `INSERT INTO session_timers (session_id, name, fires_at) VALUES ($1, $2, now())`, rig.sessionID, TimerTerminalGrace); err != nil {
				t.Fatal(err)
			}
			rig.pumpDue(ctx, t)

			got := rig.turn(ctx, t)
			if got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %s, want processing", got.Status)
			}
			if recorded := got.InterruptedGen != nil && *got.InterruptedGen == 1; recorded != tc.recorded {
				t.Fatalf("interruption recorded on gen %v, want recorded %v", got.InterruptedGen, tc.recorded)
			}
			wantWarnings := 0
			if tc.recorded {
				wantWarnings = 1
			}
			if n := len(interruptionWarningsOf(ctx, t, rig.pool, rig.sessionID)); n != wantWarnings {
				t.Fatalf("%d interruption warnings, want %d", n, wantWarnings)
			}
			if got := sandboxLostCount(ctx, t, tc.deadline) - lostBefore; got != 1 {
				t.Fatalf("turn_sandbox_lost_total{%s} moved by %d, want 1", tc.deadline, got)
			}
			wantSilent := int64(0)
			if tc.recorded {
				wantSilent = 1
			}
			if got := interruptionCount(ctx, t, turn.InterruptionSourceSilent, turn.InterruptionReasonSandboxLifetime) - silentBefore; got != wantSilent {
				t.Fatalf("turn_interruption_total{silent} moved by %d, want %d", got, wantSilent)
			}

			if tc.stopped {
				return
			}
			rig.waitRestored(t, 1)
			rig.bootGen(ctx, t, 2)
			if tc.recorded {
				assertResentWithTheContext(ctx, t, rig, first, 2, turn.InterruptionReasonSandboxLifetime, nil)
				return
			}
			prompts := sentPromptsOf(t, rig.commander)
			if len(prompts) != 2 || prompts[1].Gen != 2 || prompts[1].Text != interruptionPrompt {
				t.Fatalf("prompts %+v, want the turn re-sent to gen 2 as it was, with no context", prompts)
			}
		})
	}
}

// TestTurnInterruption_RedeliveredEnd_RecordsNothingMore: an interrupted
// end of a gen whose interruption is already recorded -- a silent loss
// read first -- is acknowledged and dropped: never stored, no second
// warning, nothing counted. And one that finds no turn in flight on its gen
// is acknowledged and dropped the same way, its gen left as it is.
func TestTurnInterruption_RedeliveredEnd_RecordsNothingMore(t *testing.T) {
	ctx := context.Background()
	t.Run("already recorded on its gen", func(t *testing.T) {
		rig := newInterruptionRig(ctx, t, runwayRigOptions{})
		if _, err := rig.pool.Exec(ctx, `UPDATE sandboxes SET status = 'failed' WHERE session_id = $1`, rig.sessionID); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.pool.Exec(ctx, `UPDATE turns SET interrupted_gen = 1, interrupted_at = now(), interruption_reason = 'sandbox_lifetime' WHERE id = $1`, rig.turnID); err != nil {
			t.Fatal(err)
		}
		before := interruptionCount(ctx, t, turn.InterruptionSourceTyped, turn.InterruptionReasonSandboxLifetime) +
			interruptionCount(ctx, t, turn.InterruptionSourceTyped, turn.InterruptionReasonSandboxStopped)
		end := typedEnd(1)
		outcome := sendSandboxEvent(ctx, t, rig.actor, end)
		barrier(ctx, t, rig.actor)
		if outcome.AckID == "" {
			t.Fatal("the redelivered end was not acknowledged")
		}
		if n := storedEnds(ctx, t, rig.pool, rig.sessionID); n != 0 {
			t.Fatalf("%d execution_complete stored, want none", n)
		}
		if n := len(interruptionWarningsOf(ctx, t, rig.pool, rig.sessionID)); n != 0 {
			t.Fatalf("%d interruption warnings, want none written by the redelivery", n)
		}
		after := interruptionCount(ctx, t, turn.InterruptionSourceTyped, turn.InterruptionReasonSandboxLifetime) +
			interruptionCount(ctx, t, turn.InterruptionSourceTyped, turn.InterruptionReasonSandboxStopped)
		if after != before {
			t.Fatalf("turn_interruption_total moved by %d, want 0", after-before)
		}
		if got := rig.turn(ctx, t); got.Status != sqlcgen.TurnStatusProcessing {
			t.Fatalf("turn %s, want processing", got.Status)
		}
	})
	t.Run("NoTurnInFlight_EndAcknowledgedNotStored", func(t *testing.T) {
		rig := newReceiptRig(ctx, t, receiptRigOptions{noTurn: true})
		end := typedEnd(1)
		outcome := sendSandboxEvent(ctx, t, rig.actor, end)
		barrier(ctx, t, rig.actor)
		if outcome.AckID == "" {
			t.Fatal("the end was not acknowledged")
		}
		if n := storedEnds(ctx, t, rig.pool, rig.sessionID); n != 0 {
			t.Fatalf("%d execution_complete stored, want none", n)
		}
		if row, err := rig.sandboxes.Get(ctx, rig.sessionID); err != nil || row.Status != sqlcgen.SandboxStatusReady || row.Gen != 1 {
			t.Fatalf("sandbox %s gen %d (%v), want gen 1 ready: no turn, nothing retired", row.Status, row.Gen, err)
		}
	})
}

// TestTurnInterruption_StopFlagged_TheEndCancelsAsTheStopAsked: a turn a
// person's stop flagged gets its own end, key or no key: stored, the turn
// cancelled, no interruption recorded. And a turn flagged while its
// replacement comes up is never re-sent there.
func TestTurnInterruption_StopFlagged_TheEndCancelsAsTheStopAsked(t *testing.T) {
	ctx := context.Background()
	t.Run("flagged before the end", func(t *testing.T) {
		rig := newInterruptionRig(ctx, t, runwayRigOptions{})
		rig.setRunway(ctx, t, -time.Minute)
		if _, err := rig.pool.Exec(ctx, `UPDATE turns SET stop_requested_at = now() WHERE id = $1`, rig.turnID); err != nil {
			t.Fatal(err)
		}
		deliver(ctx, t, rig.actor, typedEnd(1))
		got := rig.turn(ctx, t)
		if got.Status != sqlcgen.TurnStatusCancelled || got.InterruptedGen != nil {
			t.Fatalf("turn %s, interrupted on %v; want cancelled, no interruption", got.Status, got.InterruptedGen)
		}
		if n := storedEnds(ctx, t, rig.pool, rig.sessionID); n != 1 {
			t.Fatalf("%d execution_complete stored, want the end stored once", n)
		}
		if n := len(interruptionWarningsOf(ctx, t, rig.pool, rig.sessionID)); n != 0 {
			t.Fatalf("%d interruption warnings, want none", n)
		}
	})
	t.Run("StopDuringTheReplacement_NeverResent", func(t *testing.T) {
		rig := newInterruptionRig(ctx, t, runwayRigOptions{})
		rig.setRunway(ctx, t, -time.Minute)
		deliver(ctx, t, rig.actor, typedEnd(1))
		rig.waitRestored(t, 1)
		if _, err := rig.pool.Exec(ctx, `UPDATE turns SET stop_requested_at = now() WHERE id = $1`, rig.turnID); err != nil {
			t.Fatal(err)
		}
		rig.bootGen(ctx, t, 2)
		if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 {
			t.Fatalf("prompts %+v, want only the first dispatch: a flagged turn is never re-sent", prompts)
		}
	})
}

// TestTurnInterruption_LegacyTextWithElapsedSeconds_IsTheTurnsOwnEnd: the
// elapsed-seconds trap at the actor. With no key, an older agent's
// cancellation text is compared whole: the same text with its elapsed
// seconds appended is the turn's own end -- stored, the turn cancelled,
// nothing recorded and nothing re-sent -- however far past its deadline
// the gen is.
func TestTurnInterruption_LegacyTextWithElapsedSeconds_IsTheTurnsOwnEnd(t *testing.T) {
	ctx := context.Background()
	rig := newInterruptionRig(ctx, t, runwayRigOptions{})
	rig.setRunway(ctx, t, -time.Minute)
	reason := turn.LegacyInterruptionReason + " after 3600s"
	deliver(ctx, t, rig.actor, interruptedEnd(1, "cancelled", &reason, ""))
	got := rig.turn(ctx, t)
	if got.Status != sqlcgen.TurnStatusCancelled || got.InterruptedGen != nil {
		t.Fatalf("turn %s, interrupted on %v; want its own end, cancelled, no interruption", got.Status, got.InterruptedGen)
	}
	if n := storedEnds(ctx, t, rig.pool, rig.sessionID); n != 1 {
		t.Fatalf("%d execution_complete stored, want the end stored once", n)
	}
	if n := len(interruptionWarningsOf(ctx, t, rig.pool, rig.sessionID)); n != 0 {
		t.Fatalf("%d interruption warnings, want none", n)
	}
	if gens := shutdownGens(t, rig.commander); len(gens) != 0 {
		t.Fatalf("shutdown sent to gens %v, want none: the gen was not retired", gens)
	}
}

// TestTurnInterruption_TwiceInARow_EndsAtTheFirstDispatchsDeadline: a turn
// interrupted on gen 1 and again on gen 2 is re-sent to gen 3 with the
// context, its turn_deadline still its first dispatch's bound; one warning
// per gen.
func TestTurnInterruption_TwiceInARow_EndsAtTheFirstDispatchsDeadline(t *testing.T) {
	ctx := context.Background()
	rig := newInterruptionRig(ctx, t, runwayRigOptions{})
	first := rig.turn(ctx, t)
	rig.setRunway(ctx, t, -time.Minute)
	deliver(ctx, t, rig.actor, typedEnd(1))
	rig.waitRestored(t, 1)
	rig.bootGen(ctx, t, 2)
	assertResentWithTheContext(ctx, t, rig, first, 2, turn.InterruptionReasonSandboxLifetime, nil)

	rig.setRunway(ctx, t, -time.Minute)
	deliver(ctx, t, rig.actor, typedEnd(2))
	rig.waitRestored(t, 2)
	rig.bootGen(ctx, t, 3)
	prompts := sentPromptsOf(t, rig.commander)
	if len(prompts) != 3 || prompts[2].Gen != 3 || prompts[2].Text != turn.PromptWithInterruptionContext(interruptionPrompt, turn.InterruptionReasonSandboxLifetime) {
		t.Fatalf("prompts %+v, want a second re-send, to gen 3, with the context", prompts)
	}
	want := first.DispatchedAt.Time.Add(platform.DefaultTimeouts().TurnDeadline)
	if firesAt, ok := turnDeadlineOf(ctx, t, rig.pool, rig.sessionID); !ok || !firesAt.Equal(want) {
		t.Fatalf("turn_deadline at %v (armed %v), want %v: still the first dispatch's bound", firesAt, ok, want)
	}
	warnings := interruptionWarningsOf(ctx, t, rig.pool, rig.sessionID)
	if len(warnings) != 2 || warnings[0].gen != 1 || warnings[1].gen != 2 {
		t.Fatalf("interruption warnings %+v, want one at gen 1 and one at gen 2", warnings)
	}
}

// TestTurnInterruption_FreshReplacement_RecapThenContextThenPrompt: the
// interruption marks no fresh lineage; the replacement's claim decides
// under technical plan §35.5's own rule. With no snapshot, the gen is
// replaced by a fresh spawn that announces the loss once, under no_snapshot:
// the interruption's warning at gen 1 and the lineage notice at gen 2, and
// the re-send opens with the recap, then the context, then the prompt.
// Restored from its snapshot, the replacement announces nothing: the
// interruption's warning alone, and the context then the prompt.
func TestTurnInterruption_FreshReplacement_RecapThenContextThenPrompt(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{name: "fresh spawn: the lineage notice, once", fresh: true},
		{name: "restored: no lineage notice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newInterruptionRig(ctx, t, runwayRigOptions{})
			if tc.fresh {
				if _, err := rig.pool.Exec(ctx, `UPDATE sandboxes SET snapshot_id = NULL, snapshot_provenance_id = NULL, snapshot_minted_at = NULL WHERE session_id = $1`, rig.sessionID); err != nil {
					t.Fatal(err)
				}
			}
			rig.setRunway(ctx, t, -time.Minute)
			counts := freshLineageCounts(ctx, t)
			deliver(ctx, t, rig.actor, typedEnd(1))
			waitUntil(t, 5*time.Second, func() bool { return rig.provider.callCount()+rig.provider.restoreCallCount() == 1 })
			counted := countDelta(counts, freshLineageCounts(ctx, t))
			all := runwaySessionWarnings(ctx, t, rig.pool, rig.sessionID)
			withContext := turn.PromptWithInterruptionContext(interruptionPrompt, turn.InterruptionReasonSandboxLifetime)
			if !tc.fresh {
				if rig.provider.restoreCallCount() != 1 || len(counted) != 0 {
					t.Fatalf("restores %d, fresh lineages counted %v; want a restore, no fresh lineage", rig.provider.restoreCallCount(), counted)
				}
				if len(all) != 1 || all[0].messageID != turnInterruptedMessageID(rig.turnID, 1) {
					t.Fatalf("warnings %+v, want the interruption's alone: a restore announces no lost context", all)
				}
				rig.bootGen(ctx, t, 2)
				if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 2 || prompts[1].Gen != 2 || prompts[1].Text != withContext {
					t.Fatalf("prompts %+v, want the turn re-sent to gen 2 with the context and no recap", prompts)
				}
				return
			}
			if len(counted) != 1 || counted[string(sandbox.LineageCauseNoSnapshot)] != 1 {
				t.Fatalf("fresh lineages counted %v, want no_snapshot once, announced", counted)
			}
			if len(all) != 2 || all[0].messageID != turnInterruptedMessageID(rig.turnID, 1) || all[0].gen != 1 ||
				all[1].messageID != lineageNoticeMessageID(2) || all[1].gen != 2 {
				t.Fatalf("warnings %+v, want the interruption's at gen 1 and one lineage notice at gen 2", all)
			}
			rig.bootGen(ctx, t, 2)
			prompts := sentPromptsOf(t, rig.commander)
			if len(prompts) != 2 || prompts[1].Gen != 2 {
				t.Fatalf("prompts %+v, want the turn re-sent to gen 2", prompts)
			}
			text := prompts[1].Text
			rest := continuity.Separator + withContext
			if !strings.HasPrefix(text, continuity.LineHeader) || !strings.HasSuffix(text, rest) || len(text) == len(rest) ||
				strings.Count(text, turn.InterruptionContextHeader) != 1 {
				t.Fatalf("re-sent text = %q, want the recap, then the context, then the prompt", text)
			}
		})
	}
}

// TestTurnInterruption_ReceiptResendCarriesTheSameText: a receipt re-send
// to the replacement rebuilds the same text, the context included.
func TestTurnInterruption_ReceiptResendCarriesTheSameText(t *testing.T) {
	ctx := context.Background()
	rig := newInterruptionRig(ctx, t, runwayRigOptions{})
	rig.setRunway(ctx, t, -time.Minute)
	deliver(ctx, t, rig.actor, typedEnd(1))
	rig.waitRestored(t, 1)
	if _, err := rig.pool.Exec(ctx, `UPDATE sandboxes SET status = 'ready', last_seen_at = now() WHERE session_id = $1 AND gen = 2`, rig.sessionID); err != nil {
		t.Fatal(err)
	}
	deliver(ctx, t, rig.actor, receiptReady(2, true))
	deliver(ctx, t, rig.actor, receiptReady(2, true))
	prompts := sentPromptsOf(t, rig.commander)
	if len(prompts) != 3 || prompts[1].Gen != 2 || prompts[2].Gen != 2 || prompts[1].MessageId != prompts[2].MessageId {
		t.Fatalf("prompts %+v, want the re-send to gen 2 and its receipt re-send", prompts)
	}
	want := turn.PromptWithInterruptionContext(interruptionPrompt, turn.InterruptionReasonSandboxLifetime)
	if prompts[1].Text != want || prompts[2].Text != want {
		t.Fatalf("texts %q and %q, want both the context then the prompt", prompts[1].Text, prompts[2].Text)
	}
}
