//go:build integration

package wshub_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/inbound/wshub"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// segmentedRequest is a request holding messages, each one span.
func segmentedRequest(messages ...string) (string, []decisiontrace.RequestSpan) {
	body := `{"system":"the rules","messages":[`
	spans := []decisiontrace.RequestSpan{{Kind: "runtime_prompt", Start: 11, End: 20}}
	for i, m := range messages {
		if i > 0 {
			body += ","
		}
		start := int64(len(body)) + 1
		body += `"` + m + `"`
		spans = append(spans, decisiontrace.RequestSpan{Kind: "turn_prompt", Start: start, End: start + int64(len(m))})
	}
	return body + "]}", spans
}

// countingListener counts the bytes read from the connections it accepts.
type countingListener struct {
	net.Listener
	n *atomic.Int64
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return countingConn{c, l.n}, err
}

type countingConn struct {
	net.Conn
	n *atomic.Int64
}

func (c countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// TestRequestSegments_SurviveALostConnection runs technical plan §52.4's
// transport between the real agent bridge and the real handler, actor and
// store. A step's request, one segment of it longer than an event carries,
// is stored and reads back byte for byte. The connection is then lost: the
// next step's segments are dropped, not buffered, and its manifest, which
// is, is replayed on the reconnect, so the step reads incomplete. The step
// after sends what its own request holds and no ack answered, that alone, and
// both read back whole.
func TestRequestSegments_SurviveALostConnection(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	keyer, err := decisiontrace.NewKeyer(bytes.Repeat([]byte("k"), decisiontrace.KeyBytes))
	if err != nil {
		t.Fatalf("NewKeyer: %v", err)
	}
	sealer, err := requeststore.NewSealer(keyer, rand.Reader)
	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}
	timeouts := platform.DefaultTimeouts()
	store := requeststore.New(pool, narvipg.NewRequestStore(pool), narvipg.NewAuditLogStore(pool), sealer, timeouts, time.Now)
	if _, err := store.SetEnabled(ctx, pgtype.UUID{}, "acme/app", true); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	session, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{
		SpawnSource: sqlcgen.SessionSpawnSourceWeb, Repos: []byte(`[{"name":"app","url":"https://github.com/acme/app.git","branch":null}]`),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	createTestSandbox(ctx, t, pool, session.ID)
	moveSandboxStatus(ctx, t, pool, session.ID, sqlcgen.SandboxStatusReady)
	turn, err := narvipg.NewTurnStore(pool).Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusProcessing})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	prompt := uuid.NewString()
	if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_message_id = $2 WHERE id = $1`, turn.ID, prompt); err != nil {
		t.Fatalf("stamp the turn's prompt: %v", err)
	}
	if stores, err := store.DecideTurn(ctx, turn.ID, []string{"acme/app"}); err != nil || !stores {
		t.Fatalf("DecideTurn = %v, %v", stores, err)
	}
	registry, err := sessionactor.NewRegistry(ctx, pool, timeouts, nil, nil, nil, "", nil, nil, "", nil, false,
		sessionactor.RegistryOptions{TraceKeyer: keyer, RequestStore: store})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	var down atomic.Bool
	severer := &connSeverer{next: wshub.NewSandboxHandler(registry, narvipg.NewSandboxStore(pool), wshub.NewSandboxRegistry(timeouts), timeouts)}
	router := chi.NewRouter()
	router.Get("/sessions/{sessionID}/ws", func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		severer.ServeHTTP(w, r)
	})
	var received atomic.Int64
	server := httptest.NewUnstartedServer(router)
	server.Listener = countingListener{server.Listener, &received}
	server.Start()
	t.Cleanup(server.Close)
	f := bootReadyFixture{pool: pool, sessionID: session.ID, severer: severer,
		wsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/sessions/" + session.ID.String() + "/ws?type=sandbox"}
	bridge := f.startBridge(t, bootReadyLongHeartbeat, nil)

	// send sends step's request as the pi adapter does: its segments, then
	// its manifest laying them out.
	send := func(step, body string, spans []decisiontrace.RequestSpan) {
		t.Helper()
		layout, segments, err := decisiontrace.Cut([]byte(body), spans)
		if err != nil {
			t.Fatalf("Cut: %v", err)
		}
		carried := make([]ports.RequestSegment, len(segments))
		for i, seg := range segments {
			carried[i] = ports.RequestSegment(seg)
		}
		bridge.SendRequestSegments(ctx, prompt, carried, time.Hour)
		size := int(layout.Bytes)
		m := sandboxws.StepManifest{
			Type: "step_manifest", MessageId: uuid.NewString(), SessionId: session.ID.String(), Gen: 1, StepId: step, Index: 1,
			Capture: "recorded", Segmented: true, Rebased: true, PayloadSha256: &layout.SHA256, PayloadBytes: &size,
			Entered: []sandboxws.TraceUnit{{Ordinal: 1, Kind: "turn_prompt"}}, Left: []int{}, Decision: []sandboxws.TraceAction{{Class: "respond"}},
		}
		for _, p := range layout.Parts {
			m.RequestParts = append(m.RequestParts, sandboxws.RequestPart{Sha256: p.SHA256, Bytes: int(p.Bytes), Kind: p.Kind})
		}
		if err := bridge.SendBestEffort(ctx, m); err != nil {
			t.Fatalf("SendBestEffort: %v", err)
		}
	}
	reads := func(step string) (requeststore.Read, bool) {
		read, err := store.Read(ctx, session.ID, step)
		return read, err == nil
	}
	stored := func(step, body string) {
		t.Helper()
		waitUntil(t, dispatchTestWait, func() bool {
			read, ok := reads(step)
			return ok && read.State == requeststore.ReadStored && string(read.Body) == body
		})
	}

	// The connection is live once a segment sent on it is held.
	probe := sha256.Sum256([]byte("probe"))
	waitUntil(t, dispatchTestWait, func() bool {
		bridge.SendRequestSegments(ctx, prompt, []ports.RequestSegment{{SHA256: hex.EncodeToString(probe[:]), Data: []byte("probe")}}, time.Hour)
		var n int
		return pool.QueryRow(ctx, `SELECT count(*) FROM turn_request_segments`).Scan(&n) == nil && n > 0
	})
	long := strings.Repeat("0123456789", platform.MaxRequestSegmentChunkBytes/10+1)
	first, spans := segmentedRequest("one", long)
	send("s1", first, spans)
	stored("s1", first)

	down.Store(true)
	severer.severAll()
	second, spans := segmentedRequest("one", long, "two")
	send("s2", second, spans)
	down.Store(false)
	waitUntil(t, dispatchTestWait, func() bool {
		read, ok := reads("s2")
		return ok && read.State == requeststore.ReadNotStored && read.Reason == string(requeststore.StepIncomplete)
	})

	third, spans := segmentedRequest("one", long, "two", "three")
	before := received.Load()
	send("s3", third, spans)
	stored("s3", third)
	stored("s2", second)
	if n := received.Load() - before; n > int64(len(long))/4 {
		t.Fatalf("the last step sent %d bytes, want none of the %d the store had acked", n, len(long))
	}
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE session_id = $1 AND type IN ('request_segment', 'step_manifest')`, session.ID).Scan(&events); err != nil || events != 0 {
		t.Fatalf("%d of the store's events kept as session events (%v)", events, err)
	}
}
