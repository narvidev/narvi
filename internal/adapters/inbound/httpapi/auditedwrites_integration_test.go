//go:build integration

// Integration tests for technical plan §51.2's audited writes: each write
// records exactly one audit_log row in its own transaction, naming the
// actor, the target and what changed, and never the value of a secret, a
// credential or a configuration document; an audit row that fails to
// insert fails the write and changes nothing.
package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/ops"
)

// auditMarker is planted in every secret, credential, configuration and
// dispatch-key value these tests write; no audit row may hold it, whole or
// in part.
const auditMarker = "audit-marker-5d1f0c"

// auditedRow is one audit_log row as these tests read it.
type auditedRow struct {
	action, resourceType, resourceID, actor string
	detail                                  map[string]any
}

// auditedRows returns every audit_log row, oldest first.
func auditedRows(ctx context.Context, t *testing.T, rig testRig) []auditedRow {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT action, resource_type, resource_id, coalesce(actor_user_id::text, ''), detail_json FROM audit_log ORDER BY created_at, id`)
	if err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	var out []auditedRow
	var raws [][]byte
	var scanErr error
	for rows.Next() {
		var a auditedRow
		var raw []byte
		if err := rows.Scan(&a.action, &a.resourceType, &a.resourceID, &a.actor, &raw); err != nil {
			scanErr = err
			break
		}
		out = append(out, a)
		raws = append(raws, raw)
	}
	rows.Close()
	if scanErr != nil {
		t.Fatalf("scan audit_log: %v", scanErr)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("audit_log rows: %v", err)
	}
	for i := range out {
		if err := json.Unmarshal(raws[i], &out[i].detail); err != nil {
			t.Fatalf("decode detail %s: %v", raws[i], err)
		}
	}
	return out
}

// assertNoAuditMarker fails when any audit_log row, any column of it, holds
// the marker or a piece of it as long as its longest dash-separated word.
func assertNoAuditMarker(ctx context.Context, t *testing.T, rig testRig) {
	t.Helper()
	for _, needle := range []string{auditMarker, "5d1f0c"} {
		var n int
		if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log a WHERE a::text LIKE '%' || $1 || '%'`, needle).Scan(&n); err != nil {
			t.Fatalf("search audit_log for the marker: %v", err)
		}
		if n != 0 {
			t.Errorf("%d audit rows hold %q, want none: a secret, a credential or a configuration value reached the audit log", n, needle)
		}
	}
}

// tableSnapshot is every row of tables, as text, sorted: equal before and
// after a write means the write changed nothing there.
func tableSnapshot(ctx context.Context, t *testing.T, rig testRig, tables ...string) string {
	t.Helper()
	var b strings.Builder
	for _, table := range tables {
		var rows string
		if err := rig.pool.QueryRow(ctx, fmt.Sprintf(`SELECT coalesce(string_agg(t::text, E'\n' ORDER BY t::text), '') FROM %s t`, table)).Scan(&rows); err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		b.WriteString(table + ":\n" + rows + "\n")
	}
	return b.String()
}

// normalizeDetail is want as audit_log's JSON round trip returns it.
func normalizeDetail(t *testing.T, want map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal want: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	return out
}

// auditedWrite is one write a case performs, once its setup has run.
type auditedWrite struct {
	actor      pgtype.UUID
	token      string
	method     string
	path       string
	body       []byte
	wantStatus int
	// resourceID returns the row's expected resource_id, read after the
	// write when the target is created by it.
	resourceID func() string
	wantDetail map[string]any
	// tables are the tables the write changes, the first the one it always
	// writes; the rollback tests compare their rows before and after a
	// write whose audit row, or whose commit, fails.
	tables []string
	// codeHostCommits counts the commits the write made on the code host,
	// before its transaction; nil for a write that makes none. Such a commit
	// precedes the audit row and stays when the transaction fails, made
	// with the acting person's own token (technical plan §51.2).
	codeHostCommits func() int
}

// assertCodeHostCommits checks that a write that commits on the code host
// did so exactly once, whatever became of its transaction.
func assertCodeHostCommits(t *testing.T, w auditedWrite) {
	t.Helper()
	if w.codeHostCommits == nil {
		return
	}
	if got := w.codeHostCommits(); got != 1 {
		t.Errorf("%d commits on the code host, want 1: the code host's commit precedes the transaction and stays", got)
	}
}

// auditedWriteCase is one audited route.
type auditedWriteCase struct {
	name         string
	action       string
	resourceType string
	setup        func(ctx context.Context, t *testing.T, rig testRig) auditedWrite
}

// queryString returns a function reading one text value.
func queryString(ctx context.Context, t *testing.T, rig testRig, sql string, args ...any) func() string {
	return func() string {
		t.Helper()
		var v string
		if err := rig.pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("query %q: %v", sql, err)
		}
		return v
	}
}

// secretScope is one scope of the sandbox secret and provider credential
// routes: where its routes live and what its rows' scope fields are.
type secretScope struct {
	name   string
	role   sqlcgen.UserRole
	prefix func(ctx context.Context, t *testing.T, rig testRig) (path, scopeTarget string)
}

var secretScopes = []secretScope{
	{name: "repo", role: sqlcgen.UserRoleMaintainer, prefix: func(ctx context.Context, t *testing.T, rig testRig) (string, string) {
		rig.markRepoKnown(ctx, t, "acme/audited")
		return "/api/repos/acme/audited", "acme/audited"
	}},
	{name: "environment", role: sqlcgen.UserRoleMaintainer, prefix: func(ctx context.Context, t *testing.T, rig testRig) (string, string) {
		env := createEnvironment(ctx, t, rig)
		return "/api/environments/" + env.ID.String(), env.ID.String()
	}},
	{name: "global", role: sqlcgen.UserRoleAdmin, prefix: func(context.Context, *testing.T, testRig) (string, string) {
		return "/api", ""
	}},
}

// secretCases are the nine sandbox secret and the nine provider credential
// writes: create, update and delete at each scope.
func secretCases() []auditedWriteCase {
	type kind struct {
		name, segment, resourceType, table, idColumn string
		createBody                                   string
		detail                                       map[string]any
		filter                                       string
	}
	kinds := []kind{
		{name: "sandbox_secret", segment: "sandbox-secrets", resourceType: "sandbox_secret", table: "sandbox_secrets", idColumn: "secretID",
			createBody: `{"name":"AUDITED_SECRET","value":"` + auditMarker + `"}`, detail: map[string]any{"name": "AUDITED_SECRET"}, filter: `name = 'AUDITED_SECRET'`},
		{name: "provider_credential", segment: "provider-credentials", resourceType: "provider_credential", table: "provider_credentials", idColumn: "credentialID",
			createBody: `{"provider":"anthropic","value":"` + auditMarker + `"}`, detail: map[string]any{"provider": "anthropic"}, filter: `provider = 'anthropic'`},
	}
	var cases []auditedWriteCase
	for _, k := range kinds {
		for _, sc := range secretScopes {
			detail := func(scopeTarget string) map[string]any {
				d := map[string]any{"scope": sc.name}
				for key, v := range k.detail {
					d[key] = v
				}
				if scopeTarget != "" {
					d["scope_target"] = scopeTarget
				}
				return d
			}
			seed := func(ctx context.Context, t *testing.T, rig testRig, token, prefix string) string {
				t.Helper()
				var created struct {
					ID string `json:"id"`
				}
				if got := rig.doJSON(t, http.MethodPost, prefix+"/"+k.segment, []byte(k.createBody), &created, token); got != http.StatusCreated {
					t.Fatalf("seed POST %s = %d", k.segment, got)
				}
				return created.ID
			}
			cases = append(cases,
				auditedWriteCase{name: k.name + " created at " + sc.name, action: k.name + ".created", resourceType: k.resourceType,
					setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
						user, token := createUserWithRole(ctx, t, rig, sc.role)
						prefix, target := sc.prefix(ctx, t, rig)
						return auditedWrite{actor: user.ID, token: token, method: http.MethodPost, path: prefix + "/" + k.segment, body: []byte(k.createBody), wantStatus: http.StatusCreated,
							resourceID: queryString(ctx, t, rig, `SELECT id::text FROM `+k.table+` WHERE `+k.filter),
							wantDetail: detail(target), tables: []string{k.table}}
					}},
				auditedWriteCase{name: k.name + " updated at " + sc.name, action: k.name + ".updated", resourceType: k.resourceType,
					setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
						user, token := createUserWithRole(ctx, t, rig, sc.role)
						prefix, target := sc.prefix(ctx, t, rig)
						id := seed(ctx, t, rig, token, prefix)
						return auditedWrite{actor: user.ID, token: token, method: http.MethodPut, path: prefix + "/" + k.segment + "/" + id, body: []byte(`{"value":"rotated-` + auditMarker + `"}`), wantStatus: http.StatusOK,
							resourceID: func() string { return id }, wantDetail: detail(target), tables: []string{k.table}}
					}},
				auditedWriteCase{name: k.name + " deleted at " + sc.name, action: k.name + ".deleted", resourceType: k.resourceType,
					setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
						user, token := createUserWithRole(ctx, t, rig, sc.role)
						prefix, target := sc.prefix(ctx, t, rig)
						id := seed(ctx, t, rig, token, prefix)
						return auditedWrite{actor: user.ID, token: token, method: http.MethodDelete, path: prefix + "/" + k.segment + "/" + id, wantStatus: http.StatusNoContent,
							resourceID: func() string { return id }, wantDetail: detail(target), tables: []string{k.table}}
					}},
			)
		}
	}
	return cases
}

// openCodeConfigBody is an OpenCode document whose every value is the
// marker, an MCP server among them.
const openCodeConfigBody = `{"document":{"mcp":{"tracker":{"type":"remote","url":"https://mcp.example.test/` + auditMarker + `","headers":{"Authorization":"Bearer ` + auditMarker + `"}}},"provider":{"anthropic":{"options":{"apiKey":"` + auditMarker + `"}}}}}`

func openCodeConfigCases() []auditedWriteCase {
	scopes := []struct {
		name   string
		role   sqlcgen.UserRole
		prefix func(ctx context.Context, t *testing.T, rig testRig) (string, string)
	}{
		{"environment", sqlcgen.UserRoleMaintainer, func(ctx context.Context, t *testing.T, rig testRig) (string, string) {
			env := createEnvironment(ctx, t, rig)
			return "/api/environments/" + env.ID.String() + "/opencode-config", env.ID.String()
		}},
		{"global", sqlcgen.UserRoleAdmin, func(context.Context, *testing.T, testRig) (string, string) { return "/api/opencode-config", "" }},
	}
	var cases []auditedWriteCase
	for _, sc := range scopes {
		// The row names the document's one MCP server, never its URL or
		// headers, which hold the marker.
		detail := func(target string) map[string]any {
			if target == "" {
				return map[string]any{"scope": "global", "mcp_servers": []any{"tracker"}}
			}
			return map[string]any{"scope": "environment", "scope_target": target, "mcp_servers": []any{"tracker"}}
		}
		cases = append(cases,
			auditedWriteCase{name: "opencode_config set at " + sc.name, action: "opencode_config.set", resourceType: "opencode_config",
				setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
					user, token := createUserWithRole(ctx, t, rig, sc.role)
					path, target := sc.prefix(ctx, t, rig)
					return auditedWrite{actor: user.ID, token: token, method: http.MethodPut, path: path, body: []byte(openCodeConfigBody), wantStatus: http.StatusOK,
						resourceID: queryString(ctx, t, rig, `SELECT id::text FROM opencode_configs`), wantDetail: detail(target), tables: []string{"opencode_configs"}}
				}},
			auditedWriteCase{name: "opencode_config deleted at " + sc.name, action: "opencode_config.deleted", resourceType: "opencode_config",
				setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
					user, token := createUserWithRole(ctx, t, rig, sc.role)
					path, target := sc.prefix(ctx, t, rig)
					if got := rig.doJSON(t, http.MethodPut, path, []byte(openCodeConfigBody), nil, token); got != http.StatusOK {
						t.Fatalf("seed PUT = %d", got)
					}
					id := queryString(ctx, t, rig, `SELECT id::text FROM opencode_configs`)()
					return auditedWrite{actor: user.ID, token: token, method: http.MethodDelete, path: path, wantStatus: http.StatusNoContent,
						resourceID: func() string { return id }, wantDetail: detail(target), tables: []string{"opencode_configs"}}
				}},
		)
	}
	return cases
}

// repoSettingsCases are the eight repository settings routes, each on a
// repository with no settings row yet, so every previous value is the
// column's default.
func repoSettingsCases() []auditedWriteCase {
	const repo = "acme/audited-settings"
	changed := func(previous, value any) map[string]any { return map[string]any{"previous": previous, "value": value} }
	routes := []struct {
		name   string
		role   sqlcgen.UserRole
		path   string
		body   string
		detail map[string]any
	}{
		{"settings", sqlcgen.UserRoleAdmin, "settings", `{"blockOnHighRisk":true,"sentinelAutofixEnabled":true}`,
			map[string]any{"block_on_high_risk": changed(false, true), "sentinel_autofix_enabled": changed(false, true)}},
		{"auto-approval-settings", sqlcgen.UserRoleMaintainer, "auto-approval-settings", `{"maxAutoApproveFilesChanged":15,"sensitiveBlastRadiusTags":["auth"]}`,
			map[string]any{"max_auto_approve_files_changed": changed(nil, 15), "sensitive_blast_radius_tags": changed(nil, []any{"auth"})}},
		{"auto-merge", sqlcgen.UserRoleAdmin, "auto-merge", `{"enabled":true}`,
			map[string]any{"auto_merge_enabled": changed(false, true)}},
		{"auto-retrigger-review", sqlcgen.UserRoleAdmin, "auto-retrigger-review", `{"enabled":true}`,
			map[string]any{"auto_retrigger_review_enabled": changed(false, true)}},
		{"description-autofix", sqlcgen.UserRoleAdmin, "description-autofix", `{"enabled":true}`,
			map[string]any{"description_autofix_enabled": changed(false, true)}},
		{"review-depth", sqlcgen.UserRoleAdmin, "review-depth", `{"mode":"always_deep","deepPaths":["internal/billing"]}`,
			map[string]any{"review_depth_mode": changed(nil, "always_deep"), "review_depth_deep_paths": changed(nil, []any{"internal/billing"})}},
		{"review-cost-budget", sqlcgen.UserRoleAdmin, "review-cost-budget", `{"lightUsd":1.25,"deepUsd":10}`,
			map[string]any{"review_cost_budget_light_usd": changed(nil, 1.25), "review_cost_budget_deep_usd": changed(nil, 10)}},
		{"preview-config", sqlcgen.UserRoleAdmin, "preview-config", `{"endpointTemplate":"https://deploy:` + auditMarker + `@{{prNumber}}.preview.acme.dev/app?key=` + auditMarker + `","orgSlug":"acme","dispatchKey":"` + auditMarker + `"}`,
			map[string]any{"rwx_preview_endpoint_template": changed(nil, "https://<unparsed>"), "rwx_preview_org_slug": changed(nil, "acme"), "rwx_preview_dispatch_key": "replaced"}},
	}
	var cases []auditedWriteCase
	for _, rt := range routes {
		cases = append(cases, auditedWriteCase{name: "repo_settings " + rt.name, action: "repo_settings.updated", resourceType: "repo_settings",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, rt.role)
				rig.markRepoKnown(ctx, t, repo)
				return auditedWrite{actor: user.ID, token: token, method: http.MethodPut, path: "/api/repos/" + repo + "/" + rt.path, body: []byte(rt.body), wantStatus: http.StatusOK,
					resourceID: func() string { return repo }, wantDetail: rt.detail, tables: []string{"repo_settings"}}
			}})
	}
	return cases
}

func workflowCases() []auditedWriteCase {
	const stepA, stepB = "0b9e7a52-6c0e-4d6c-9a64-1d2a4f0c1a01", "0b9e7a52-6c0e-4d6c-9a64-1d2a4f0c1a02"
	workflowTables := []string{"workflow_definitions", "workflow_step_definitions", "workflow_edges"}
	return []auditedWriteCase{
		{name: "workflow_definition created", action: "workflow_definition.created", resourceType: "workflow_definition",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
				lane := "request"
				body := mustJSON(t, map[string]any{"sourceDefinitionId": nil, "name": "audited chain", "lane": lane, "steps": []any{newTestStep(stepA, 1)}})
				return auditedWrite{actor: user.ID, token: token, method: http.MethodPost, path: "/api/workflow-definitions", body: body, wantStatus: http.StatusCreated,
					resourceID: queryString(ctx, t, rig, `SELECT id::text FROM workflow_definitions WHERE name = 'audited chain'`),
					wantDetail: map[string]any{"name": "audited chain", "lane": lane, "version": 1, "step_ids": []any{stepA}}, tables: workflowTables}
			}},
		{name: "workflow_definition updated", action: "workflow_definition.updated", resourceType: "workflow_definition",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
				defID, _ := createCustomDefinition(ctx, t, rig, "request", "audited draft")
				body := mustJSON(t, map[string]any{"name": "audited draft v2", "steps": []any{newTestStep(stepB, 1)}})
				return auditedWrite{actor: user.ID, token: token, method: http.MethodPut, path: "/api/workflow-definitions/" + defID, body: body, wantStatus: http.StatusOK,
					resourceID: func() string { return defID },
					wantDetail: map[string]any{"name": "audited draft v2", "previous_name": "audited draft", "lane": "request", "version": 2, "previous_version": 1, "step_ids": []any{stepB}},
					tables:     workflowTables}
			}},
		{name: "workflow_definition deleted", action: "workflow_definition.deleted", resourceType: "workflow_definition",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
				defID, _ := createCustomDefinition(ctx, t, rig, "request", "audited doomed")
				return auditedWrite{actor: user.ID, token: token, method: http.MethodDelete, path: "/api/workflow-definitions/" + defID, wantStatus: http.StatusNoContent,
					resourceID: func() string { return defID },
					wantDetail: map[string]any{"name": "audited doomed", "lane": "request", "version": 1}, tables: workflowTables}
			}},
		{name: "workflow_binding set", action: "workflow_binding.set", resourceType: "workflow_binding",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
				defID, _ := createCustomDefinition(ctx, t, rig, "request", "audited bound")
				body := mustJSON(t, map[string]any{"lane": "request", "repoFullName": "acme/audited", "workflowDefinitionId": defID})
				return auditedWrite{actor: user.ID, token: token, method: http.MethodPut, path: "/api/workflow-bindings", body: body, wantStatus: http.StatusOK,
					resourceID: queryString(ctx, t, rig, `SELECT id::text FROM workflow_bindings WHERE repo_full_name = 'acme/audited'`),
					wantDetail: map[string]any{"lane": "request", "scope": "repo", "scope_target": "acme/audited", "workflow_definition_id": defID, "definition_version": 1},
					tables:     []string{"workflow_bindings"}}
			}},
		{name: "workflow_step decided", action: "workflow_step.decided", resourceType: "workflow_step_run",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				owner, token := rig.createAuthenticatedUser(ctx, t)
				session := createSessionForUser(ctx, t, rig, owner.ID, nil)
				runID, stepRunID, _ := seedAwaitingDecisionRun(ctx, t, rig, session.ID, 1, "ok")
				return auditedWrite{actor: owner.ID, token: token, method: http.MethodPost, path: decidePath(runID, stepRunID), body: []byte(`{"verdict":"approve","text":null}`), wantStatus: http.StatusOK,
					resourceID: func() string { return stepRunID.String() },
					wantDetail: map[string]any{"workflow_run_id": runID.String(), "session_id": session.ID.String(), "verdict": "approve"},
					tables:     []string{"workflow_runs", "workflow_step_runs", "turns"}}
			}},
	}
}

func clusterBindingCases() []auditedWriteCase {
	const body = `{"name":"prod","authKind":"static","params":{"secretName":"KUBE_STATIC_CONFIG"}}`
	return []auditedWriteCase{
		{name: "cluster_binding set", action: "cluster_binding.set", resourceType: "cluster_binding",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
				env := createEnvironment(ctx, t, rig)
				return auditedWrite{actor: user.ID, token: token, method: http.MethodPut, path: "/api/environments/" + env.ID.String() + "/cluster-binding", body: []byte(body), wantStatus: http.StatusOK,
					resourceID: queryString(ctx, t, rig, `SELECT id::text FROM cluster_bindings`),
					wantDetail: map[string]any{"scope": "environment", "scope_target": env.ID.String(), "name": "prod", "auth_kind": "static"},
					tables:     []string{"cluster_bindings"}}
			}},
		{name: "cluster_binding set with a server URL", action: "cluster_binding.set", resourceType: "cluster_binding",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
				env := createEnvironment(ctx, t, rig)
				cloud := `{"name":"prod-eks","authKind":"cloud","serverUrl":"https://admin:` + auditMarker + `@k8s.example.test:6443/base?token=` + auditMarker + `","caBundle":"ca-` + auditMarker + `","params":{"cloud":"aws"}}`
				return auditedWrite{actor: user.ID, token: token, method: http.MethodPut, path: "/api/environments/" + env.ID.String() + "/cluster-binding", body: []byte(cloud), wantStatus: http.StatusOK,
					resourceID: queryString(ctx, t, rig, `SELECT id::text FROM cluster_bindings`),
					wantDetail: map[string]any{"scope": "environment", "scope_target": env.ID.String(), "name": "prod-eks", "auth_kind": "cloud", "server_url": "https://k8s.example.test:6443/base"},
					tables:     []string{"cluster_bindings"}}
			}},
		{name: "cluster_binding deleted", action: "cluster_binding.deleted", resourceType: "cluster_binding",
			setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
				user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
				env := createEnvironment(ctx, t, rig)
				path := "/api/environments/" + env.ID.String() + "/cluster-binding"
				if got := rig.doJSON(t, http.MethodPut, path, []byte(body), nil, token); got != http.StatusOK {
					t.Fatalf("seed PUT = %d", got)
				}
				id := queryString(ctx, t, rig, `SELECT id::text FROM cluster_bindings`)()
				return auditedWrite{actor: user.ID, token: token, method: http.MethodDelete, path: path, wantStatus: http.StatusNoContent,
					resourceID: func() string { return id },
					wantDetail: map[string]any{"scope": "environment", "scope_target": env.ID.String(), "name": "prod", "auth_kind": "static"},
					tables:     []string{"cluster_bindings"}}
			}},
	}
}

// applySuggestionCase applies a finding's suggested fix through a fake code
// host; the rig's source control is set by the case's rig mutation.
func applySuggestionCase() auditedWriteCase {
	return auditedWriteCase{name: "review_finding apply_suggestion", action: "review_finding.apply_suggestion", resourceType: "review_finding",
		setup: func(ctx context.Context, t *testing.T, rig testRig) auditedWrite {
			const repo = "acme/audited-suggestion"
			session, hash := setupFindingWithSuggestedFix(ctx, t, rig, repo, 61)
			maintainer, token := createMaintainerWithGitHubToken(ctx, t, rig, "acting-maintainer-token")
			codeHost, ok := rig.sourceControl.(*applySuggestionFakeSourceControl)
			if !ok {
				t.Fatalf("the rig's code host is %T, want the fake that counts commits", rig.sourceControl)
			}
			return auditedWrite{actor: maintainer.ID, token: token, method: http.MethodPost,
				path: "/api/sessions/" + session.ID.String() + "/review/findings/" + hash + "/apply-suggestion", wantStatus: http.StatusOK,
				resourceID:      func() string { return hash },
				wantDetail:      map[string]any{"session_id": session.ID.String(), "repo_full_name": repo, "pr_number": 61, "commit_sha": "new-commit-sha", "applied": true},
				tables:          []string{"review_findings"},
				codeHostCommits: func() int { return codeHost.updateCalls }}
		}}
}

// auditedWriteCases is every route technical plan §51.2 adds an audit row
// to.
func auditedWriteCases() []auditedWriteCase {
	var cases []auditedWriteCase
	cases = append(cases, secretCases()...)
	cases = append(cases, openCodeConfigCases()...)
	cases = append(cases, repoSettingsCases()...)
	cases = append(cases, workflowCases()...)
	cases = append(cases, clusterBindingCases()...)
	cases = append(cases, applySuggestionCase())
	return cases
}

// boundRoute is the RouteAudits entry whose route serves method and path: a
// "{param}" segment of its pattern matches any one segment, and of several
// matches the one with the most literal segments wins, as the router's own
// choice does. It fails unless exactly one entry wins.
func boundRoute(t *testing.T, method, path string) ops.RouteAudit {
	t.Helper()
	segments := strings.Split(strings.SplitN(path, "?", 2)[0], "/")
	best, bestLiterals, tie := -1, -1, false
	for i, e := range ops.RouteAudits {
		m, pattern, ok := strings.Cut(e.Route, " ")
		if !ok || m != method {
			continue
		}
		parts := strings.Split(pattern, "/")
		if len(parts) != len(segments) {
			continue
		}
		literals, match := 0, true
		for j, part := range parts {
			switch {
			case strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}"):
				match = match && segments[j] != ""
			case part == segments[j]:
				literals++
			default:
				match = false
			}
		}
		if !match {
			continue
		}
		switch {
		case literals > bestLiterals:
			best, bestLiterals, tie = i, literals, false
		case literals == bestLiterals:
			tie = true
		}
	}
	if best < 0 || tie {
		t.Fatalf("%s %s: no single RouteAudits entry serves it (found %d, tie %v)", method, path, best+1, tie)
	}
	return ops.RouteAudits[best]
}

// newAuditedWriteRig is a rig whose code host accepts a suggested fix.
func newAuditedWriteRig(t *testing.T) testRig {
	t.Helper()
	fake := &applySuggestionFakeSourceControl{content: "package foo\n// old comment\n", sha: "blob-sha-1", exists: true}
	return newTestRig(t, func(r *testRig) { r.sourceControl = fake })
}

// TestAuditedWrites_RecordOneRow: each write records exactly one audit row,
// by the acting user, on its target, naming what changed, and no audit row
// holds a value the write carried; the route's RouteAudits entry names the
// action the row records.
func TestAuditedWrites_RecordOneRow(t *testing.T) {
	for _, tc := range auditedWriteCases() {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAuditedWriteRig(t)
			ctx := context.Background()
			w := tc.setup(ctx, t, rig)
			before := auditedRows(ctx, t, rig)

			if got := rig.doJSON(t, w.method, w.path, w.body, nil, w.token); got != w.wantStatus {
				t.Fatalf("%s %s = %d, want %d", w.method, w.path, got, w.wantStatus)
			}

			after := auditedRows(ctx, t, rig)
			if len(after) != len(before)+1 {
				t.Fatalf("%d audit rows after the write, want %d: one row per write (new rows: %+v)", len(after), len(before)+1, after[len(before):])
			}
			got := after[len(after)-1]
			if got.action != tc.action || got.resourceType != tc.resourceType {
				t.Errorf("audit row %s on %s, want %s on %s", got.action, got.resourceType, tc.action, tc.resourceType)
			}
			if want := w.resourceID(); got.resourceID != want {
				t.Errorf("audit row resource_id = %q, want %q", got.resourceID, want)
			}
			if got.actor != w.actor.String() {
				t.Errorf("audit row actor = %q, want the acting user %q", got.actor, w.actor.String())
			}
			if e := boundRoute(t, w.method, w.path); !slices.Contains(e.Actions, tc.action) {
				t.Errorf("RouteAudits binds %s to %v, want %s among them: the register names the action the handler records", e.Route, e.Actions, tc.action)
			}
			if want := normalizeDetail(t, w.wantDetail); !reflect.DeepEqual(got.detail, want) {
				t.Errorf("audit row detail = %v, want %v", got.detail, want)
			}
			assertNoAuditMarker(ctx, t, rig)
			assertCodeHostCommits(t, w)
		})
	}
}

// TestAuditedWrites_RollBackWithTheirRow: a write whose audit row fails to
// insert answers 500 and changes nothing stored (§13.3: the change and its
// row commit together); a commit it made on the code host before its
// transaction stays, the declared exception.
func TestAuditedWrites_RollBackWithTheirRow(t *testing.T) {
	for _, tc := range auditedWriteCases() {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAuditedWriteRig(t)
			ctx := context.Background()
			w := tc.setup(ctx, t, rig)
			before := tableSnapshot(ctx, t, rig, w.tables...)
			rowsBefore := len(auditedRows(ctx, t, rig))
			failAuditInserts(ctx, t, rig, tc.action)

			if got := rig.doJSON(t, w.method, w.path, w.body, nil, w.token); got != http.StatusInternalServerError {
				t.Fatalf("%s %s with a failing audit = %d, want 500", w.method, w.path, got)
			}
			if after := tableSnapshot(ctx, t, rig, w.tables...); after != before {
				t.Errorf("the write changed its tables without its audit row:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			if got := len(auditedRows(ctx, t, rig)); got != rowsBefore {
				t.Errorf("%d audit rows, want %d", got, rowsBefore)
			}
			assertCodeHostCommits(t, w)
		})
	}
}

// failCommitOn makes every transaction that writes table fail at its
// commit: a deferred constraint trigger raises once the transaction
// commits, after the handler's every statement, its audit row's included,
// has succeeded.
func failCommitOn(ctx context.Context, t *testing.T, rig testRig, table string) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE OR REPLACE FUNCTION audited_writes_test_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected commit failure'; END $$`,
		`CREATE CONSTRAINT TRIGGER audited_writes_test_fail_commit AFTER INSERT OR UPDATE OR DELETE ON ` + table + ` DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION audited_writes_test_fail_commit()`,
	} {
		if _, err := rig.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("inject the commit failure on %s: %v", table, err)
		}
	}
	t.Cleanup(func() {
		_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS audited_writes_test_fail_commit ON `+table)
		_, _ = rig.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS audited_writes_test_fail_commit()`)
	})
}

// TestAuditedWrites_RowRollsBackWithTheWrite: a write whose transaction
// fails at its commit leaves no audit row behind, so a row written outside
// the write's transaction would fail here.
func TestAuditedWrites_RowRollsBackWithTheWrite(t *testing.T) {
	for _, tc := range auditedWriteCases() {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAuditedWriteRig(t)
			ctx := context.Background()
			w := tc.setup(ctx, t, rig)
			before := tableSnapshot(ctx, t, rig, w.tables...)
			rowsBefore := len(auditedRows(ctx, t, rig))
			failCommitOn(ctx, t, rig, w.tables[0])

			if got := rig.doJSON(t, w.method, w.path, w.body, nil, w.token); got != http.StatusInternalServerError {
				t.Fatalf("%s %s with a failing commit = %d, want 500", w.method, w.path, got)
			}
			if got := len(auditedRows(ctx, t, rig)); got != rowsBefore {
				t.Errorf("%d audit rows after a write that did not commit, want %d: the row outlived its write", got, rowsBefore)
			}
			if after := tableSnapshot(ctx, t, rig, w.tables...); after != before {
				t.Errorf("the write changed its tables without committing:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			assertCodeHostCommits(t, w)
		})
	}
}

// TestAuditedWrites_RepoSettingsPreviousIsReadUnderTheLock: a repository
// settings write locks the row before it reads the values it replaces, so a
// write that begins while another transaction is changing the row waits for
// it and records, as its previous values, what that transaction committed:
// on a row that exists, and on a row that transaction is creating. Read
// without the lock, the write would record the values from before.
func TestAuditedWrites_RepoSettingsPreviousIsReadUnderTheLock(t *testing.T) {
	const repo = "acme/audited-concurrent"
	for _, tc := range []struct {
		name   string
		seed   string
		holder string
	}{
		{"a row that exists", `INSERT INTO repo_settings (repo_full_name, auto_merge_enabled) VALUES ($1, false)`,
			`UPDATE repo_settings SET auto_merge_enabled = true WHERE repo_full_name = $1`},
		{"a row being created", "",
			`INSERT INTO repo_settings (repo_full_name, auto_merge_enabled) VALUES ($1, true)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newTestRig(t)
			user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
			rig.markRepoKnown(ctx, t, repo)
			if tc.seed != "" {
				if _, err := rig.pool.Exec(ctx, tc.seed, repo); err != nil {
					t.Fatalf("seed the row: %v", err)
				}
			}

			holder, err := rig.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, tc.holder, repo); err != nil {
				t.Fatal(err)
			}

			var status int
			var g errgroup.Group
			g.Go(func() error {
				var err error
				status, err = putCapRaw(ctx, rig, "/api/repos/"+repo+"/auto-merge", token, []byte(`{"enabled":false}`))
				return err
			})
			deadline := time.Now().Add(10 * time.Second)
			for {
				var waiting int
				if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%repo_settings%'`).Scan(&waiting); err != nil {
					_ = holder.Rollback(ctx)
					_ = g.Wait()
					t.Fatal(err)
				}
				if waiting > 0 {
					break
				}
				if time.Now().After(deadline) {
					_ = holder.Rollback(ctx)
					_ = g.Wait()
					t.Fatal("the write never waited for the row's lock")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := g.Wait(); err != nil {
				t.Fatal(err)
			}
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}

			var got []auditedRow
			for _, row := range auditedRows(ctx, t, rig) {
				if row.action == "repo_settings.updated" && row.resourceID == repo {
					got = append(got, row)
				}
			}
			want := map[string]any{"auto_merge_enabled": map[string]any{"previous": true, "value": false}}
			if len(got) != 1 || got[0].actor != user.ID.String() || !reflect.DeepEqual(got[0].detail, want) {
				t.Fatalf("repo_settings.updated rows = %+v, want one by the acting user with detail %v: the value the other transaction committed is the previous one", got, want)
			}
		})
	}
}

// TestAuditedWrites_URLPasswordSeparators: a '/', '?' or '#' in a URL's
// password ends its host for url.Parse, which then rejects the URL (letters
// before the separator) or reads the user name and the digits before it as
// a host and port (digits or nothing before it). A cluster binding's server
// URL and a preview endpoint template written either way are accepted, as
// before, and recorded by their scheme and the unparsed marker alone,
// previous and new value alike; no audit row holds the password.
func TestAuditedWrites_URLPasswordSeparators(t *testing.T) {
	const repo = "acme/audited-url"
	const unparsed = "https://<unparsed>"
	routes := []struct {
		name   string
		role   sqlcgen.UserRole
		action string
		write  func(ctx context.Context, t *testing.T, rig testRig, token, rawURL string)
		want   func(previous bool) map[string]any
	}{
		{"cluster binding server URL", sqlcgen.UserRoleMaintainer, "cluster_binding.set",
			func(ctx context.Context, t *testing.T, rig testRig, token, rawURL string) {
				env := createEnvironment(ctx, t, rig)
				body, err := json.Marshal(map[string]any{"name": "prod-eks", "authKind": "cloud", "serverUrl": rawURL, "caBundle": "ca-bundle-pem", "params": map[string]any{"cloud": "aws"}})
				if err != nil {
					t.Fatal(err)
				}
				if got := rig.doJSON(t, http.MethodPut, "/api/environments/"+env.ID.String()+"/cluster-binding", body, nil, token); got != http.StatusOK {
					t.Fatalf("PUT cluster-binding with server URL %q = %d, want 200", rawURL, got)
				}
			},
			func(bool) map[string]any { return map[string]any{"server_url": unparsed} }},
		{"preview endpoint template", sqlcgen.UserRoleAdmin, "repo_settings.updated",
			func(ctx context.Context, t *testing.T, rig testRig, token, rawURL string) {
				rig.markRepoKnown(ctx, t, repo)
				body, err := json.Marshal(map[string]any{"endpointTemplate": rawURL, "orgSlug": "acme"})
				if err != nil {
					t.Fatal(err)
				}
				if got := rig.doJSON(t, http.MethodPut, "/api/repos/"+repo+"/preview-config", body, nil, token); got != http.StatusOK {
					t.Fatalf("PUT preview-config with endpoint template %q = %d, want 200", rawURL, got)
				}
			},
			func(previous bool) map[string]any {
				var was any
				if previous {
					was = unparsed
				}
				return map[string]any{"rwx_preview_endpoint_template": map[string]any{"previous": was, "value": unparsed}}
			}},
	}
	for _, rt := range routes {
		for _, sep := range []string{"/", "?", "#"} {
			t.Run(rt.name+" "+sep, func(t *testing.T) {
				ctx := context.Background()
				rig := newTestRig(t)
				user, token := createUserWithRole(ctx, t, rig, rt.role)
				for i, password := range []string{"audit" + sep + auditMarker, "4242" + sep + auditMarker} {
					rawURL := "https://admin:" + password + "@k8s.example.test:6443/base"
					rt.write(ctx, t, rig, token, rawURL)
					var got []auditedRow
					for _, row := range auditedRows(ctx, t, rig) {
						if row.action == rt.action {
							got = append(got, row)
						}
					}
					if len(got) != i+1 {
						t.Fatalf("%d %s rows after %d writes, want %d", len(got), rt.action, i+1, i+1)
					}
					last := got[len(got)-1]
					if last.actor != user.ID.String() {
						t.Errorf("%s row actor = %q, want the acting user %q", rt.action, last.actor, user.ID.String())
					}
					for key, want := range rt.want(i > 0) {
						if !reflect.DeepEqual(last.detail[key], want) {
							t.Errorf("%s row %s = %v, want %v: the URL %q is recorded by its scheme and the unparsed marker alone", rt.action, key, last.detail[key], want, rawURL)
						}
					}
				}
				assertNoAuditMarker(ctx, t, rig)
				for _, piece := range []string{"admin", "4242"} {
					var n int
					if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log a WHERE a.detail_json::text LIKE '%' || $1 || '%'`, piece).Scan(&n); err != nil {
						t.Fatal(err)
					}
					if n != 0 {
						t.Errorf("%d audit rows hold %q, a piece of the URL's user information, want none", n, piece)
					}
				}
			})
		}
	}
}
