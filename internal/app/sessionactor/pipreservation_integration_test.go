//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	plandomain "github.com/narvidev/narvi/internal/domain/plan"
)

// The preservation criteria a runtime bump must keep (technical plan
// §7.1, §6.1), asserted through a pi session: a session whose runtime is
// pi, its gen's ready stating pi, its turns dispatched through the
// runtime gate, and every frame shaped as pi's adapter sends it -- a
// part's id minted under the prompt's (`<prompt>.p.<n>.t<i>`), a step's
// under its message's, and the turn's end naming its prompt.

// piFrames builds the frames pi's adapter sends for one prompt on gen.
type piFrames struct {
	t       *testing.T
	session string
	gen     int
	prompt  string
}

// raw marshals v, failing the test on error.
func (f piFrames) raw(v any) json.RawMessage {
	f.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

// message is the n-th assistant message's id.
func (f piFrames) message(n int) string { return f.prompt + ".p." + strconv.Itoa(n) }

func (f piFrames) stepStart(n int) SandboxEvent {
	id := f.message(n)
	return SandboxEvent{Type: "step_start", Gen: f.gen, MessageID: id, Raw: f.raw(sandboxws.StepStart{
		Type: "step_start", MessageId: id, SessionId: f.session, Gen: f.gen, StepId: id + ".s",
	})}
}

func (f piFrames) token(n int, text string) SandboxEvent {
	id := f.message(n) + ".t0"
	return SandboxEvent{Type: "token", Gen: f.gen, MessageID: id, Raw: f.raw(sandboxws.Token{
		Type: "token", MessageId: id, SessionId: f.session, Gen: f.gen, Text: text,
	})}
}

func (f piFrames) stepFinish(n int) SandboxEvent {
	id := f.message(n)
	usd := 0.01
	return SandboxEvent{Type: "step_finish", Gen: f.gen, MessageID: id, Raw: f.raw(sandboxws.StepFinish{
		Type: "step_finish", MessageId: id, SessionId: f.session, Gen: f.gen, StepId: id + ".s",
		Cost: sandboxws.StepFinishCost{Usd: &usd, Tokens: sandboxws.StepFinishCostTokens{Input: 10, Output: 2}},
	})}
}

// end is the turn's execution_complete, completed, naming its prompt,
// under its own minted id as pi's adapter mints it.
func (f piFrames) end() SandboxEvent {
	id := uuid.NewString()
	prompt := f.prompt
	return SandboxEvent{Type: "execution_complete", Gen: f.gen, MessageID: id, Raw: f.raw(sandboxws.ExecutionComplete{
		Type: "execution_complete", MessageId: id, SessionId: f.session, Gen: f.gen, AckId: "execution_complete:" + id,
		Outcome: sandboxws.ExecutionCompleteOutcomeCompleted, PromptMessageId: &prompt,
	})}
}

// newPiSessionRig is a pi session with a ready gen 1 whose agent stated
// pi, its actor hosted on a registry wired like production.
func newPiSessionRig(ctx context.Context, t *testing.T, pool *pgxpool.Pool) (pgtype.UUID, *holdRig) {
	t.Helper()
	sessionID := createRuntimeSession(ctx, t, pool, agentruntime.Pi, sqlcgen.CreateSessionParams{})
	seedReadySandbox(ctx, t, pool, sessionID)
	rig := newRuntimeRig(ctx, t, pool, sessionID)
	deliver(ctx, t, rig.actor, runtimeReady(1, "pi"))
	return sessionID, rig
}

// dispatchPiTurn creates a pending turn, has it dispatched, and returns it
// with the messageId of the prompt the runtime gate sent.
func dispatchPiTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, rig *holdRig, sessionID pgtype.UUID, text string) (sqlcgen.Turn, string) {
	t.Helper()
	turns := narvipg.NewTurnStore(pool)
	turn := createPendingTurn(ctx, t, turns, sessionID, text)
	sent := len(sentPayloads(rig.commander))
	sendEnsureDispatched(ctx, t, rig.actor)
	waitForTurnStatus(ctx, t, turns, turn.ID, sqlcgen.TurnStatusProcessing)
	var prompt sandboxws.Prompt
	waitUntil(t, 5*time.Second, func() bool {
		for _, p := range sentPayloads(rig.commander)[sent:] {
			if json.Unmarshal(p, &prompt) == nil && prompt.Type == "prompt" {
				return true
			}
		}
		return false
	})
	got, err := turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DispatchedMessageID == nil || *got.DispatchedMessageID != prompt.MessageId {
		t.Fatalf("turn dispatched as %v, the prompt sent as %q", got.DispatchedMessageID, prompt.MessageId)
	}
	return got, prompt.MessageId
}

// piSnapshotProvenance is a pi agent's snapshot provenance.
const piSnapshotProvenance = `{"agentProtocol":"1.56.0","runtimeVersion":"1.10.0","runtimeName":"pi"}`

// answerSnapshot answers the snapshot command the actor sent gen after a
// turn's end with the agent's snapshot_ready, as a pi agent mints it, so
// the sandbox takes the next turn.
func answerSnapshot(ctx context.Context, t *testing.T, rig *holdRig, gen int, snapshotID string) {
	t.Helper()
	cmdID := ""
	for _, p := range sentPayloads(rig.commander) {
		var c struct {
			Type      string `json:"type"`
			MessageID string `json:"messageId"`
		}
		if json.Unmarshal(p, &c) == nil && c.Type == "snapshot" {
			cmdID = c.MessageID
		}
	}
	if cmdID == "" {
		t.Fatalf("no snapshot command was sent: %v", sentCommandTypes(t, rig.commander))
	}
	deliver(ctx, t, rig.actor, snapshotReady(gen, cmdID, snapshotID, piSnapshotProvenance))
}

// turnStatus reads a turn's status.
func turnStatus(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) sqlcgen.TurnStatus {
	t.Helper()
	got, err := narvipg.NewTurnStore(pool).Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return got.Status
}

// TestPiSession_AnEarlierTurnsLateFramesNeitherEndNorExtendTheCurrentTurn:
// on a pi session, the earlier turn's frames replayed once the next turn
// is Processing on the same gen -- its part's text, a later frame of it,
// its execution_complete as the agent resends it, and an end of it the
// control plane never stored -- add no row to the current turn's window
// and never end it; the current turn ends on its own end, and its window
// reads its own text alone.
func TestPiSession_AnEarlierTurnsLateFramesNeitherEndNorExtendTheCurrentTurn(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID, rig := newPiSessionRig(ctx, t, pool)

	first, firstPrompt := dispatchPiTurn(ctx, t, pool, rig, sessionID, "turn one")
	one := piFrames{t: t, session: sessionID.String(), gen: 1, prompt: firstPrompt}
	firstEnd := one.end()
	for _, ev := range []SandboxEvent{one.stepStart(1), one.token(1, "Turn one"), one.token(1, "Turn one answer."), one.stepFinish(1), firstEnd} {
		deliver(ctx, t, rig.actor, ev)
	}
	if got := turnStatus(ctx, t, pool, first.ID); got != sqlcgen.TurnStatusCompleted {
		t.Fatalf("turn one is %s after its end, want completed", got)
	}
	answerSnapshot(ctx, t, rig, 1, "snap-turn-one")

	second, secondPrompt := dispatchPiTurn(ctx, t, pool, rig, sessionID, "turn two")
	before := listEventRows(ctx, t, pool, sessionID)

	// The replay: turn one's frames, a frame of its part never sent
	// before, and its end, resent as the agent resends an unacknowledged
	// critical frame; then an end of turn one the control plane never
	// stored, as an agent sends one for a turn a turn_deadline ended
	// while it ran on.
	for _, ev := range []SandboxEvent{one.stepStart(1), one.token(1, "Turn one"), one.token(1, "Turn one answer."), one.token(1, "Turn one answer, late."), one.stepFinish(1), firstEnd} {
		deliver(ctx, t, rig.actor, ev)
	}
	if got := turnStatus(ctx, t, pool, second.ID); got != sqlcgen.TurnStatusProcessing {
		t.Fatalf("turn two is %s after turn one's resent end, want still processing", got)
	}
	if out := sendSandboxEventForTest(ctx, t, rig.actor, one.end()); !out.Persisted {
		t.Fatalf("turn one's late end: outcome %+v, want stored (its gen is current)", out)
	}
	barrier(ctx, t, rig.actor)
	if got := turnStatus(ctx, t, pool, second.ID); got != sqlcgen.TurnStatusProcessing {
		t.Fatalf("turn two is %s after turn one's late end, want still processing", got)
	}
	after := listEventRows(ctx, t, pool, sessionID)
	for _, row := range after[len(before):] {
		if row.eventType == "token" || row.eventType == "step_start" || row.eventType == "step_finish" {
			t.Errorf("turn one's replay added a %s row %+v to turn two's window", row.eventType, row)
		}
	}

	two := piFrames{t: t, session: sessionID.String(), gen: 1, prompt: secondPrompt}
	for _, ev := range []SandboxEvent{two.stepStart(1), two.token(1, "Turn two"), two.token(1, "Turn two answer."), two.stepFinish(1), two.end()} {
		deliver(ctx, t, rig.actor, ev)
	}
	if got := turnStatus(ctx, t, pool, second.ID); got != sqlcgen.TurnStatusCompleted {
		t.Fatalf("turn two is %s after its own end, want completed", got)
	}
	recent, err := narvipg.NewEventStore(pool).ListRecentForSession(ctx, sessionID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if got := plandomain.ExtractContent(ToContentEvents(recent), second.DispatchedEventID, nil); got != (plandomain.Final{Text: "Turn two answer."}) {
		t.Errorf("turn two's window reads %+v, want its own text alone", got)
	}
}

// TestPiSession_ASupersededGensLateAnswerIsRejected: on a pi session whose
// turn runs on gen 2, gen 1's late frames -- a token, a step and an
// execution_complete naming the same prompt -- are neither stored nor
// acknowledged and never end the turn; gen 2's own end does.
func TestPiSession_ASupersededGensLateAnswerIsRejected(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID, rig := newPiSessionRig(ctx, t, pool)
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = 2, status = 'ready' WHERE session_id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	deliver(ctx, t, rig.actor, runtimeReady(2, "pi"))

	turn, prompt := dispatchPiTurn(ctx, t, pool, rig, sessionID, "the turn")
	if turn.DispatchedSandboxGen == nil || *turn.DispatchedSandboxGen != 2 {
		t.Fatalf("turn dispatched on gen %v, want 2", turn.DispatchedSandboxGen)
	}
	before := listEventRows(ctx, t, pool, sessionID)
	stale := piFrames{t: t, session: sessionID.String(), gen: 1, prompt: prompt}
	for _, ev := range []SandboxEvent{stale.stepStart(1), stale.token(1, "A superseded gen's answer."), stale.stepFinish(1), stale.end()} {
		if out := sendSandboxEventForTest(ctx, t, rig.actor, ev); out.Persisted || out.AckID != "" {
			t.Errorf("gen 1's %s: outcome %+v, want neither stored nor acknowledged", ev.Type, out)
		}
	}
	if got := turnStatus(ctx, t, pool, turn.ID); got != sqlcgen.TurnStatusProcessing {
		t.Fatalf("the turn is %s after gen 1's late end, want still processing", got)
	}
	if after := listEventRows(ctx, t, pool, sessionID); len(after) != len(before) {
		t.Fatalf("gen 1's late frames added %d rows %+v, want none", len(after)-len(before), after[len(before):])
	}

	current := piFrames{t: t, session: sessionID.String(), gen: 2, prompt: prompt}
	for _, ev := range []SandboxEvent{current.stepStart(1), current.token(1, "The current gen's answer."), current.stepFinish(1), current.end()} {
		deliver(ctx, t, rig.actor, ev)
	}
	if got := turnStatus(ctx, t, pool, turn.ID); got != sqlcgen.TurnStatusCompleted {
		t.Fatalf("the turn is %s after gen 2's end, want completed", got)
	}
}
