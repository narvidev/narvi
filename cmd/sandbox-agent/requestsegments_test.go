package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/wsbridge"
)

// scriptedRuntime is a runtime adapter whose turn is run.
type scriptedRuntime struct {
	runtimeAdapter
	run func(sink ports.EventSink)
}

func (s scriptedRuntime) StartTurn(_ context.Context, _ sandboxws.Prompt, sink ports.EventSink, _ ports.ConversationIDReporter) (string, error) {
	s.run(sink)
	return "", nil
}

// TestHandlePrompt_RequestSegmentsAreNoWireEvent: what an adapter hands over
// of a step's request (ports.RequestSegments, technical plan §52.4) goes out
// as request_segment events, between the events around it, and never as an
// event of its own shape; and no more of them than the send budget allows.
func TestHandlePrompt_RequestSegmentsAreNoWireEvent(t *testing.T) {
	frames := make(chan json.RawMessage, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(platform.MaxFrameBytesHeader, strconv.Itoa(platform.MaxEventFrameBytes))
		w.Header().Set(platform.RequestSegmentsHeader, platform.RequestSegmentsHeaderValue)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(platform.MaxEventFrameBytes)
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			frames <- data
		}
	}))
	t.Cleanup(srv.Close)
	next := func() (kind, id string, raw string) {
		t.Helper()
		for {
			select {
			case f := <-frames:
				var env struct{ Type, MessageID, Sha256 string }
				if err := json.Unmarshal(f, &env); err != nil {
					t.Errorf("a frame that is no object: %s", f)
				}
				if env.Type != "ready" && env.Type != "heartbeat" {
					return env.Type, env.MessageID + env.Sha256, string(f)
				}
			case <-time.After(10 * time.Second):
				t.Error("no frame arrived")
				return "", "", ""
			}
		}
	}

	timeouts := platform.DefaultTimeouts()
	timeouts.RequestSegmentSendBudget = 0 // one event a step
	cfg := sessionconfig.SessionConfig{ControlPlaneWsUrl: "ws" + strings.TrimPrefix(srv.URL, "http"), SessionId: "6b1a4b1a-9b1a-4b1c-9e2e-6b1a9b1a4b1a", SandboxToken: "t", Gen: 1}
	token := func(id string) ports.AgentEvent {
		return ports.AgentEvent{Payload: sandboxws.Token{Type: "token", MessageId: id, SessionId: cfg.SessionId, Gen: 1, Text: "t"}}
	}
	sha := strings.Repeat("ab", 32)
	h := &commandHandler{runCtx: context.Background(), cfg: boot.Config{SessionConfig: &cfg}, timeouts: timeouts, adapter: scriptedRuntime{run: func(sink ports.EventSink) {
		// A send returns only once the connection's replay has ended: past
		// the second, the connection is live.
		sink(token("a"))
		if _, id, _ := next(); id != "a" {
			t.Errorf("the first frame is %q, want a", id)
		}
		sink(token("b"))
		sink(ports.AgentEvent{Payload: ports.RequestSegments{PromptMessageID: "p1", Segments: []ports.RequestSegment{{SHA256: sha, Data: make([]byte, platform.MaxRequestSegmentChunkBytes+1)}}}})
		sink(token("c"))
	}}}
	h.bridge = wsbridge.New(cfg, "sbx-test", "v", "d", h, timeouts.SandboxWSDialTimeout, timeouts.SandboxWSHeartbeatInterval,
		timeouts.SandboxWSReconnectMinBackoff, timeouts.SandboxWSReconnectMaxBackoff)
	ctx, cancel := context.WithCancel(context.Background())
	var group errgroup.Group
	group.Go(func() error { return h.bridge.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		_ = group.Wait()
	})

	h.HandlePrompt(ctx, sandboxws.Prompt{Type: "prompt", MessageId: "p1", SessionId: cfg.SessionId, Gen: 1, Text: "t"})
	if err := h.group.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"token b", "request_segment " + "p1:1" + sha, "token c"} {
		kind, id, raw := next()
		if kind+" "+id != want {
			t.Fatalf("the agent sent %s, want %s", raw, want)
		}
	}
}
