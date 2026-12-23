//go:build integration

package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// requestStoreServices builds the request store over pool with the trace
// key "k", and without a key.
func requestStoreServices(t *testing.T, r *creatorReadRig) (withKey, noKey *requeststore.Service) {
	t.Helper()
	k, err := decisiontrace.NewKeyer([]byte(strings.Repeat("k", decisiontrace.KeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := requeststore.NewSealer(k, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rows, audit := postgres.NewRequestStore(r.pool), postgres.NewAuditLogStore(r.pool)
	return requeststore.New(r.pool, rows, audit, sealer, platform.DefaultTimeouts(), time.Now),
		requeststore.New(r.pool, rows, audit, nil, platform.DefaultTimeouts(), time.Now)
}

// TestPutRequestStore drives PUT /api/repos/{owner}/{repo}/request-store
// through the real route and sign-in (technical plan §52.4): a maintainer
// and an administrator turn it on and off, the answer carrying the
// repository's settings; a member is refused; an unknown repository is
// 404; a malformed body 400; turning it on with no trace key 409, and off
// is still allowed; the write leaves its audit row, naming its actor.
func TestPutRequestStore(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	withKey, noKey := requestStoreServices(t, r)
	repoSettings, prSessions := postgres.NewRepoSettingsStore(r.pool), postgres.NewGitHubPRSessionStore(r.pool)
	router := chi.NewRouter()
	mount := func(prefix string, svc *requeststore.Service) {
		router.Route(prefix+"/api/repos/{owner}/{repo}/request-store", func(rt chi.Router) {
			rt.Use(auth.Middleware(r.userSessions, r.users))
			rt.Put("/", PutRequestStore(svc, repoSettings, prSessions))
		})
	}
	mount("", withKey)
	mount("/nokey", noKey)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	maintainer, maintainerCookie := r.person(ctx, t, sqlcgen.UserRoleMaintainer, "Maintainer", true)
	_, adminCookie := r.person(ctx, t, sqlcgen.UserRoleAdmin, "Admin", true)
	_, memberCookie := r.person(ctx, t, sqlcgen.UserRoleMember, "Member", true)
	repo := fmt.Sprintf("acme/store-%d", time.Now().UnixNano())
	claim, err := r.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, Repos: []byte(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ($1, 1, $2)`, repo, claim.ID); err != nil {
		t.Fatal(err)
	}

	put := func(t *testing.T, path, cookie, body string) (int, restdtos.RepoSettings) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPut, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: cookie})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var settings restdtos.RepoSettings
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&settings); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, settings
	}
	path := "/api/repos/" + repo + "/request-store"
	tests := []struct {
		name       string
		path       string
		cookie     string
		body       string
		wantStatus int
		wantOn     bool
	}{
		{"a maintainer turns it on", path, maintainerCookie, `{"enabled":true}`, http.StatusOK, true},
		{"an administrator turns it off", path, adminCookie, `{"enabled":false}`, http.StatusOK, false},
		{"a member is refused", path, memberCookie, `{"enabled":true}`, http.StatusForbidden, false},
		{"an unknown repository", "/api/repos/acme/never-seen/request-store", maintainerCookie, `{"enabled":true}`, http.StatusNotFound, false},
		{"a malformed body", path, maintainerCookie, `{"enabled":`, http.StatusBadRequest, false},
		{"no trace key: on is refused", "/nokey" + path, maintainerCookie, `{"enabled":true}`, http.StatusConflict, false},
		{"no trace key: off is allowed", "/nokey" + path, maintainerCookie, `{"enabled":false}`, http.StatusOK, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, settings := put(t, tt.path, tt.cookie, tt.body)
			if status != tt.wantStatus {
				t.Fatalf("status = %d, want %d", status, tt.wantStatus)
			}
			if status == http.StatusOK && (settings.RequestStoreEnabled == nil || *settings.RequestStoreEnabled != tt.wantOn || settings.RepoFullName != repo) {
				t.Fatalf("settings = %+v, want %s with requestStoreEnabled %v", settings, repo, tt.wantOn)
			}
			var on bool
			_ = r.pool.QueryRow(ctx, `SELECT request_store_enabled FROM repo_settings WHERE repo_full_name = $1`, repo).Scan(&on)
			if on != tt.wantOn {
				t.Fatalf("stored request_store_enabled = %v, want %v", on, tt.wantOn)
			}
		})
	}
	var actor pgtype.UUID
	if err := r.pool.QueryRow(ctx, `SELECT actor_user_id FROM audit_log WHERE action = 'request_store.set' AND resource_id = $1 ORDER BY created_at LIMIT 1`, repo).Scan(&actor); err != nil || actor != maintainer.ID {
		t.Fatalf("the first write's audit actor = %v (err %v), want the maintainer", actor, err)
	}
}

// TestGetStepRequest reads a stored request through the real route and
// sign-in (technical plan §52.4): a viewer reads the exact bytes, base64,
// with their spans and sha256; a step the session has no record of is
// 404, a malformed step id 400; a caller who has not signed in is refused.
func TestGetStepRequest(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	withKey, _ := requestStoreServices(t, r)
	router := chi.NewRouter()
	router.Route("/api/sessions", func(rt chi.Router) {
		rt.Use(auth.Middleware(r.userSessions, r.users))
		rt.Get("/{sessionID}/steps/{stepID}/request", GetStepRequest(r.sessions, withKey))
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	creator, _ := r.person(ctx, t, sqlcgen.UserRoleMember, "Creator", false)
	_, viewerCookie := r.person(ctx, t, sqlcgen.UserRoleViewer, "Viewer", true)
	session, err := r.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: creator.ID, Repos: []byte(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := postgres.NewTurnStore(r.pool).Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `UPDATE turns SET completed_at = now() WHERE id = $1`, turn.ID); err != nil {
		t.Fatal(err)
	}
	repo := fmt.Sprintf("acme/read-%d", time.Now().UnixNano())
	if _, err := withKey.SetEnabled(ctx, pgtype.UUID{}, repo, true); err != nil {
		t.Fatal(err)
	}
	if stores, err := withKey.DecideTurn(ctx, turn.ID, []string{repo}); err != nil || !stores {
		t.Fatalf("DecideTurn = %v, %v", stores, err)
	}
	body := []byte(`{"model":"m","system":"rules","messages":[{"role":"user","content":"hi"}]}`)
	spans := []decisiontrace.RequestSpan{
		{Kind: "runtime_prompt", Ref: "rules", Start: 23, End: 28},
		{Kind: "turn_prompt", Start: int64(bytes.Index(body, []byte(`{"role"`))), End: int64(len(body)) - 2},
	}
	layout, segments, err := decisiontrace.Cut(body, spans)
	if err != nil {
		t.Fatal(err)
	}
	for _, seg := range segments {
		if _, err := withKey.WriteChunks(ctx, turn.ID, []requeststore.Chunk{{SHA256: seg.SHA256, Chunks: 1, Data: seg.Data}}); err != nil {
			t.Fatal(err)
		}
	}
	const stepID = "msg_1.main.1.s"
	if state, err := withKey.WriteStep(ctx, session.ID, turn.ID, stepID, layout); err != nil || state != requeststore.StepStored {
		t.Fatalf("WriteStep = %s, %v", state, err)
	}

	base := "/api/sessions/" + session.ID.String() + "/steps/"
	tests := []struct {
		name       string
		step       string
		cookie     string
		wantStatus int
	}{
		{"a viewer reads the stored request", stepID, viewerCookie, http.StatusOK},
		{"an unknown step", "msg_9.main.1.s", viewerCookie, http.StatusNotFound},
		{"a malformed step id", "a%20b", viewerCookie, http.StatusBadRequest},
		{"not signed in", stepID, "", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, raw := creatorReadGet(t, server, base+tt.step+"/request", tt.cookie)
			if status != tt.wantStatus {
				t.Fatalf("status = %d (%s), want %d", status, raw, tt.wantStatus)
			}
			if status != http.StatusOK {
				return
			}
			var resp restdtos.StepRequestResponse
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.State != "stored" || resp.Body == nil || resp.Sha256 == nil || *resp.Sha256 != layout.SHA256 || resp.Bytes == nil || *resp.Bytes != len(body) {
				t.Fatalf("response = %s", raw)
			}
			got, err := base64.StdEncoding.DecodeString(*resp.Body)
			if err != nil || !bytes.Equal(got, body) {
				t.Fatalf("body decodes to %q (%v), want the request", got, err)
			}
			if len(resp.Spans) != 2 || resp.Spans[0].Kind != "runtime_prompt" || resp.Spans[0].Ref == nil || *resp.Spans[0].Ref != "rules" || resp.Spans[1].Ref != nil {
				t.Fatalf("spans = %+v", resp.Spans)
			}
			if resp.ExpiresAt == nil || resp.TurnId != turn.ID.String() {
				t.Fatalf("expiresAt %v, turnId %s; want an expiry and the turn", resp.ExpiresAt, resp.TurnId)
			}
		})
	}
}
