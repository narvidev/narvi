//go:build integration

package wshub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/platform"
)

// TestSandboxSocket_EventWithANUL_StoredAndAcked proves an event whose text
// holds a NUL is stored, the NUL marked, and acknowledged. Postgres refuses
// a NUL in the events' jsonb payload: the event used to be lost, and a
// critical one, never acknowledged, sent again on every reconnect.
func TestSandboxSocket_EventWithANUL_StoredAndAcked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool := newTestPool(t)
	registry, err := sessionactor.NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })
	server, wsURL := newTestServer(registry, narvipg.NewSandboxStore(pool), platform.DefaultTimeouts())
	t.Cleanup(server.Close)
	sessionID := createTestSession(ctx, t, pool)
	createTestSandbox(ctx, t, pool, sessionID)
	header := http.Header{}
	for k, v := range baseHeaders() {
		header.Set(k, v)
	}
	conn, _, err := websocket.Dial(ctx, wsURL+"/sessions/"+sessionID.String()+"/ws?type=sandbox", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	frame := fmt.Sprintf(`{"type":"push_error","messageId":"nul-1","sessionId":%q,"gen":1,"ackId":"push_error:nul-1","error":"bad\u0000ref"}`, sessionID.String())
	if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read the ack: %v", err)
		}
		var ack struct{ Type, AckID string }
		if err := json.Unmarshal(data, &ack); err != nil {
			t.Fatalf("decode %s: %v", data, err)
		}
		if ack.Type != "ack" {
			continue
		}
		if ack.AckID != "push_error:nul-1" {
			t.Fatalf("ack = %+v, want the event's", ack)
		}
		break
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT payload->>'error' FROM events WHERE session_id = $1 AND message_id = 'nul-1'`, sessionID).Scan(&stored); err != nil {
		t.Fatalf("read the event: %v", err)
	}
	if stored != "bad\uFFFDref" {
		t.Errorf("stored error = %q, want the NUL marked", stored)
	}
}
