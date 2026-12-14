//go:build integration

package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/platform"
)

// TestMCPPrompt_NoProgress_IsErrorWithTheText: a turn an MCP client drives
// is bounded like an automatic one (the owner, 2026-12-14): past the
// session's no-progress budget, narvi_send_prompt is a tool error carrying
// the refusal's own text and creates no turn, and it is no resumption --
// asked again, it is refused again. The same person's prompt through the
// web surface is a person's act: admitted, it opens a new window, after
// which the MCP prompt is admitted too.
func TestMCPPrompt_NoProgress_IsErrorWithTheText(t *testing.T) {
	ctx := context.Background()
	rig := newMCPTestRig(t)
	user, cookie := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)
	session := createSessionForUser(ctx, t, rig, user.ID)
	bearer := mintMCPToken(ctx, t, rig, user.ID, []string{"mcp:read", "mcp:write"})
	if _, err := rig.pool.Exec(ctx, `INSERT INTO turns (session_id, status, dispatched_at, completed_at, cost_usd) VALUES ($1, 'completed', now(), now(), 50)`, session.ID); err != nil {
		t.Fatalf("store the window's spend: %v", err)
	}
	facts, err := narvipg.NewSessionGuardStore(rig.pool).Facts(ctx, session.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, refusal := sessionguard.Decide(facts, sessionguard.OriginAutomatic, platform.DefaultTimeouts().NoProgressBudget())
	if refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
		t.Fatalf("the session: %v, want past its no-progress budget", refusal)
	}
	countTurns := func() int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM turns WHERE session_id = $1`, session.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for i := 0; i < 2; i++ {
		status, env := rig.callTool(t, "narvi_send_prompt", fmt.Sprintf(`{"sessionId":%q,"prompt":"keep going"}`, session.ID.String()), bearer)
		if status != http.StatusOK || env.Result == nil || !env.Result.IsError || len(env.Result.Content) != 1 || env.Result.Content[0].Text != sessionguard.Text(*refusal) {
			t.Fatalf("narvi_send_prompt #%d: status %d, result %+v; want a tool error carrying the no-progress refusal's text", i+1, status, env.Result)
		}
	}
	if n := countTurns(); n != 1 {
		t.Fatalf("turns = %d, want the spend's alone: an MCP prompt past the budget creates none", n)
	}
	var warnings int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND message_id = $2`, session.ID, turnguard.WarningMessageID(*refusal)).Scan(&warnings); err != nil {
		t.Fatal(err)
	}
	if warnings != 1 {
		t.Fatalf("warnings at the crossing's id = %d, want 1: two MCP prompts are one crossing, no resumption between them", warnings)
	}

	var created struct {
		ID string `json:"id"`
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", []byte(`{"prompt":"keep going","modelId":null,"effort":null,"planMode":false}`), &created, cookie); status != http.StatusCreated {
		t.Fatalf("the person's own prompt: %d, want 201: a person's act is never refused by the budget", status)
	}
	// The person's turn runs and ends, as it would once dispatched.
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', dispatched_at = now(), completed_at = now() WHERE id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	status, env := rig.callTool(t, "narvi_send_prompt", fmt.Sprintf(`{"sessionId":%q,"prompt":"and then this"}`, session.ID.String()), bearer)
	if status != http.StatusOK || env.Result == nil || env.Result.IsError {
		t.Fatalf("narvi_send_prompt after the person's act: status %d, result %+v; want admitted in the new window", status, env.Result)
	}
	if n := countTurns(); n != 3 {
		t.Fatalf("turns = %d, want the person's and the MCP prompt's beside the spend's", n)
	}
}
