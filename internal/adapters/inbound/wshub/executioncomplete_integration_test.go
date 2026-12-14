//go:build integration

package wshub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/narvidev/narvi/contracts/gen/go/clientws"
	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// servedEnd is an execution_complete element of a `subscribed` or
// `fetch_history` reply, its payload kept as the members the web reads
// (web/src/session/eventPayloads.ts reads env.payload).
type servedEnd struct {
	ID      int64                      `json:"id"`
	Type    string                     `json:"type"`
	Payload map[string]json.RawMessage `json:"payload"`
}

// servedEnds re-decodes a reply's events and keeps its execution_complete
// elements, in the order served.
func servedEnds(t *testing.T, elems any) []servedEnd {
	t.Helper()
	raw, err := json.Marshal(elems)
	if err != nil {
		t.Fatalf("marshal reply events: %v", err)
	}
	var all []servedEnd
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatalf("decode reply events: %v (%s)", err, raw)
	}
	var out []servedEnd
	for _, e := range all {
		if e.Type == "execution_complete" {
			out = append(out, e)
		}
	}
	return out
}

// promptNamed returns the prompt an end's payload names, and whether the
// payload carries the key at all.
func promptNamed(t *testing.T, payload map[string]json.RawMessage) (string, bool) {
	t.Helper()
	raw, ok := payload["promptMessageId"]
	if !ok {
		return "", false
	}
	var prompt string
	if err := json.Unmarshal(raw, &prompt); err != nil {
		t.Fatalf("promptMessageId %s is not a string: %v", raw, err)
	}
	return prompt, true
}

// TestExecutionComplete_PromptMessageId_SandboxToClients drives two agent
// ends from a real sandbox socket through the real actor and store to real
// web clients (technical plan §6.1, contracts 1.42.0): one from an agent
// built before the key existed, without it, and one naming the prompt it
// ends. The control plane reads nothing new: each end completes its turn
// as before, and is stored, broadcast and served byte for byte as the
// agent sent it, so a reader gets the key exactly when the agent sent it,
// live, in a fetch_history backfill and in a fresh subscribe's replay.
// The prompt it names is the turn's dispatched_message_id, the join a
// reader of the timeline makes.
func TestExecutionComplete_PromptMessageId_SandboxToClients(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	timeouts.ClientFetchHistoryMinInterval = 0
	rig, sessionRow := newClientTestRigWithBroadcast(t, timeouts)
	ctx := context.Background()
	sessionID := sessionRow.ID.String()
	sandboxRow, err := rig.sandboxes.Create(ctx, sessionRow.ID)
	if err != nil {
		t.Fatalf("create test sandbox: %v", err)
	}

	token := func() string {
		return createTestWSToken(ctx, t, rig.pool, sessionRow.ID, time.Now().Add(24*time.Hour))
	}
	live, liveSubscribed := dialAndSubscribe(ctx, t, rig.wsURL, sessionID, token())
	defer func() { _ = live.CloseNow() }()
	var cursor int64
	for _, e := range decodeWireEvents(t, liveSubscribed.Events) {
		cursor = max(cursor, e.ID)
	}

	header := http.Header{}
	for k, v := range baseHeaders() {
		header.Set(k, v)
	}
	sandbox, _, err := websocket.Dial(ctx, rig.wsURL+"/sessions/"+sessionID+"/ws?type=sandbox",
		&websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatalf("dial sandbox socket: %v", err)
	}
	defer func() { _ = sandbox.CloseNow() }()

	// readEndBroadcast reads conn until the next execution_complete
	// broadcast, and returns its members.
	readEndBroadcast := func(conn *websocket.Conn) map[string]json.RawMessage {
		t.Helper()
		for {
			rc, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, data, err := conn.Read(rc)
			cancel()
			if err != nil {
				t.Fatalf("read broadcast: %v", err)
			}
			var frame map[string]json.RawMessage
			if json.Unmarshal(data, &frame) == nil && string(frame["type"]) == `"execution_complete"` {
				return frame
			}
		}
	}

	ends := []struct {
		name   string
		prompt string
		named  bool
	}{
		{name: "an agent built before 1.42.0", prompt: "prompt-older-agent"},
		{name: "an agent naming its prompt", prompt: "prompt-this-release", named: true},
	}
	turns := make([]sqlcgen.Turn, len(ends))
	for i, e := range ends {
		turn, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionRow.ID, Status: sqlcgen.TurnStatusProcessing})
		if err != nil {
			t.Fatalf("%s: create processing turn: %v", e.name, err)
		}
		watermark, err := rig.events.MaxEventIDForSession(ctx, sessionRow.ID)
		if err != nil {
			t.Fatalf("%s: read events high-water mark: %v", e.name, err)
		}
		prompt, gen := e.prompt, sandboxRow.Gen
		if turn, err = rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
			ID: turn.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedEventID: &watermark,
			DispatchedMessageID: &prompt, DispatchedSandboxGen: &gen,
		}); err != nil {
			t.Fatalf("%s: stamp the dispatch: %v", e.name, err)
		}
		turns[i] = turn

		messageID := fmt.Sprintf("end-%d", i)
		end := sandboxws.ExecutionComplete{
			Type: "execution_complete", MessageId: messageID, SessionId: sessionID, Gen: int(sandboxRow.Gen),
			AckId: "execution_complete:" + messageID, Outcome: sandboxws.ExecutionCompleteOutcomeCompleted, Reason: nil,
		}
		if e.named {
			end.PromptMessageId = &prompt
		}
		raw, err := json.Marshal(end)
		if err != nil {
			t.Fatalf("%s: marshal end: %v", e.name, err)
		}
		if err := sandbox.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatalf("%s: write end: %v", e.name, err)
		}

		// Live: broadcast as sent.
		got, ok := promptNamed(t, readEndBroadcast(live))
		if ok != e.named || (e.named && got != e.prompt) {
			t.Errorf("%s: live broadcast names prompt %q (key present %v), want %q (key present %v)", e.name, got, ok, e.prompt, e.named)
		}
		// The end took the ordinary path: its turn completed.
		waitUntil(t, 10*time.Second, func() bool {
			row, err := rig.turns.Get(ctx, turn.ID)
			return err == nil && row.Status == sqlcgen.TurnStatusCompleted
		})
	}

	// checkServed: the ends a store read serves, in order, each naming
	// its prompt exactly when its agent did, the named one resolving to
	// its own turn.
	checkServed := func(who string, served []servedEnd) {
		t.Helper()
		if len(served) != len(ends) {
			t.Fatalf("%s served %d execution_complete events, want %d", who, len(served), len(ends))
		}
		for i, e := range ends {
			got, ok := promptNamed(t, served[i].Payload)
			if ok != e.named || (e.named && got != e.prompt) {
				t.Errorf("%s: %s's end names prompt %q (key present %v), want %q (key present %v)", who, e.name, got, ok, e.prompt, e.named)
				continue
			}
			if !ok {
				continue
			}
			joined, err := rig.turns.GetByDispatchedMessageID(ctx, sessionRow.ID, got)
			if err != nil || joined.ID != turns[i].ID {
				t.Errorf("%s: the prompt %q resolves to turn %v (%v), want %v", who, got, joined.ID, err, turns[i].ID)
			}
		}
	}

	// Backfill: everything after the live client's cursor.
	msg := fmt.Sprintf(`{"type":"fetch_history","sessionId":%q,"cursor":%s,"limit":100}`, sessionID, strconv.Quote(strconv.FormatInt(cursor, 10)))
	if err := live.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		t.Fatalf("write fetch_history: %v", err)
	}
	// The reply has no type of its own: it is the frame carrying events
	// and nextCursor, read past any broadcast still queued.
	var history clientws.FetchHistoryResponse
	for {
		rc, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, data, err := live.Read(rc)
		cancel()
		if err != nil {
			t.Fatalf("read fetch_history response: %v", err)
		}
		var probe map[string]json.RawMessage
		if json.Unmarshal(data, &probe) != nil {
			continue
		}
		if _, ok := probe["nextCursor"]; !ok {
			continue
		}
		if err := json.Unmarshal(data, &history); err != nil {
			t.Fatalf("unmarshal fetch_history response: %v (%s)", err, data)
		}
		break
	}
	checkServed("fetch_history", servedEnds(t, history.Events))

	// Reload: a fresh subscribe replays both.
	fresh, freshSubscribed := dialAndSubscribe(ctx, t, rig.wsURL, sessionID, token())
	defer func() { _ = fresh.CloseNow() }()
	checkServed("subscribed replay", servedEnds(t, freshSubscribed.Events))

	if got := countEvents(ctx, t, rig.pool, sessionRow.ID, "execution_complete"); got != len(ends) {
		t.Errorf("stored execution_complete rows = %d, want %d", got, len(ends))
	}
}
