//go:build integration

// This file is a session's runtime chosen at creation (technical plan
// §45.3 and §13.3, docs/DECISIONS.md), on the router Build returns, over
// REST by cookie and over MCP through the official SDK client and the
// real consent flow, as TestOAuth_ProductionRouter's subtests. Every test
// reads the stored row, so a handler that drops runtime, a bridge that
// does not carry it, or a store that records the default over it fails.
//
// The order of the two refusals is the route's: the role check (403)
// comes before the runtime is resolved against what the deployment offers
// (422), so a caller who may not choose learns nothing about the offer.
package controlplane

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// runtimeChoiceForbidden is the 403 every role but admin gets for naming
// runtime, a runtime other than the deployment's default.
func runtimeChoiceForbidden(runtime string) string {
	return fmt.Sprintf("runtime `%s`: only an admin may choose a runtime other than the deployment's default; omit runtime to use the default", runtime)
}

// createArgumentsOn is createArguments naming runtime.
func createArgumentsOn(prompt, key, runtime string) map[string]any {
	args := createArguments(prompt, key)
	args["runtime"] = runtime
	return args
}

// restCreateBodyOn is restCreateBody naming runtime, none when "".
func restCreateBodyOn(prompt, key, runtime string) []byte {
	if runtime == "" {
		return restCreateBody(prompt, key)
	}
	return []byte(fmt.Sprintf(`{"spawnSource":"web","title":"Delegated","prompt":%q,"repos":[{"name":"widgets","url":"https://github.com/%s","branch":null}],"modelId":null,"effort":null,"planMode":false,"runtime":%q,"idempotencyKey":%q}`, prompt, createRepo, runtime, key))
}

// callCreateOn calls narvi_create_session naming runtime.
func callCreateOn(ctx context.Context, s *sdkmcp.ClientSession, prompt, key, runtime string) (*sdkmcp.CallToolResult, error) {
	return s.CallTool(ctx, &sdkmcp.CallToolParams{Name: "narvi_create_session", Arguments: createArgumentsOn(prompt, key, runtime)})
}

// toolErrorText is a refused call's one text, failing unless res is a
// tool error with exactly one.
func toolErrorText(t *testing.T, res *sdkmcp.CallToolResult, err error) string {
	t.Helper()
	if err != nil || res == nil || !res.IsError || len(res.Content) != 1 {
		t.Fatalf("res %+v err %v, want a tool error", res, err)
	}
	text, _ := res.Content[0].(*sdkmcp.TextContent)
	if text == nil {
		t.Fatalf("tool error content %+v, want text", res.Content[0])
	}
	return text.Text
}

// writesOf is how many sessions userID created and how many audit rows
// name them as actor: what a refused create must leave as it found.
func (r *oauthRouterRig) writesOf(ctx context.Context, t *testing.T, user sqlcgen.User) (sessions, audits int) {
	t.Helper()
	return r.countOf(ctx, t, `SELECT count(*) FROM sessions WHERE created_by = $1`, user.ID),
		r.countOf(ctx, t, `SELECT count(*) FROM audit_log WHERE actor_user_id = $1`, user.ID)
}

// sdkCreateSessionRuntimeChoice is TestOAuth_ProductionRouter's
// CreateSession_RuntimeChoice_SDKClient, on a router offering pi beside
// its default, OpenCode. An admin naming pi gets a session on pi, over MCP
// and by cookie. A member naming none, or naming the default, gets one on
// OpenCode, over MCP and by cookie. A member naming pi is refused -- a
// tool error carrying REST's 403 text, and the 403 itself -- and so is a
// maintainer; neither writes a session or an audit row. A member's retry
// naming pi with a key it already used gets the 403, not the 409: the role
// check comes before the replay. An admin's retry with the same key naming
// another runtime is refused like any other changed request, by cookie and
// over MCP, and starts nothing.
func sdkCreateSessionRuntimeChoice(t *testing.T, rig *oauthRouterRig) {
	ctx := oauthTestCtx(t)

	// An admin's choice.
	admin := rig.connectSDKClientAs(ctx, t, sqlcgen.UserRoleAdmin, nil)
	res, err := callCreateOn(ctx, admin.session, "run it on pi", "1b2c3d4e-5f6a-4b7c-8d9e-0f1a2b3c4d5e", "pi")
	if err != nil || res.IsError {
		t.Fatalf("an admin's create naming pi over MCP: res %+v err %v", res, err)
	}
	overMCP, _ := structured(t, res)
	var byCookie map[string]any
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("run it on pi", "2c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f", "pi"), &byCookie, admin.cookie); status != http.StatusCreated {
		t.Fatalf("an admin's create naming pi by cookie: status %d body %v", status, byCookie)
	}
	if overMCP["runtime"] != "pi" || byCookie["runtime"] != "pi" {
		t.Fatalf("answered runtimes %v (MCP) and %v (REST), want pi", overMCP["runtime"], byCookie["runtime"])
	}
	assertCreatedRuntime(ctx, t, rig, "pi", overMCP["id"], byCookie["id"])

	// A member naming none, or the default.
	member := rig.connectSDKClientAs(ctx, t, sqlcgen.UserRoleMember, nil)
	res, err = callCreateOn(ctx, member.session, "the default, named", "3d4e5f6a-7b8c-4d9e-8f0a-1b2c3d4e5f6a", "opencode")
	if err != nil || res.IsError {
		t.Fatalf("a member's create naming the default over MCP: res %+v err %v", res, err)
	}
	namedOverMCP, _ := structured(t, res)
	var ids []any
	for _, named := range []struct{ runtime, key string }{
		{"", "4e5f6a7b-8c9d-4e0f-9a1b-2c3d4e5f6a7a"},
		{"opencode", "4e5f6a7b-8c9d-4e0f-9a1b-2c3d4e5f6a7b"},
	} {
		var got map[string]any
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("the default", named.key, named.runtime), &got, member.cookie); status != http.StatusCreated {
			t.Fatalf("a member's create naming %q by cookie: status %d body %v", named.runtime, status, got)
		}
		ids = append(ids, got["id"])
	}
	assertCreatedRuntime(ctx, t, rig, "opencode", append(ids, namedOverMCP["id"])...)

	// A member, and a maintainer, naming pi.
	sessionsBefore, auditsBefore := rig.writesOf(ctx, t, member.member)
	res, err = callCreateOn(ctx, member.session, "not mine to choose", "5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c", "pi")
	text := toolErrorText(t, res, err)
	var rest struct {
		Error string `json:"error"`
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("not mine to choose", "6a7b8c9d-0e1f-4a2b-9c3d-4e5f6a7b8c9d", "pi"), &rest, member.cookie); status != http.StatusForbidden {
		t.Fatalf("a member's create naming pi by cookie: status %d body %v, want 403", status, rest)
	}
	if rest.Error != runtimeChoiceForbidden("pi") || text != rest.Error {
		t.Fatalf("refusals %q (MCP) and %q (REST), want both %q", text, rest.Error, runtimeChoiceForbidden("pi"))
	}
	if s, a := rig.writesOf(ctx, t, member.member); s != sessionsBefore || a != auditsBefore {
		t.Fatalf("a member's refused choice wrote: sessions %d -> %d, audit rows %d -> %d", sessionsBefore, s, auditsBefore, a)
	}
	maintainer, maintainerCookie := createRouterUser(ctx, t, rig.pool, sqlcgen.UserRoleMaintainer)
	rest.Error = ""
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("not mine either", "7b8c9d0e-1f2a-4b3c-8d4e-5f6a7b8c9d0e", "pi"), &rest, maintainerCookie); status != http.StatusForbidden || rest.Error != runtimeChoiceForbidden("pi") {
		t.Fatalf("a maintainer's create naming pi: status %d error %q, want 403 %q", status, rest.Error, runtimeChoiceForbidden("pi"))
	}
	if s, a := rig.writesOf(ctx, t, maintainer); s != 0 || a != 0 {
		t.Fatalf("a maintainer's refused choice wrote %d sessions and %d audit rows", s, a)
	}

	// A member's retry naming pi with a key it already used: the role
	// check comes before the replay, so the answer is the 403, not the
	// 409 a changed request gets, by cookie and over MCP.
	const memberRESTKey = "ab1c2d3e-4f5a-4b6c-8d7e-9f0a1b2c3d4e"
	const memberMCPKey = "bc2d3e4f-5a6b-4c7d-9e8f-0a1b2c3d4e5f"
	var firstByCookie map[string]any
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("keyed", memberRESTKey, ""), &firstByCookie, member.cookie); status != http.StatusCreated {
		t.Fatalf("a member's keyed create by cookie: status %d body %v", status, firstByCookie)
	}
	rest.Error = ""
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("keyed", memberRESTKey, "pi"), &rest, member.cookie); status != http.StatusForbidden || rest.Error != runtimeChoiceForbidden("pi") {
		t.Fatalf("a member's retry naming pi by cookie: status %d error %q, want 403 %q", status, rest.Error, runtimeChoiceForbidden("pi"))
	}
	if res, err := callCreate(ctx, member.session, "keyed", memberMCPKey); err != nil || res.IsError {
		t.Fatalf("a member's keyed create over MCP: res %+v err %v", res, err)
	}
	res, err = callCreateOn(ctx, member.session, "keyed", memberMCPKey, "pi")
	if text := toolErrorText(t, res, err); text != runtimeChoiceForbidden("pi") {
		t.Fatalf("a member's retry naming pi over MCP: %q, want %q", text, runtimeChoiceForbidden("pi"))
	}
	for _, key := range []string{memberRESTKey, memberMCPKey} {
		if n := rig.countOf(ctx, t, `SELECT count(*) FROM sessions WHERE created_by = $1 AND create_idempotency_key = $2`, member.member.ID, key); n != 1 {
			t.Fatalf("key %s started %d sessions, want 1", key, n)
		}
	}

	// A retry naming another runtime.
	const reused = "idempotencyKey reused with a different request"
	const restKey = "8c9d0e1f-2a3b-4c4d-9e5f-6a7b8c9d0e1f"
	var first map[string]any
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("once", restKey, "pi"), &first, admin.cookie); status != http.StatusCreated {
		t.Fatalf("an admin's keyed create: status %d body %v", status, first)
	}
	rest.Error = ""
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("once", restKey, "opencode"), &rest, admin.cookie); status != http.StatusConflict || rest.Error != reused {
		t.Fatalf("the same key naming another runtime by cookie: status %d error %q, want 409 %q", status, rest.Error, reused)
	}
	const mcpKey = "9d0e1f2a-3b4c-4d5e-8f6a-7b8c9d0e1f2a"
	if res, err := callCreateOn(ctx, admin.session, "once", mcpKey, "pi"); err != nil || res.IsError {
		t.Fatalf("an admin's keyed create over MCP: res %+v err %v", res, err)
	}
	res, err = callCreateOn(ctx, admin.session, "once", mcpKey, "opencode")
	if text := toolErrorText(t, res, err); text != reused {
		t.Fatalf("the same key naming another runtime over MCP: %q, want %q", text, reused)
	}
	for _, key := range []string{restKey, mcpKey} {
		if n := rig.countOf(ctx, t, `SELECT count(*) FROM sessions WHERE created_by = $1 AND create_idempotency_key = $2`, admin.member.ID, key); n != 1 {
			t.Fatalf("key %s started %d sessions, want 1", key, n)
		}
	}
}

// sdkCreateSessionRuntimeNotOffered is TestOAuth_ProductionRouter's
// CreateSession_RuntimeNotOffered_SDKClient, on a router that does not
// offer pi (NARVI_PI_DEFAULT_MODEL unset). An admin naming pi is refused
// -- a tool error carrying REST's 422 text, and the 422 itself -- and a
// member naming pi gets the 403, not the 422: the role check comes first,
// so the refusal says nothing about what the deployment offers. Nothing is
// written.
func sdkCreateSessionRuntimeNotOffered(t *testing.T, rig *oauthRouterRig) {
	ctx := oauthTestCtx(t)
	const notOffered = "this deployment does not offer `pi`: NARVI_PI_DEFAULT_MODEL is unset"
	for _, tc := range []struct {
		role            sqlcgen.UserRole
		mcpKey, restKey string
		wantStatus      int
		want            string
	}{
		{sqlcgen.UserRoleAdmin, "0e1f2a3b-4c5d-4e6f-9a7b-8c9d0e1f2a3b", "1f2a3b4c-5d6e-4f7a-8b9c-0d1e2f3a4b5c", http.StatusUnprocessableEntity, notOffered},
		{sqlcgen.UserRoleMember, "4c5d6e7f-8a9b-4c0d-9e1f-2a3b4c5d6e7f", "5d6e7f8a-9b0c-4d1e-8f2a-3b4c5d6e7f8a", http.StatusForbidden, runtimeChoiceForbidden("pi")},
	} {
		flow := rig.connectSDKClientAs(ctx, t, tc.role, nil)
		sessionsBefore, auditsBefore := rig.writesOf(ctx, t, flow.member)
		res, err := callCreateOn(ctx, flow.session, "pi, not offered", tc.mcpKey, "pi")
		text := toolErrorText(t, res, err)
		var rest struct {
			Error string `json:"error"`
		}
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("pi, not offered", tc.restKey, "pi"), &rest, flow.cookie); status != tc.wantStatus {
			t.Fatalf("%s's create naming pi by cookie: status %d body %v, want %d", tc.role, status, rest, tc.wantStatus)
		}
		if rest.Error != tc.want || text != rest.Error {
			t.Fatalf("%s's refusals %q (MCP) and %q (REST), want both %q", tc.role, text, rest.Error, tc.want)
		}
		if s, a := rig.writesOf(ctx, t, flow.member); s != sessionsBefore || a != auditsBefore {
			t.Fatalf("%s's refused create wrote: sessions %d -> %d, audit rows %d -> %d", tc.role, sessionsBefore, s, auditsBefore, a)
		}
	}
}

// sdkCreateSessionRuntimeOnPiDefault is TestOAuth_ProductionRouter's
// CreateSession_RuntimeChoiceOnPiDefault, on a router whose default is
// pi: the rule follows the default, not a runtime's name, so a member
// naming pi -- the default -- gets a session on pi, and a member naming
// OpenCode is refused the 403 and writes nothing. Once pi is every
// deployment's default (§45.3), this is every deployment's case with no
// code change.
func sdkCreateSessionRuntimeOnPiDefault(t *testing.T, rig *oauthRouterRig) {
	ctx := oauthTestCtx(t)
	member, cookie := createRouterUser(ctx, t, rig.pool, sqlcgen.UserRoleMember)
	var created map[string]any
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("the default, named", "2a3b4c5d-6e7f-4a8b-9c0d-1e2f3a4b5c6d", "pi"), &created, cookie); status != http.StatusCreated {
		t.Fatalf("a member's create naming the default pi: status %d body %v", status, created)
	}
	assertCreatedRuntime(ctx, t, rig, "pi", created["id"])
	var rest struct {
		Error string `json:"error"`
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", restCreateBodyOn("not the default", "3b4c5d6e-7f8a-4b9c-8d0e-1f2a3b4c5d6e", "opencode"), &rest, cookie); status != http.StatusForbidden || rest.Error != runtimeChoiceForbidden("opencode") {
		t.Fatalf("a member's create naming opencode on a pi default: status %d error %q, want 403 %q", status, rest.Error, runtimeChoiceForbidden("opencode"))
	}
	if s, _ := rig.writesOf(ctx, t, member); s != 1 {
		t.Fatalf("the member has %d sessions, want the one naming the default", s)
	}
}

// sdkSendPromptRuntimeRefused is TestOAuth_ProductionRouter's
// SendPrompt_RuntimeRefusedLikeREST_SDKClient, on a router whose default is
// pi: on a member's pi session, a prompt naming a model pi's catalogue does
// not list is refused over MCP with a tool error carrying REST's 422 text,
// the runtime and the model named, as the same prompt by cookie is refused
// with the 422 itself; nothing is queued or audited. Before technical plan
// §43.8 took 422 into its tool-error row, the bridge answered this refusal
// -32603 "internal error".
func sdkSendPromptRuntimeRefused(t *testing.T, rig *oauthRouterRig) {
	ctx := oauthTestCtx(t)
	const unlisted = "anthropic/claude-nonexistent-9"
	const want = "modelId: this session's runtime `pi` cannot run the model `" + unlisted + "`: its catalogue does not list it"
	flow := rig.connectSDKClientAs(ctx, t, sqlcgen.UserRoleMember, nil)
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	offer, err := agentruntime.NewOffer(agentruntime.Pi, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode},
		agentruntime.Pi:       {Capabilities: pi, DefaultModel: "anthropic/claude-haiku-4-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	newPiSession := func() pgtype.UUID {
		session, err := narvipg.NewSessionStore(rig.pool).WithRuntimeOffer(offer).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: flow.member.ID})
		if err != nil {
			t.Fatal(err)
		}
		if session.AgentRuntime != string(agentruntime.Pi) {
			t.Fatalf("the session runs on %q, want pi", session.AgentRuntime)
		}
		return session.ID
	}
	mcpSession, restSession := newPiSession(), newPiSession()

	res, err := flow.session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "narvi_send_prompt", Arguments: map[string]any{"sessionId": mcpSession.String(), "prompt": "go", "modelId": unlisted}})
	text := toolErrorText(t, res, err)
	var rest restError
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+restSession.String()+"/turns", []byte(fmt.Sprintf(`{"prompt":"go","modelId":%q,"effort":null,"planMode":false}`, unlisted)), &rest, flow.cookie); status != http.StatusUnprocessableEntity {
		t.Fatalf("REST prompt naming %s: status %d body %v, want 422", unlisted, status, rest)
	}
	if rest.Error != want || text != rest.Error {
		t.Fatalf("refusals %q (MCP) and %q (REST), want both %q", text, rest.Error, want)
	}
	for name, session := range map[string]pgtype.UUID{"MCP": mcpSession, "REST": restSession} {
		if turns, audited := sessionTurns(ctx, t, rig, session); len(turns) != 0 || audited != 0 {
			t.Fatalf("%s: turns %v with %d turn.create audit row(s), want none", name, turns, audited)
		}
	}
}

// twinEffortLevels is model's levels in pi's generated catalogue, read
// from it rather than written here, so a pi bump moves them.
func twinEffortLevels(t *testing.T, model string) []string {
	t.Helper()
	provider, id, _ := strings.Cut(model, "/")
	m, ok := modelcatalog.PiModelOf(provider, id)
	if !ok {
		t.Fatalf("pi's catalogue does not list %s", model)
	}
	return m.Variants
}

// twinUnservedEffort is a level pi serves for some model but not model.
func twinUnservedEffort(t *testing.T, model string) string {
	t.Helper()
	served := twinEffortLevels(t, model)
	for _, p := range modelcatalog.PiCatalog().Providers {
		for _, m := range p.Models {
			for _, level := range m.Variants {
				if !slices.Contains(served, level) {
					return level
				}
			}
		}
	}
	t.Fatalf("every level of pi's catalogue is one %s serves", model)
	return ""
}

// sdkEffortRefusedLikeREST is TestOAuth_ProductionRouter's
// Effort_RefusedLikeREST_SDKClient, on a router whose default is pi with
// claude-haiku-4-5 as its default model (technical plan §45.3 and §29.8,
// docs/DECISIONS.md): an effort the model does not serve is refused by
// each MCP twin with a tool error carrying REST's 422 text, the field, the
// effort, the model and the levels it serves named, as REST refuses the
// same body -- narvi_create_session's effort, narvi_send_prompt's effort
// on the model it names, and narvi_request_plan_revision's empty effort on
// the default model -- and nothing is created, queued or audited.
func sdkEffortRefusedLikeREST(t *testing.T, rig *oauthRouterRig) {
	ctx := oauthTestCtx(t)
	const model = "anthropic/claude-haiku-4-5"
	unserved := twinUnservedEffort(t, model)
	refusal := func(field, effort string) string {
		shown := "`" + effort + "`"
		if effort == "" {
			shown = `""`
		}
		return field + ": this session's runtime `pi` cannot run the model `" + model + "`: it does not serve the effort " + shown +
			" (it serves " + strings.Join(twinEffortLevels(t, model), ", ") + ")"
	}
	flow := rig.connectSDKClientAs(ctx, t, sqlcgen.UserRoleMember, nil)

	// narvi_create_session and POST /api/sessions.
	sessionsBefore, auditsBefore := rig.writesOf(ctx, t, flow.member)
	args := createArguments("go", "4a5b6c7d-8e9f-4a0b-9c1d-2e3f4a5b6c7d")
	args["modelId"], args["effort"] = model, unserved
	res, err := flow.session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "narvi_create_session", Arguments: args})
	text := toolErrorText(t, res, err)
	var rest restError
	body := []byte(fmt.Sprintf(`{"spawnSource":"web","title":"Delegated","prompt":"go","repos":[{"name":"widgets","url":"https://github.com/%s","branch":null}],"modelId":%q,"effort":%q,"planMode":false,"idempotencyKey":"5b6c7d8e-9f0a-4b1c-8d2e-3f4a5b6c7d8e"}`, createRepo, model, unserved))
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions", body, &rest, flow.cookie); status != http.StatusUnprocessableEntity {
		t.Fatalf("REST create at effort %s: status %d body %v, want 422", unserved, status, rest)
	}
	if want := refusal("effort", unserved); rest.Error != want || text != rest.Error {
		t.Fatalf("create refusals %q (MCP) and %q (REST), want both %q", text, rest.Error, want)
	}
	if s, a := rig.writesOf(ctx, t, flow.member); s != sessionsBefore || a != auditsBefore {
		t.Fatalf("refused creates wrote %d sessions and %d audit rows, want none", s-sessionsBefore, a-auditsBefore)
	}

	// narvi_send_prompt and narvi_request_plan_revision, and their route.
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	offer, err := agentruntime.NewOffer(agentruntime.Pi, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode},
		agentruntime.Pi:       {Capabilities: pi, DefaultModel: model},
	})
	if err != nil {
		t.Fatal(err)
	}
	newPiSession := func() pgtype.UUID {
		session, err := narvipg.NewSessionStore(rig.pool).WithRuntimeOffer(offer).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: flow.member.ID})
		if err != nil {
			t.Fatal(err)
		}
		return session.ID
	}
	for _, tc := range []struct {
		tool, field string
		arguments   func(session pgtype.UUID) map[string]any
		restBody    string
		want        string
	}{
		{
			tool: "narvi_send_prompt",
			arguments: func(session pgtype.UUID) map[string]any {
				return map[string]any{"sessionId": session.String(), "prompt": "go", "modelId": model, "effort": unserved}
			},
			restBody: fmt.Sprintf(`{"prompt":"go","modelId":%q,"effort":%q,"planMode":false}`, model, unserved),
			want:     refusal("effort", unserved),
		},
		{
			tool: "narvi_request_plan_revision",
			arguments: func(session pgtype.UUID) map[string]any {
				return map[string]any{"sessionId": session.String(), "feedback": "shorter", "effort": ""}
			},
			restBody: `{"prompt":"shorter","modelId":null,"effort":"","planMode":true}`,
			want:     refusal("effort", ""),
		},
	} {
		mcpSession, restSession := newPiSession(), newPiSession()
		res, err := flow.session.CallTool(ctx, &sdkmcp.CallToolParams{Name: tc.tool, Arguments: tc.arguments(mcpSession)})
		text := toolErrorText(t, res, err)
		var rest restError
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+restSession.String()+"/turns", []byte(tc.restBody), &rest, flow.cookie); status != http.StatusUnprocessableEntity {
			t.Fatalf("%s's route: status %d body %v, want 422", tc.tool, status, rest)
		}
		if rest.Error != tc.want || text != rest.Error {
			t.Fatalf("%s: refusals %q (MCP) and %q (REST), want both %q", tc.tool, text, rest.Error, tc.want)
		}
		for name, session := range map[string]pgtype.UUID{"MCP": mcpSession, "REST": restSession} {
			if turns, audited := sessionTurns(ctx, t, rig, session); len(turns) != 0 || audited != 0 {
				t.Fatalf("%s over %s: turns %v with %d turn.create audit row(s), want none", tc.tool, name, turns, audited)
			}
		}
	}
}
