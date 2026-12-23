//go:build integration

// Integration tests for technical plan §50.1 and §50.2 at the HTTP edge:
// an administrator sets the model router's trigger and saves and
// activates versions of its parameters through /api/model-router, each
// write audited in its own transaction, against a real Postgres instance
// and this package's testRig. Nothing else reads the trigger yet.
package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/platform"
)

// modelRouterDeps is the rig's wiring of the model router's routes, as
// controlplane/serve.go wires them: the rater runs on the one provider the
// control plane's model port runs.
func (r testRig) modelRouterDeps() httpapi.ModelRouterDeps {
	return httpapi.ModelRouterDeps{
		Pool:           r.pool,
		Settings:       narvipg.NewPlatformSettingsStore(r.pool),
		AuditLog:       r.auditLog,
		Added:          narvipg.NewAddedModelStore(r.pool),
		Resolver:       modelcatalog.NewResolver(thisPin(), platform.DefaultTimeouts().AddedModelProbeMaxInconclusive),
		RaterProviders: []string{"anthropic"},
		Routing:        narvipg.NewSessionRoutingStore(r.pool),
		Sessions:       r.sessions,
		PiDefaultModel: routerDefaultModel,
		// The replay reads the providers served; the readout's window is
		// the shipped one.
		ProviderCredentials: narvipg.NewProviderCredentialStore(r.pool),
		ReadoutWindow:       platform.DefaultTimeouts().ModelRouterReadoutWindow,
	}
}

// routerDefaultModel is the model a turn naming none runs on pi in the
// rig, a replay's default.
const routerDefaultModel = "anthropic/claude-default-1"

// routerParams is a version every check accepts once seedServeTestModels
// ran: XS on a priced generated model with an active added model as its
// fallback, L on that added model, which serves low and medium.
const routerParams = `{
	"rater": {"model": "anthropic/rater-small", "instruction": "Rate how hard the requested work is, not how many tool calls it might take.", "maxInputChars": 8000},
	"calibration": null,
	"thresholds": {"XS": 0.1, "S": 0.15, "M": 0.2, "L": 0.25},
	"noRatingLevel": "L",
	"levels": {
		"XS": {"model": "anthropic/claude-fable-5", "effort": "low", "effortMin": "low", "effortMax": "medium", "fallback": "anthropic/claude-live-1"},
		"L": {"model": "anthropic/claude-live-1", "effort": "medium", "effortMin": "low", "effortMax": "medium", "fallback": null}
	}
}`

// versionBody is POST /api/model-router/parameters's body for params and
// a note ("" for none).
func versionBody(params, note string) []byte {
	if note == "" {
		return []byte(`{"parameters": ` + params + `}`)
	}
	n, _ := json.Marshal(note)
	return []byte(`{"parameters": ` + params + `, "note": ` + string(n) + `}`)
}

// routerResponse is a response's status and body text.
type routerResponse struct {
	Code int
	Body *bytes.Buffer
}

// routerDo issues method against the rig's server as doJSON does and
// returns the status and the body text, to read a refusal's words.
func routerDo(t *testing.T, rig testRig, method, path string, body []byte, token string) routerResponse {
	t.Helper()
	var reqBody io.Reader
	if body != nil {
		reqBody = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rig.server.URL+path, reqBody)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: token})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return routerResponse{Code: resp.StatusCode, Body: &buf}
}

// routerAuditRows returns the detail of every audit_log row with action on
// platform/model_router, oldest first, and its actor.
func routerAuditRows(ctx context.Context, t *testing.T, rig testRig, action string) ([]map[string]any, []pgtype.UUID) {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT detail_json, actor_user_id FROM audit_log WHERE action = $1 AND resource_type = 'platform' AND resource_id = 'model_router' ORDER BY created_at, id`, action)
	if err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	var raws [][]byte
	var actors []pgtype.UUID
	for rows.Next() {
		var raw []byte
		var actor pgtype.UUID
		if err := rows.Scan(&raw, &actor); err != nil {
			rows.Close()
			t.Fatalf("scan audit_log: %v", err)
		}
		raws = append(raws, raw)
		actors = append(actors, actor)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("audit_log rows: %v", err)
	}
	details := make([]map[string]any, 0, len(raws))
	for _, raw := range raws {
		var detail map[string]any
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatalf("decode detail_json %s: %v", raw, err)
		}
		details = append(details, detail)
	}
	return details, actors
}

// routerState reads what the routes wrote, straight from the database: the
// trigger, the active version's id ("" for none), and how many versions and
// model_router audit rows exist.
func routerState(ctx context.Context, t *testing.T, rig testRig) (mode, active string, versions, audits int) {
	t.Helper()
	var activeID pgtype.UUID
	if err := rig.pool.QueryRow(ctx, `SELECT model_router_mode, model_router_parameters_id FROM platform_settings WHERE id = 1`).Scan(&mode, &activeID); err != nil {
		t.Fatalf("read platform_settings: %v", err)
	}
	if activeID.Valid {
		active = activeID.String()
	}
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM model_router_parameters`).Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE resource_type = 'platform' AND resource_id = 'model_router'`).Scan(&audits); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	return mode, active, versions, audits
}

// TestModelRouter_TriggerDefaultsAndChanges: every role reads the trigger
// at its default, shadow, never changed and with no version; an
// administrator turns it off and back to shadow, each change answering
// the router with who, when and the trimmed reason, and writing one
// model_router.mode_changed row naming the mode before and after; each
// change counts one more generation of the trigger (the session actor's
// test of whether a pick still applies); setting the mode it has is
// refused 409 and changes nothing; enforcing is set like any other mode.
func TestModelRouter_TriggerDefaultsAndChanges(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	generation := func() int64 {
		t.Helper()
		var g int64
		if err := rig.pool.QueryRow(ctx, `SELECT COALESCE((SELECT model_router_mode_generation FROM platform_settings WHERE id = 1), 0)`).Scan(&g); err != nil {
			t.Fatalf("read the trigger's generation: %v", err)
		}
		return g
	}
	before := generation()
	admin, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	_, viewerToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleViewer)

	var read restdtos.ModelRouter
	if status := rig.doJSON(t, http.MethodGet, "/api/model-router", nil, &read, viewerToken); status != http.StatusOK {
		t.Fatalf("viewer GET status = %d, want 200", status)
	}
	if read.Mode != restdtos.ModelRouterModeShadow || read.ModeChange != nil || read.ActiveVersionId != nil || len(read.Versions) != 0 {
		t.Fatalf("GET before any change = %+v, want shadow, never changed, no version", read)
	}

	var off restdtos.ModelRouter
	if status := rig.doJSON(t, http.MethodPut, "/api/model-router/mode", []byte(`{"mode":"off","reason":"  quiet for a week  "}`), &off, adminToken); status != http.StatusOK {
		t.Fatalf("PUT off status = %d, want 200", status)
	}
	if off.Mode != restdtos.ModelRouterModeOff || off.ModeChange == nil || off.ModeChange.Reason != "quiet for a week" ||
		off.ModeChange.ChangedByUserId == nil || *off.ModeChange.ChangedByUserId != admin.ID.String() ||
		off.ModeChange.ChangedByDisplayName == nil || *off.ModeChange.ChangedByDisplayName != admin.DisplayName || off.ModeChange.ChangedAt.IsZero() {
		t.Fatalf("PUT off answered %+v (change %+v), want off by the admin with the trimmed reason", off, off.ModeChange)
	}
	if mode, _, _, _ := routerState(ctx, t, rig); mode != "off" || generation() != before+1 {
		t.Fatalf("platform_settings.model_router_mode = %q at generation %d after the off, want off at %d", mode, generation(), before+1)
	}
	details, actors := routerAuditRows(ctx, t, rig, "model_router.mode_changed")
	if len(details) != 1 || details[0]["from"] != "shadow" || details[0]["to"] != "off" || details[0]["reason"] != "quiet for a week" || actors[0] != admin.ID {
		t.Fatalf("model_router.mode_changed rows = %v by %v, want one, shadow to off, by the admin", details, actors)
	}

	if status := rig.doJSON(t, http.MethodPut, "/api/model-router/mode", []byte(`{"mode":"off","reason":"again"}`), nil, adminToken); status != http.StatusConflict {
		t.Fatalf("PUT the mode it has: status = %d, want 409", status)
	}
	if mode, _, _, audits := routerState(ctx, t, rig); mode != "off" || audits != 1 || generation() != before+1 {
		t.Fatalf("after the refusal: mode %q, %d audit rows, generation %d; want off, the one row, still %d", mode, audits, generation(), before+1)
	}

	var on restdtos.ModelRouter
	if status := rig.doJSON(t, http.MethodPut, "/api/model-router/mode", []byte(`{"mode":"enforcing","reason":"turn it on"}`), &on, adminToken); status != http.StatusOK || on.Mode != restdtos.ModelRouterModeEnforcing {
		t.Fatalf("PUT enforcing: status %d, mode %q; want 200 and enforcing", status, on.Mode)
	}
	if mode, _, _, _ := routerState(ctx, t, rig); mode != "enforcing" || generation() != before+2 {
		t.Fatalf("platform_settings.model_router_mode = %q at generation %d after the enforcing, want enforcing at %d", mode, generation(), before+2)
	}

	var back restdtos.ModelRouter
	if status := rig.doJSON(t, http.MethodPut, "/api/model-router/mode", []byte(`{"mode":"shadow","reason":"collect again"}`), &back, adminToken); status != http.StatusOK || back.Mode != restdtos.ModelRouterModeShadow {
		t.Fatalf("PUT shadow: status %d, mode %q; want 200 and shadow", status, back.Mode)
	}
	if details, _ := routerAuditRows(ctx, t, rig, "model_router.mode_changed"); len(details) != 3 ||
		details[1]["from"] != "off" || details[1]["to"] != "enforcing" || details[2]["from"] != "enforcing" || details[2]["to"] != "shadow" {
		t.Fatalf("model_router.mode_changed rows = %v, want two more, off to enforcing then enforcing to shadow", details)
	}
}

// TestModelRouter_Refusals pins every refusal of the three writes: admin
// only, never without a cookie, a malformed or out-of-bounds body 400, an
// unknown version 404. None writes the trigger, a version or an audit row.
func TestModelRouter_Refusals(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)

	for _, tc := range []struct {
		name   string
		role   sqlcgen.UserRole
		noAuth bool
		method string
		path   string
		body   string
		want   int
	}{
		{name: "viewer sets the trigger", role: sqlcgen.UserRoleViewer, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"x"}`, want: http.StatusForbidden},
		{name: "member sets the trigger", role: sqlcgen.UserRoleMember, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"x"}`, want: http.StatusForbidden},
		{name: "maintainer sets the trigger", role: sqlcgen.UserRoleMaintainer, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"x"}`, want: http.StatusForbidden},
		{name: "maintainer saves a version", role: sqlcgen.UserRoleMaintainer, method: http.MethodPost, path: "/api/model-router/parameters", body: string(versionBody(routerParams, "")), want: http.StatusForbidden},
		{name: "member activates a version", role: sqlcgen.UserRoleMember, method: http.MethodPost, path: "/api/model-router/parameters/00000000-0000-0000-0000-000000000001/activate", want: http.StatusForbidden},
		{name: "no cookie", noAuth: true, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"x"}`, want: http.StatusUnauthorized},
		{name: "no cookie reads", noAuth: true, method: http.MethodGet, path: "/api/model-router", want: http.StatusUnauthorized},
		{name: "blank reason", role: sqlcgen.UserRoleAdmin, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"   "}`, want: http.StatusBadRequest},
		{name: "missing reason", role: sqlcgen.UserRoleAdmin, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off"}`, want: http.StatusBadRequest},
		{name: "501-character reason", role: sqlcgen.UserRoleAdmin, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"` + strings.Repeat("é", 501) + `"}`, want: http.StatusBadRequest},
		{name: "NUL in the reason", role: sqlcgen.UserRoleAdmin, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"a\u0000b"}`, want: http.StatusBadRequest},
		{name: "unknown mode", role: sqlcgen.UserRoleAdmin, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"auto","reason":"x"}`, want: http.StatusBadRequest},
		{name: "mistyped mode", role: sqlcgen.UserRoleAdmin, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"Off","reason":"x"}`, want: http.StatusBadRequest},
		{name: "unknown key on the trigger", role: sqlcgen.UserRoleAdmin, method: http.MethodPut, path: "/api/model-router/mode", body: `{"mode":"off","reason":"x","scope":"repo"}`, want: http.StatusBadRequest},
		{name: "unknown key in a level", role: sqlcgen.UserRoleAdmin, method: http.MethodPost, path: "/api/model-router/parameters",
			body: string(versionBody(strings.Replace(routerParams, `"fallback": null`, `"fallback": null, "fallbak": "x"`, 1), "")), want: http.StatusBadRequest},
		{name: "thresholds missing", role: sqlcgen.UserRoleAdmin, method: http.MethodPost, path: "/api/model-router/parameters",
			body: string(versionBody(strings.Replace(routerParams, `"thresholds": {"XS": 0.1, "S": 0.15, "M": 0.2, "L": 0.25},`, ``, 1), "")), want: http.StatusBadRequest},
		{name: "no parameters", role: sqlcgen.UserRoleAdmin, method: http.MethodPost, path: "/api/model-router/parameters", body: `{"note":"empty"}`, want: http.StatusBadRequest},
		{name: "malformed version id", role: sqlcgen.UserRoleAdmin, method: http.MethodPost, path: "/api/model-router/parameters/rp-0123456789ab/activate", want: http.StatusBadRequest},
		{name: "unknown version", role: sqlcgen.UserRoleAdmin, method: http.MethodPost, path: "/api/model-router/parameters/00000000-0000-0000-0000-000000000001/activate", want: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := ""
			if !tc.noAuth {
				_, token = createUserWithRole(ctx, t, rig, tc.role)
			}
			var body []byte
			if tc.body != "" {
				body = []byte(tc.body)
			}
			if status := rig.doJSON(t, tc.method, tc.path, body, nil, token); status != tc.want {
				t.Fatalf("status = %d, want %d", status, tc.want)
			}
		})
	}
	if mode, active, versions, audits := routerState(ctx, t, rig); mode != "shadow" || active != "" || versions != 0 || audits != 0 {
		t.Fatalf("after the refusals: mode %q, active %q, %d versions, %d audit rows; want shadow and nothing written", mode, active, versions, audits)
	}
}

// TestModelRouter_MCPGrantRefused: an administrator's credential held by
// an agent -- a request carrying an MCP grant -- never changes the trigger
// or a version, even past the cookie gate.
func TestModelRouter_MCPGrantRefused(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)
	admin, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	var saved restdtos.ModelRouterVersion
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters", versionBody(routerParams, ""), &saved, adminToken); status != http.StatusCreated {
		t.Fatalf("save a version: status %d, want 201", status)
	}
	deps := rig.modelRouterDeps()

	router := chi.NewRouter()
	withGrant := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c := platform.WithUser(r.Context(), platform.AuthenticatedUser{ID: admin.ID.String(), Role: string(sqlcgen.UserRoleAdmin)})
			c = platform.WithMCPGrant(c, platform.MCPGrant{GrantID: "grant-1", ClientID: "client-1", Scopes: []string{"mcp:write"}})
			h(w, r.WithContext(c))
		}
	}
	router.Put("/api/model-router/mode", withGrant(httpapi.PutModelRouterMode(deps)))
	router.Post("/api/model-router/parameters", withGrant(httpapi.CreateModelRouterVersion(deps)))
	router.Post("/api/model-router/parameters/{versionID}/activate", withGrant(httpapi.ActivateModelRouterVersion(deps)))

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/model-router/mode", `{"mode":"off","reason":"from an agent"}`},
		{http.MethodPost, "/api/model-router/parameters", string(versionBody(strings.Replace(routerParams, "0.25", "0.3", 1), ""))},
		{http.MethodPost, "/api/model-router/parameters/" + saved.Id + "/activate", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(tc.body)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "interactive session") {
			t.Fatalf("%s %s with an MCP grant: status %d, body %s; want 403 naming the interactive session", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if mode, active, versions, _ := routerState(ctx, t, rig); mode != "shadow" || active != "" || versions != 1 {
		t.Fatalf("after the MCP grant: mode %q, active %q, %d versions; want nothing changed", mode, active, versions)
	}
}

// TestModelRouter_SaveAndActivate: an administrator saves a version, named
// by its content's hash, not active, audited; the same content written
// otherwise is refused 409 naming it; activating it makes it active,
// audited with no previous version; activating it again is 409; a second
// version activated names the first as the previous one; and a version
// whose model went inactive since it was saved can no longer be
// activated, naming the field.
func TestModelRouter_SaveAndActivate(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)
	admin, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	var want modelrouter.Parameters
	if err := json.Unmarshal([]byte(routerParams), &want); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	wantVersion, _, err := modelrouter.Version(want)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}

	var first restdtos.ModelRouterVersion
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters", versionBody(routerParams, "  first try  "), &first, token); status != http.StatusCreated {
		t.Fatalf("save: status %d, want 201", status)
	}
	if first.Version != wantVersion || first.Active || first.Note == nil || *first.Note != "first try" ||
		first.CreatedByUserId == nil || *first.CreatedByUserId != admin.ID.String() || first.CreatedByDisplayName == nil {
		t.Fatalf("saved = %+v, want version %s, not active, the trimmed note, by the admin", first, wantVersion)
	}
	xs := first.Parameters.Levels.XS
	if xs == nil || xs.Model != "anthropic/claude-fable-5" || xs.Fallback == nil || *xs.Fallback != "anthropic/claude-live-1" ||
		first.Parameters.Levels.L == nil || first.Parameters.Levels.L.Fallback != nil || first.Parameters.Levels.M != nil ||
		first.Parameters.Calibration != nil || first.Parameters.Thresholds.L != 0.25 || first.Parameters.NoRatingLevel != "L" {
		t.Fatalf("saved parameters = %+v, want the request's content back", first.Parameters)
	}
	if details, _ := routerAuditRows(ctx, t, rig, "model_router.parameters_created"); len(details) != 1 || details[0]["version"] != wantVersion || details[0]["versionId"] != first.Id || details[0]["note"] != "first try" {
		t.Fatalf("model_router.parameters_created rows = %v, want one naming %s", details, wantVersion)
	}

	// The same content, its keys in another order, its numbers written
	// otherwise and with another note, already has a name.
	reordered := `{"levels": {"L": {"fallback": null, "effortMax": "medium", "effortMin": "low", "effort": "medium", "model": "anthropic/claude-live-1"},
		"XS": {"fallback": "anthropic/claude-live-1", "effortMax": "medium", "effortMin": "low", "effort": "low", "model": "anthropic/claude-fable-5"}},
		"noRatingLevel": "L", "thresholds": {"L": 0.250, "M": 0.20, "S": 0.15, "XS": 0.10}, "calibration": null,
		"rater": {"maxInputChars": 8000, "instruction": "Rate how hard the requested work is, not how many tool calls it might take.", "model": "anthropic/rater-small"}}`
	rec := routerDo(t, rig, http.MethodPost, "/api/model-router/parameters", versionBody(reordered, "another note"), token)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), wantVersion) {
		t.Fatalf("the same content again: status %d, body %s; want 409 naming %s", rec.Code, rec.Body.String(), wantVersion)
	}

	var activated restdtos.ModelRouter
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters/"+first.Id+"/activate", nil, &activated, token); status != http.StatusOK {
		t.Fatalf("activate: status %d, want 200", status)
	}
	if activated.ActiveVersionId == nil || *activated.ActiveVersionId != first.Id || len(activated.Versions) != 1 || !activated.Versions[0].Active {
		t.Fatalf("after the activation = %+v, want the version active", activated)
	}
	details, _ := routerAuditRows(ctx, t, rig, "model_router.parameters_activated")
	if len(details) != 1 || details[0]["versionId"] != first.Id || details[0]["previousVersionId"] != nil || details[0]["previousVersion"] != nil {
		t.Fatalf("model_router.parameters_activated rows = %v, want one, with no previous version", details)
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters/"+first.Id+"/activate", nil, nil, token); status != http.StatusConflict {
		t.Fatalf("activate the active version: status %d, want 409", status)
	}

	var second restdtos.ModelRouterVersion
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters", versionBody(strings.Replace(routerParams, "0.25", "0.3", 1), ""), &second, token); status != http.StatusCreated {
		t.Fatalf("save a second version: status %d, want 201", status)
	}
	if second.Version == first.Version || second.Note != nil {
		t.Fatalf("second = %+v, want another name and no note", second)
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters/"+second.Id+"/activate", nil, &activated, token); status != http.StatusOK {
		t.Fatalf("activate the second: status %d, want 200", status)
	}
	if len(activated.Versions) != 2 || activated.Versions[0].Id != second.Id || !activated.Versions[0].Active || activated.Versions[1].Active {
		t.Fatalf("versions = %+v, want the second first and active, the first inactive", activated.Versions)
	}
	if details, _ := routerAuditRows(ctx, t, rig, "model_router.parameters_activated"); len(details) != 2 || details[1]["previousVersionId"] != first.Id || details[1]["previousVersion"] != first.Version {
		t.Fatalf("model_router.parameters_activated rows = %v, want the second naming the first as previous", details)
	}

	// claude-live-1 is retired: the first version names it, so it can no
	// longer be activated, and the second stays active.
	if _, err := rig.pool.Exec(ctx, `UPDATE added_models SET retired_at = now() WHERE model_id = 'claude-live-1'`); err != nil {
		t.Fatalf("retire claude-live-1: %v", err)
	}
	rec = routerDo(t, rig, http.MethodPost, "/api/model-router/parameters/"+first.Id+"/activate", nil, token)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "can no longer be activated") || !strings.Contains(rec.Body.String(), "parameters.levels.XS.fallback") {
		t.Fatalf("activate a version naming a retired model: status %d, body %s; want 422 naming parameters.levels.XS.fallback", rec.Code, rec.Body.String())
	}
	if _, active, versions, _ := routerState(ctx, t, rig); active != second.Id || versions != 2 {
		t.Fatalf("after the refused activation: active %q, %d versions; want the second, two", active, versions)
	}
}

// TestModelRouter_VersionChecks: a version naming a model that cannot be
// picked, an effort the model does not serve, a rater the port does not
// run, or a note out of bounds is refused 422 naming the field, and
// nothing is written.
func TestModelRouter_VersionChecks(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	for _, tc := range []struct {
		name, params, note, wantField, wantIn string
	}{
		{name: "an unpriced generated model", params: strings.Replace(routerParams, `"model": "anthropic/claude-fable-5"`, `"model": "google/gemma-4-26b-a4b-it"`, 1),
			wantField: "parameters.levels.XS.model", wantIn: "no price"},
		{name: "an added model not active", params: strings.Replace(routerParams, `"model": "anthropic/claude-live-1"`, `"model": "anthropic/claude-next-1"`, 1),
			wantField: "parameters.levels.L.model", wantIn: "probe_pending"},
		{name: "a model found nowhere", params: strings.Replace(routerParams, `"model": "anthropic/claude-fable-5"`, `"model": "anthropic/no-such-model"`, 1),
			wantField: "parameters.levels.XS.model", wantIn: "neither"},
		{name: "an effort the added model's probe did not keep", params: strings.Replace(routerParams, `"effort": "medium", "effortMin": "low", "effortMax": "medium", "fallback": null`, `"effort": "high", "effortMin": "low", "effortMax": "high", "fallback": null`, 1),
			wantField: "parameters.levels.L.effort", wantIn: "serves"},
		{name: "a rater the port does not run", params: strings.Replace(routerParams, `"anthropic/rater-small"`, `"openai/rater-small"`, 1),
			wantField: "parameters.rater.model", wantIn: "does not run"},
		{name: "a threshold at 1", params: strings.Replace(routerParams, `"L": 0.25`, `"L": 1`, 1),
			wantField: "parameters.thresholds.L", wantIn: "below 1"},
		{name: "a note too long", params: routerParams, note: strings.Repeat("é", 501),
			wantField: "note", wantIn: "at most 500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := routerDo(t, rig, http.MethodPost, "/api/model-router/parameters", versionBody(tc.params, tc.note), token)
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.wantField+":") || !strings.Contains(rec.Body.String(), tc.wantIn) {
				t.Fatalf("status %d, body %s; want 422 naming %s and %q", rec.Code, rec.Body.String(), tc.wantField, tc.wantIn)
			}
		})
	}
	if _, _, versions, audits := routerState(ctx, t, rig); versions != 0 || audits != 0 {
		t.Fatalf("after the refusals: %d versions, %d audit rows; want none", versions, audits)
	}
}

// TestModelRouter_AuditInTheSameTransaction: each write and its audit row
// commit together (§13.3): an audit insert that fails fails the request
// and leaves the trigger, the versions and the active version as they
// were.
func TestModelRouter_AuditInTheSameTransaction(t *testing.T) {
	t.Run("trigger", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		failAuditInserts(ctx, t, rig, "model_router.mode_changed")
		if status := rig.doJSON(t, http.MethodPut, "/api/model-router/mode", []byte(`{"mode":"off","reason":"an incident"}`), nil, token); status != http.StatusInternalServerError {
			t.Fatalf("PUT with a failing audit: status %d, want 500", status)
		}
		if mode, _, _, _ := routerState(ctx, t, rig); mode != "shadow" {
			t.Fatalf("mode = %q although its audit row was never written, want shadow", mode)
		}
	})
	t.Run("save", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		seedServeTestModels(ctx, t, rig)
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		failAuditInserts(ctx, t, rig, "model_router.parameters_created")
		if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters", versionBody(routerParams, ""), nil, token); status != http.StatusInternalServerError {
			t.Fatalf("save with a failing audit: status %d, want 500", status)
		}
		if _, _, versions, _ := routerState(ctx, t, rig); versions != 0 {
			t.Fatalf("%d versions although the audit row was never written, want none", versions)
		}
	})
	t.Run("activate", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		seedServeTestModels(ctx, t, rig)
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		var saved restdtos.ModelRouterVersion
		if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters", versionBody(routerParams, ""), &saved, token); status != http.StatusCreated {
			t.Fatalf("save: status %d, want 201", status)
		}
		failAuditInserts(ctx, t, rig, "model_router.parameters_activated")
		if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters/"+saved.Id+"/activate", nil, nil, token); status != http.StatusInternalServerError {
			t.Fatalf("activate with a failing audit: status %d, want 500", status)
		}
		if _, active, _, _ := routerState(ctx, t, rig); active != "" {
			t.Fatalf("active version %q although its audit row was never written, want none", active)
		}
	})
	// The converse: a change whose commit fails leaves no audit row, so
	// the audit row is never written outside the change's transaction.
	t.Run("commit fails", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		seedServeTestModels(ctx, t, rig)
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		for _, stmt := range []string{
			`CREATE OR REPLACE FUNCTION model_router_test_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected commit failure'; END $$`,
			`CREATE CONSTRAINT TRIGGER model_router_test_fail_commit_settings AFTER UPDATE ON platform_settings DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION model_router_test_fail_commit()`,
			`CREATE CONSTRAINT TRIGGER model_router_test_fail_commit_versions AFTER INSERT ON model_router_parameters DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION model_router_test_fail_commit()`,
		} {
			if _, err := rig.pool.Exec(ctx, stmt); err != nil {
				t.Fatalf("inject the commit failure: %v", err)
			}
		}
		t.Cleanup(func() {
			_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS model_router_test_fail_commit_settings ON platform_settings`)
			_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS model_router_test_fail_commit_versions ON model_router_parameters`)
			_, _ = rig.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS model_router_test_fail_commit()`)
		})
		if status := rig.doJSON(t, http.MethodPut, "/api/model-router/mode", []byte(`{"mode":"off","reason":"an incident"}`), nil, token); status != http.StatusInternalServerError {
			t.Fatalf("PUT whose commit fails: status %d, want 500", status)
		}
		if status := rig.doJSON(t, http.MethodPost, "/api/model-router/parameters", versionBody(routerParams, ""), nil, token); status != http.StatusInternalServerError {
			t.Fatalf("save whose commit fails: status %d, want 500", status)
		}
		if mode, _, versions, audits := routerState(ctx, t, rig); mode != "shadow" || versions != 0 || audits != 0 {
			t.Fatalf("after failed commits: mode %q, %d versions, %d audit rows; want shadow and nothing written", mode, versions, audits)
		}
	})
}
