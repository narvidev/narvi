//go:build integration

package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// TestParity_ListSessions_CarriesEachSessionsActivity pins the MCP twin of
// the sessions list carrying each session's activity (technical plan
// §43.20, §43): narvi_list_sessions returns, on every row, the activity,
// awaiting.kind and lastRun GET /api/sessions returns that user for the same
// session, which are the status route's answer for it, its structured
// content equal to the REST body. Turns are written through the store, so
// no session actor starts.
func TestParity_ListSessions_CarriesEachSessionsActivity(t *testing.T) {
	ctx := context.Background()
	rig := newMCPTestRig(t)
	plans := narvipg.NewPlanStore(rig.pool)
	owner, cookie := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)
	bearer := mintMCPToken(ctx, t, rig, owner.ID, []string{"mcp:read"})

	turnTo := func(session pgtype.UUID, planMode bool, triggers ...turn.Trigger) pgtype.UUID {
		t.Helper()
		row, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session, Status: sqlcgen.TurnStatusPending, PlanMode: planMode})
		if err != nil {
			t.Fatalf("create turn: %v", err)
		}
		state := turn.StatePending
		for _, trig := range triggers {
			to, err := turn.Transition(state, trig)
			if err != nil {
				t.Fatalf("turn.Transition(%s, %s): %v", state, trig, err)
			}
			arg := sqlcgen.UpdateTurnStatusParams{ID: row.ID, Status: sqlcgen.TurnStatus(to)}
			now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
			if to == turn.StateDispatched {
				arg.DispatchedAt = now
			}
			if turn.IsTerminal(to) {
				arg.CompletedAt = now
			}
			if _, err := rig.turns.UpdateStatus(ctx, arg); err != nil {
				t.Fatalf("persist turn %s -> %s: %v", state, to, err)
			}
			state = to
		}
		return row.ID
	}
	derive := func(session pgtype.UUID, status sqlcgen.SessionStatus, reason *sqlcgen.SessionFailureReason) {
		t.Helper()
		if _, err := rig.sessions.UpdateStatus(ctx, sqlcgen.UpdateSessionStatusParams{ID: session, Status: status, FailureReason: reason}); err != nil {
			t.Fatalf("derive the session's status: %v", err)
		}
	}
	timeout := sqlcgen.SessionFailureReasonTimeout

	cases := []struct {
		name string
		seed func(session pgtype.UUID)
		want string
	}{
		{
			name: "a first turn running",
			seed: func(s pgtype.UUID) { turnTo(s, false, turn.TriggerDispatch, turn.TriggerStartProcessing) },
			want: `{"activity":"running","awaiting":null,"lastRun":null}`,
		},
		{
			name: "a plan awaiting approval after its turn completed",
			seed: func(s pgtype.UUID) {
				planTurn := turnTo(s, true, turn.TriggerDispatch, turn.TriggerStartProcessing, turn.TriggerComplete)
				if _, err := plans.Create(ctx, sqlcgen.CreatePlanParams{SessionID: s, TurnID: planTurn, Version: 1, Status: sqlcgen.PlanStatusAwaitingApproval}); err != nil {
					t.Fatalf("create plan: %v", err)
				}
				derive(s, sqlcgen.SessionStatusCompleted, nil)
			},
			want: `{"activity":"awaiting_approval","awaiting":{"kind":"plan"},"lastRun":{"failureReason":null,"outcome":"completed"}}`,
		},
		{
			name: "a failed last run with its reason",
			seed: func(s pgtype.UUID) {
				turnTo(s, false, turn.TriggerDispatch, turn.TriggerStartProcessing, turn.TriggerTimeout)
				derive(s, sqlcgen.SessionStatusFailed, &timeout)
			},
			want: `{"activity":"finished","awaiting":null,"lastRun":{"failureReason":"timeout","outcome":"failed"}}`,
		},
		{
			name: "a session with no turn",
			seed: func(pgtype.UUID) {},
			want: `{"activity":"idle","awaiting":null,"lastRun":null}`,
		},
	}
	ids := make([]string, len(cases))
	for i, tc := range cases {
		session := createSessionForUser(ctx, t, rig, owner.ID)
		tc.seed(session.ID)
		ids[i] = session.ID.String()
	}

	var restBody json.RawMessage
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions", nil, &restBody, cookie); status != http.StatusOK {
		t.Fatalf("REST GET /api/sessions = %d, want 200", status)
	}
	status, env := rig.callTool(t, "narvi_list_sessions", `{}`, bearer)
	if status != http.StatusOK || env.Result == nil || env.Result.IsError {
		t.Fatalf("MCP narvi_list_sessions = %d %+v, want a successful result", status, env.Result)
	}
	assertCanonicalJSONEqual(t, "narvi_list_sessions", restBody, env.Result.StructuredContent)

	activities := func(side string, body json.RawMessage) map[string]string {
		t.Helper()
		var list struct {
			Sessions []struct {
				ID       string          `json:"id"`
				Activity json.RawMessage `json:"activity"`
			} `json:"sessions"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			t.Fatalf("%s: decode %s: %v", side, body, err)
		}
		out := map[string]string{}
		for _, row := range list.Sessions {
			var v any
			if err := json.Unmarshal(row.Activity, &v); err != nil {
				t.Fatalf("%s: session %s's activity %s: %v", side, row.ID, row.Activity, err)
			}
			canon, _ := json.Marshal(v)
			out[row.ID] = string(canon)
		}
		return out
	}
	rest, mcp := activities("REST", restBody), activities("MCP", env.Result.StructuredContent)
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rest[ids[i]] != tc.want || mcp[ids[i]] != tc.want {
				t.Fatalf("REST %s, MCP %s, want %s", rest[ids[i]], mcp[ids[i]], tc.want)
			}
			var statusBody struct {
				Activity string `json:"activity"`
				Awaiting *struct {
					Kind string `json:"kind"`
				} `json:"awaiting"`
				LastRun *struct {
					Outcome       string  `json:"outcome"`
					FailureReason *string `json:"failureReason"`
				} `json:"lastRun"`
			}
			if code := rig.doJSON(t, http.MethodGet, "/api/sessions/"+ids[i]+"/status", nil, &statusBody, cookie); code != http.StatusOK {
				t.Fatalf("GET status = %d", code)
			}
			chip := map[string]any{"activity": statusBody.Activity, "awaiting": nil, "lastRun": nil}
			if statusBody.Awaiting != nil {
				chip["awaiting"] = map[string]any{"kind": statusBody.Awaiting.Kind}
			}
			if statusBody.LastRun != nil {
				chip["lastRun"] = map[string]any{"outcome": statusBody.LastRun.Outcome, "failureReason": statusBody.LastRun.FailureReason}
			}
			canon, _ := json.Marshal(chip)
			if string(canon) != mcp[ids[i]] {
				t.Fatalf("narvi_list_sessions says %s, the status route %s", mcp[ids[i]], canon)
			}
		})
	}

	// narvi_get_session, which shares the Session definition, leaves the
	// key out.
	status, env = rig.callTool(t, "narvi_get_session", fmt.Sprintf(`{"sessionId":%q}`, ids[0]), bearer)
	if status != http.StatusOK || env.Result == nil || env.Result.IsError {
		t.Fatalf("MCP narvi_get_session = %d %+v, want a successful result", status, env.Result)
	}
	var single map[string]json.RawMessage
	if err := json.Unmarshal(env.Result.StructuredContent, &single); err != nil {
		t.Fatal(err)
	}
	if raw, present := single["activity"]; present {
		t.Fatalf("narvi_get_session carries an activity key: %s", raw)
	}
}
