//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/platform"
)

// This file is technical plan §40.1's fourth item as the session actor
// meets it: a capped session with unpriced spend -- steps whose tokens
// arrived without a cost above zero, recorded as unpriced (§25.15) -- is
// told once, ever, by a persisted warning at its per-session id, written
// either by the step that records a turn's first unpriced step or by the
// guard's read at a turn's dispatch; never a notice, never a refusal (the
// owner, 2026-12-08), and never for a session with no cap.

// unpricedWarningRig is a web session an automation created, with a ready
// sandbox and a live actor whose commander records the prompts; its cap is
// the automation's. A web session, not a review one: a review turn that
// ends without a verdict is followed by an automatic reminder turn (§36.2),
// which would take prompts this file counts.
type unpricedWarningRig struct {
	pool        *pgxpool.Pool
	sessionID   pgtype.UUID
	automation  pgtype.UUID
	commander   *fakeSendCommander
	broadcaster *lockedBroadcaster
	actor       *Actor
}

// countMessageID counts the payloads b recorded (sandboxstatus_integration_test.go's
// lockedBroadcaster) whose messageId is id.
func (b *lockedBroadcaster) countMessageID(id string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, p := range b.payloads {
		var env struct {
			MessageID string `json:"messageId"`
		}
		if json.Unmarshal([]byte(p), &env) == nil && env.MessageID == id {
			n++
		}
	}
	return n
}

// newUnpricedWarningRig builds the rig, the automation's cap at limit (""
// for none).
func newUnpricedWarningRig(ctx context.Context, t *testing.T, limit string) unpricedWarningRig {
	t.Helper()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	var automationID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO automations (name, repos) VALUES ('unpriced', '[]'::jsonb) RETURNING id`).Scan(&automationID); err != nil {
		t.Fatalf("create the automation: %v", err)
	}
	if _, err := pool.Exec(ctx, `WITH inv AS (
			INSERT INTO automation_invocations (automation_id, targets, total_runs) VALUES ($1, '[]'::jsonb, 1) RETURNING id)
		INSERT INTO automation_runs (invocation_id, automation_id, target, session_id)
		SELECT inv.id, $1, '{}'::jsonb, $2 FROM inv`, automationID, sessionID); err != nil {
		t.Fatalf("record the automation's run of the session: %v", err)
	}
	seedReadySandbox(ctx, t, pool, sessionID)
	commander := &fakeSendCommander{}
	broadcaster := &lockedBroadcaster{}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), broadcaster, commander, nil, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	rig := unpricedWarningRig{pool: pool, sessionID: sessionID, automation: automationID, commander: commander, broadcaster: broadcaster, actor: a}
	if limit != "" {
		rig.setCap(ctx, t, limit)
	}
	return rig
}

// setCap sets the automation's session spend cap to limit.
func (r unpricedWarningRig) setCap(ctx context.Context, t *testing.T, limit string) {
	t.Helper()
	if _, err := r.pool.Exec(ctx, `UPDATE automations SET session_spend_cap_usd = $2::numeric WHERE id = $1`, r.automation, limit); err != nil {
		t.Fatalf("set the cap: %v", err)
	}
}

// dispatch admits a turn and waits for its prompt, the n-th one sent.
func (r unpricedWarningRig) dispatch(ctx context.Context, t *testing.T, prompt string, n int) sqlcgen.Turn {
	t.Helper()
	created := admitTurn(ctx, t, r.pool, r.sessionID, prompt)
	sendEnsureDispatched(ctx, t, r.actor)
	deadline := time.Now().Add(10 * time.Second)
	for promptCount(r.commander) != n {
		if time.Now().After(deadline) {
			rows, err := r.pool.Query(ctx, `SELECT status::text || coalesce(' ' || end_reason, '') FROM turns WHERE session_id = $1 ORDER BY created_at`, r.sessionID)
			if err != nil {
				t.Fatal(err)
			}
			var turns []string
			for rows.Next() {
				var st string
				if err := rows.Scan(&st); err != nil {
					break
				}
				turns = append(turns, st)
			}
			rows.Close()
			t.Fatalf("%q: %d prompts sent, want %d; turns %v, commands %v", prompt, promptCount(r.commander), n, turns, commandTypes(r.commander))
		}
		time.Sleep(20 * time.Millisecond)
	}
	return created
}

// unpricedStep sends one step_finish with tokens at a cost of zero (usd
// 0) or none (usd nil), as a step on a model with no price here reports it.
func (r unpricedWarningRig) unpricedStep(ctx context.Context, t *testing.T, stepID string, usd *float64) {
	t.Helper()
	messageID := uuid.NewString()
	raw, err := json.Marshal(sandboxws.StepFinish{
		Type: "step_finish", MessageId: messageID, SessionId: r.sessionID.String(), Gen: 1, StepId: stepID,
		Cost: sandboxws.StepFinishCost{Tokens: sandboxws.StepFinishCostTokens{Input: 120, Output: 30}, Usd: sandboxws.StepFinishCostUsd(usd)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome := sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: messageID, Raw: raw}); !outcome.Persisted {
		t.Fatalf("step_finish %s not persisted", stepID)
	}
}

// complete ends the turn processing, as its agent's execution_complete
// does, and reports the post-turn snapshot it is followed by, so the
// sandbox is ready for the next turn.
func (r unpricedWarningRig) complete(ctx context.Context, t *testing.T, turnID pgtype.UUID) {
	t.Helper()
	snapshots := func() []sandboxws.Snapshot {
		r.commander.mu.Lock()
		defer r.commander.mu.Unlock()
		var out []sandboxws.Snapshot
		for _, p := range r.commander.payloads {
			var cmd sandboxws.Snapshot
			if json.Unmarshal(p, &cmd) == nil && cmd.Type == "snapshot" {
				out = append(out, cmd)
			}
		}
		return out
	}
	before := len(snapshots())
	sendExecutionComplete(ctx, t, r.actor, r.sessionID)
	store := narvipg.NewTurnStore(r.pool)
	waitUntil(t, 10*time.Second, func() bool {
		got, err := store.Get(ctx, turnID)
		return err == nil && got.Status == sqlcgen.TurnStatusCompleted
	})
	waitUntil(t, 10*time.Second, func() bool { return len(snapshots()) == before+1 })
	snapshot := snapshots()[before]
	messageID := uuid.NewString()
	raw := json.RawMessage(`{"type":"snapshot_ready","messageId":"` + messageID + `","sessionId":"` + r.sessionID.String() +
		`","gen":1,"ackId":"snapshot_ready:` + messageID + `","snapshotId":"snap-` + messageID + `","commandMessageId":"` + snapshot.MessageId + `"}`)
	if outcome := sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{Type: "snapshot_ready", Gen: 1, MessageID: messageID, Raw: raw}); !outcome.Persisted {
		t.Fatal("snapshot_ready not persisted")
	}
	sandboxes := narvipg.NewSandboxStore(r.pool)
	waitUntil(t, 10*time.Second, func() bool {
		got, err := sandboxes.Get(ctx, r.sessionID)
		return err == nil && got.Status == sqlcgen.SandboxStatusReady
	})
}

// warnings counts the session's warnings at the unpriced warning's id and
// in all, and its outbox rows of any kind.
func (r unpricedWarningRig) warnings(ctx context.Context, t *testing.T) (atID, all, outbox int) {
	t.Helper()
	atID = scalarInt(ctx, t, r.pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND message_id = $2`,
		r.sessionID, turnguard.UnpricedWarningMessageID(r.sessionID.Bytes))
	all = scalarInt(ctx, t, r.pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning'`, r.sessionID)
	outbox = scalarInt(ctx, t, r.pool, `SELECT count(*) FROM outbox WHERE session_id = $1`, r.sessionID)
	return atID, all, outbox
}

// warningRowVersion is the unpriced warning's row id and xmin: an upsert
// of the row, even one that changes nothing, writes a new version with a
// new xmin.
func (r unpricedWarningRig) warningRowVersion(ctx context.Context, t *testing.T) string {
	t.Helper()
	var version string
	if err := r.pool.QueryRow(ctx, `SELECT id::text || '/' || xmin::text FROM events WHERE session_id = $1 AND message_id = $2`,
		r.sessionID, turnguard.UnpricedWarningMessageID(r.sessionID.Bytes)).Scan(&version); err != nil {
		t.Fatalf("read the unpriced warning's row: %v", err)
	}
	return version
}

// unpricedSteps counts the session's unpriced step rows.
func (r unpricedWarningRig) unpricedSteps(ctx context.Context, t *testing.T) int {
	t.Helper()
	return scalarInt(ctx, t, r.pool, `SELECT count(*) FROM turn_step_costs WHERE session_id = $1 AND cost_usd IS NULL`, r.sessionID)
}

// TestUnpricedSpend_CappedSessionWarnedOnce: a capped session whose turns
// record unpriced steps -- OpenCode's shape and pi's, two turns' worth --
// across three dispatches, its cap raised before the third, is told once:
// one warning, at the per-session id, written by the first turn's first
// unpriced step and broadcast to the session's live subscribers then, and
// never again; its row is never written again either -- each later
// admission and unpriced step finds it and writes nothing -- with the text that
// holds whatever made a step unpriced; no notice; and every turn
// dispatched, none refused or ended.
func TestUnpricedSpend_CappedSessionWarnedOnce(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedWarningRig(ctx, t, "100.00")

	first := r.dispatch(ctx, t, "the first", 1)
	if atID, all, _ := r.warnings(ctx, t); atID != 0 || all != 0 {
		t.Fatalf("before any unpriced step: %d warnings (%d at the unpriced id), want none", all, atID)
	}
	r.unpricedStep(ctx, t, "t1-s1", costUSDf64(0))
	if atID, _, _ := r.warnings(ctx, t); atID != 1 {
		t.Fatalf("after the first turn's first unpriced step: %d warnings at the unpriced id, want 1 (the step tells it)", atID)
	}
	unpricedID := turnguard.UnpricedWarningMessageID(r.sessionID.Bytes)
	waitUntil(t, 5*time.Second, func() bool { return r.broadcaster.countMessageID(unpricedID) == 1 })
	written := r.warningRowVersion(ctx, t)
	r.unpricedStep(ctx, t, "t1-s2", nil)
	r.complete(ctx, t, first.ID)

	second := r.dispatch(ctx, t, "the second", 2)
	r.unpricedStep(ctx, t, "t2-s1", nil)
	r.complete(ctx, t, second.ID)
	// A raised cap is no new warning: the text names no cap value.
	r.setCap(ctx, t, "150.00")
	third := r.dispatch(ctx, t, "the third", 3)

	if n := r.unpricedSteps(ctx, t); n != 3 {
		t.Fatalf("%d unpriced step rows, want 3: the steps were not recorded as unpriced", n)
	}
	atID, all, outbox := r.warnings(ctx, t)
	if atID != 1 || all != 1 || outbox != 0 {
		t.Fatalf("after three dispatches and two turns of unpriced steps: %d warnings (%d at the unpriced id), %d outbox rows; want one warning at its id and no notice", all, atID, outbox)
	}
	var payload sandboxws.Warning
	var raw []byte
	if err := r.pool.QueryRow(ctx, `SELECT payload FROM events WHERE session_id = $1 AND message_id = $2`, r.sessionID, turnguard.UnpricedWarningMessageID(r.sessionID.Bytes)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Message != sessionguard.UnpricedText() || payload.SessionId != r.sessionID.String() || payload.Gen != 1 || payload.Type != "warning" {
		t.Fatalf("warning = %+v, want the unpriced text for this session at gen 1", payload)
	}
	if n := r.broadcaster.countMessageID(unpricedID); n != 1 {
		t.Fatalf("the unpriced warning was broadcast %d times, want once, when the step wrote it", n)
	}
	if now := r.warningRowVersion(ctx, t); now != written {
		t.Fatalf("the unpriced warning's row is %s after three dispatches, %s when the step wrote it: a later admission or step wrote it again", now, written)
	}
	for _, tr := range []sqlcgen.Turn{first, second, third} {
		got, err := narvipg.NewTurnStore(r.pool).Get(ctx, tr.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !got.DispatchedAt.Valid || got.EndReason != nil {
			t.Fatalf("turn %s: dispatched %v, end reason %v; want dispatched and never ended by the guard", tr.ID.String(), got.DispatchedAt.Valid, got.EndReason)
		}
	}
}

// TestUnpricedSpend_CapSetLaterWarnsAtTheNextDispatch: a session with no
// cap whose turn recorded unpriced steps is told nothing; it gains a cap,
// and is still told nothing until its next turn is dispatched, whose
// dispatch -- the guard's read, with no unpriced step after it -- writes
// the one warning.
func TestUnpricedSpend_CapSetLaterWarnsAtTheNextDispatch(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedWarningRig(ctx, t, "")

	first := r.dispatch(ctx, t, "the first", 1)
	r.unpricedStep(ctx, t, "t1-s1", costUSDf64(0))
	r.unpricedStep(ctx, t, "t1-s2", nil)
	r.complete(ctx, t, first.ID)
	if n := r.unpricedSteps(ctx, t); n != 2 {
		t.Fatalf("%d unpriced step rows, want 2", n)
	}
	if atID, all, _ := r.warnings(ctx, t); atID != 0 || all != 0 {
		t.Fatalf("uncapped, after unpriced steps: %d warnings (%d at the unpriced id), want none", all, atID)
	}

	r.setCap(ctx, t, "100.00")
	// Nothing is told before the next dispatch: the session takes no step
	// and no turn meanwhile, and gaining a cap writes no event.
	sendEnsureDispatched(ctx, t, r.actor)
	if atID, all, _ := r.warnings(ctx, t); atID != 0 || all != 0 {
		t.Fatalf("capped, before its next dispatch: %d warnings (%d at the unpriced id), want none", all, atID)
	}

	r.dispatch(ctx, t, "the second", 2)
	atID, all, outbox := r.warnings(ctx, t)
	if atID != 1 || all != 1 || outbox != 0 {
		t.Fatalf("after the next dispatch: %d warnings (%d at the unpriced id), %d outbox rows; want one warning at its id and no notice", all, atID, outbox)
	}
}

// TestUnpricedSpend_UncappedSessionIsNotWarned: a session with no cap is
// never told, however many unpriced steps and dispatches: nothing it
// spends is held to a cap.
func TestUnpricedSpend_UncappedSessionIsNotWarned(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedWarningRig(ctx, t, "")

	first := r.dispatch(ctx, t, "the first", 1)
	r.unpricedStep(ctx, t, "t1-s1", costUSDf64(0))
	r.complete(ctx, t, first.ID)
	second := r.dispatch(ctx, t, "the second", 2)
	r.unpricedStep(ctx, t, "t2-s1", nil)
	r.complete(ctx, t, second.ID)
	r.dispatch(ctx, t, "the third", 3)

	if n := r.unpricedSteps(ctx, t); n != 2 {
		t.Fatalf("%d unpriced step rows, want 2", n)
	}
	if atID, all, outbox := r.warnings(ctx, t); atID != 0 || all != 0 || outbox != 0 {
		t.Fatalf("an uncapped session: %d warnings (%d at the unpriced id), %d outbox rows; want none", all, atID, outbox)
	}
}

// TestUnpricedSpend_ARefusedDispatchStillWarnsAndTheRefusalSaysSo: the
// guard's read at a dispatch writes the unpriced warning whether it admits
// or refuses. A session with no cap ran a turn of $1.00 priced and one
// unpriced step; its cap is then set to $0.50, below what it spent, and a
// turn queued without asking the guard (as one queued before the cap was
// set would be) is ended at its dispatch, spend_cap -- and the same read
// writes the one unpriced warning, beside the crossing's own warning, whose
// text says part of the spend is not in its figure.
func TestUnpricedSpend_ARefusedDispatchStillWarnsAndTheRefusalSaysSo(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedWarningRig(ctx, t, "")

	first := r.dispatch(ctx, t, "the first", 1)
	sendStepCost(ctx, t, r.actor, r.sessionID, 1, 1.00)
	r.unpricedStep(ctx, t, "t1-s1", nil)
	r.complete(ctx, t, first.ID)
	if atID, all, _ := r.warnings(ctx, t); atID != 0 || all != 0 {
		t.Fatalf("uncapped: %d warnings (%d at the unpriced id), want none", all, atID)
	}

	r.setCap(ctx, t, "0.50")
	queued := createPendingTurn(ctx, t, narvipg.NewTurnStore(r.pool), r.sessionID, "queued before the cap")
	sendEnsureDispatched(ctx, t, r.actor)
	store := narvipg.NewTurnStore(r.pool)
	waitUntil(t, 10*time.Second, func() bool {
		got, err := store.Get(ctx, queued.ID)
		return err == nil && got.EndReason != nil
	})
	got, err := store.Get(ctx, queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if *got.EndReason != "spend_cap" || got.DispatchedAt.Valid {
		t.Fatalf("the queued turn: end reason %q, dispatched %v; want ended spend_cap, never dispatched", *got.EndReason, got.DispatchedAt.Valid)
	}
	atID, all, _ := r.warnings(ctx, t)
	if atID != 1 || all != 2 {
		t.Fatalf("after the refused dispatch: %d warnings (%d at the unpriced id); want the unpriced warning and the crossing's", all, atID)
	}
	var refusalText string
	if err := r.pool.QueryRow(ctx, `SELECT payload->>'message' FROM events WHERE session_id = $1 AND type = 'warning' AND message_id <> $2`,
		r.sessionID, turnguard.UnpricedWarningMessageID(r.sessionID.Bytes)).Scan(&refusalText); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(refusalText, "it has spent $1.00, at or past its spend cap of $0.50") ||
		!strings.Contains(refusalText, "Part of its spend was recorded without a price and is not in that figure.") {
		t.Fatalf("the crossing's warning = %q; want the priced figure and the sentence that part of the spend is not in it", refusalText)
	}
}
