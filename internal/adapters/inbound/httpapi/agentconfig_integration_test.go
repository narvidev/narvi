//go:build integration

// Integration tests for the agent configuration routes (agentconfig.go,
// technical plan §27.2) against a real Postgres instance, through this
// package's testRig (httpapi_integration_test.go).
package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// agentConfigDeps is the rig's wiring of the routes, as
// controlplane/serve.go wires them.
func (r testRig) agentConfigDeps() httpapi.AgentConfigDeps {
	return httpapi.AgentConfigDeps{Pool: r.pool, Configs: r.agentConfigs, AuditLog: r.auditLog}
}

// agentConfigBody is a PUT body holding document.
func agentConfigBody(document string) []byte {
	return []byte(`{"document":` + document + `}`)
}

// A document with one server of each kind and an instruction, its
// canonical form, and its env and header values, which no audit row holds.
const (
	agentConfigSample          = `{"instructions":["Run make test before every commit."],"mcpServers":{"tracker":{"url":"https://mcp.example.test/v1","headers":{"Authorization":"Bearer header-value-1"},"secretHeaders":{"X-Api-Key":{"prefix":"key ","secret":"TRACKER_KEY"}}},"docs-search":{"command":"/usr/local/bin/docs-mcp","args":["--stdio"],"env":{"DOCS_TOKEN":"env-value-1"},"secretEnv":{"DOCS_API_KEY":{"secret":"DOCS_API_KEY"}}}}}`
	agentConfigSampleCanonical = `{"mcpServers":{"docs-search":{"command":"/usr/local/bin/docs-mcp","args":["--stdio"],"env":{"DOCS_TOKEN":"env-value-1"},"secretEnv":{"DOCS_API_KEY":{"secret":"DOCS_API_KEY"}}},"tracker":{"url":"https://mcp.example.test/v1","headers":{"Authorization":"Bearer header-value-1"},"secretHeaders":{"X-Api-Key":{"secret":"TRACKER_KEY","prefix":"key "}}}},"instructions":["Run make test before every commit."]}`
)

// agentConfigError is a refusal's body.
type agentConfigError struct {
	Error string `json:"error"`
}

// agentConfigRows counts agent_configs rows.
func agentConfigRows(ctx context.Context, t *testing.T, rig testRig) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM agent_configs`).Scan(&n); err != nil {
		t.Fatalf("count agent_configs: %v", err)
	}
	return n
}

// agentConfigAudit is one agent_config audit row.
type agentConfigAudit struct {
	action     string
	actor      string
	resourceID string
	detail     map[string]any
}

// agentConfigAuditRows returns every agent_config audit row, in no
// particular order (audit_log's id is a random UUID).
func agentConfigAuditRows(ctx context.Context, t *testing.T, rig testRig) []agentConfigAudit {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT action, actor_user_id::text, resource_id, detail_json FROM audit_log WHERE resource_type = 'agent_config'`)
	if err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	var out []agentConfigAudit
	var raws [][]byte
	for rows.Next() {
		var a agentConfigAudit
		var raw []byte
		if err := rows.Scan(&a.action, &a.actor, &a.resourceID, &raw); err != nil {
			rows.Close()
			t.Fatalf("scan audit_log: %v", err)
		}
		out = append(out, a)
		raws = append(raws, raw)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatalf("audit_log rows: %v", err)
	}
	for i := range out {
		if err := json.Unmarshal(raws[i], &out[i].detail); err != nil {
			t.Fatalf("decode detail %s: %v", raws[i], err)
		}
	}
	return out
}

func agentConfigEnvironment(ctx context.Context, t *testing.T, rig testRig) string {
	t.Helper()
	env, err := rig.environments.Create(ctx, sqlcgen.CreateEnvironmentParams{PathScope: []byte(`[]`)})
	if err != nil {
		t.Fatalf("create environment: %v", err)
	}
	return env.ID.String()
}

// TestAgentConfig_Roles: the global document is an administrator's, an
// environment's is a maintainer's or an administrator's, reads included,
// as for the OpenCode configuration; a refused write stores nothing.
func TestAgentConfig_Roles(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	envPath := "/api/environments/" + agentConfigEnvironment(ctx, t, rig) + "/agent-config"
	_, member := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMember)
	_, maintainer := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	_, admin := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	tests := []struct {
		name   string
		token  string
		method string
		path   string
		want   int
	}{
		{"a member reads no global document", member, http.MethodGet, "/api/agent-config", http.StatusForbidden},
		{"a member writes no global document", member, http.MethodPut, "/api/agent-config", http.StatusForbidden},
		{"a member deletes no global document", member, http.MethodDelete, "/api/agent-config", http.StatusForbidden},
		{"a member reads no environment's document", member, http.MethodGet, envPath, http.StatusForbidden},
		{"a member writes no environment's document", member, http.MethodPut, envPath, http.StatusForbidden},
		{"a member deletes no environment's document", member, http.MethodDelete, envPath, http.StatusForbidden},
		{"a maintainer reads no global document", maintainer, http.MethodGet, "/api/agent-config", http.StatusForbidden},
		{"a maintainer writes no global document", maintainer, http.MethodPut, "/api/agent-config", http.StatusForbidden},
		{"a maintainer deletes no global document", maintainer, http.MethodDelete, "/api/agent-config", http.StatusForbidden},
		{"a maintainer writes an environment's document", maintainer, http.MethodPut, envPath, http.StatusOK},
		{"a maintainer reads an environment's document", maintainer, http.MethodGet, envPath, http.StatusOK},
		{"a maintainer deletes an environment's document", maintainer, http.MethodDelete, envPath, http.StatusNoContent},
		{"an administrator writes the global document", admin, http.MethodPut, "/api/agent-config", http.StatusOK},
		{"an administrator reads the global document", admin, http.MethodGet, "/api/agent-config", http.StatusOK},
		{"an administrator deletes the global document", admin, http.MethodDelete, "/api/agent-config", http.StatusNoContent},
		{"an administrator writes an environment's document", admin, http.MethodPut, envPath, http.StatusOK},
		{"no session reads nothing", "", http.MethodGet, "/api/agent-config", http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var body []byte
			if tc.method == http.MethodPut {
				body = agentConfigBody(agentConfigSample)
			}
			before := agentConfigRows(ctx, t, rig)
			if got := rig.doJSON(t, tc.method, tc.path, body, nil, tc.token); got != tc.want {
				t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, got, tc.want)
			}
			if tc.want == http.StatusForbidden && agentConfigRows(ctx, t, rig) != before {
				t.Errorf("a refused %s changed agent_configs", tc.method)
			}
		})
	}
}

// TestAgentConfig_RoundTrip: per scope, nothing is configured until a PUT
// stores its document's canonical form, which GET returns; a PUT replaces
// it; DELETE removes it, and a second DELETE finds nothing.
func TestAgentConfig_RoundTrip(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, admin := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	environmentID := agentConfigEnvironment(ctx, t, rig)

	tests := []struct {
		name       string
		path       string
		scope      restdtos.AgentConfigScope
		target     *string
		notFoundIs string
	}{
		{"global", "/api/agent-config", restdtos.AgentConfigScopeGlobal, nil, "no global agent config configured"},
		{"environment", "/api/environments/" + environmentID + "/agent-config", restdtos.AgentConfigScopeEnvironment, &environmentID, "no agent config configured for this environment"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var missing agentConfigError
			if got := rig.doJSON(t, http.MethodGet, tc.path, nil, &missing, admin); got != http.StatusNotFound || missing.Error != tc.notFoundIs {
				t.Fatalf("GET before any PUT = %d %q, want 404 %q", got, missing.Error, tc.notFoundIs)
			}

			var put restdtos.AgentConfig
			if got := rig.doJSON(t, http.MethodPut, tc.path, agentConfigBody(agentConfigSample), &put, admin); got != http.StatusOK {
				t.Fatalf("PUT = %d, want 200", got)
			}
			if put.Scope != tc.scope || !reflect.DeepEqual((*string)(put.ScopeTarget), tc.target) {
				t.Errorf("PUT scope = %q %v, want %q %v", put.Scope, put.ScopeTarget, tc.scope, tc.target)
			}
			if !sameAgentConfigDocument(t, put.Document, agentConfigSampleCanonical) {
				t.Errorf("PUT document = %s, want %s", encodeAgentConfigDocument(t, put.Document), agentConfigSampleCanonical)
			}

			var get restdtos.AgentConfig
			if got := rig.doJSON(t, http.MethodGet, tc.path, nil, &get, admin); got != http.StatusOK {
				t.Fatalf("GET = %d, want 200", got)
			}
			if !sameAgentConfigDocument(t, get.Document, agentConfigSampleCanonical) {
				t.Errorf("GET document = %s, want %s", encodeAgentConfigDocument(t, get.Document), agentConfigSampleCanonical)
			}

			var replaced restdtos.AgentConfig
			if got := rig.doJSON(t, http.MethodPut, tc.path, agentConfigBody(`{"instructions":["Be brief."]}`), &replaced, admin); got != http.StatusOK {
				t.Fatalf("second PUT = %d, want 200", got)
			}
			if !sameAgentConfigDocument(t, replaced.Document, `{"instructions":["Be brief."]}`) {
				t.Errorf("replaced document = %s, want the second PUT's alone", encodeAgentConfigDocument(t, replaced.Document))
			}

			if got := rig.doJSON(t, http.MethodDelete, tc.path, nil, nil, admin); got != http.StatusNoContent {
				t.Fatalf("DELETE = %d, want 204", got)
			}
			if got := rig.doJSON(t, http.MethodGet, tc.path, nil, nil, admin); got != http.StatusNotFound {
				t.Errorf("GET after DELETE = %d, want 404", got)
			}
			var gone agentConfigError
			if got := rig.doJSON(t, http.MethodDelete, tc.path, nil, &gone, admin); got != http.StatusNotFound || gone.Error != tc.notFoundIs {
				t.Errorf("second DELETE = %d %q, want 404 %q", got, gone.Error, tc.notFoundIs)
			}
		})
	}
}

// TestAgentConfig_ScopesAreSeparate: one environment's document is not
// another's, nor the global one.
func TestAgentConfig_ScopesAreSeparate(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, admin := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	first := "/api/environments/" + agentConfigEnvironment(ctx, t, rig) + "/agent-config"
	second := "/api/environments/" + agentConfigEnvironment(ctx, t, rig) + "/agent-config"

	if got := rig.doJSON(t, http.MethodPut, first, agentConfigBody(`{"instructions":["first"]}`), nil, admin); got != http.StatusOK {
		t.Fatalf("PUT first = %d", got)
	}
	if got := rig.doJSON(t, http.MethodPut, "/api/agent-config", agentConfigBody(`{"instructions":["global"]}`), nil, admin); got != http.StatusOK {
		t.Fatalf("PUT global = %d", got)
	}
	if got := rig.doJSON(t, http.MethodGet, second, nil, nil, admin); got != http.StatusNotFound {
		t.Errorf("GET second = %d, want 404: the first environment's document is not the second's", got)
	}
	var global restdtos.AgentConfig
	if got := rig.doJSON(t, http.MethodGet, "/api/agent-config", nil, &global, admin); got != http.StatusOK || !reflect.DeepEqual(global.Document.Instructions, []string{"global"}) {
		t.Errorf("GET global = %d %v, want the global document", got, global.Document.Instructions)
	}
	if got := rig.doJSON(t, http.MethodDelete, "/api/agent-config", nil, nil, admin); got != http.StatusNoContent {
		t.Fatalf("DELETE global = %d", got)
	}
	var kept restdtos.AgentConfig
	if got := rig.doJSON(t, http.MethodGet, first, nil, &kept, admin); got != http.StatusOK || !reflect.DeepEqual(kept.Document.Instructions, []string{"first"}) {
		t.Errorf("GET first after the global DELETE = %d %v, want its document kept", got, kept.Document.Instructions)
	}
}

// TestAgentConfig_SecretNameReservedSince: a document stored while
// MISTRAL_API_KEY was an ordinary secret name, before Mistral's key took
// it, is still read, so it can be corrected, and deleted with its servers
// in the audit row; written again as it is, it is refused, naming where.
func TestAgentConfig_SecretNameReservedSince(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, admin := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	const document = `{"mcpServers":{"docs":{"url":"https://mcp.example.test/v1","secretHeaders":{"Authorization":{"secret":"MISTRAL_API_KEY","prefix":"Bearer "}}}},"instructions":["Be brief."]}`
	if _, err := rig.pool.Exec(ctx, `INSERT INTO agent_configs (scope, document) VALUES ('global', $1)`, document); err != nil {
		t.Fatalf("store the document: %v", err)
	}

	var got restdtos.AgentConfig
	if code := rig.doJSON(t, http.MethodGet, "/api/agent-config", nil, &got, admin); code != http.StatusOK || !sameAgentConfigDocument(t, got.Document, document) {
		t.Errorf("GET = %d %s, want 200 with the stored document", code, encodeAgentConfigDocument(t, got.Document))
	}
	var refused agentConfigError
	if code := rig.doJSON(t, http.MethodPut, "/api/agent-config", agentConfigBody(document), &refused, admin); code != http.StatusBadRequest || !strings.Contains(refused.Error, "mcpServers.docs.secretHeaders.Authorization.secret") {
		t.Errorf("PUT = %d %q, want 400 naming the reference", code, refused.Error)
	}
	if code := rig.doJSON(t, http.MethodDelete, "/api/agent-config", nil, nil, admin); code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", code)
	}
	audit := agentConfigAuditRows(ctx, t, rig)
	if len(audit) != 1 || !strings.Contains(fmt.Sprint(audit[0].detail), "docs") {
		t.Errorf("audit rows = %+v, want the deletion alone, naming its server", audit)
	}
}

// TestAgentConfig_ClosedShapeRefused: a body or a document outside the
// closed shape is a 400 naming where, storing nothing and auditing
// nothing; a document already stored stays as it was.
func TestAgentConfig_ClosedShapeRefused(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, admin := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	environmentID := agentConfigEnvironment(ctx, t, rig)
	envPath := "/api/environments/" + environmentID + "/agent-config"
	if got := rig.doJSON(t, http.MethodPut, envPath, agentConfigBody(agentConfigSample), nil, admin); got != http.StatusOK {
		t.Fatalf("seed PUT = %d", got)
	}
	auditBefore := len(agentConfigAuditRows(ctx, t, rig))

	tests := []struct {
		name    string
		path    string
		body    string
		wantErr string
	}{
		{"an unknown top-level key", "/api/agent-config", `{"document":{"mcpServers":{},"agent":{}}}`, `document: unknown key "agent"`},
		{"an OpenCode setting", envPath, `{"document":{"permission":{"edit":"allow"}}}`, `document: unknown key "permission"`},
		{"a key differing only in case", "/api/agent-config", `{"document":{"Instructions":["x"]}}`, `document: unknown key "Instructions"`},
		{"an unknown server key", envPath, `{"document":{"mcpServers":{"s":{"command":"srv","cwd":"/tmp"}}}}`, `document: mcpServers.s: unknown key "cwd"`},
		{"a server both command and url", "/api/agent-config", `{"document":{"mcpServers":{"s":{"command":"srv","url":"https://h.test"}}}}`, "document: mcpServers.s: a server is a command or a url, not both"},
		{"a command line", envPath, `{"document":{"mcpServers":{"s":{"command":"npx -y srv"}}}}`, "document: mcpServers.s.command: names one executable"},
		{"a header injection", "/api/agent-config", `{"document":{"mcpServers":{"s":{"url":"https://h.test","headers":{"X":"a\r\nY: b"}}}}}`, "document: mcpServers.s.headers.X: holds a control character"},
		{"a document not an object", envPath, `{"document":["x"]}`, "document: the document is a JSON object"},
		{"a null document", "/api/agent-config", `{"document":null}`, "document: the document is a JSON object"},
		{"another body key", envPath, `{"document":{},"scope":"global"}`, `unknown key "scope": the body holds document only`},
		{"no document", "/api/agent-config", `{}`, "document is required"},
		{"a body not an object", envPath, `[]`, "malformed request body"},
		{"a body not JSON", "/api/agent-config", `{"document":`, "malformed request body"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var refusal agentConfigError
			if got := rig.doJSON(t, http.MethodPut, tc.path, []byte(tc.body), &refusal, admin); got != http.StatusBadRequest {
				t.Fatalf("PUT %s = %d, want 400", tc.body, got)
			}
			if !strings.HasPrefix(refusal.Error, tc.wantErr) {
				t.Errorf("refusal = %q, want it to start with %q", refusal.Error, tc.wantErr)
			}
		})
	}

	if got := agentConfigRows(ctx, t, rig); got != 1 {
		t.Errorf("%d agent_configs rows after the refusals, want the seeded one alone", got)
	}
	var kept restdtos.AgentConfig
	if got := rig.doJSON(t, http.MethodGet, envPath, nil, &kept, admin); got != http.StatusOK || !sameAgentConfigDocument(t, kept.Document, agentConfigSampleCanonical) {
		t.Errorf("the stored document after the refusals = %d %s, want it unchanged", got, encodeAgentConfigDocument(t, kept.Document))
	}
	if got := len(agentConfigAuditRows(ctx, t, rig)); got != auditBefore {
		t.Errorf("%d audit rows after the refusals, want %d: a refusal audits nothing", got, auditBefore)
	}
	var malformed agentConfigError
	if got := rig.doJSON(t, http.MethodPut, "/api/environments/not-a-uuid/agent-config", agentConfigBody(`{}`), &malformed, admin); got != http.StatusBadRequest || malformed.Error != "malformed environment id" {
		t.Errorf("PUT on a malformed environment id = %d %q, want 400 naming it", got, malformed.Error)
	}
}

// TestAgentConfig_Audited: each write records one audit row in its
// transaction, naming the actor, the row, the scope, the server names and
// the instruction count, and never an env or header value.
func TestAgentConfig_Audited(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	maintainer, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	environmentID := agentConfigEnvironment(ctx, t, rig)
	path := "/api/environments/" + environmentID + "/agent-config"

	if got := rig.doJSON(t, http.MethodPut, path, agentConfigBody(agentConfigSample), nil, token); got != http.StatusOK {
		t.Fatalf("PUT = %d", got)
	}
	var rowID string
	if err := rig.pool.QueryRow(ctx, `SELECT id::text FROM agent_configs WHERE scope_target_id = $1`, environmentID).Scan(&rowID); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if got := rig.doJSON(t, http.MethodDelete, path, nil, nil, token); got != http.StatusNoContent {
		t.Fatalf("DELETE = %d", got)
	}

	rows := agentConfigAuditRows(ctx, t, rig)
	byAction := make(map[string]agentConfigAudit, len(rows))
	for _, row := range rows {
		byAction[row.action] = row
	}
	if len(rows) != 2 || len(byAction) != 2 {
		t.Fatalf("agent_config audit rows = %+v, want one agent_config.set and one agent_config.deleted", rows)
	}
	wantDetail := map[string]any{"scope": "environment", "environmentId": environmentID, "mcpServers": []any{"docs-search", "tracker"}, "instructions": float64(1)}
	for _, wantAction := range []string{"agent_config.set", "agent_config.deleted"} {
		got, ok := byAction[wantAction]
		if !ok {
			t.Errorf("no %s audit row", wantAction)
			continue
		}
		if got.actor != maintainer.ID.String() || got.resourceID != rowID {
			t.Errorf("%s audit row by %s on %s, want by %s on %s", wantAction, got.actor, got.resourceID, maintainer.ID.String(), rowID)
		}
		if !reflect.DeepEqual(got.detail, wantDetail) {
			t.Errorf("%s audit row detail = %v, want %v", wantAction, got.detail, wantDetail)
		}
	}
	var leaked int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE detail_json::text LIKE '%env-value-1%' OR detail_json::text LIKE '%header-value-1%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Errorf("%d audit rows hold an env or header value (err %v), want none", leaked, err)
	}
}

// TestAgentConfig_AuditInTheSameTransaction: a write whose audit row fails
// to insert fails and changes nothing (§13.3).
func TestAgentConfig_AuditInTheSameTransaction(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		_, admin := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		failAuditInserts(ctx, t, rig, "agent_config.set")
		if got := rig.doJSON(t, http.MethodPut, "/api/agent-config", agentConfigBody(agentConfigSample), nil, admin); got != http.StatusInternalServerError {
			t.Fatalf("PUT with a failing audit = %d, want 500", got)
		}
		if got := agentConfigRows(ctx, t, rig); got != 0 {
			t.Errorf("%d agent_configs rows, want none stored without its audit row", got)
		}
	})
	t.Run("deleted", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		_, admin := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		if got := rig.doJSON(t, http.MethodPut, "/api/agent-config", agentConfigBody(agentConfigSample), nil, admin); got != http.StatusOK {
			t.Fatalf("seed PUT = %d", got)
		}
		failAuditInserts(ctx, t, rig, "agent_config.deleted")
		if got := rig.doJSON(t, http.MethodDelete, "/api/agent-config", nil, nil, admin); got != http.StatusInternalServerError {
			t.Fatalf("DELETE with a failing audit = %d, want 500", got)
		}
		if got := agentConfigRows(ctx, t, rig); got != 1 {
			t.Errorf("%d agent_configs rows, want the document kept without its audit row", got)
		}
	})
}

// TestAgentConfig_MCPGrantRefused: an administrator's credential held by an
// agent -- a request carrying an MCP grant, as auth.RequireMCPBearer
// attaches one -- never writes a document, even past the cookie gate.
func TestAgentConfig_MCPGrantRefused(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	admin, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	environmentID := agentConfigEnvironment(ctx, t, rig)
	if got := rig.doJSON(t, http.MethodPut, "/api/agent-config", agentConfigBody(`{"instructions":["kept"]}`), nil, token); got != http.StatusOK {
		t.Fatalf("seed PUT = %d", got)
	}

	deps := rig.agentConfigDeps()
	withGrant := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c := platform.WithUser(r.Context(), platform.AuthenticatedUser{ID: admin.ID.String(), Role: string(sqlcgen.UserRoleAdmin)})
			c = platform.WithMCPGrant(c, platform.MCPGrant{GrantID: "grant-1", ClientID: "client-1", Scopes: []string{"mcp:write"}})
			h(w, r.WithContext(c))
		}
	}
	router := chi.NewRouter()
	router.Put("/api/agent-config", withGrant(httpapi.PutGlobalAgentConfig(deps)))
	router.Delete("/api/agent-config", withGrant(httpapi.DeleteGlobalAgentConfig(deps)))
	router.Put("/api/environments/{environmentID}/agent-config", withGrant(httpapi.PutEnvironmentAgentConfig(deps)))
	router.Delete("/api/environments/{environmentID}/agent-config", withGrant(httpapi.DeleteEnvironmentAgentConfig(deps)))

	envPath := "/api/environments/" + environmentID + "/agent-config"
	tests := []struct {
		method string
		path   string
	}{
		{http.MethodPut, "/api/agent-config"},
		{http.MethodDelete, "/api/agent-config"},
		{http.MethodPut, envPath},
		{http.MethodDelete, envPath},
	}
	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(agentConfigBody(agentConfigSample)))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "interactive session") {
				t.Fatalf("status %d, body %s; want 403 naming the interactive session", rec.Code, rec.Body.String())
			}
		})
	}
	var kept restdtos.AgentConfig
	if got := rig.doJSON(t, http.MethodGet, "/api/agent-config", nil, &kept, token); got != http.StatusOK || !reflect.DeepEqual(kept.Document.Instructions, []string{"kept"}) {
		t.Errorf("the global document after the grant's writes = %d %v, want it unchanged", got, kept.Document.Instructions)
	}
	if got := agentConfigRows(ctx, t, rig); got != 1 {
		t.Errorf("%d agent_configs rows, want the seeded one alone", got)
	}
}

// encodeAgentConfigDocument is doc's JSON encoding.
func encodeAgentConfigDocument(t *testing.T, doc restdtos.AgentConfigDocument) string {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(b)
}

// sameAgentConfigDocument reports whether doc encodes the same JSON value
// as want, member order aside.
func sameAgentConfigDocument(t *testing.T, doc restdtos.AgentConfigDocument, want string) bool {
	t.Helper()
	var got, wanted any
	if err := json.Unmarshal([]byte(encodeAgentConfigDocument(t, doc)), &got); err != nil {
		t.Fatalf("decode the document: %v", err)
	}
	if err := json.Unmarshal([]byte(want), &wanted); err != nil {
		t.Fatalf("decode %s: %v", want, err)
	}
	return reflect.DeepEqual(got, wanted)
}
