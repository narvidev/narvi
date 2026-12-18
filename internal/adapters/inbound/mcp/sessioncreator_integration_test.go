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

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestParity_GetSession_NamesTheCreator pins the MCP twin of the session
// read naming its creator (technical plan §13.3, §43): narvi_get_session
// returns, to every role, the same creator GET /api/sessions/{sessionID}
// returns that user for the same session -- the creator's user id and
// display name, or null, the key present, for a session no person started
// and for one whose creator was deleted -- its structured content equal to
// the REST body.
func TestParity_GetSession_NamesTheCreator(t *testing.T) {
	ctx := context.Background()
	rig := newMCPTestRig(t)

	person := func(name string) sqlcgen.User {
		t.Helper()
		user, err := rig.users.Create(ctx, sqlcgen.CreateUserParams{
			PrimaryEmail: fmt.Sprintf("mcp-creator-%d@example.com", time.Now().UnixNano()), DisplayName: name, Role: sqlcgen.UserRoleMember,
		})
		if err != nil {
			t.Fatalf("create user %q: %v", name, err)
		}
		return user
	}
	creator, deleted := person("Ada Lovelace"), person("Alan Turing")
	named := createSessionForUser(ctx, t, rig, creator.ID)
	unnamed := createSessionForUser(ctx, t, rig, pgtype.UUID{})
	orphaned := createSessionForUser(ctx, t, rig, deleted.ID)
	if _, err := rig.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, deleted.ID); err != nil {
		t.Fatalf("delete the creator: %v", err)
	}

	cases := []struct {
		name    string
		session sqlcgen.Session
		want    string // the creator as JSON
	}{
		{name: "a person's session", session: named, want: fmt.Sprintf(`{"displayName":"Ada Lovelace","userId":%q}`, creator.ID.String())},
		{name: "a session no person started", session: unnamed, want: "null"},
		{name: "a session whose creator was deleted", session: orphaned, want: "null"},
	}
	for _, role := range []sqlcgen.UserRole{sqlcgen.UserRoleAdmin, sqlcgen.UserRoleMaintainer, sqlcgen.UserRoleMember, sqlcgen.UserRoleViewer} {
		reader, cookie := createUserWithRole(ctx, t, rig, role)
		bearer := mintMCPToken(ctx, t, rig, reader.ID, []string{"mcp:read"})
		for _, tc := range cases {
			t.Run(string(role)+"/"+tc.name, func(t *testing.T) {
				id := tc.session.ID.String()
				var restBody json.RawMessage
				if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+id, nil, &restBody, cookie); status != http.StatusOK {
					t.Fatalf("REST GET /api/sessions/%s = %d, want 200", id, status)
				}
				status, env := rig.callTool(t, "narvi_get_session", fmt.Sprintf(`{"sessionId":%q}`, id), bearer)
				if status != http.StatusOK || env.Result == nil || env.Result.IsError {
					t.Fatalf("MCP narvi_get_session = %d %+v, want a successful result", status, env.Result)
				}
				for _, side := range []struct {
					name string
					body json.RawMessage
				}{{"REST", restBody}, {"MCP", env.Result.StructuredContent}} {
					var wire map[string]json.RawMessage
					if err := json.Unmarshal(side.body, &wire); err != nil {
						t.Fatalf("%s: decode %s: %v", side.name, side.body, err)
					}
					raw, present := wire["creator"]
					if !present {
						t.Fatalf("%s: no creator key in %s", side.name, side.body)
					}
					var got any
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatal(err)
					}
					canon, _ := json.Marshal(got)
					if string(canon) != tc.want {
						t.Fatalf("%s: creator = %s, want %s", side.name, canon, tc.want)
					}
				}
				assertCanonicalJSONEqual(t, "narvi_get_session", restBody, env.Result.StructuredContent)
			})
		}
	}
}
