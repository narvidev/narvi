//go:build integration

// This file is an automation's model (technical plan §45.3) on the router
// Build returns, by cookie: POST /api/automations naming a model, PUT
// /api/automations/{automationID}/model, the runtime route checking the
// stored model, and an automation's held launches on its read routes.
// Every test reads the stored row and the audit log, so a handler that
// drops the model, writes on a refusal, or skips the audit fails.
//
// The order of the model route's refusals: the route's own permission
// (403), the body (400), the automation (404), then the model on its
// runtime (422) -- and nothing is written on any of them.
package controlplane

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/piruntime"
)

const (
	// inactiveAddedModel is added in Settings with no probe: not active.
	inactiveAddedModel = "anthropic/claude-next-1"
	// activeAddedModel is added in Settings with a probe passed at this
	// binary's pin: active, on pi alone.
	activeAddedModel = "anthropic/claude-next-2"
)

// addRouterTestModel adds anthropic/<id> on pi in Settings, by createdBy,
// active at this binary's pin when active.
func addRouterTestModel(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id string, createdBy pgtype.UUID, active bool) {
	t.Helper()
	var modelID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO added_models (runtime, provider, model_id, declared_efforts, default_effort, context_window,
		price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by)
		VALUES ('pi', 'anthropic', $1, ARRAY['medium'], 'medium', 200000, 2.5, 10, 0, 0, 'https://github.com/acme/widgets', $2, $2)
		RETURNING id`, id, createdBy).Scan(&modelID); err != nil {
		t.Fatalf("add %s in Settings: %v", id, err)
	}
	if !active {
		return
	}
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO added_model_probes (added_model_id, revision, runtime_name, runtime_version, queued_for_version,
		trigger, status, kept_efforts, started_at, finished_at) VALUES ($1, 1, 'pi', $2, $2, 'added', 'passed', ARRAY['medium'], now(), now())`,
		modelID, pin.PiVersion); err != nil {
		t.Fatalf("pass %s's probe: %v", id, err)
	}
}

// createAutomationModelBody is createAutomationBody naming runtime ("" for
// none) and model (a raw JSON value, "" for no key).
func createAutomationModelBody(name, runtime, model string) string {
	body := createAutomationBody(name, runtime)
	if model == "" {
		return body
	}
	return body[:len(body)-1] + `,"modelId":` + model + `}`
}

// storedAutomationModels is the model of every automation named name,
// "null" for none.
func storedAutomationModels(ctx context.Context, t *testing.T, pool *pgxpool.Pool, name string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT coalesce(model_id, 'null') FROM automations WHERE name = $1 ORDER BY created_at`, name)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var model string
		if err := rows.Scan(&model); err != nil {
			t.Fatal(err)
		}
		got = append(got, model)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// modelAudits is every automation_model.set row of id, as "<actor>
// <previous>-><model>", oldest first.
func modelAudits(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT actor_user_id::text || ' ' || coalesce(detail_json->>'previous_model_id', 'null') || '->' || coalesce(detail_json->>'model_id', 'null')
		FROM audit_log WHERE action = 'automation_model.set' AND resource_type = 'automation' AND resource_id = $1 ORDER BY created_at`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCreateAutomation_ModelChecked(t *testing.T) {
	setRequiredEnv(t)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	ctx := context.Background()
	if err := narvipg.NewGitHubPRSessionStore(pool).EnsureRow(ctx, automationRuntimeRepo, 1); err != nil {
		t.Fatalf("make %s known: %v", automationRuntimeRepo, err)
	}
	app := buildAutomationRuntimeApp(t, pool, map[string]string{"NARVI_PI_DEFAULT_MODEL": "anthropic/claude-haiku-4-5"})
	admin, adminCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleAdmin)
	_, maintainerCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleMaintainer)
	addRouterTestModel(ctx, t, pool, "claude-next-1", admin.ID, false)
	addRouterTestModel(ctx, t, pool, "claude-next-2", admin.ID, true)

	for _, tc := range []struct {
		name, runtime, model, cookie string
		wantStatus                   int
		wantModel                    string
		wantError                    string
	}{
		{name: "an active added model on pi", runtime: "pi", model: `"` + activeAddedModel + `"`, cookie: adminCookie, wantStatus: http.StatusCreated, wantModel: activeAddedModel},
		{name: "a listed model on the default", model: `"anthropic/claude-sonnet-4-5"`, cookie: maintainerCookie, wantStatus: http.StatusCreated, wantModel: "anthropic/claude-sonnet-4-5"},
		{name: "no model", cookie: maintainerCookie, wantStatus: http.StatusCreated, wantModel: "null"},
		{name: "an inactive added model on pi", runtime: "pi", model: `"` + inactiveAddedModel + `"`, cookie: adminCookie, wantStatus: http.StatusUnprocessableEntity,
			wantError: "modelId: the automation's runtime `pi` cannot run the model `" + inactiveAddedModel + "`: it was added in Settings and is not active: probe_pending"},
		{name: "a model pi's catalogue does not list", runtime: "pi", model: `"anthropic/claude-nope-9"`, cookie: adminCookie, wantStatus: http.StatusUnprocessableEntity,
			wantError: "modelId: the automation's runtime `pi` cannot run the model `anthropic/claude-nope-9`: its catalogue does not list it"},
		{name: "an empty model", model: `""`, cookie: maintainerCookie, wantStatus: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "create model: " + tc.name
			status, got := serveJSON(t, app.Router, http.MethodPost, "/api/automations", createAutomationModelBody(name, tc.runtime, tc.model), tc.cookie)
			if status != tc.wantStatus {
				t.Fatalf("status %d body %v, want %d", status, got, tc.wantStatus)
			}
			stored := storedAutomationModels(ctx, t, pool, name)
			if tc.wantStatus != http.StatusCreated {
				if tc.wantError != "" && got["error"] != tc.wantError {
					t.Fatalf("error %q, want %q", got["error"], tc.wantError)
				}
				if len(stored) != 0 {
					t.Fatalf("a refused create stored automations on %v, want none", stored)
				}
				return
			}
			answered, _ := got["automation"].(map[string]any)
			answeredModel := "null"
			if m, ok := answered["modelId"].(string); ok {
				answeredModel = m
			}
			if answeredModel != tc.wantModel || len(stored) != 1 || stored[0] != tc.wantModel {
				t.Fatalf("answered %v, stored %v; want %s", answered["modelId"], stored, tc.wantModel)
			}
			if answered["heldModelId"] != nil || answered["heldReason"] != nil {
				t.Fatalf("a new automation answers held %v %v, want null", answered["heldModelId"], answered["heldReason"])
			}
		})
	}
}

func TestSetAutomationModel_AuditedAndAuthorised(t *testing.T) {
	setRequiredEnv(t)
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	ctx := context.Background()
	if err := narvipg.NewGitHubPRSessionStore(pool).EnsureRow(ctx, automationRuntimeRepo, 1); err != nil {
		t.Fatalf("make %s known: %v", automationRuntimeRepo, err)
	}
	app := buildAutomationRuntimeApp(t, pool, map[string]string{"NARVI_PI_DEFAULT_MODEL": "anthropic/claude-haiku-4-5"})
	admin, adminCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleAdmin)
	maintainer, maintainerCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleMaintainer)
	_, memberCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleMember)
	addRouterTestModel(ctx, t, pool, "claude-next-1", admin.ID, false)
	addRouterTestModel(ctx, t, pool, "claude-next-2", admin.ID, true)

	const name = "put model"
	status, created := serveJSON(t, app.Router, http.MethodPost, "/api/automations", createAutomationBody(name, "pi"), adminCookie)
	if status != http.StatusCreated {
		t.Fatalf("create: status %d body %v", status, created)
	}
	id, _ := created["automation"].(map[string]any)["id"].(string)
	path := "/api/automations/" + id + "/model"
	const absent = "/api/automations/00000000-0000-0000-0000-000000000000/model"

	for _, tc := range []struct {
		name, path, body, cookie string
		wantStatus               int
		wantError                string
	}{
		{"a member", path, `{"modelId":null}`, memberCookie, http.StatusForbidden, ""},
		// The permission comes first: a member's malformed body is a 403.
		{"a member's malformed body", path, `{`, memberCookie, http.StatusForbidden, ""},
		{"no modelId", path, `{}`, maintainerCookie, http.StatusBadRequest, ""},
		{"an empty model", path, `{"modelId":""}`, maintainerCookie, http.StatusBadRequest, ""},
		// The body before the automation: no modelId on an absent one is a 400.
		{"no modelId, absent automation", absent, `{}`, maintainerCookie, http.StatusBadRequest, ""},
		// The automation before the model: an inactive model on an absent one is a 404.
		{"an inactive model, absent automation", absent, `{"modelId":"` + inactiveAddedModel + `"}`, adminCookie, http.StatusNotFound, ""},
		{"an inactive added model", path, `{"modelId":"` + inactiveAddedModel + `"}`, maintainerCookie, http.StatusUnprocessableEntity,
			"modelId: the automation's runtime `pi` cannot run the model `" + inactiveAddedModel + "`: it was added in Settings and is not active: probe_pending"},
		{"a model of a provider pi does not run", path, `{"modelId":"nope/some-model"}`, adminCookie, http.StatusUnprocessableEntity, ""},
	} {
		status, got := serveJSON(t, app.Router, http.MethodPut, tc.path, tc.body, tc.cookie)
		if status != tc.wantStatus || (tc.wantError != "" && got["error"] != tc.wantError) {
			t.Fatalf("%s: status %d body %v, want %d %q", tc.name, status, got, tc.wantStatus, tc.wantError)
		}
		if stored := storedAutomationModels(ctx, t, pool, name); len(stored) != 1 || stored[0] != "null" {
			t.Fatalf("%s: stored %v, want null, unchanged", tc.name, stored)
		}
		if audits := modelAudits(ctx, t, pool, id); len(audits) != 0 {
			t.Fatalf("%s: audit rows %v, want none", tc.name, audits)
		}
	}

	for _, step := range []struct {
		cookie, body, want, wantAudit string
	}{
		{maintainerCookie, `{"modelId":"` + activeAddedModel + `"}`, activeAddedModel, maintainer.ID.String() + " null->" + activeAddedModel},
		{adminCookie, `{"modelId":null}`, "null", admin.ID.String() + " " + activeAddedModel + "->null"},
		{adminCookie, `{"modelId":"` + activeAddedModel + `"}`, activeAddedModel, admin.ID.String() + " null->" + activeAddedModel},
	} {
		status, got := serveJSON(t, app.Router, http.MethodPut, path, step.body, step.cookie)
		answered := "null"
		if m, ok := got["modelId"].(string); ok {
			answered = m
		}
		if status != http.StatusOK || answered != step.want {
			t.Fatalf("set %s: status %d body %v, want 200 answering %s", step.want, status, got, step.want)
		}
		if stored := storedAutomationModels(ctx, t, pool, name); len(stored) != 1 || stored[0] != step.want {
			t.Fatalf("set %s: stored %v", step.want, stored)
		}
		audits := modelAudits(ctx, t, pool, id)
		if len(audits) == 0 || audits[len(audits)-1] != step.wantAudit {
			t.Fatalf("set %s: audit rows %v, want the last %q", step.want, audits, step.wantAudit)
		}
	}

	// The runtime route checks the stored model on the new runtime: an
	// automation on OpenCode, whose catalogue takes any model, names the
	// model added in Settings that is not active; moving it to pi, which
	// reads Settings, is a 422 naming why, and writes nothing.
	t.Run("the runtime route checks the stored model", func(t *testing.T) {
		const onOpenCode = "put model, on opencode"
		status, created := serveJSON(t, app.Router, http.MethodPost, "/api/automations", createAutomationModelBody(onOpenCode, "", `"`+inactiveAddedModel+`"`), maintainerCookie)
		if status != http.StatusCreated {
			t.Fatalf("create on opencode: status %d body %v", status, created)
		}
		otherID, _ := created["automation"].(map[string]any)["id"].(string)
		status, got := serveJSON(t, app.Router, http.MethodPut, "/api/automations/"+otherID+"/runtime", `{"runtime":"pi"}`, adminCookie)
		const want = "runtime: `pi` cannot run the automation's model `" + inactiveAddedModel + "`: it was added in Settings and is not active: probe_pending"
		if status != http.StatusUnprocessableEntity || got["error"] != want {
			t.Fatalf("status %d body %v, want 422 %q", status, got, want)
		}
		if stored := storedAutomationRuntimes(ctx, t, pool, onOpenCode); len(stored) != 1 || stored[0] != "opencode" {
			t.Fatalf("stored %v, want opencode, unchanged", stored)
		}
		if audits := runtimeAudits(ctx, t, pool, otherID); len(audits) != 0 {
			t.Fatalf("runtime audit rows %v, want none", audits)
		}
	})

	// An automation's held launches on every route that answers it: the
	// open hold's model and reason, null once it resolves.
	t.Run("health names the hold", func(t *testing.T) {
		var holdID pgtype.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO automation_model_holds (automation_id, model_id, reason, pin) VALUES ($1, $2, 'probe_failed', 'test-pin') RETURNING id`,
			id, activeAddedModel).Scan(&holdID); err != nil {
			t.Fatal(err)
		}
		// A webhook-triggered automation, held too, for the token routes.
		webhookBody := strings.Replace(createAutomationBody("put model, webhook", ""), `"triggerType":"manual"`, `"triggerType":"webhook"`, 1)
		status, created := serveJSON(t, app.Router, http.MethodPost, "/api/automations", webhookBody, adminCookie)
		if status != http.StatusCreated {
			t.Fatalf("create a webhook automation: status %d body %v", status, created)
		}
		webhookID, _ := created["automation"].(map[string]any)["id"].(string)
		if _, err := pool.Exec(ctx, `INSERT INTO automation_model_holds (automation_id, model_id, reason, pin) VALUES ($1, $2, 'probe_failed', 'test-pin')`,
			webhookID, activeAddedModel); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, method, path, body string
			// nested is the key the automation sits under, "" for the body itself.
			nested string
		}{
			{"pause", http.MethodPost, "/api/automations/" + id + "/pause", "", ""},
			{"resume", http.MethodPost, "/api/automations/" + id + "/resume", "", ""},
			{"session spend cap", http.MethodPut, "/api/automations/" + id + "/session-spend-cap", `{"capUsd": 5}`, ""},
			{"runtime", http.MethodPut, "/api/automations/" + id + "/runtime", `{"runtime":"pi"}`, ""},
			{"model", http.MethodPut, "/api/automations/" + id + "/model", `{"modelId":"` + activeAddedModel + `"}`, ""},
			{"rotate the webhook token", http.MethodPost, "/api/automations/" + webhookID + "/webhook-token", "", "automation"},
			{"revoke the webhook token", http.MethodDelete, "/api/automations/" + webhookID + "/webhook-token", "", ""},
		} {
			status, got := serveJSON(t, app.Router, tc.method, tc.path, tc.body, adminCookie)
			answered := got
			if tc.nested != "" {
				answered, _ = got[tc.nested].(map[string]any)
			}
			if status != http.StatusOK || answered["heldModelId"] != activeAddedModel || answered["heldReason"] != "probe_failed" {
				t.Fatalf("%s: status %d held %v %v, want 200 naming %s probe_failed (body %v)", tc.name, status, answered["heldModelId"], answered["heldReason"], activeAddedModel, got)
			}
		}
		status, got := serveJSON(t, app.Router, http.MethodGet, "/api/automations/"+id, "", maintainerCookie)
		if status != http.StatusOK || got["heldModelId"] != activeAddedModel || got["heldReason"] != "probe_failed" {
			t.Fatalf("get: status %d held %v %v, want %s probe_failed", status, got["heldModelId"], got["heldReason"], activeAddedModel)
		}
		status, list := serveJSON(t, app.Router, http.MethodGet, "/api/automations", "", maintainerCookie)
		found := false
		for _, a := range list["automations"].([]any) {
			if a := a.(map[string]any); a["id"] == id {
				found = a["heldModelId"] == activeAddedModel && a["heldReason"] == "probe_failed"
			}
		}
		if status != http.StatusOK || !found {
			t.Fatalf("list: status %d, the automation's hold not shown in %v", status, list)
		}
		if _, err := pool.Exec(ctx, `UPDATE automation_model_holds SET resolved_at = now() WHERE id = $1`, holdID); err != nil {
			t.Fatal(err)
		}
		status, got = serveJSON(t, app.Router, http.MethodGet, "/api/automations/"+id, "", maintainerCookie)
		if status != http.StatusOK || got["heldModelId"] != nil || got["heldReason"] != nil {
			t.Fatalf("get after the hold resolved: status %d held %v %v, want null", status, got["heldModelId"], got["heldReason"])
		}
	})
}
