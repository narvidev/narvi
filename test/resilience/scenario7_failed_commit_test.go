//go:build integration

// Resilience scenario #7, the other way round (technical plan §6.1): an
// event the control plane received and could not store. An ack takes an
// event out of its agent's buffer for good, so one written for a
// transaction that failed loses the event: a turn whose execution_complete
// was lost so stays Processing until turn_deadline.
//
// Every test here is a control plane that loses Postgres at the moment it
// commits a critical event: every connection it holds, the one with its
// actors' locks included, as in a failover. Nothing cuts the agent's own
// socket: the actor stops with its lock, its socket closes, and the real
// wsbridge.Bridge reconnects and sends again what no ack answered.
package resilience_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/inbound/wshub"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/sandboxagent/wsbridge"
)

// postgresLink is every connection one control plane holds to Postgres. It
// loses them all together, once, as the transaction that wrote marker
// commits: before the COMMIT leaves, or, when committed, once Postgres has
// it and before its answer is read.
type postgresLink struct {
	marker    []byte
	committed bool

	mu    sync.Mutex
	conns []net.Conn
	lost  bool
}

func (l *postgresLink) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conns = append(l.conns, conn)
	return &linkConn{Conn: conn, link: l}, nil
}

func (l *postgresLink) isLost() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lost
}

type linkConn struct {
	net.Conn
	link *postgresLink
	// wrote is set once this connection carried the marker, until its
	// transaction ends. One goroutine at a time writes on a connection.
	wrote bool
}

func (c *linkConn) Write(b []byte) (int, error) {
	c.wrote = c.wrote || bytes.Contains(b, c.link.marker)
	if !c.wrote || !bytes.Contains(b, []byte("commit\x00")) {
		return c.Conn.Write(b)
	}
	c.wrote = false
	c.link.mu.Lock()
	defer c.link.mu.Unlock()
	if c.link.lost {
		return c.Conn.Write(b)
	}
	c.link.lost = true
	if c.link.committed {
		if n, err := c.Conn.Write(b); err != nil {
			return n, err
		}
		// Postgres answers a COMMIT it has done; wait for that answer to
		// be on its way, unread.
		time.Sleep(100 * time.Millisecond)
	}
	for _, conn := range c.link.conns {
		_ = conn.Close()
	}
	return 0, errors.New("connection to Postgres lost")
}

// TestResilience_CriticalEventOutlivesAFailedCommit: a critical event whose
// transaction fails is not acked, its agent sends it again once it has
// reconnected, and it is stored once, with its effect: an
// execution_complete's turn ends. So too when Postgres had committed and
// only its answer was lost.
func TestResilience_CriticalEventOutlivesAFailedCommit(t *testing.T) {
	h := newHarness(t)
	h.Timeouts.ActorLockProbeInterval = 50 * time.Millisecond
	for _, tc := range ackRedeliveryCases() {
		for _, committed := range []bool{false, true} {
			name := tc.name + "/before the commit"
			if committed {
				name = tc.name + "/before its answer"
			}
			t.Run(name, func(t *testing.T) { runFailedCommitCase(t, h, tc, committed) })
		}
	}
}

func runFailedCommitCase(t *testing.T, h *Harness, tc ackRedeliveryCase, committed bool) {
	ctx := context.Background()
	sessionID := h.CreateSession(ctx, t)
	if _, err := h.Sandboxes.Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	tc.seed(ctx, t, h, sessionID)

	// The control plane on its own pool, whose connections the link can
	// lose; the test reads and seeds on the harness's.
	messageID := "msg-" + tc.eventType + "-" + sessionID.String()
	link := &postgresLink{marker: []byte(messageID), committed: committed}
	config := h.Pool.Config()
	config.ConnConfig.DialFunc = link.dial
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("the control plane's pool: %v", err)
	}
	t.Cleanup(pool.Close)
	commander := wshub.NewSandboxRegistry(h.Timeouts)
	registry, err := sessionactor.NewRegistry(ctx, pool, h.Timeouts, h.Hub, commander, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })
	router := chi.NewRouter()
	router.Get("/sessions/{sessionID}/ws", wshub.NewSandboxHandler(registry, h.Sandboxes, commander, h.Timeouts))
	backend := httptest.NewServer(router)
	t.Cleanup(backend.Close)

	// The relay only watches: it never cuts a connection.
	ackID := tc.eventType + ":" + messageID
	sent, acked := make(chan []byte, 64), make(chan struct{}, 64)
	proxy := newWSProxy("ws"+strings.TrimPrefix(backend.URL, "http"), func(payload []byte) {
		if relayType(payload) == tc.eventType {
			sent <- append([]byte(nil), payload...)
		}
	})
	proxy.onBackend = func(payload []byte) {
		if relayType(payload) == "ack" && bytes.Contains(payload, []byte(ackID)) {
			acked <- struct{}{}
		}
	}
	proxyServer := httptest.NewServer(proxy)
	t.Cleanup(proxyServer.Close)

	bridge := wsbridge.New(sessionconfig.SessionConfig{
		BootMode:          sessionconfig.SessionConfigBootModeFresh,
		ControlPlaneWsUrl: "ws" + strings.TrimPrefix(proxyServer.URL, "http") + "/sessions/" + sessionID.String() + "/ws?type=sandbox",
		Gen:               ackTestGen,
		SandboxToken:      "scenario7-test-token",
		SessionId:         sessionID.String(),
	}, "sbx-scenario7", "test-agent-version", "test-image-digest", noopCommandHandler{},
		ackTestDialTimeout, 100*time.Millisecond, ackTestMinBackoff, ackTestMaxBackoff)
	runCtx, cancel := context.WithCancel(ctx)
	var group errgroup.Group
	group.Go(func() error { return bridge.Run(runCtx) })
	group.Go(func() error { _ = registry.RunLockProbe(runCtx); return nil })
	t.Cleanup(func() {
		cancel()
		if err := group.Wait(); err != nil {
			t.Errorf("bridge.Run() error = %v, want nil after ctx cancellation", err)
		}
	})

	if err := bridge.SendCritical(runCtx, tc.buildEvent(sessionID.String(), messageID, ackID), ackID); err != nil {
		t.Fatalf("SendCritical: %v", err)
	}
	first := waitChan(t, sent, ackTestWait)
	waitUntil(t, ackTestWait, link.isLost)
	select {
	case again := <-sent:
		if !bytes.Equal(again, first) {
			t.Fatalf("the event sent again differs:\nfirst: %s\nagain: %s", first, again)
		}
	case <-acked:
		t.Fatal("the event was acked though its transaction failed: its agent never sends it again")
	case <-time.After(ackTestWait):
		t.Fatal("the event was never sent again")
	}
	waitChan(t, acked, ackTestWait)
	if n := countEventsByMessageID(ctx, t, h, sessionID, messageID); n != 1 {
		t.Fatalf("%d rows for the event, want 1", n)
	}
	if tc.verify != nil {
		tc.verify(ctx, t, h, sessionID)
	}
}
