//go:build integration

package wshub_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestSandboxHandler_ActorUnavailable_503WithRetryAfter (T6) proves the
// sandbox handshake answers a replica that cannot hydrate the session's
// actor in time -- its query pool saturated for the whole
// ActorHydrateTimeout -- with 503 and Retry-After set to that bound in
// whole seconds, rounded up: a status the agent's reconnect loop already
// retries, never the 500 it reserves for a real failure. The Registry runs
// on its own one-connection pool, held by the test; the sandbox row is read
// through the shared pool, so every step before the actor's is reached.
func TestSandboxHandler_ActorUnavailable_503WithRetryAfter(t *testing.T) {
	ctx := context.Background()
	shared, connStr := IntegrationTestPoolAndConnStr(t)
	sessionID := createTestSession(ctx, t, shared)
	createTestSandbox(ctx, t, shared, sessionID)

	saturated, err := narvipg.NewPoolWithMaxConns(ctx, connStr, 1)
	if err != nil {
		t.Fatalf("NewPoolWithMaxConns: %v", err)
	}
	t.Cleanup(saturated.Close)
	held, err := saturated.Acquire(ctx)
	if err != nil {
		t.Fatalf("hold the registry pool's only connection: %v", err)
	}
	t.Cleanup(held.Release)

	timeouts := platform.DefaultTimeouts()
	timeouts.ActorHydrateTimeout = 1100 * time.Millisecond // 1.1s: Retry-After rounds up to 2
	registry, err := sessionactor.NewRegistry(ctx, saturated, timeouts, nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })

	server, wsURL := newTestServer(registry, narvipg.NewSandboxStore(shared), timeouts)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http"+wsURL[len("ws"):]+"/sessions/"+sessionID.String()+"/ws?type=sandbox", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	for k, v := range baseHeaders() {
		req.Header.Set(k, v)
	}
	var resp *http.Response
	metrictest.Moved(t, "sandbox_ws_rejected_total", metrictest.Attrs{"reason": "actor_unavailable"}, func() {
		resp, err = http.DefaultClient.Do(req)
	})
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d (the actor could not be hydrated within ActorHydrateTimeout)", resp.StatusCode, http.StatusServiceUnavailable)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want \"2\" (ActorHydrateTimeout 1.1s in whole seconds, rounded up)", got)
	}
}

// TestSandboxHandler_ActorNotTaken_IsCounted: a sandbox whose session
// another replica holds is told to come back, and one whose handshake could
// not be checked, at its row or at its actor, that it failed; each is
// counted under its own reason.
func TestSandboxHandler_ActorNotTaken_IsCounted(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	createTestSandbox(ctx, t, pool, sessionID)
	timeouts := platform.DefaultTimeouts()
	newRegistry := func() *sessionactor.Registry {
		registry, err := sessionactor.NewRegistry(ctx, pool, timeouts, nil, nil, nil, "", nil, nil, "", nil, false)
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		t.Cleanup(func() { _ = registry.Shutdown() })
		return registry
	}
	holder := newRegistry()
	if _, err := holder.GetOrSpawn(ctx, sessionID); err != nil {
		t.Fatalf("hold the session's actor: %v", err)
	}
	// A session whose actor cannot take its epoch: the write itself fails.
	broken := createTestSession(ctx, t, pool)
	createTestSandbox(ctx, t, pool, broken)
	if _, err := pool.Exec(ctx, `
CREATE FUNCTION refuse_epoch_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no epoch'; END $$;
CREATE TRIGGER refuse_epoch_test BEFORE UPDATE ON sessions FOR EACH ROW WHEN (OLD.id = '`+broken.String()+`') EXECUTE FUNCTION refuse_epoch_test();`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DROP TRIGGER refuse_epoch_test ON sessions; DROP FUNCTION refuse_epoch_test();`)
	})
	unreachable, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	unreachable.Close()

	for _, tc := range []struct {
		name       string
		session    pgtype.UUID
		registry   *sessionactor.Registry
		sandboxes  *narvipg.SandboxStore
		wantStatus int
		wantReason string
	}{
		{"another replica holds it", sessionID, newRegistry(), narvipg.NewSandboxStore(pool), http.StatusServiceUnavailable, "actor_elsewhere"},
		{"its sandbox cannot be read", sessionID, holder, narvipg.NewSandboxStore(unreachable), http.StatusInternalServerError, "error"},
		{"its actor cannot start", broken, holder, narvipg.NewSandboxStore(pool), http.StatusInternalServerError, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, wsURL := newTestServer(tc.registry, tc.sandboxes, timeouts)
			t.Cleanup(server.Close)
			var got int
			metrictest.Moved(t, "sandbox_ws_rejected_total", metrictest.Attrs{"reason": tc.wantReason}, func() {
				got = doHandshake(t, wsURL, "/sessions/"+tc.session.String()+"/ws", "type=sandbox", baseHeaders())
			})
			if got != tc.wantStatus {
				t.Errorf("status = %d, want %d", got, tc.wantStatus)
			}
		})
	}
}
