//go:build integration

package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestCreateSessionTool_UnreadableRepositoryRefusedAsREST pins §31.4's
// access check through narvi_create_session: the tool reaches POST
// /api/sessions' own handler, so a repository the user's GitHub account
// cannot read is refused with the route's one body -- the same whether
// the deployment knows the repository or not -- as isError, and nothing
// is started. The rig's default configuration (every user has a GitHub
// token, every other repository is readable) is what the parity suite's
// creates already run on.
func TestCreateSessionTool_UnreadableRepositoryRefusedAsREST(t *testing.T) {
	ctx := context.Background()
	rig := newMCPTestRig(t)
	user, cookie := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)
	bearer := mintMCPToken(ctx, t, rig, user.ID, []string{"mcp:read", "mcp:write"})
	const fullName = "acme/" + unreadableRepoPrefix + "widgets"
	const want = "repository not available to you: " + fullName

	for i, tc := range []struct {
		name  string
		known bool
	}{{"unknown to this deployment", false}, {"known to this deployment", true}} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.known {
				if err := rig.prSessions.EnsureRow(ctx, fullName, 1); err != nil {
					t.Fatal(err)
				}
			}
			mcpKey := fmt.Sprintf("1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c%02d", i)
			restKey := fmt.Sprintf("9f8e7d6c-5b4a-4c3d-9e2f-1a0b9c8d7e%02d", i)
			arguments := fmt.Sprintf(`{"prompt":"look around","repos":[{"name":"widgets","url":"https://github.com/%s"}],"idempotencyKey":%q}`, fullName, mcpKey)
			status, env := rig.callTool(t, "narvi_create_session", arguments, bearer)
			if status != http.StatusOK || env.Result == nil || !env.Result.IsError || len(env.Result.Content) != 1 || env.Result.Content[0].Text != want {
				t.Fatalf("narvi_create_session: status %d result %+v, want isError %q", status, env.Result, want)
			}

			restRequest := fmt.Sprintf(`{"spawnSource":"web","title":null,"prompt":"look around","repos":[{"name":"widgets","url":"https://github.com/%s","branch":null}],"modelId":null,"effort":null,"planMode":false,"idempotencyKey":%q}`, fullName, restKey)
			var restBody json.RawMessage
			restStatus := rig.doJSON(t, http.MethodPost, "/api/sessions", []byte(restRequest), &restBody, cookie)
			var restErr struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(restBody, &restErr)
			if restStatus != http.StatusForbidden || restErr.Error != want {
				t.Fatalf("POST /api/sessions: %d %s, want 403 %q", restStatus, restBody, want)
			}
		})
	}

	var sessions int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE created_by = $1`, user.ID).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Fatalf("the refused creates wrote %d sessions, want none", sessions)
	}
}
