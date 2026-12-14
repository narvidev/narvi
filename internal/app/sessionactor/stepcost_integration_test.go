//go:build integration

// This file proves §25.15's own control-plane wiring end to end: a real
// step_finish sandbox-ws event, driven through the real handleSandboxEvent
// entry point (exactly like every other test in this package -- see
// boottiming_integration_test.go's own top comment), genuinely adds its
// own cost.usd onto the session's currently-processing turn's own
// cost_usd running total -- and a forced §6.1 reconnect replay (the SAME
// raw bytes delivered twice) leaves that total holding the increment
// exactly once, never twice, mirroring boot_timing's own identical
// redelivery-safety proof one wire event type over.
package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewtriage "github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// stepFinishRaw marshals a real, schema-valid sandboxws.StepFinish wire
// payload -- mirrors bootTimingRaw's own shape exactly
// (boottiming_integration_test.go), including its own "return the
// freshly-minted messageId separately" convention, needed for the
// redelivery test below to resend the IDENTICAL raw bytes a second time.
// usd is a pointer so the nil case (§6.1: cost.usd is optional/nullable)
// can be exercised directly, mirroring StepFinishCost.Usd's own
// *float64-shaped generated type.
//
// NOTE the fresh message id per call: that is what the SUMMATION tests
// need (two step_finish events must be two distinct events), and it is
// NOT what production sends -- a real step_finish shares its message id
// with the step_start that preceded it. Relying on this helper alone once
// hid a bug that made every production cost write a no-op, so the
// production shape has its own test above
// (TestHandleSandboxEvent_StepStartThenStepFinish_SharedMessageID_
// StillRecordsCost). Do not treat a green run of the tests below as
// evidence that the wire path works.
func stepFinishRaw(t *testing.T, sessionID string, gen int, usd *float64) (json.RawMessage, string) {
	t.Helper()
	messageID := uuid.NewString()
	evt := sandboxws.StepFinish{
		Type:      "step_finish",
		MessageId: messageID,
		SessionId: sessionID,
		Gen:       gen,
		StepId:    "step-" + messageID,
		Cost: sandboxws.StepFinishCost{
			Tokens: sandboxws.StepFinishCostTokens{Input: 10, Output: 20},
			Usd:    sandboxws.StepFinishCostUsd(usd),
		},
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal step_finish: %v", err)
	}
	return raw, messageID
}

// costUSDf64 is a small helper so call sites can write costUSDf64(1.23)
// inline rather than declaring a local variable just to take its address.
func costUSDf64(v float64) *float64 { return &v }

// TestHandleSandboxEvent_StepFinish_AddsCostToProcessingTurn proves the
// happy path: a step_finish carrying a real cost.usd adds exactly that
// amount onto the session's own currently-processing turn.
func TestHandleSandboxEvent_StepFinish_AddsCostToProcessingTurn(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turnStore := narvipg.NewTurnStore(pool)
	turn := createProcessingTurn(ctx, t, turnStore, sessionID)

	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	raw, messageID := stepFinishRaw(t, sessionID.String(), 1, costUSDf64(1.23))
	outcome := sendSandboxEventForTest(ctx, t, a, SandboxEvent{
		Type:      "step_finish",
		Gen:       1,
		MessageID: messageID,
		Raw:       raw,
	})
	if !outcome.Persisted {
		t.Error("outcome.Persisted = false, want true")
	}

	got, err := turnStore.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	v, ok := appreviewtriage.NumericToFloat64(got.CostUsd)
	if !ok {
		t.Fatal("turn cost_usd is NULL after a step_finish with a real cost.usd, want 1.23")
	}
	if v != 1.23 {
		t.Errorf("turn cost_usd = %v, want 1.23", v)
	}
}

// TestHandleSandboxEvent_StepStartThenStepFinish_SharedMessageID_StillRecordsCost
// is the shape production ACTUALLY sends, and the one every other test in
// this file was missing.
//
// OpenCode emits step-start and step-finish as two parts of the SAME
// assistant message, and both wire events carry that enclosing message's
// id (translate.go -- the token event is the only part-derived event that
// uses its own part id). The step_start therefore claims the
// (session_id, message_id) row in the events table, and the step_finish
// upserts onto it and comes back inserted=false.
//
// An earlier version of the cost write gated on exactly that flag, so no
// production step_finish ever reached it and turns.cost_usd was NULL for
// every turn that had ever run. Every test here passed anyway, because the
// fixture minted a fresh message id per step_finish and never sent the
// step_start that always precedes it. This test sends both, in order, with
// the shared id -- if the cost write ever goes back to keying on anything
// but the step id, this is what fails.
func TestHandleSandboxEvent_StepStartThenStepFinish_SharedMessageID_StillRecordsCost(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turnStore := narvipg.NewTurnStore(pool)
	turn := createProcessingTurn(ctx, t, turnStore, sessionID)

	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	raw, messageID := stepFinishRaw(t, sessionID.String(), 1, costUSDf64(1.23))

	// The step_start that precedes it in every real turn, carrying the
	// SAME message id -- this is what claims the events row first.
	startRaw, err := json.Marshal(map[string]any{
		"type": "step_start", "messageId": messageID,
		"sessionId": sessionID.String(), "gen": 1, "stepId": "start-" + messageID,
	})
	if err != nil {
		t.Fatalf("marshal step_start: %v", err)
	}
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_start", Gen: 1, MessageID: messageID, Raw: startRaw})
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: messageID, Raw: raw})

	got, err := turnStore.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	v, ok := appreviewtriage.NumericToFloat64(got.CostUsd)
	if !ok {
		t.Fatal("turn cost_usd is NULL after step_start + step_finish sharing one messageId -- the production shape; want 1.23")
	}
	if v != 1.23 {
		t.Errorf("turn cost_usd = %v, want 1.23", v)
	}
}

// TestHandleSandboxEvent_StepFinish_SumsAcrossMultipleEvents proves
// accumulation, not replacement: TWO distinct step_finish events (main
// lane and, in production, potentially a §7.1 sub-task lane -- this test
// only needs two DIFFERENT messageIds to prove summation, not the fan-out
// itself) must both land, summed.
func TestHandleSandboxEvent_StepFinish_SumsAcrossMultipleEvents(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turnStore := narvipg.NewTurnStore(pool)
	turn := createProcessingTurn(ctx, t, turnStore, sessionID)

	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	raw1, msgID1 := stepFinishRaw(t, sessionID.String(), 1, costUSDf64(0.10))
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: msgID1, Raw: raw1})

	raw2, msgID2 := stepFinishRaw(t, sessionID.String(), 1, costUSDf64(0.25))
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: msgID2, Raw: raw2})

	got, err := turnStore.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	v, ok := appreviewtriage.NumericToFloat64(got.CostUsd)
	if !ok {
		t.Fatal("turn cost_usd is NULL after two step_finish events, want 0.35")
	}
	if v != 0.35 {
		t.Errorf("turn cost_usd = %v, want 0.35 (0.10 + 0.25, summed not replaced)", v)
	}
}

// TestHandleSandboxEvent_RedeliveredStepFinish_DoesNotDoubleCountCost
// proves the SAME raw bytes (identical messageId), sent through
// handleSandboxEvent TWICE -- reproducing a real §6.1 buffered-resend
// replay of a not-yet-acked event before reconnect (step_finish is not
// one of the 6 critical acked types, but CreateEvent's own upsert-on-
// messageId dedup applies to every event type, not only the critical
// ones) -- leaves the turn's own cost_usd holding that ONE step_finish's
// cost exactly once, never twice.
func TestHandleSandboxEvent_RedeliveredStepFinish_DoesNotDoubleCountCost(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turnStore := narvipg.NewTurnStore(pool)
	turn := createProcessingTurn(ctx, t, turnStore, sessionID)

	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	raw, messageID := stepFinishRaw(t, sessionID.String(), 1, costUSDf64(2.00))
	first := sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: messageID, Raw: raw})
	if !first.Persisted {
		t.Fatal("first delivery: outcome.Persisted = false, want true")
	}
	second := sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: messageID, Raw: raw})
	if !second.Persisted {
		t.Fatal("redelivery: outcome.Persisted = false, want true (still acked, just deduped)")
	}

	got, err := turnStore.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	v, ok := appreviewtriage.NumericToFloat64(got.CostUsd)
	if !ok {
		t.Fatal("turn cost_usd is NULL after a step_finish delivered twice, want 2.00")
	}
	if v != 2.00 {
		t.Errorf("turn cost_usd = %v, want 2.00 (the SAME step_finish counted once, not twice)", v)
	}
}

// TestHandleSandboxEvent_StepFinish_NilUsd_LeavesCostNull proves §25.15's
// own "no cost yet must never render as free" requirement holds even at
// the wire-decode level: a step_finish whose cost.usd is absent/null
// (§6.1: OPTIONAL) must leave the turn's own cost_usd column genuinely
// NULL, never a fabricated 0.
func TestHandleSandboxEvent_StepFinish_NilUsd_LeavesCostNull(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turnStore := narvipg.NewTurnStore(pool)
	turn := createProcessingTurn(ctx, t, turnStore, sessionID)

	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	raw, messageID := stepFinishRaw(t, sessionID.String(), 1, nil)
	outcome := sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: messageID, Raw: raw})
	if !outcome.Persisted {
		t.Error("outcome.Persisted = false, want true")
	}

	got, err := turnStore.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	if v, ok := appreviewtriage.NumericToFloat64(got.CostUsd); ok {
		t.Errorf("turn cost_usd = %v (valid), want NULL (cost.usd was absent on the wire)", v)
	}
}

// TestStepCost_StepFinishStored_CountedOnce: a step_finish in the shape
// production sends -- under its message's id, behind that message's
// step_start -- is stored once, under the key its stepId derives, and its
// cost is counted once; a resend of the whole message, as a reconnect
// replays it, adds neither a row nor money. The page sums its cost from
// stored step_finish rows (web/src/session/costRollup.ts), so before the
// row was stored the page read none, while turns.cost_usd, keyed on the
// stepId, was right all along.
func TestStepCost_StepFinishStored_CountedOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turn := createDispatchedProcessingTurn(ctx, t, pool, sessionID)
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	message := oneMessageForTest(t, sessionID.String(), "msg_1")
	for range 2 { // sent, then replayed
		for _, cmd := range message {
			sendSandboxEventForTest(ctx, t, a, cmd)
		}
	}

	var rows int
	var stored []byte
	if err := pool.QueryRow(ctx, `SELECT count(*), max(payload::text) FROM events WHERE session_id = $1 AND type = 'step_finish'`, sessionID).Scan(&rows, &stored); err != nil {
		t.Fatalf("read the stored step_finish: %v", err)
	}
	if rows != 1 {
		t.Fatalf("%d step_finish rows, want exactly 1", rows)
	}
	var finish sandboxws.StepFinish
	if err := json.Unmarshal(stored, &finish); err != nil || finish.Cost.Usd == nil || *finish.Cost.Usd != 0.25 || finish.Cost.Tokens.Input != 100 {
		t.Fatalf("stored step_finish = %s (%v), want the step's cost, $0.25 and 100 tokens in", stored, err)
	}

	got, err := narvipg.NewTurnStore(pool).Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	if v, ok := appreviewtriage.NumericToFloat64(got.CostUsd); !ok || v != 0.25 {
		t.Fatalf("turn cost_usd = %v (valid %v), want 0.25, counted once", v, ok)
	}
	var steps int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM turn_step_costs WHERE turn_id = $1`, turn.ID).Scan(&steps); err != nil {
		t.Fatalf("count turn_step_costs: %v", err)
	}
	if steps != 1 {
		t.Fatalf("%d turn_step_costs rows, want 1", steps)
	}
}

// piSpendEvents are the step and tool events the pi adapter emits for a
// turn reporting spend at every point pi does -- a compaction before the
// turn's first message, a usage entry while a message streams, a tool's
// usage while another tool runs, a compaction between messages
// (internal/adapters/outbound/pi/testdata/spend.events.jsonl, which that
// package's TestTranslate_SpendFiledWhereTheControlPlaneStoresIt holds to
// what its translation emits) -- each re-addressed to sessionID at gen 1,
// as wshub delivers it, and the sum of their cost.usd.
func piSpendEvents(t *testing.T, sessionID string) ([]SandboxEvent, float64) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "adapters", "outbound", "pi", "testdata", "spend.events.jsonl"))
	if err != nil {
		t.Fatalf("read the pi adapter's spend events: %v", err)
	}
	var events []SandboxEvent
	var total float64
	for line := range strings.Lines(string(raw)) {
		var payload map[string]any
		if err := json.Unmarshal([]byte(line), &payload); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		payload["sessionId"], payload["gen"] = sessionID, 1
		var peek struct {
			Type      string `json:"type"`
			MessageID string `json:"messageId"`
			CallID    string `json:"callId"`
			StepID    string `json:"stepId"`
			Cost      struct {
				Usd *float64 `json:"usd"`
			} `json:"cost"`
		}
		if err := json.Unmarshal([]byte(line), &peek); err != nil {
			t.Fatalf("peek %q: %v", line, err)
		}
		if peek.Cost.Usd != nil {
			total += *peek.Cost.Usd
		}
		readdressed, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, SandboxEvent{Type: peek.Type, Gen: 1, MessageID: peek.MessageID, CallID: peek.CallID, StepID: peek.StepID, Raw: readdressed})
	}
	return events, total
}

// TestStepCost_PiTurnStoredRowsAddUpToTheTurnCost: every step_finish of a
// pi turn is stored and broadcast, its message anchored by a stored
// step_start, so the step_finish rows the page sums its cost from
// (web/src/session/costRollup.ts) add up to turns.cost_usd. A step_finish
// under a message id with no stored step_start is acked, counted in
// turns.cost_usd, and never stored: the page then read less than the
// turn cost.
func TestStepCost_PiTurnStoredRowsAddUpToTheTurnCost(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turn := createDispatchedProcessingTurn(ctx, t, pool, sessionID)
	fb := &fakeBroadcaster{}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), fb, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	events, spent := piSpendEvents(t, sessionID.String())
	finishes := 0
	for _, cmd := range events {
		if cmd.Type == "step_finish" {
			finishes++
		}
		if outcome := sendSandboxEventForTest(ctx, t, a, cmd); !outcome.Persisted {
			t.Fatalf("%s %s: outcome %+v, want Persisted", cmd.Type, cmd.MessageID, outcome)
		}
	}
	if spent != 7.875 || finishes != 6 {
		t.Fatalf("the adapter's events spend %v over %d step_finish, want 7.875 over 6", spent, finishes)
	}

	rows, err := pool.Query(ctx, `SELECT payload FROM events WHERE session_id = $1 AND type = 'step_finish' ORDER BY id`, sessionID)
	if err != nil {
		t.Fatalf("read the stored step_finish rows: %v", err)
	}
	var payloads [][]byte
	for rows.Next() {
		var p []byte
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		payloads = append(payloads, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate: %v", err)
	}
	var stored float64
	for _, p := range payloads {
		var finish sandboxws.StepFinish
		if err := json.Unmarshal(p, &finish); err != nil {
			t.Fatalf("decode stored step_finish %s: %v", p, err)
		}
		if finish.Cost.Usd != nil {
			stored += *finish.Cost.Usd
		}
	}
	got, err := narvipg.NewTurnStore(pool).Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	ledger, ok := appreviewtriage.NumericToFloat64(got.CostUsd)
	if !ok || ledger != spent {
		t.Fatalf("turn cost_usd = %v (valid %v), want the turn's whole spend %v", ledger, ok, spent)
	}
	if len(payloads) != finishes || stored != ledger {
		t.Fatalf("%d step_finish rows stored adding up to %v, turns.cost_usd %v: want all %d stored, adding up to it", len(payloads), stored, ledger, finishes)
	}
	broadcast := 0
	for _, call := range fb.calls {
		var p struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(call.payload, &p); err != nil {
			t.Fatalf("decode broadcast: %v", err)
		}
		if p.Type == "step_finish" {
			broadcast++
		}
	}
	if broadcast != finishes {
		t.Fatalf("%d step_finish broadcast, want all %d on the live page", broadcast, finishes)
	}
}

// unpricedStepRig is one session with a sandbox and a processing turn, and
// its live actor: what each unpriced-step test below drives through the
// real handleSandboxEvent path.
type unpricedStepRig struct {
	pool      *pgxpool.Pool
	sessionID pgtype.UUID
	turns     *narvipg.TurnStore
	turn      sqlcgen.Turn
	actor     *Actor
}

func newUnpricedStepRig(ctx context.Context, t *testing.T) unpricedStepRig {
	t.Helper()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turnStore := narvipg.NewTurnStore(pool)
	turn := createProcessingTurn(ctx, t, turnStore, sessionID)
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return unpricedStepRig{pool: pool, sessionID: sessionID, turns: turnStore, turn: turn, actor: a}
}

// stepFinishShape is one step_finish's cost as a runtime reports it.
type stepFinishShape struct {
	stepID        string
	input, output int
	cached        int
	usd           *float64
	subTaskID     string
}

// send drives one step_finish of shape s through handleSandboxEvent, under
// a fresh message id: the key is the step id, so a replay needs only the
// same shape.
func (r unpricedStepRig) send(ctx context.Context, t *testing.T, s stepFinishShape) {
	t.Helper()
	messageID := uuid.NewString()
	cached := s.cached
	evt := sandboxws.StepFinish{
		Type: "step_finish", MessageId: messageID, SessionId: r.sessionID.String(), Gen: 1, StepId: s.stepID,
		Cost: sandboxws.StepFinishCost{
			Tokens: sandboxws.StepFinishCostTokens{Input: s.input, Output: s.output, Cached: &cached},
			Usd:    sandboxws.StepFinishCostUsd(s.usd),
		},
	}
	if s.subTaskID != "" {
		sub := s.subTaskID
		evt.SubTaskId = &sub
	}
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal step_finish: %v", err)
	}
	if outcome := sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{Type: "step_finish", Gen: 1, MessageID: messageID, Raw: raw}); !outcome.Persisted {
		t.Fatalf("step_finish %s: outcome %+v, want Persisted", s.stepID, outcome)
	}
}

// turnCostRecord is what a turn's row and its step rows say of its cost.
type turnCostRecord struct {
	costUSD       *float64 // nil: NULL
	unpricedSteps int32
	steps         map[string]string // step id -> its cost as a number, "NULL" for a NULL cost
}

func readTurnCostRecord(ctx context.Context, t *testing.T, pool *pgxpool.Pool, turns *narvipg.TurnStore, turnID pgtype.UUID) turnCostRecord {
	t.Helper()
	got, err := turns.Get(ctx, turnID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	rec := turnCostRecord{unpricedSteps: got.UnpricedSteps, steps: map[string]string{}}
	if v, ok := appreviewtriage.NumericToFloat64(got.CostUsd); ok {
		rec.costUSD = &v
	}
	rows, err := pool.Query(ctx, `SELECT step_id, cost_usd FROM turn_step_costs WHERE turn_id = $1`, turnID)
	if err != nil {
		t.Fatalf("read turn_step_costs: %v", err)
	}
	type stepRow struct {
		id   string
		cost pgtype.Numeric
	}
	var read []stepRow
	var scanErr error
	for rows.Next() {
		var row stepRow
		if scanErr = rows.Scan(&row.id, &row.cost); scanErr != nil {
			break
		}
		read = append(read, row)
	}
	rows.Close()
	if scanErr != nil {
		t.Fatalf("scan turn_step_costs: %v", scanErr)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate turn_step_costs: %v", err)
	}
	// Compared as a number, never as the text Postgres renders at the
	// column's scale.
	for _, row := range read {
		rec.steps[row.id] = "NULL"
		if v, ok := appreviewtriage.NumericToFloat64(row.cost); ok {
			rec.steps[row.id] = strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return rec
}

func (rec turnCostRecord) String() string {
	cost := "NULL"
	if rec.costUSD != nil {
		cost = fmt.Sprint(*rec.costUSD)
	}
	return fmt.Sprintf("cost_usd %s, unpriced_steps %d, step rows %v", cost, rec.unpricedSteps, rec.steps)
}

// TestRecordStepFinishCost_ZeroCostWithTokensIsUnpriced: OpenCode's shape
// for a model with no price -- tokens at an explicit cost of zero -- is
// recorded as unpriced, never as $0: a step row with a NULL cost, one
// unpriced step on the turn, and turns.cost_usd still NULL. A sub-task's
// step of the same shape takes the same path (§25.15).
func TestRecordStepFinishCost_ZeroCostWithTokensIsUnpriced(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedStepRig(ctx, t)

	r.send(ctx, t, stepFinishShape{stepID: "step-main", input: 10, output: 20, usd: costUSDf64(0)})
	r.send(ctx, t, stepFinishShape{stepID: "step-sub", input: 0, output: 5, usd: costUSDf64(0), subTaskID: "sub-1"})

	rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID)
	if rec.costUSD != nil || rec.unpricedSteps != 2 || len(rec.steps) != 2 || rec.steps["step-main"] != "NULL" || rec.steps["step-sub"] != "NULL" {
		t.Fatalf("after two unpriced steps at $0 with tokens (main lane and a sub-task): %v; want cost_usd NULL, unpriced_steps 2, both step rows NULL", rec)
	}
}

// TestRecordStepFinishCost_NullCostWithTokensIsUnpriced: pi's shape for a
// model with no price -- tokens and no cost at all -- is recorded the
// same way. Before, it recorded nothing.
func TestRecordStepFinishCost_NullCostWithTokensIsUnpriced(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedStepRig(ctx, t)

	r.send(ctx, t, stepFinishShape{stepID: "m1.s", input: 100, output: 7, cached: 40, usd: nil})

	rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID)
	if rec.costUSD != nil || rec.unpricedSteps != 1 || len(rec.steps) != 1 || rec.steps["m1.s"] != "NULL" {
		t.Fatalf("after one step with tokens and no cost: %v; want cost_usd NULL, unpriced_steps 1, one NULL step row", rec)
	}
}

// TestRecordStepFinishCost_PricedAndUnpricedOnOneTurn: a priced step after
// an unpriced one adds only its own cost -- never the unpriced step's $0
// first, from a NULL turned to zero -- and the turn says both: its priced
// sum and its one unpriced step.
func TestRecordStepFinishCost_PricedAndUnpricedOnOneTurn(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedStepRig(ctx, t)

	r.send(ctx, t, stepFinishShape{stepID: "step-unpriced", input: 10, output: 20, usd: costUSDf64(0)})
	if rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID); rec.costUSD != nil {
		t.Fatalf("after the unpriced step alone: %v; want cost_usd still NULL", rec)
	}
	r.send(ctx, t, stepFinishShape{stepID: "step-priced", input: 10, output: 20, usd: costUSDf64(0.40)})

	rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID)
	if rec.costUSD == nil || *rec.costUSD != 0.40 || rec.unpricedSteps != 1 || rec.steps["step-unpriced"] != "NULL" || rec.steps["step-priced"] != "0.4" {
		t.Fatalf("after an unpriced then a $0.40 step: %v; want cost_usd 0.4, unpriced_steps 1, rows NULL and 0.4", rec)
	}
}

// TestRecordStepFinishCost_UnpricedReplayCountsOnce: the same unpriced step
// delivered twice is one row and one count; delivered again after its turn
// ended -- with no turn processing, then under the session's next turn --
// it records nothing at all: the key is the session's, not the turn's. A
// fresh unpriced step with no turn processing records nothing either.
func TestRecordStepFinishCost_UnpricedReplayCountsOnce(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedStepRig(ctx, t)

	step := stepFinishShape{stepID: "step-replayed", input: 10, output: 20, usd: costUSDf64(0)}
	r.send(ctx, t, step)
	r.send(ctx, t, step)
	if rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID); rec.unpricedSteps != 1 || len(rec.steps) != 1 {
		t.Fatalf("after the same unpriced step twice: %v; want one row and unpriced_steps 1", rec)
	}

	if _, err := r.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: r.turn.ID, Status: sqlcgen.TurnStatusCompleted}); err != nil {
		t.Fatalf("end the turn: %v", err)
	}
	r.send(ctx, t, step)
	r.send(ctx, t, stepFinishShape{stepID: "step-no-turn", input: 3, output: 4, usd: nil})
	var rows int
	if err := r.pool.QueryRow(ctx, `SELECT count(*) FROM turn_step_costs WHERE session_id = $1`, r.sessionID).Scan(&rows); err != nil {
		t.Fatalf("count turn_step_costs: %v", err)
	}
	if rows != 1 {
		t.Fatalf("%d step rows after a replay and a fresh unpriced step with no turn processing, want still 1", rows)
	}

	next := createProcessingTurn(ctx, t, r.turns, r.sessionID)
	r.send(ctx, t, step)
	if rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID); rec.unpricedSteps != 1 || len(rec.steps) != 1 {
		t.Fatalf("the ended turn after its step was replayed under the next: %v; want unpriced_steps 1, one row", rec)
	}
	if rec := readTurnCostRecord(ctx, t, r.pool, r.turns, next.ID); rec.unpricedSteps != 0 || len(rec.steps) != 0 || rec.costUSD != nil {
		t.Fatalf("the next turn after an earlier turn's unpriced step was replayed under it: %v; want nothing recorded", rec)
	}
}

// TestRecordStepFinishCost_NoTokensAtZeroIsAPricedZero: a step that
// counted no input or output tokens -- cache reads alone -- at a cost of
// zero spent nothing, and stays a priced $0, as before: cost_usd 0 and no
// unpriced step. Cached tokens are not tokens to the rule.
func TestRecordStepFinishCost_NoTokensAtZeroIsAPricedZero(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedStepRig(ctx, t)

	r.send(ctx, t, stepFinishShape{stepID: "step-free", input: 0, output: 0, cached: 5000, usd: costUSDf64(0)})

	rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID)
	if rec.costUSD == nil || *rec.costUSD != 0 || rec.unpricedSteps != 0 || rec.steps["step-free"] != "0" {
		t.Fatalf("after a cache-only step at $0: %v; want cost_usd 0, unpriced_steps 0, one row at 0", rec)
	}
}

// TestRecordStepFinishCost_EmptyStepIDRecordsNothing: a step_finish with
// no stepId is malformed (§6.1 requires one) and has no key to be
// idempotent on, so nothing of it is recorded, priced or not -- counting
// what a reconnect could count again is the worse error. Two unpriced
// steps (tokens at zero, then at no cost) and a priced one, each without a
// stepId, leave no step row, no unpriced step and cost_usd NULL.
func TestRecordStepFinishCost_EmptyStepIDRecordsNothing(t *testing.T) {
	ctx := context.Background()
	r := newUnpricedStepRig(ctx, t)

	r.send(ctx, t, stepFinishShape{stepID: "", input: 10, output: 20, usd: costUSDf64(0)})
	r.send(ctx, t, stepFinishShape{stepID: "", input: 10, output: 20, usd: nil})
	r.send(ctx, t, stepFinishShape{stepID: "", input: 10, output: 20, usd: costUSDf64(0.5)})

	rec := readTurnCostRecord(ctx, t, r.pool, r.turns, r.turn.ID)
	if rec.costUSD != nil || rec.unpricedSteps != 0 || len(rec.steps) != 0 {
		t.Fatalf("after three step_finish without a stepId: %v; want nothing recorded", rec)
	}
}
