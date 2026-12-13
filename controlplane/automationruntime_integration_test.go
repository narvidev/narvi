//go:build integration

// This file is an automation's runtime (technical plan §45.3 and §13.3,
// docs/DECISIONS.md decisions 13 to 16) on the router Build returns, by
// cookie: POST /api/automations naming a runtime, PUT
// /api/automations/{automationID}/runtime, GET /api/agent-runtimes, and a
// run's launch through the engine Build wired. Every test reads the stored
// row, so a handler that drops runtime, or a store that records the default
// over it, fails.
//
// The order of the refusals is each route's: the route's own permission
// (403), then, for a runtime other than the deployment's default, the
// administrator's (403 naming the runtime), before the runtime is resolved
// against what the deployment offers (422) -- so a maintainer learns
// nothing about the offer -- and nothing is written on any of them.
package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/automation"
	domainautomation "github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/internal/platform"
)

// automationRuntimeRepo is the repository every automation in this file
// targets.
const automationRuntimeRepo = "acme/automation-runtime"

// serveJSON serves one request with body through h in process, by cookie,
// and decodes the response into a map.
func serveJSON(t *testing.T, h http.Handler, method, path, body, cookie string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: cookie})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	return rec.Code, got
}

// createAutomationBody is a manual automation named name targeting
// automationRuntimeRepo, with no prompt, naming runtime ("" for none).
func createAutomationBody(name, runtime string) string {
	runtimeField := ""
	if runtime != "" {
		runtimeField = `,"runtime":"` + runtime + `"`
	}
	return `{"name":"` + name + `","prompt":null,"repos":[{"name":"automation-runtime","url":"https://github.com/` + automationRuntimeRepo + `","branch":null}],"triggerType":"manual"` + runtimeField + `}`
}

// storedAutomationRuntimes is the runtime of every automation named name.
func storedAutomationRuntimes(ctx context.Context, t *testing.T, pool *pgxpool.Pool, name string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT agent_runtime FROM automations WHERE name = $1 ORDER BY created_at`, name)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var runtime string
		if err := rows.Scan(&runtime); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		got = append(got, runtime)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// runtimeAudits is the detail of every automation_runtime.set row of id,
// with its actor, oldest first.
func runtimeAudits(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT actor_user_id::text || ' ' || (detail_json->>'previous_runtime') || '->' || (detail_json->>'runtime')
		FROM audit_log WHERE action = 'automation_runtime.set' AND resource_type = 'automation' AND resource_id = $1 ORDER BY created_at`, id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		got = append(got, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// buildAutomationRuntimeApp builds the composition root as production boot
// does, with env set for the Build alone.
func buildAutomationRuntimeApp(t *testing.T, pool *pgxpool.Pool, env map[string]string) *App {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
	cfg, err := platform.Load()
	if err != nil {
		t.Fatalf("platform.Load: %v", err)
	}
	app, err := Build(context.Background(), cfg, pool)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	t.Cleanup(func() { _ = app.registry.Shutdown() })
	for k := range env {
		t.Setenv(k, "")
	}
	return app
}

func TestAutomationRuntime_ProductionRouter(t *testing.T) {
	setRequiredEnv(t)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	ctx := context.Background()
	if err := narvipg.NewGitHubPRSessionStore(pool).EnsureRow(ctx, automationRuntimeRepo, 1); err != nil {
		t.Fatalf("make %s known: %v", automationRuntimeRepo, err)
	}

	// A deployment whose default is OpenCode, offering pi beside it.
	offered := buildAutomationRuntimeApp(t, pool, map[string]string{"NARVI_PI_DEFAULT_MODEL": "anthropic/claude-haiku-4-5"})
	admin, adminCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleAdmin)
	maintainer, maintainerCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleMaintainer)
	_, memberCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleMember)

	// Decision 13 and the owner's decision 15 at creation: an admin's
	// choice of pi is stored; a maintainer naming pi is refused with 403
	// naming it, even for a runtime this release does not know, and
	// nothing is written; a maintainer naming the default, or none, gets
	// the default; an admin naming an unknown runtime gets 422.
	t.Run("create", func(t *testing.T) {
		for _, tc := range []struct {
			name, runtime, cookie string
			wantStatus            int
			wantRuntime           string
			wantError             string
		}{
			{"admin names pi", "pi", adminCookie, http.StatusCreated, "pi", ""},
			{"maintainer names pi", "pi", maintainerCookie, http.StatusForbidden, "",
				"runtime `pi`: only an admin may choose a runtime other than the deployment's default; omit runtime to use the default"},
			{"maintainer names an unknown runtime", "nope", maintainerCookie, http.StatusForbidden, "",
				"runtime `nope`: only an admin may choose a runtime other than the deployment's default; omit runtime to use the default"},
			{"maintainer names the default", "opencode", maintainerCookie, http.StatusCreated, "opencode", ""},
			{"maintainer names none", "", maintainerCookie, http.StatusCreated, "opencode", ""},
			{"admin names an unknown runtime", "nope", adminCookie, http.StatusUnprocessableEntity, "", "runtime: unknown runtime `nope`"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				name := "create: " + tc.name
				status, got := serveJSON(t, offered.Router, http.MethodPost, "/api/automations", createAutomationBody(name, tc.runtime), tc.cookie)
				if status != tc.wantStatus {
					t.Fatalf("status %d body %v, want %d", status, got, tc.wantStatus)
				}
				stored := storedAutomationRuntimes(ctx, t, pool, name)
				if tc.wantError != "" {
					if got["error"] != tc.wantError {
						t.Fatalf("error %q, want %q", got["error"], tc.wantError)
					}
					if len(stored) != 0 {
						t.Fatalf("a refused create stored automations on %v, want none", stored)
					}
					return
				}
				answered, _ := got["automation"].(map[string]any)
				if answered["runtime"] != tc.wantRuntime || len(stored) != 1 || stored[0] != tc.wantRuntime {
					t.Fatalf("answered %v, stored %v; want %s", answered["runtime"], stored, tc.wantRuntime)
				}
			})
		}
	})

	// Decision 14 and the owner's decision 15 on the runtime route: a
	// member may not manage automations; a maintainer naming pi is refused
	// with 403 naming it; an unknown runtime is 422 for an admin; a body
	// naming none is 400; an absent automation is 404 -- each writing
	// nothing. An admin moves the automation to pi, a maintainer back to
	// the default, each audited with the runtime it replaced.
	t.Run("put_runtime", func(t *testing.T) {
		status, created := serveJSON(t, offered.Router, http.MethodPost, "/api/automations", createAutomationBody("put runtime", ""), maintainerCookie)
		if status != http.StatusCreated {
			t.Fatalf("create: status %d body %v", status, created)
		}
		id, _ := created["automation"].(map[string]any)["id"].(string)
		path := "/api/automations/" + id + "/runtime"

		for _, tc := range []struct {
			name, body, cookie string
			wantStatus         int
			wantError          string
		}{
			{"member names the default", `{"runtime":"opencode"}`, memberCookie, http.StatusForbidden, ""},
			{"maintainer names pi", `{"runtime":"pi"}`, maintainerCookie, http.StatusForbidden,
				"runtime `pi`: only an admin may choose a runtime other than the deployment's default; name the default to use it"},
			// The role check comes before the runtime is resolved: a
			// maintainer naming a runtime this release does not know learns
			// nothing about the offer, a 403 and not a 422.
			{"maintainer names an unknown runtime", `{"runtime":"nope"}`, maintainerCookie, http.StatusForbidden,
				"runtime `nope`: only an admin may choose a runtime other than the deployment's default; name the default to use it"},
			{"admin names an unknown runtime", `{"runtime":"nope"}`, adminCookie, http.StatusUnprocessableEntity, "runtime: unknown runtime `nope`"},
			{"admin names none", `{}`, adminCookie, http.StatusBadRequest, ""},
		} {
			status, got := serveJSON(t, offered.Router, http.MethodPut, path, tc.body, tc.cookie)
			if status != tc.wantStatus || (tc.wantError != "" && got["error"] != tc.wantError) {
				t.Fatalf("%s: status %d body %v, want %d %q", tc.name, status, got, tc.wantStatus, tc.wantError)
			}
			if stored := storedAutomationRuntimes(ctx, t, pool, "put runtime"); len(stored) != 1 || stored[0] != "opencode" {
				t.Fatalf("%s: stored %v, want opencode, unchanged", tc.name, stored)
			}
			if audits := runtimeAudits(ctx, t, pool, id); len(audits) != 0 {
				t.Fatalf("%s: audit rows %v, want none", tc.name, audits)
			}
		}
		if status, got := serveJSON(t, offered.Router, http.MethodPut, "/api/automations/00000000-0000-0000-0000-000000000000/runtime", `{"runtime":"pi"}`, adminCookie); status != http.StatusNotFound {
			t.Fatalf("an absent automation: status %d body %v, want 404", status, got)
		}

		for _, step := range []struct {
			cookie, runtime, wantAudit string
		}{
			{adminCookie, "pi", admin.ID.String() + " opencode->pi"},
			{maintainerCookie, "opencode", maintainer.ID.String() + " pi->opencode"},
		} {
			status, got := serveJSON(t, offered.Router, http.MethodPut, path, `{"runtime":"`+step.runtime+`"}`, step.cookie)
			if status != http.StatusOK || got["runtime"] != step.runtime {
				t.Fatalf("set %s: status %d body %v, want 200 answering %s", step.runtime, status, got, step.runtime)
			}
			if stored := storedAutomationRuntimes(ctx, t, pool, "put runtime"); len(stored) != 1 || stored[0] != step.runtime {
				t.Fatalf("set %s: stored %v", step.runtime, stored)
			}
			audits := runtimeAudits(ctx, t, pool, id)
			if len(audits) == 0 || audits[len(audits)-1] != step.wantAudit {
				t.Fatalf("set %s: audit rows %v, want the last %q", step.runtime, audits, step.wantAudit)
			}
		}
	})

	// Decision 16's read: an admin may name every offered runtime, anyone
	// else the default alone.
	t.Run("agent_runtimes", func(t *testing.T) {
		for _, tc := range []struct {
			cookie string
			want   string
		}{
			{adminCookie, "opencode,pi"},
			{maintainerCookie, "opencode"},
			{memberCookie, "opencode"},
		} {
			status, got := serveJSON(t, offered.Router, http.MethodGet, "/api/agent-runtimes", "", tc.cookie)
			names := []string{}
			for _, n := range got["runtimes"].([]any) {
				names = append(names, n.(string))
			}
			if status != http.StatusOK || got["defaultRuntime"] != "opencode" || strings.Join(names, ",") != tc.want {
				t.Fatalf("status %d body %v, want default opencode and runtimes %s", status, got, tc.want)
			}
		}
	})

	// The owner's decision 15 at launch: an automation a maintainer created
	// and an admin pinned to pi launches on pi through the engine Build
	// wired, its creator since demoted to viewer -- no role is checked at
	// launch.
	t.Run("a_pinned_automation_launches_whoever_created_it", func(t *testing.T) {
		status, created := serveJSON(t, offered.Router, http.MethodPost, "/api/automations", createAutomationBody("launch", ""), maintainerCookie)
		if status != http.StatusCreated {
			t.Fatalf("create: status %d body %v", status, created)
		}
		id, _ := created["automation"].(map[string]any)["id"].(string)
		if status, got := serveJSON(t, offered.Router, http.MethodPut, "/api/automations/"+id+"/runtime", `{"runtime":"pi"}`, adminCookie); status != http.StatusOK {
			t.Fatalf("pin pi: status %d body %v", status, got)
		}
		if _, err := pool.Exec(ctx, `UPDATE users SET role = 'viewer' WHERE id = $1`, maintainer.ID); err != nil {
			t.Fatal(err)
		}
		var automationID pgtype.UUID
		if err := automationID.Scan(id); err != nil {
			t.Fatal(err)
		}
		targets := []domainautomation.Target{{Name: "automation-runtime", URL: "https://github.com/" + automationRuntimeRepo}}
		inv, err := automation.CreateInvocation(ctx, narvipg.NewAutomationInvocationStore(pool), automationID, targets)
		if err != nil {
			t.Fatalf("create invocation: %v", err)
		}
		if err := offered.automationEngine.PumpOnce(ctx); err != nil {
			t.Fatalf("PumpOnce: %v", err)
		}
		var runtime string
		var reason *string
		if err := pool.QueryRow(ctx, `SELECT s.agent_runtime, r.failure_reason FROM automation_runs r JOIN sessions s ON s.id = r.session_id WHERE r.invocation_id = $1`, inv.ID).Scan(&runtime, &reason); err != nil {
			t.Fatalf("read the run's session: %v", err)
		}
		if runtime != "pi" || reason != nil {
			t.Fatalf("the run's session runs on %q (reason %v), want pi", runtime, reason)
		}
	})

	// A deployment that does not offer pi refuses an admin naming it, at
	// creation and on the runtime route, with 422, and tells an admin the
	// default alone. A maintainer naming it gets the 403 instead, on both
	// routes: the role check comes first, so the refusal says nothing about
	// whether the deployment offers pi.
	t.Run("pi_not_offered", func(t *testing.T) {
		notOffered := buildAutomationRuntimeApp(t, pool, nil)
		const notOfferedError = "runtime: this deployment does not offer `pi`: NARVI_PI_DEFAULT_MODEL is unset"
		status, got := serveJSON(t, notOffered.Router, http.MethodPost, "/api/automations", createAutomationBody("not offered", "pi"), adminCookie)
		if status != http.StatusUnprocessableEntity || got["error"] != notOfferedError {
			t.Fatalf("create naming pi: status %d body %v, want 422 %q", status, got, notOfferedError)
		}
		if stored := storedAutomationRuntimes(ctx, t, pool, "not offered"); len(stored) != 0 {
			t.Fatalf("a refused create stored %v", stored)
		}
		status, created := serveJSON(t, notOffered.Router, http.MethodPost, "/api/automations", createAutomationBody("not offered, put", ""), adminCookie)
		if status != http.StatusCreated {
			t.Fatalf("create: status %d body %v", status, created)
		}
		id, _ := created["automation"].(map[string]any)["id"].(string)
		status, got = serveJSON(t, notOffered.Router, http.MethodPut, "/api/automations/"+id+"/runtime", `{"runtime":"pi"}`, adminCookie)
		if status != http.StatusUnprocessableEntity || got["error"] != notOfferedError {
			t.Fatalf("put pi: status %d body %v, want 422 %q", status, got, notOfferedError)
		}
		// A maintainer of its own: the launch subtest demoted the shared one.
		_, notOfferedMaintainerCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleMaintainer)
		for _, tc := range []struct {
			method, path, body, want string
		}{
			{http.MethodPost, "/api/automations", createAutomationBody("not offered, maintainer", "pi"),
				"runtime `pi`: only an admin may choose a runtime other than the deployment's default; omit runtime to use the default"},
			{http.MethodPut, "/api/automations/" + id + "/runtime", `{"runtime":"pi"}`,
				"runtime `pi`: only an admin may choose a runtime other than the deployment's default; name the default to use it"},
		} {
			status, got := serveJSON(t, notOffered.Router, tc.method, tc.path, tc.body, notOfferedMaintainerCookie)
			if status != http.StatusForbidden || got["error"] != tc.want {
				t.Fatalf("a maintainer's %s %s naming pi where it is not offered: status %d body %v, want 403 %q", tc.method, tc.path, status, got, tc.want)
			}
		}
		if stored := storedAutomationRuntimes(ctx, t, pool, "not offered, put"); len(stored) != 1 || stored[0] != "opencode" {
			t.Fatalf("after the refusals: stored %v, want opencode, unchanged", stored)
		}
		if stored := storedAutomationRuntimes(ctx, t, pool, "not offered, maintainer"); len(stored) != 0 {
			t.Fatalf("a maintainer's refused create stored %v", stored)
		}
		status, got = serveJSON(t, notOffered.Router, http.MethodGet, "/api/agent-runtimes", "", adminCookie)
		if runtimes, _ := got["runtimes"].([]any); status != http.StatusOK || len(runtimes) != 1 || runtimes[0] != "opencode" {
			t.Fatalf("agent runtimes: status %d body %v, want opencode alone", status, got)
		}
	})
}
