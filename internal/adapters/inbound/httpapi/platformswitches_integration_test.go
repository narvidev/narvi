//go:build integration

// Integration tests for technical plan §40.2's amendment at the HTTP edge:
// an administrator turns a platform switch off at runtime and clears it,
// through /api/platform-switches, each change audited in its own
// transaction; and an ingress route's gate (RequireSwitchOn) refuses the
// next request while its switch is off, exactly as an unmounted route
// does, with no restart -- against a real Postgres instance and this
// package's testRig.
package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	appplatformswitch "github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/platform"
)

// platformSwitchesDeps is the rig's wiring of the three routes: its own
// pool, stores and configuration, as controlplane/serve.go wires them.
func (r testRig) platformSwitchesDeps() httpapi.PlatformSwitchesDeps {
	return httpapi.PlatformSwitchesDeps{
		Pool:       r.pool,
		Settings:   narvipg.NewPlatformSettingsStore(r.pool),
		AuditLog:   r.auditLog,
		Configured: appplatformswitch.Configured(r.cfg),
	}
}

// switchAuditRows returns the detail of every audit_log row with action on
// the platform/<s> resource, oldest first, and its actor.
func switchAuditRows(ctx context.Context, t *testing.T, rig testRig, action string, s platformswitch.Switch) ([]map[string]any, []pgtype.UUID) {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT detail_json, actor_user_id FROM audit_log WHERE action = $1 AND resource_type = 'platform' AND resource_id = $2 ORDER BY id`, action, string(s))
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

// switchOffInDB reads platform_switch_off directly: the rows every gate
// reads.
func switchOffInDB(ctx context.Context, t *testing.T, rig testRig, s platformswitch.Switch) bool {
	t.Helper()
	names, err := narvipg.NewPlatformSettingsStore(rig.pool).PlatformSwitchOffs(ctx)
	if err != nil {
		t.Fatalf("read the runtime switches: %v", err)
	}
	return platformswitch.OffsOf(names)[s]
}

// switchDTO returns the entry for s in got.
func switchDTO(t *testing.T, got restdtos.PlatformSwitches, s platformswitch.Switch) restdtos.PlatformSwitch {
	t.Helper()
	for _, dto := range got.Switches {
		if string(dto.Name) == string(s) {
			return dto
		}
	}
	t.Fatalf("no %s in %+v", s, got)
	return restdtos.PlatformSwitch{}
}

// TestPlatformSwitches_AdminTurnsOffAndClears_Audited: an administrator's
// off stores the trimmed reason, answers every switch with this one off by
// the admin, is what every gate reads, and writes one
// platform_switch.turned_off row naming actor, switch and reason; the
// clear returns it to the environment's value and writes one
// platform_switch.cleared row naming what was cleared.
func TestPlatformSwitches_AdminTurnsOffAndClears_Audited(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	admin, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	var before restdtos.PlatformSwitches
	if status := rig.doJSON(t, http.MethodGet, "/api/platform-switches", nil, &before, token); status != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", status)
	}
	if len(before.Switches) != len(platformswitch.All()) {
		t.Fatalf("GET lists %d switches, want %d", len(before.Switches), len(platformswitch.All()))
	}
	if slack := switchDTO(t, before, platformswitch.IngressSlack); !slack.Configured || slack.TurnedOff || !slack.Effective || slack.Reason != nil || slack.TurnedOffAt != nil {
		t.Fatalf("Slack ingress before = %+v, want configured, on, no off", slack)
	}

	var got restdtos.PlatformSwitches
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/ingress_slack/off", []byte(`{"reason":"  a webhook storm  "}`), &got, token); status != http.StatusOK {
		t.Fatalf("off status = %d, want 200", status)
	}
	slack := switchDTO(t, got, platformswitch.IngressSlack)
	if !slack.Configured || !slack.TurnedOff || slack.Effective || slack.Reason == nil || *slack.Reason != "a webhook storm" ||
		slack.TurnedOffAt == nil || slack.TurnedOffByUserId == nil || *slack.TurnedOffByUserId != admin.ID.String() ||
		slack.TurnedOffByDisplayName == nil || *slack.TurnedOffByDisplayName != admin.DisplayName {
		t.Fatalf("off response for Slack ingress = %+v, want off by the admin with the trimmed reason", slack)
	}
	if linear := switchDTO(t, got, platformswitch.IngressLinear); linear.TurnedOff || !linear.Effective {
		t.Errorf("Linear ingress = %+v, want untouched", linear)
	}
	if !switchOffInDB(ctx, t, rig, platformswitch.IngressSlack) {
		t.Fatal("platform_switch_off holds no Slack ingress row after the off")
	}
	details, actors := switchAuditRows(ctx, t, rig, "platform_switch.turned_off", platformswitch.IngressSlack)
	if len(details) != 1 || actors[0] != admin.ID || details[0]["switch"] != "ingress_slack" || details[0]["reason"] != "a webhook storm" || details[0]["configured"] != true {
		t.Fatalf("platform_switch.turned_off rows = %v by %v, want one naming the switch and reason, by the admin", details, actors)
	}

	var cleared restdtos.PlatformSwitches
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/ingress_slack/clear", nil, &cleared, token); status != http.StatusOK {
		t.Fatalf("clear status = %d, want 200", status)
	}
	if slack := switchDTO(t, cleared, platformswitch.IngressSlack); slack.TurnedOff || !slack.Effective || slack.Reason != nil {
		t.Fatalf("clear response for Slack ingress = %+v, want back on", slack)
	}
	if switchOffInDB(ctx, t, rig, platformswitch.IngressSlack) {
		t.Fatal("platform_switch_off still holds the Slack ingress row after the clear")
	}
	details, actors = switchAuditRows(ctx, t, rig, "platform_switch.cleared", platformswitch.IngressSlack)
	if len(details) != 1 || actors[0] != admin.ID || details[0]["reason"] != "a webhook storm" || details[0]["turned_off_by"] != admin.ID.String() ||
		details[0]["turned_off_at"] == nil || details[0]["off_seconds"] == nil || details[0]["configured"] != true {
		t.Fatalf("platform_switch.cleared rows = %v by %v, want one naming what was cleared, by the admin", details, actors)
	}
}

// TestPlatformSwitches_ClearWhileConfiguredOff_StaysOff: a switch the
// environment has off may be turned off at runtime too (it only narrows),
// and clearing that off returns it to the environment's value -- off --
// never beyond it.
func TestPlatformSwitches_ClearWhileConfiguredOff_StaysOff(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	if rig.cfg.MCPDCREnabled {
		t.Fatal("the rig's configuration has dynamic client registration on; this test needs it off")
	}

	var got restdtos.PlatformSwitches
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/mcp_dcr/off", []byte(`{"reason":"keep it off across a rolling change"}`), &got, token); status != http.StatusOK {
		t.Fatalf("off of a switch the environment has off: status = %d, want 200", status)
	}
	if dcr := switchDTO(t, got, platformswitch.MCPDCR); dcr.Configured || !dcr.TurnedOff || dcr.Effective {
		t.Fatalf("after the off = %+v, want configured off, turned off, not effective", dcr)
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/mcp_dcr/clear", nil, &got, token); status != http.StatusOK {
		t.Fatalf("clear status = %d, want 200", status)
	}
	var read restdtos.PlatformSwitches
	if status := rig.doJSON(t, http.MethodGet, "/api/platform-switches", nil, &read, token); status != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", status)
	}
	if dcr := switchDTO(t, read, platformswitch.MCPDCR); dcr.Configured || dcr.TurnedOff || dcr.Effective {
		t.Fatalf("after the clear = %+v, want effective false: a clear never turns a switch on beyond its configuration", dcr)
	}
	details, _ := switchAuditRows(ctx, t, rig, "platform_switch.cleared", platformswitch.MCPDCR)
	if len(details) != 1 || details[0]["configured"] != false {
		t.Fatalf("platform_switch.cleared rows = %v, want one recording the environment's off", details)
	}
}

// TestPlatformSwitches_Refusals pins every refusal of the two writes:
// admin only; never with an MCP grant on the request; never without a
// cookie; an unknown switch 404; 409 for a second off, a clear of a switch
// not off, and GitHub outbound, which cannot be changed at runtime yet;
// 400 for a reason out of bounds. None writes a row or an audit entry.
func TestPlatformSwitches_Refusals(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	_, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)

	for _, tc := range []struct {
		name   string
		role   sqlcgen.UserRole
		noAuth bool
		path   string
		body   string
		want   int
	}{
		{name: "viewer turns off", role: sqlcgen.UserRoleViewer, path: "/api/platform-switches/ingress_slack/off", body: `{"reason":"x"}`, want: http.StatusForbidden},
		{name: "maintainer turns off", role: sqlcgen.UserRoleMaintainer, path: "/api/platform-switches/ingress_slack/off", body: `{"reason":"x"}`, want: http.StatusForbidden},
		{name: "member clears", role: sqlcgen.UserRoleMember, path: "/api/platform-switches/ingress_slack/clear", want: http.StatusForbidden},
		{name: "no cookie", noAuth: true, path: "/api/platform-switches/ingress_slack/off", body: `{"reason":"x"}`, want: http.StatusUnauthorized},
		{name: "unknown switch", role: sqlcgen.UserRoleAdmin, path: "/api/platform-switches/ingress_teams/off", body: `{"reason":"x"}`, want: http.StatusNotFound},
		{name: "mistyped case", role: sqlcgen.UserRoleAdmin, path: "/api/platform-switches/Ingress_Slack/off", body: `{"reason":"x"}`, want: http.StatusNotFound},
		{name: "clear a switch not off", role: sqlcgen.UserRoleAdmin, path: "/api/platform-switches/mcp/clear", want: http.StatusConflict},
		{name: "blank reason", role: sqlcgen.UserRoleAdmin, path: "/api/platform-switches/mcp/off", body: `{"reason":"   "}`, want: http.StatusBadRequest},
		{name: "missing reason", role: sqlcgen.UserRoleAdmin, path: "/api/platform-switches/mcp/off", body: `{}`, want: http.StatusBadRequest},
		{name: "501-character reason", role: sqlcgen.UserRoleAdmin, path: "/api/platform-switches/mcp/off", body: `{"reason":"` + strings.Repeat("é", 501) + `"}`, want: http.StatusBadRequest},
		{name: "NUL in the reason", role: sqlcgen.UserRoleAdmin, path: "/api/platform-switches/mcp/off", body: `{"reason":"a\u0000b"}`, want: http.StatusBadRequest},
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
			if status := rig.doJSON(t, http.MethodPost, tc.path, body, nil, token); status != tc.want {
				t.Fatalf("status = %d, want %d", status, tc.want)
			}
		})
	}
	if names, err := narvipg.NewPlatformSettingsStore(rig.pool).PlatformSwitchOffs(ctx); err != nil || len(names) != 0 {
		t.Fatalf("runtime offs after the refusals = %v (err %v), want none", names, err)
	}

	// A 500-character reason is accepted; a second off is refused and
	// keeps the first.
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/mcp/off", []byte(`{"reason":"`+strings.Repeat("é", 500)+`"}`), nil, adminToken); status != http.StatusOK {
		t.Fatalf("a 500-character reason: status = %d, want 200", status)
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/mcp/off", []byte(`{"reason":"a second off"}`), nil, adminToken); status != http.StatusConflict {
		t.Fatalf("a second off: status = %d, want 409", status)
	}
	var read restdtos.PlatformSwitches
	rig.doJSON(t, http.MethodGet, "/api/platform-switches", nil, &read, adminToken)
	if mcp := switchDTO(t, read, platformswitch.MCP); mcp.Reason == nil || *mcp.Reason != strings.Repeat("é", 500) {
		t.Fatalf("after a second off = %+v, want the first off kept", mcp)
	}
	if details, _ := switchAuditRows(ctx, t, rig, "platform_switch.turned_off", platformswitch.MCP); len(details) != 1 {
		t.Fatalf("%d platform_switch.turned_off rows, want the first alone", len(details))
	}
}

// TestPlatformSwitches_MCPGrantRefused: an administrator's credential held
// by an agent -- a request carrying an MCP grant, as auth.RequireMCPBearer
// attaches one -- never changes a switch, even past the cookie gate.
func TestPlatformSwitches_MCPGrantRefused(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	admin, _ := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	deps := rig.platformSwitchesDeps()

	router := chi.NewRouter()
	withGrant := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c := platform.WithUser(r.Context(), platform.AuthenticatedUser{ID: admin.ID.String(), Role: string(sqlcgen.UserRoleAdmin)})
			c = platform.WithMCPGrant(c, platform.MCPGrant{GrantID: "grant-1", ClientID: "client-1", Scopes: []string{"mcp:write"}})
			h(w, r.WithContext(c))
		}
	}
	router.Post("/api/platform-switches/{switch}/off", withGrant(httpapi.PostTurnPlatformSwitchOff(deps)))
	router.Post("/api/platform-switches/{switch}/clear", withGrant(httpapi.PostClearPlatformSwitch(deps)))

	if _, err := deps.Settings.TurnSwitchOff(ctx, string(platformswitch.MCP), pgtype.UUID{}, "an earlier off"); err != nil {
		t.Fatalf("seed an off: %v", err)
	}
	for _, path := range []string{"/api/platform-switches/ingress_slack/off", "/api/platform-switches/mcp/clear"} {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(`{"reason":"from an agent"}`)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "interactive session") {
			t.Fatalf("%s with an MCP grant: status %d, body %s; want 403 naming the interactive session", path, rec.Code, rec.Body.String())
		}
	}
	if switchOffInDB(ctx, t, rig, platformswitch.IngressSlack) || !switchOffInDB(ctx, t, rig, platformswitch.MCP) {
		t.Fatal("an MCP grant changed a switch")
	}
}

// TestPlatformSwitches_AuditInTheSameTransaction: the change and its audit
// row commit together (§13.3). An audit insert that fails fails the
// request and leaves the switch as it was.
func TestPlatformSwitches_AuditInTheSameTransaction(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		failAuditInserts(ctx, t, rig, "platform_switch.turned_off")
		if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/ingress_linear/off", []byte(`{"reason":"an incident"}`), nil, token); status != http.StatusInternalServerError {
			t.Fatalf("off with a failing audit: status = %d, want 500", status)
		}
		if switchOffInDB(ctx, t, rig, platformswitch.IngressLinear) {
			t.Fatal("the switch is off although its platform_switch.turned_off row was never written")
		}
	})
	t.Run("clear", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/ingress_linear/off", []byte(`{"reason":"an incident"}`), nil, token); status != http.StatusOK {
			t.Fatalf("off status = %d, want 200", status)
		}
		failAuditInserts(ctx, t, rig, "platform_switch.cleared")
		if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/ingress_linear/clear", nil, nil, token); status != http.StatusInternalServerError {
			t.Fatalf("clear with a failing audit: status = %d, want 500", status)
		}
		if !switchOffInDB(ctx, t, rig, platformswitch.IngressLinear) {
			t.Fatal("the switch was cleared although its platform_switch.cleared row was never written")
		}
	})
	// The converse: a change whose commit fails leaves no audit row, so
	// the audit row is never written outside the change's transaction.
	t.Run("commit fails", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
		for _, stmt := range []string{
			`CREATE OR REPLACE FUNCTION platform_switch_test_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected commit failure'; END $$`,
			`CREATE CONSTRAINT TRIGGER platform_switch_test_fail_commit AFTER INSERT ON platform_switch_off DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION platform_switch_test_fail_commit()`,
		} {
			if _, err := rig.pool.Exec(ctx, stmt); err != nil {
				t.Fatalf("inject the commit failure: %v", err)
			}
		}
		t.Cleanup(func() {
			_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS platform_switch_test_fail_commit ON platform_switch_off`)
			_, _ = rig.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS platform_switch_test_fail_commit()`)
		})
		if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/ingress_linear/off", []byte(`{"reason":"an incident"}`), nil, token); status != http.StatusInternalServerError {
			t.Fatalf("off whose commit fails: status = %d, want 500", status)
		}
		if details, _ := switchAuditRows(ctx, t, rig, "platform_switch.turned_off", platformswitch.IngressLinear); len(details) != 0 {
			t.Fatalf("platform_switch.turned_off rows = %v after a failed commit, want none", details)
		}
	})
}

// TestPlatformSwitches_ImpliedOffReported: an administrator turns GitHub
// outbound off at runtime through the API, audited with the GitHub ingress
// it implies; every role then reads GitHub ingress as implied off, not
// turned off itself; and the clear brings GitHub ingress back with it.
func TestPlatformSwitches_ImpliedOffReported(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	admin, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleViewer)
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/outbound_github/off", []byte(`{"reason":"a bot token leak"}`), nil, adminToken); status != http.StatusOK {
		t.Fatalf("off status = %d, want 200: GitHub outbound can be turned off at runtime", status)
	}
	details, actors := switchAuditRows(ctx, t, rig, "platform_switch.turned_off", platformswitch.OutboundGitHub)
	if len(details) != 1 || actors[0] != admin.ID || fmt.Sprint(details[0]["implies"]) != "[ingress_github]" {
		t.Fatalf("platform_switch.turned_off rows = %v by %v, want one by the admin naming the GitHub ingress it implies", details, actors)
	}

	var read restdtos.PlatformSwitches
	if status := rig.doJSON(t, http.MethodGet, "/api/platform-switches", nil, &read, token); status != http.StatusOK {
		t.Fatalf("viewer GET status = %d, want 200: every role reads the switches", status)
	}
	ingress := switchDTO(t, read, platformswitch.IngressGitHub)
	if ingress.TurnedOff || ingress.Effective || ingress.ImpliedOffBy == nil || ingress.ImpliedOffBy.Value != "outbound_github" {
		t.Fatalf("GitHub ingress = %+v, want implied off by outbound_github", ingress)
	}
	if outbound := switchDTO(t, read, platformswitch.OutboundGitHub); !outbound.TurnedOff || outbound.Effective || outbound.TurnedOffByUserId == nil || *outbound.TurnedOffByUserId != admin.ID.String() {
		t.Fatalf("GitHub outbound = %+v, want turned off by the admin", outbound)
	}

	var cleared restdtos.PlatformSwitches
	if status := rig.doJSON(t, http.MethodPost, "/api/platform-switches/outbound_github/clear", nil, &cleared, adminToken); status != http.StatusOK {
		t.Fatalf("clear status = %d, want 200", status)
	}
	if ingress := switchDTO(t, cleared, platformswitch.IngressGitHub); !ingress.Effective || ingress.ImpliedOffBy != nil {
		t.Fatalf("GitHub ingress after the clear = %+v, want back on", ingress)
	}
}

// ingressGateRig is one ingress route behind RequireSwitchOn, with a real
// Reader on the rig's pool, as controlplane/serve.go mounts the webhooks.
func ingressGateRig(t *testing.T, rig testRig, s platformswitch.Switch) (http.Handler, *int) {
	t.Helper()
	reader, err := appplatformswitch.NewReader(rig.pool)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	reached := new(int)
	router := chi.NewRouter()
	router.With(httpapi.RequireSwitchOn(reader, s, http.NotFound)).Post("/webhooks/hook", func(w http.ResponseWriter, _ *http.Request) {
		*reached++
		w.WriteHeader(http.StatusOK)
	})
	return router, reached
}

// unmountedAnswer is what the router answers a POST to a route never
// mounted: the environment's own off.
func unmountedAnswer(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	http.NotFound(rec, httptest.NewRequest(http.MethodPost, "/webhooks/hook", strings.NewReader(`{}`)))
	return rec
}

// TestRequireSwitchOn_RefusesLikeAnUnmountedRoute: with the switch off at
// runtime, the next POST answers byte for byte what an unmounted route
// answers, without reaching the handler and with no restart; cleared, the
// next one reaches it. GitHub outbound off refuses the GitHub webhook too,
// and a store that cannot be read reads the switch as off.
func TestRequireSwitchOn_RefusesLikeAnUnmountedRoute(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		gate   platformswitch.Switch
		turnOf platformswitch.Switch
	}{
		{name: "slack ingress off", gate: platformswitch.IngressSlack, turnOf: platformswitch.IngressSlack},
		{name: "linear ingress off", gate: platformswitch.IngressLinear, turnOf: platformswitch.IngressLinear},
		{name: "github ingress off", gate: platformswitch.IngressGitHub, turnOf: platformswitch.IngressGitHub},
		{name: "github outbound off refuses github ingress", gate: platformswitch.IngressGitHub, turnOf: platformswitch.OutboundGitHub},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			handler, reached := ingressGateRig(t, rig, tc.gate)
			post := func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhooks/hook", strings.NewReader(`{}`)))
				return rec
			}
			if rec := post(); rec.Code != http.StatusOK || *reached != 1 {
				t.Fatalf("before the off: status %d, reached %d; want the handler", rec.Code, *reached)
			}
			settings := narvipg.NewPlatformSettingsStore(rig.pool)
			if _, err := settings.TurnSwitchOff(ctx, string(tc.turnOf), pgtype.UUID{}, "an incident"); err != nil {
				t.Fatalf("turn off %s: %v", tc.turnOf, err)
			}
			want := unmountedAnswer(t)
			rec := post()
			if rec.Code != want.Code || rec.Body.String() != want.Body.String() || rec.Header().Get("Content-Type") != want.Header().Get("Content-Type") ||
				rec.Header().Get("X-Content-Type-Options") != want.Header().Get("X-Content-Type-Options") || *reached != 1 {
				t.Fatalf("while off: status %d, body %q, headers %v, reached %d; want an unmounted route's %d %q %v, the handler not reached",
					rec.Code, rec.Body.String(), rec.Header(), *reached, want.Code, want.Body.String(), want.Header())
			}
			if _, err := settings.ClearSwitch(ctx, string(tc.turnOf)); err != nil {
				t.Fatalf("clear %s: %v", tc.turnOf, err)
			}
			if rec := post(); rec.Code != http.StatusOK || *reached != 2 {
				t.Fatalf("after the clear: status %d, reached %d; want the handler again", rec.Code, *reached)
			}
		})
	}
	t.Run("the store unreadable", func(t *testing.T) {
		rig := newTestRig(t)
		handler, reached := ingressGateRig(t, rig, platformswitch.IngressSlack)
		if _, err := rig.pool.Exec(ctx, `ALTER TABLE platform_switch_off RENAME TO platform_switch_off_unreadable`); err != nil {
			t.Fatalf("make the switches unreadable: %v", err)
		}
		t.Cleanup(func() {
			if _, err := rig.pool.Exec(context.Background(), `ALTER TABLE platform_switch_off_unreadable RENAME TO platform_switch_off`); err != nil {
				t.Errorf("restore platform_switch_off: %v", err)
			}
		})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/webhooks/hook", strings.NewReader(`{}`)))
		if want := unmountedAnswer(t); rec.Code != want.Code || rec.Body.String() != want.Body.String() || *reached != 0 {
			t.Fatalf("unreadable: status %d, body %q, reached %d; want an unmounted route's answer", rec.Code, rec.Body.String(), *reached)
		}
	})
}

// TestPlatformSwitches_BearerOnlyRefused: the routes are cookie-only: an
// MCP access token in an Authorization header is not a credential here.
func TestPlatformSwitches_BearerOnlyRefused(t *testing.T) {
	rig := newTestRig(t)
	req, err := http.NewRequest(http.MethodPost, rig.server.URL+"/api/platform-switches/mcp/off", strings.NewReader(`{"reason":"x"}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer narvi_mcp_at_not-a-cookie")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bearer only: status = %d, want 401", resp.StatusCode)
	}
}
