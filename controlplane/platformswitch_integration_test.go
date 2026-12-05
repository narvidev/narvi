//go:build integration

package controlplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/platform"
)

// TestPlatformSwitches_ProductionRouter proves Build's wiring of technical
// plan §40.2's amendment on its own router, with no restart between
// steps: the administrator's routes are mounted behind the cookie gate; an
// ingress webhook turned off answers what an unmounted route answers, and
// GitHub outbound off refuses the GitHub webhook too; dynamic registration
// turned off answers the disabled 503 on /oauth/register; the MCP surface
// turned off answers it on /mcp, every /oauth route and both discovery
// documents; and each comes back once cleared.
func TestPlatformSwitches_ProductionRouter(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("NARVI_MCP_ENABLED", "true")
	t.Setenv("NARVI_MCP_DCR_ENABLED", "true")
	pool, connStr := newTestPool(t)
	t.Setenv("NARVI_DATABASE_URL", connStr)
	cfg, err := platform.Load()
	if err != nil {
		t.Fatalf("platform.Load: %v", err)
	}
	app, err := Build(context.Background(), cfg, pool)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	ctx := oauthTestCtx(t)
	settings := postgres.NewPlatformSettingsStore(pool)
	off := func(s platformswitch.Switch) {
		t.Helper()
		if _, err := settings.TurnSwitchOff(ctx, string(s), pgtype.UUID{}, "an incident"); err != nil {
			t.Fatalf("turn %s off: %v", s, err)
		}
	}
	clearOff := func(s platformswitch.Switch) {
		t.Helper()
		if _, err := settings.ClearSwitch(ctx, string(s)); err != nil {
			t.Fatalf("clear %s: %v", s, err)
		}
	}
	post := func(path, body, cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: cookie})
		}
		rec := httptest.NewRecorder()
		app.Router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("admin routes", func(t *testing.T) {
		_, adminCookie := createRouterUser(ctx, t, pool, sqlcgen.UserRoleAdmin)
		rec := post("/api/platform-switches/ingress_linear/off", `{"reason":"through the router"}`, adminCookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST off: status %d body %s, want 200", rec.Code, rec.Body.String())
		}
		rec = serveRouter(app.Router, http.MethodGet, "/api/platform-switches", adminCookie)
		var got restdtos.PlatformSwitches
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("GET: status %d body %s, want 200", rec.Code, rec.Body.String())
		}
		for _, dto := range got.Switches {
			wantConfigured := dto.Name != restdtos.PlatformSwitchNameMcpCimd || cfg.MCPCIMDEnabled
			if dto.Configured != wantConfigured {
				t.Errorf("%s configured = %v, want %v (this replica's environment)", dto.Name, dto.Configured, wantConfigured)
			}
			if wantOff := dto.Name == restdtos.PlatformSwitchNameIngressLinear; dto.TurnedOff != wantOff {
				t.Errorf("%s turned off = %v, want %v", dto.Name, dto.TurnedOff, wantOff)
			}
		}
		if rec := post("/api/platform-switches/ingress_linear/clear", "", adminCookie); rec.Code != http.StatusOK {
			t.Fatalf("POST clear: status %d body %s, want 200", rec.Code, rec.Body.String())
		}
		if rec := post("/api/platform-switches/ingress_linear/off", `{"reason":"no cookie"}`, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST off with no cookie: status %d, want 401", rec.Code)
		}
	})

	t.Run("ingress", func(t *testing.T) {
		unmounted := httptest.NewRecorder()
		http.NotFound(unmounted, httptest.NewRequest(http.MethodPost, "/webhooks/slack", nil))
		for _, tc := range []struct {
			path string
			turn platformswitch.Switch
		}{
			{"/webhooks/slack", platformswitch.IngressSlack},
			{"/webhooks/slack/interactive", platformswitch.IngressSlack},
			{"/webhooks/linear", platformswitch.IngressLinear},
			{"/webhooks/github", platformswitch.IngressGitHub},
			{"/webhooks/github", platformswitch.OutboundGitHub},
		} {
			if rec := post(tc.path, `{}`, ""); rec.Code == http.StatusNotFound {
				t.Fatalf("POST %s before the off: 404, want the handler's own refusal of an unsigned request", tc.path)
			}
			off(tc.turn)
			rec := post(tc.path, `{}`, "")
			if rec.Code != unmounted.Code || rec.Body.String() != unmounted.Body.String() {
				t.Errorf("POST %s with %s off: status %d body %q, want an unmounted route's %d %q", tc.path, tc.turn, rec.Code, rec.Body.String(), unmounted.Code, unmounted.Body.String())
			}
			clearOff(tc.turn)
			if rec := post(tc.path, `{}`, ""); rec.Code == http.StatusNotFound {
				t.Errorf("POST %s after the clear: 404, want the handler again", tc.path)
			}
		}
		if rec := serveRouter(app.Router, http.MethodGet, "/auth/linear/install", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET /auth/linear/install before the off: status %d, want the cookie gate's 401", rec.Code)
		}
		off(platformswitch.IngressLinear)
		if rec := serveRouter(app.Router, http.MethodGet, "/auth/linear/install", ""); rec.Code != http.StatusNotFound {
			t.Errorf("GET /auth/linear/install with Linear ingress off: status %d, want 404", rec.Code)
		}
		clearOff(platformswitch.IngressLinear)
	})

	// The bearer gate Build wires reads the mechanisms at runtime: a
	// metadata-document client's and a dynamic client's live token are
	// refused on /mcp while their mechanism is off at runtime, and accepted
	// again once it is cleared; a pre-registered client's never is.
	t.Run("mcp bearer", func(t *testing.T) {
		member, _ := createRouterUser(ctx, t, pool, sqlcgen.UserRoleMember)
		call := func(token string) int {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			app.Router.ServeHTTP(rec, req)
			return rec.Code
		}
		preregistered := mintBuildBearer(ctx, t, pool, cfg, member.ID)
		for _, tc := range []struct {
			kind string
			s    platformswitch.Switch
		}{
			{"metadata_document", platformswitch.MCPCIMD},
			{"dynamic", platformswitch.MCPDCR},
		} {
			token := mintBuildBearerOfKind(ctx, t, pool, cfg, member.ID, tc.kind)
			if code := call(token); code == http.StatusUnauthorized {
				t.Fatalf("%s client's token before the off: 401, want it accepted", tc.kind)
			}
			off(tc.s)
			if code := call(token); code != http.StatusUnauthorized {
				t.Errorf("%s client's token with %s off at runtime: status %d, want 401", tc.kind, tc.s, code)
			}
			if code := call(preregistered); code == http.StatusUnauthorized {
				t.Errorf("pre-registered client's token with %s off: 401, want it accepted", tc.s)
			}
			clearOff(tc.s)
			if code := call(token); code == http.StatusUnauthorized {
				t.Errorf("%s client's token after the clear: 401, want it accepted again", tc.kind)
			}
		}
	})

	t.Run("mcp", func(t *testing.T) {
		disabled := func(rec *httptest.ResponseRecorder) bool {
			return rec.Code == http.StatusServiceUnavailable && rec.Body.String() == mcpDisabledBody && rec.Header().Get("Content-Type") == "application/json"
		}
		if rec := post("/oauth/register", `{}`, ""); disabled(rec) {
			t.Fatal("POST /oauth/register before the off answers the disabled 503")
		}
		off(platformswitch.MCPDCR)
		if rec := post("/oauth/register", `{}`, ""); !disabled(rec) {
			t.Errorf("POST /oauth/register with dynamic registration off: status %d body %s, want the disabled 503", rec.Code, rec.Body.String())
		}
		if rec := serveRouter(app.Router, http.MethodGet, "/.well-known/oauth-authorization-server/oauth", ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "registration_endpoint") {
			t.Errorf("authorization server metadata with dynamic registration off: status %d body %s, want 200 with no registration endpoint", rec.Code, rec.Body.String())
		}
		clearOff(platformswitch.MCPDCR)

		routes := []struct{ method, path string }{
			{http.MethodGet, "/.well-known/oauth-protected-resource/mcp"},
			{http.MethodGet, "/.well-known/oauth-authorization-server/oauth"},
			{http.MethodGet, "/oauth/authorize"},
			{http.MethodGet, "/oauth/consent"},
			{http.MethodPost, "/oauth/consent"},
			{http.MethodPost, "/oauth/token"},
			{http.MethodPost, "/oauth/revoke"},
			{http.MethodPost, "/oauth/register"},
			{http.MethodPost, "/mcp"},
		}
		off(platformswitch.MCP)
		for _, route := range routes {
			if rec := serveRouter(app.Router, route.method, route.path, ""); !disabled(rec) {
				t.Errorf("%s %s with the MCP surface off: status %d body %s, want the disabled 503", route.method, route.path, rec.Code, rec.Body.String())
			}
		}
		clearOff(platformswitch.MCP)
		if rec := serveRouter(app.Router, http.MethodGet, "/.well-known/oauth-protected-resource/mcp", ""); rec.Code != http.StatusOK {
			t.Errorf("discovery after the clear: status %d, want 200", rec.Code)
		}
		if rec := serveRouter(app.Router, http.MethodPost, "/mcp", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("/mcp with no bearer after the clear: status %d, want the bearer gate's 401", rec.Code)
		}
	})
}

// mintBuildBearerOfKind is mintBuildBearer for a client of kind
// (metadata_document or dynamic): the same token, its client's kind
// changed in place, a metadata-document client with the stamps its kind
// requires.
func mintBuildBearerOfKind(ctx context.Context, t *testing.T, pool *pgxpool.Pool, cfg *platform.Config, userID pgtype.UUID, kind string) string {
	t.Helper()
	token := mintBuildBearer(ctx, t, pool, cfg, userID)
	fetched, stale := "NULL::timestamptz", "NULL::timestamptz"
	if kind == "metadata_document" {
		fetched, stale = "now()", "now() + interval '1 hour'"
	}
	tag, err := pool.Exec(ctx, `UPDATE mcp_oauth_clients c SET kind = $1::mcp_oauth_client_kind,
			client_id = CASE WHEN $1 = 'metadata_document' THEN 'https://client.example/'||c.client_id||'.json' ELSE c.client_id END,
			metadata_fetched_at = `+fetched+`, metadata_stale_at = `+stale+`
		FROM mcp_oauth_grants g JOIN mcp_oauth_access_tokens a ON a.grant_id = g.id
		WHERE g.client_id = c.id AND a.token_hash = $2`, kind, platform.HashToken(token))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the client %s: rows %d, err %v", kind, tag.RowsAffected(), err)
	}
	return token
}
