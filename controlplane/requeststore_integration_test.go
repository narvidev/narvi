//go:build integration

package controlplane

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/platform"
)

// TestBuild_SessionActorsHoldTheRequestStore proves Build hands the request
// store (technical plan §52.4) to the session actors it builds: a
// request_segment sent to an actor of the built registry, on a turn that
// stores, is held by the turn. Without it every turn would silently store
// nothing.
func TestBuild_SessionActorsHoldTheRequestStore(t *testing.T) {
	setRequiredEnv(t)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	t.Setenv("NARVI_TRACE_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	cfg, err := platform.Load()
	if err != nil {
		t.Fatalf("platform.Load: %v", err)
	}
	ctx := context.Background()
	app, err := Build(ctx, cfg, pool)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { _ = app.registry.Shutdown() })

	session, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
	if err != nil {
		t.Fatalf("create the session: %v", err)
	}
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, session.ID); err != nil {
		t.Fatalf("create the sandbox: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO repo_settings (repo_full_name, request_store_enabled) VALUES ('acme/app', true)`); err != nil {
		t.Fatalf("turn the repository's store on: %v", err)
	}
	prompt := uuid.NewString()
	var turnID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO turns (session_id, status, prompt, dispatched_message_id, request_store, request_store_repos)
		VALUES ($1, 'processing', 'x', $2, true, '{acme/app}') RETURNING id`, session.ID, prompt).Scan(&turnID); err != nil {
		t.Fatalf("insert a storing turn: %v", err)
	}

	actor, err := app.registry.GetOrSpawn(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	id := uuid.NewString()
	raw, err := json.Marshal(map[string]any{
		"type": "request_segment", "messageId": id, "sessionId": session.ID.String(), "gen": 1, "promptMessageId": prompt,
		"sha256": "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", // "hello"
		"chunk":  0, "chunks": 1, "data": base64.StdEncoding.EncodeToString([]byte("hello")),
	})
	if err != nil {
		t.Fatal(err)
	}
	reply := make(chan sessionactor.SandboxEventOutcome, 1)
	if err := actor.Send(ctx, sessionactor.SandboxEvent{Type: "request_segment", Gen: 1, MessageID: id, Raw: raw, Reply: reply}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	waitFor(t, 10*time.Second, "the turn to hold the segment sent to its session's actor", func() bool {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, turnID).Scan(&n); err != nil {
			t.Fatalf("count the turn's segments: %v", err)
		}
		return n == 1
	})
}
