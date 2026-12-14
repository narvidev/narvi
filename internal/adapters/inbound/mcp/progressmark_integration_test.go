//go:build integration

package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// progressMarkEpoch is the instant a test rewinds a session's mark to.
var progressMarkEpoch = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// TestProgressMark_MCPGrantIsNotAResumption: a turn an MCP client drives is
// bounded like an automatic one and is never a person's resumption (the
// owner's answer of 2026-12-14, technical plan §40.3's amendment): a
// prompt, a request for a plan's next version and a plan approval made
// through an MCP grant each create their turn and leave the session's mark
// where it was. (There is no MCP tool that decides a workflow step.)
func TestProgressMark_MCPGrantIsNotAResumption(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		tool     string
		withPlan bool
		args     func(sessionID, planID string) string
	}{
		{name: "a prompt", tool: "narvi_send_prompt", args: func(s, _ string) string {
			return fmt.Sprintf(`{"sessionId":%q,"prompt":"go on with the change"}`, s)
		}},
		{name: "a request for the plan's next version", tool: "narvi_request_plan_revision", withPlan: true, args: func(s, _ string) string {
			return fmt.Sprintf(`{"sessionId":%q,"feedback":"split the second step"}`, s)
		}},
		{name: "a plan approval", tool: "narvi_approve_plan", withPlan: true, args: func(s, p string) string {
			return fmt.Sprintf(`{"sessionId":%q,"planId":%q}`, s, p)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newMCPTestRig(t)
			user, _ := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)
			session := createSessionForUser(ctx, t, rig, user.ID)
			bearer := mintMCPToken(ctx, t, rig, user.ID, []string{"mcp:read", "mcp:write"})
			var planID string
			if tc.withPlan {
				producing, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted, PlanMode: true})
				if err != nil {
					t.Fatalf("seed the plan's turn: %v", err)
				}
				plan, err := narvipg.NewPlanStore(rig.pool).Create(ctx, sqlcgen.CreatePlanParams{SessionID: session.ID, TurnID: producing.ID, Version: 1, Status: sqlcgen.PlanStatusAwaitingApproval})
				if err != nil {
					t.Fatalf("seed an awaiting plan: %v", err)
				}
				planID = plan.ID.String()
			}
			if _, err := rig.pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = $2, progress_observed_kind = 'session_started' WHERE id = $1`, session.ID, progressMarkEpoch); err != nil {
				t.Fatal(err)
			}
			turnsBefore := countTurns(ctx, t, rig, session.ID)

			status, env := rig.callTool(t, tc.tool, tc.args(session.ID.String(), planID), bearer)
			if status != http.StatusOK || env.Result == nil || env.Result.IsError {
				t.Fatalf("%s: status %d, result %+v; want it to succeed", tc.tool, status, env.Result)
			}
			if n := countTurns(ctx, t, rig, session.ID); n != turnsBefore+1 {
				t.Fatalf("turns = %d, want the one %s queued", n, tc.tool)
			}
			var at time.Time
			var kind *string
			if err := rig.pool.QueryRow(ctx, `SELECT progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, session.ID).Scan(&at, &kind); err != nil {
				t.Fatal(err)
			}
			if !at.Equal(progressMarkEpoch) || kind == nil || *kind != "session_started" {
				t.Fatalf("after %s through an MCP grant: mark %v %v, want it unmoved: an MCP call is never a resumption", tc.tool, at, kind)
			}
		})
	}
}

func countTurns(ctx context.Context, t *testing.T, rig *mcpTestRig, sessionID pgtype.UUID) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM turns WHERE session_id = $1`, sessionID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
