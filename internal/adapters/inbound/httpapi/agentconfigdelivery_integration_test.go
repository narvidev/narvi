//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// Integration tests of the agent configuration documents' delivery to the
// sandbox agent (agentconfigdelivery.go), on real Postgres: the handshake
// every delivery route shares, both scopes at once, and none for a review
// session.

type agentConfigDeliveryResp struct {
	Global      json.RawMessage `json:"global,omitempty"`
	Environment json.RawMessage `json:"environment,omitempty"`
}

func postAgentConfig(t *testing.T, r testRig, sessionID, bearer, gen string) (int, agentConfigDeliveryResp) {
	t.Helper()
	status, body := postAgentConfigTo(t, r.server.URL, sessionID, bearer, gen)
	var got agentConfigDeliveryResp
	_ = json.Unmarshal(body, &got)
	return status, got
}

// postAgentConfigTo posts to baseURL's route and returns the status and
// the body as sent.
func postAgentConfigTo(t *testing.T, baseURL, sessionID, bearer, gen string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/sessions/"+sessionID+"/agent-config", strings.NewReader(``))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if gen != "" {
		req.Header.Set("X-Sandbox-Gen", gen)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the body: %v", err)
	}
	return resp.StatusCode, body
}

const (
	agentConfigDeliveryRepos = `[{"name":"widgets","url":"https://github.com/acme/widgets","branch":null}]`
	agentConfigDeliveryToken = "sandbox-bearer-token"
	globalAgentConfig        = `{"mcpServers":{"docs":{"url":"https://mcp.example.test","secretHeaders":{"Authorization":{"secret":"DOCS_TOKEN","prefix":"Bearer "}}}},"instructions":["global"]}`
	environmentAgentConfig   = `{"instructions":["environment"]}`
)

// TestAgentConfigDelivery_Handshake: the outcomes every delivery route
// shares, before any document is read.
func TestAgentConfigDelivery_Handshake(t *testing.T) {
	tests := []struct {
		name       string
		session    string // "" = the session created for the case
		bearer     string
		gen        string
		dead       bool
		wantStatus int
	}{
		{name: "no bearer", gen: "1", wantStatus: http.StatusUnauthorized},
		{name: "an unknown session", session: "11111111-1111-1111-1111-111111111111", bearer: "any-token", gen: "1", wantStatus: http.StatusNotFound},
		{name: "a session id that is not one", session: "not-a-uuid", bearer: "any-token", gen: "1", wantStatus: http.StatusNotFound},
		{name: "a dead sandbox", bearer: agentConfigDeliveryToken, gen: "1", dead: true, wantStatus: http.StatusGone},
		{name: "another gen", bearer: agentConfigDeliveryToken, gen: "999", wantStatus: http.StatusForbidden},
		{name: "no gen", bearer: agentConfigDeliveryToken, wantStatus: http.StatusForbidden},
		{name: "a wrong token", bearer: "totally-wrong-token", gen: "1", wantStatus: http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			session := rig.createSessionWithReposAndEnvironment(ctx, t, agentConfigDeliveryRepos, true)
			createSandboxWithToken(ctx, t, rig, session.ID, agentConfigDeliveryToken)
			if tc.dead {
				moveSandboxStatus(ctx, t, rig, session.ID, sqlcgen.SandboxStatusStopped)
			}
			id := tc.session
			if id == "" {
				id = session.ID.String()
			}
			if status, _ := postAgentConfig(t, rig, id, tc.bearer, tc.gen); status != tc.wantStatus {
				t.Errorf("status = %d, want %d", status, tc.wantStatus)
			}
		})
	}
}

// TestAgentConfigDelivery_Documents: the global document and the
// session's environment's, each as stored, never another environment's.
func TestAgentConfigDelivery_Documents(t *testing.T) {
	tests := []struct {
		name            string
		withEnvironment bool
		global          string
		environment     string // stored for the session's environment
		other           string // stored for another environment
		wantGlobal      string
		wantEnvironment string
	}{
		{name: "neither stored", withEnvironment: true},
		{name: "global alone", withEnvironment: true, global: globalAgentConfig, wantGlobal: globalAgentConfig},
		{name: "both scopes at once", withEnvironment: true, global: globalAgentConfig, environment: environmentAgentConfig, wantGlobal: globalAgentConfig, wantEnvironment: environmentAgentConfig},
		{name: "a session with no environment", global: globalAgentConfig, other: environmentAgentConfig, wantGlobal: globalAgentConfig},
		{name: "another environment's document", withEnvironment: true, other: environmentAgentConfig},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			session := rig.createSessionWithReposAndEnvironment(ctx, t, agentConfigDeliveryRepos, tc.withEnvironment)
			createSandboxWithToken(ctx, t, rig, session.ID, agentConfigDeliveryToken)
			if tc.global != "" {
				if _, err := rig.agentConfigs.Upsert(ctx, nil, []byte(tc.global)); err != nil {
					t.Fatalf("store the global document: %v", err)
				}
			}
			if tc.environment != "" {
				id := session.EnvironmentID.String()
				if _, err := rig.agentConfigs.Upsert(ctx, &id, []byte(tc.environment)); err != nil {
					t.Fatalf("store the environment's document: %v", err)
				}
			}
			if tc.other != "" {
				other, err := rig.environments.Create(ctx, sqlcgen.CreateEnvironmentParams{PathScope: []byte(`[]`)})
				if err != nil {
					t.Fatalf("create another environment: %v", err)
				}
				id := other.ID.String()
				if _, err := rig.agentConfigs.Upsert(ctx, &id, []byte(tc.other)); err != nil {
					t.Fatalf("store another environment's document: %v", err)
				}
			}
			status, got := postAgentConfig(t, rig, session.ID.String(), agentConfigDeliveryToken, "1")
			if status != http.StatusOK {
				t.Fatalf("status = %d, want %d", status, http.StatusOK)
			}
			assertSameJSON(t, "global", got.Global, tc.wantGlobal)
			assertSameJSON(t, "environment", got.Environment, tc.wantEnvironment)
		})
	}
}

// TestAgentConfig_NeverInAReviewSession: a pull request's review session
// is delivered neither document, both being stored (§27.2).
func TestAgentConfig_NeverInAReviewSession(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	session := rig.createSessionWithReposAndEnvironment(ctx, t, agentConfigDeliveryRepos, true)
	createSandboxWithToken(ctx, t, rig, session.ID, agentConfigDeliveryToken)
	if _, err := rig.agentConfigs.Upsert(ctx, nil, []byte(globalAgentConfig)); err != nil {
		t.Fatalf("store the global document: %v", err)
	}
	id := session.EnvironmentID.String()
	if _, err := rig.agentConfigs.Upsert(ctx, &id, []byte(environmentAgentConfig)); err != nil {
		t.Fatalf("store the environment's document: %v", err)
	}
	// The same session, before and after a pull request claims it.
	if status, got := postAgentConfig(t, rig, session.ID.String(), agentConfigDeliveryToken, "1"); status != http.StatusOK || len(got.Global) == 0 || len(got.Environment) == 0 {
		t.Fatalf("before the claim: status %d, %+v; want both documents", status, got)
	}
	if err := rig.prSessions.EnsureRow(ctx, "acme/widgets", 7); err != nil {
		t.Fatalf("ensure the pull request's row: %v", err)
	}
	if err := rig.prSessions.SetSessionID(ctx, "acme/widgets", 7, session.ID); err != nil {
		t.Fatalf("claim the session for the pull request: %v", err)
	}
	status, got := postAgentConfig(t, rig, session.ID.String(), agentConfigDeliveryToken, "1")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}
	if len(got.Global) != 0 || len(got.Environment) != 0 {
		t.Errorf("a review session was delivered %+v, want neither document", got)
	}
}

// assertSameJSON fails unless got is want as JSON, or both are absent.
func assertSameJSON(t *testing.T, what string, got json.RawMessage, want string) {
	t.Helper()
	if want == "" {
		if len(got) != 0 {
			t.Errorf("%s = %s, want absent", what, got)
		}
		return
	}
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s = %q, not JSON: %v", what, got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Errorf("%s = %s, want %s", what, gb, wb)
	}
}

// failingClaims is a claim read that fails with an error other than "no
// claim", as a lost connection or a timeout does.
type failingClaims struct{}

func (failingClaims) GetBySessionID(context.Context, pgtype.UUID) (sqlcgen.GithubPrSession, error) {
	return sqlcgen.GithubPrSession{}, errors.New("connection reset by peer")
}

// TestAgentConfigDelivery_ClaimReadFailsClosed: a claim read that fails
// is a 500 that carries neither document, both being stored, never read
// as "no claim", which would deliver them to what may be a review session.
func TestAgentConfigDelivery_ClaimReadFailsClosed(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	session := rig.createSessionWithReposAndEnvironment(ctx, t, agentConfigDeliveryRepos, true)
	createSandboxWithToken(ctx, t, rig, session.ID, agentConfigDeliveryToken)
	if _, err := rig.agentConfigs.Upsert(ctx, nil, []byte(globalAgentConfig)); err != nil {
		t.Fatalf("store the global document: %v", err)
	}
	id := session.EnvironmentID.String()
	if _, err := rig.agentConfigs.Upsert(ctx, &id, []byte(environmentAgentConfig)); err != nil {
		t.Fatalf("store the environment's document: %v", err)
	}
	router := chi.NewRouter()
	router.Post("/sessions/{sessionID}/agent-config",
		httpapi.AgentConfigDelivery(rig.sessions, rig.sandboxes, failingClaims{}, rig.agentConfigs))
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	status, body := postAgentConfigTo(t, srv.URL, session.ID.String(), agentConfigDeliveryToken, "1")
	if status != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", status, http.StatusInternalServerError)
	}
	for _, document := range []string{"mcpServers", "instructions", "global", "environment"} {
		if strings.Contains(string(body), document) {
			t.Errorf("the answer %s carries %q, want neither document", body, document)
		}
	}
}
