//go:build integration

// This file is GET /api/sessions/{sessionID}/turns (technical plan §45.3,
// docs/DECISIONS.md decisions 11 and 17) on the router Build returns, by
// cookie: each turn's runtime, read after its session has ended, as the
// dispatch write recorded it (internal/app/sessionactor's
// TestListSessionTurns_ReadsWhatTheDispatchWrote proves the actor's own
// dispatch writes those columns), the order, the bound, and the gate --
// GetSession's own.
package controlplane

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// createTurnsReadSession creates a session on runtime for createdBy through
// the store every creation path uses, with the offer the deployment has.
func createTurnsReadSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, offer agentruntime.Offer, runtime agentruntime.Name, createdBy pgtype.UUID) pgtype.UUID {
	t.Helper()
	created, err := narvipg.NewSessionStore(pool).WithRuntimeOffer(offer).Create(ctx, sqlcgen.CreateSessionParams{
		SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: createdBy, AgentRuntime: string(runtime),
		Repos: []byte(`[{"name":"widgets","url":"https://github.com/acme/widgets","branch":null}]`),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return created.ID
}

// endedTurn creates a turn of sessionID naming model ("" for none) and
// ends it with status through the write production uses
// (UpdateTurnStatus), dispatched with messageID and, when runtime is not
// "", the runtime and version the dispatch write stamps; a turn with no
// messageID is ended as the dispatch gate's refusal ends one, writing its
// status and completion alone.
func endedTurn(ctx context.Context, t *testing.T, turns *narvipg.TurnStore, sessionID pgtype.UUID, model, messageID, runtime, version string, status sqlcgen.TurnStatus) sqlcgen.Turn {
	t.Helper()
	params := sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending}
	if model != "" {
		params.ModelID = &model
	}
	created, err := turns.Create(ctx, params)
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	end := sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: status, CompletedAt: now}
	if messageID != "" {
		end.DispatchedAt, end.DispatchedMessageID = now, &messageID
		if runtime != "" {
			end.RuntimeName, end.RuntimeVersion = &runtime, &version
		}
	}
	ended, err := turns.UpdateStatus(ctx, end)
	if err != nil {
		t.Fatalf("end turn: %v", err)
	}
	return ended
}

// turnsReadOffer is the offer of a deployment whose default is OpenCode,
// offering pi with model as its default model.
func turnsReadOffer(t *testing.T, model string) agentruntime.Offer {
	t.Helper()
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	offer, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode},
		agentruntime.Pi:       {Capabilities: pi, DefaultModel: model},
	})
	if err != nil {
		t.Fatal(err)
	}
	return offer
}

// newestTurnIDs is the ids of sessionID's newest n turns, oldest first: by
// created_at, a tie broken by id, compared as Postgres compares a uuid
// (its 16 bytes in order). Read whole and ordered here, apart from the
// query under test.
func newestTurnIDs(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, n int) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT id, created_at FROM turns WHERE session_id = $1`, sessionID)
	if err != nil {
		t.Fatalf("read turns: %v", err)
	}
	defer rows.Close()
	type key struct {
		id pgtype.UUID
		at time.Time
	}
	var all []key
	for rows.Next() {
		var k key
		var at pgtype.Timestamptz
		if err := rows.Scan(&k.id, &at); err != nil {
			t.Fatalf("scan turn: %v", err)
		}
		k.at = at.Time
		all = append(all, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read turns: %v", err)
	}
	slices.SortFunc(all, func(a, b key) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return bytes.Compare(a.id.Bytes[:], b.id.Bytes[:])
	})
	if len(all) > n {
		all = all[len(all)-n:]
	}
	ids := make([]string, len(all))
	for i, k := range all {
		ids[i] = k.id.String()
	}
	return ids
}

// TestListSessionTurns_RuntimeReadableAfterTheFact is the runtime choice's
// exit E3 (technical plan §45.3): in a pi session since ended, a turn
// dispatched on pi reads pi and its pinned version, a turn refused at
// dispatch reads null for every dispatch column, and a turn dispatched
// before migration 000190 reads a null runtime, never one reconstructed;
// the turns come oldest first; past platform.MaxTurnsListed the newest are
// served, with truncated set; and the read refuses exactly what GET
// /api/sessions/{sessionID} refuses.
func TestListSessionTurns_RuntimeReadableAfterTheFact(t *testing.T) {
	setRequiredEnv(t)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	ctx := context.Background()
	const piModel = "anthropic/claude-haiku-4-5"
	app := buildAutomationRuntimeApp(t, pool, map[string]string{"NARVI_PI_DEFAULT_MODEL": piModel})
	admin, adminCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleAdmin)
	_, viewerCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleViewer)
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}

	offer := turnsReadOffer(t, piModel)
	turns := narvipg.NewTurnStore(pool)
	sessionID := createTurnsReadSession(ctx, t, pool, offer, agentruntime.Pi, admin.ID)
	old := endedTurn(ctx, t, turns, sessionID, "", "pre-000190-prompt", "", "", sqlcgen.TurnStatusCompleted)
	refused := endedTurn(ctx, t, turns, sessionID, "anthropic/claude-nonexistent-9", "", "", "", sqlcgen.TurnStatusFailed)
	dispatched := endedTurn(ctx, t, turns, sessionID, piModel, "b0c8a1f2-0d1e-4f5a-8b9c-7d6e5f4a3b2c", "pi", pin.PiVersion, sqlcgen.TurnStatusCompleted)
	if _, err := narvipg.NewSessionStore(pool).UpdateStatus(ctx, sqlcgen.UpdateSessionStatusParams{ID: sessionID, Status: sqlcgen.SessionStatusCompleted}); err != nil {
		t.Fatalf("end the session: %v", err)
	}
	path := "/api/sessions/" + sessionID.String() + "/turns"

	t.Run("after_the_fact", func(t *testing.T) {
		status, got := serveJSON(t, app.Router, http.MethodGet, path, "", adminCookie)
		if status != http.StatusOK {
			t.Fatalf("status %d body %v, want 200", status, got)
		}
		listed, _ := got["turns"].([]any)
		if len(listed) != 3 || got["truncated"] != false {
			t.Fatalf("turns %v truncated %v, want 3 turns, not truncated", listed, got["truncated"])
		}
		for i, tc := range []struct {
			name string
			id   pgtype.UUID
			want map[string]any
		}{
			{"pre_000190", old.ID, map[string]any{"status": "completed", "dispatchedMessageId": "pre-000190-prompt", "modelId": nil, "effort": nil, "planMode": false, "runtimeName": nil, "runtimeVersion": nil}},
			{"refused", refused.ID, map[string]any{"status": "failed", "dispatchedAt": nil, "dispatchedMessageId": nil, "modelId": "anthropic/claude-nonexistent-9", "runtimeName": nil, "runtimeVersion": nil}},
			{"dispatched_on_pi", dispatched.ID, map[string]any{"status": "completed", "dispatchedMessageId": "b0c8a1f2-0d1e-4f5a-8b9c-7d6e5f4a3b2c", "modelId": piModel, "runtimeName": "pi", "runtimeVersion": pin.PiVersion}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				turn, _ := listed[i].(map[string]any)
				if turn["id"] != tc.id.String() {
					t.Fatalf("turn %d is %v, want %s (oldest first)", i, turn["id"], tc.id.String())
				}
				for key, want := range tc.want {
					if value, present := turn[key]; !present || value != want {
						t.Fatalf("%s = %v (present %v), want %v", key, value, present, want)
					}
				}
				if tc.name != "refused" && turn["dispatchedAt"] == nil {
					t.Fatalf("dispatchedAt null on a dispatched turn")
				}
			})
		}
	})

	// The bound: past MaxTurnsListed the newest turns are served, oldest
	// first, and truncated says some were left out; a session of exactly
	// MaxTurnsListed turns is served whole. Turns one transaction creates
	// share its now(), so "newest" breaks a tie on created_at by id: the
	// oldest turns here share one created_at, and the cut falls among them.
	// MUTATION TEST: order the query's inner subquery ascending, drop its
	// "id DESC" tie-break, or compute truncated as len(rows) >= limit, and
	// re-run -- the served turns, or truncated, are wrong.
	t.Run("bound", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			total, tied   int
			wantTruncated bool
		}{
			{name: "past_the_bound", total: platform.MaxTurnsListed + 10, tied: 20, wantTruncated: true},
			{name: "at_the_bound", total: platform.MaxTurnsListed, tied: 20, wantTruncated: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				long := createTurnsReadSession(ctx, t, pool, offer, agentruntime.Pi, admin.ID)
				base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
				// The first `tied` turns at base, the rest one second apart after it.
				if _, err := pool.Exec(ctx, `INSERT INTO turns (session_id, status, created_at)
					SELECT $1, 'completed', $2::timestamptz + make_interval(secs => CASE WHEN i < $3::int THEN 0 ELSE i END)
					FROM generate_series(0, $4::int - 1) AS i`,
					long, base, tc.tied, tc.total); err != nil {
					t.Fatalf("insert %d turns: %v", tc.total, err)
				}
				want := newestTurnIDs(ctx, t, pool, long, platform.MaxTurnsListed)

				status, got := serveJSON(t, app.Router, http.MethodGet, "/api/sessions/"+long.String()+"/turns", "", adminCookie)
				if status != http.StatusOK {
					t.Fatalf("status %d, want 200", status)
				}
				listed, _ := got["turns"].([]any)
				served := make([]string, len(listed))
				for i, raw := range listed {
					turn, _ := raw.(map[string]any)
					served[i], _ = turn["id"].(string)
				}
				if got["truncated"] != tc.wantTruncated {
					t.Fatalf("truncated %v, want %v", got["truncated"], tc.wantTruncated)
				}
				if len(served) != len(want) {
					t.Fatalf("%d turns served, want %d", len(served), len(want))
				}
				for i := range want {
					if served[i] != want[i] {
						t.Fatalf("turn %d served is %s, want %s: the newest %d by created_at then id, oldest first", i, served[i], want[i], len(want))
					}
				}
			})
		}
	})

	// The gate is GET /api/sessions/{sessionID}'s: the read answers what
	// that route answers, for each caller.
	t.Run("gate", func(t *testing.T) {
		unknown := "/api/sessions/" + fmt.Sprintf("%08x-0000-4000-8000-000000000000", 211)
		for _, tc := range []struct {
			name, session, cookie string
			want                  int
		}{
			{"unauthenticated", "/api/sessions/" + sessionID.String(), "not-a-session", http.StatusUnauthorized},
			{"unknown_session", unknown, adminCookie, http.StatusNotFound},
			{"malformed_id", "/api/sessions/not-a-uuid", adminCookie, http.StatusBadRequest},
			{"viewer_not_a_participant", "/api/sessions/" + sessionID.String(), viewerCookie, http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sessionStatus, _ := serveJSON(t, app.Router, http.MethodGet, tc.session, "", tc.cookie)
				turnsStatus, _ := serveJSON(t, app.Router, http.MethodGet, tc.session+"/turns", "", tc.cookie)
				if turnsStatus != tc.want || sessionStatus != tc.want {
					t.Fatalf("turns %d, session %d; want both %d", turnsStatus, sessionStatus, tc.want)
				}
			})
		}
	})
}
