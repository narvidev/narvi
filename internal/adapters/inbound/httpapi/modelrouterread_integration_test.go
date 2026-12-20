//go:build integration

// Integration tests for what the model router recorded, as the session and
// turns reads serve it (technical plan §50.6): GET /api/sessions/{id}
// carries the session's decision, always present on that read and null
// when the router never considered the session; GET
// /api/sessions/{id}/turns carries each turn's record, absent when it
// recorded none.
package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

func TestSessionReads_ServeTheModelRouterRecords(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	session := rig.createSession(ctx, t)
	other := rig.createSession(ctx, t)
	_, token := rig.createAuthenticatedUser(ctx, t)

	const version = "rp-0123456789ab"
	var versionID pgtype.UUID
	if err := rig.pool.QueryRow(ctx, `INSERT INTO model_router_parameters (version, content_sha256, content) VALUES ($1, '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef', '{}') RETURNING id`, version).Scan(&versionID); err != nil {
		t.Fatalf("save a version: %v", err)
	}
	if _, err := rig.pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, parameters_id, reason, decided_at, rater_model, rating_started_at, level,
		calibrated_distribution, pick_model, pick_effort, pick_source, late)
		VALUES ($1, 'shadow', $2, 'rated', now(), 'anthropic/rater-small', now(), 'XS', '{"XS":0.9,"S":0.1,"M":0,"L":0,"XL":0}', 'anthropic/claude-fable-5', 'low', 'level', false)`,
		session.ID, versionID); err != nil {
		t.Fatalf("seed a decision: %v", err)
	}
	turns := narvipg.NewTurnStore(rig.pool)
	recorded, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusPending, Prompt: strPtrRead("a")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusPending, Prompt: strPtrRead("b")}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET router_mode = 'shadow', router_applied = false, router_reason = 'session_pick',
		router_pick_model = 'anthropic/claude-fable-5', router_pick_effort = 'low', router_parameters_id = $2, router_ran_model = 'anthropic/claude-haiku-4-5' WHERE id = $1`,
		recorded.ID, versionID); err != nil {
		t.Fatalf("seed a turn record: %v", err)
	}

	var got restdtos.Session
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+session.ID.String(), nil, &got, token); status != http.StatusOK {
		t.Fatalf("GET session status = %d, want 200", status)
	}
	r := got.Routing
	if r == nil || r.Mode != "shadow" || r.Reason == nil || r.Reason.Value != "rated" || r.Level == nil || r.Level.Value != "XS" ||
		r.PickModel == nil || *r.PickModel != "anthropic/claude-fable-5" || r.PickEffort == nil || *r.PickEffort != "low" ||
		r.Source == nil || r.Source.Value != "level" || r.ParametersVersion == nil || *r.ParametersVersion != version ||
		r.Calibrated == nil || r.Calibrated.XS != 0.9 || r.Late {
		t.Fatalf("routing = %+v, want the seeded decision", r)
	}

	// A session the router never considered: the key present, null.
	var raw map[string]json.RawMessage
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+other.ID.String(), nil, &raw, token); status != http.StatusOK {
		t.Fatalf("GET other session status = %d, want 200", status)
	}
	if v, ok := raw["routing"]; !ok || string(v) != "null" {
		t.Fatalf("routing of a session never considered = %s (present %v), want null", v, ok)
	}

	var list restdtos.ListSessionTurnsResponse
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+session.ID.String()+"/turns", nil, &list, token); status != http.StatusOK {
		t.Fatalf("GET turns status = %d, want 200", status)
	}
	if len(list.Turns) != 2 {
		t.Fatalf("%d turns, want 2", len(list.Turns))
	}
	for _, turn := range list.Turns {
		if turn.Id != recorded.ID.String() {
			if turn.Router != nil {
				t.Fatalf("a turn with no record serves router %+v, want none", turn.Router)
			}
			continue
		}
		rt := turn.Router
		if rt == nil || rt.Mode != "shadow" || rt.Applied || rt.Reason != "session_pick" || rt.PickModel == nil || *rt.PickModel != "anthropic/claude-fable-5" ||
			rt.ParametersVersion == nil || *rt.ParametersVersion != version || rt.RanModel == nil || *rt.RanModel != "anthropic/claude-haiku-4-5" {
			t.Fatalf("router = %+v, want the seeded record with its version's name", rt)
		}
	}
}

func strPtrRead(s string) *string { return &s }
