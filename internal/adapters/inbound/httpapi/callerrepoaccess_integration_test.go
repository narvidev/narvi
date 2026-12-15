//go:build integration

// This file proves §31.4's check that POST /api/sessions makes before it
// creates anything: every repository a request names must be readable
// with the caller's own GitHub account (callerrepoaccess.go). Each test
// drives the route through the production NewCallerRepoAccess and a real
// repoaccess.Reader, over a fake code host that answers per (token,
// repository) -- no test calls GitHub.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/repoaccess"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/platform"
)

// callerAccessTestKey encrypts the GitHub tokens these tests store; the
// handlers here decrypt with it.
var callerAccessTestKey = []byte("01234567890123456789012345678901")

// personCodeHost answers RepoPermissions per token, then per "owner/repo"
// (as asked, case kept): an error first, then an answer, and otherwise
// "cannot read". block makes every question wait for its context.
type personCodeHost struct {
	ports.SourceControl

	mu      sync.Mutex
	answers map[string]map[string]ports.RepoPermissions
	errs    map[string]map[string]error
	block   bool
	asked   []string // "token owner/repo"
}

func newPersonCodeHost() *personCodeHost {
	return &personCodeHost{answers: map[string]map[string]ports.RepoPermissions{}, errs: map[string]map[string]error{}}
}

func (h *personCodeHost) grant(token, fullName string, p ports.RepoPermissions) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.answers[token] == nil {
		h.answers[token] = map[string]ports.RepoPermissions{}
	}
	h.answers[token][fullName] = p
}

func (h *personCodeHost) fail(token, fullName string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.errs[token] == nil {
		h.errs[token] = map[string]error{}
	}
	h.errs[token][fullName] = err
}

func (h *personCodeHost) RepoPermissions(ctx context.Context, spec ports.CheckRepoAccessSpec) (ports.RepoPermissions, error) {
	h.mu.Lock()
	fullName := spec.Owner + "/" + spec.Repo
	h.asked = append(h.asked, spec.Token+" "+fullName)
	block := h.block
	err, hasErr := h.errs[spec.Token][fullName]
	answer := h.answers[spec.Token][fullName]
	h.mu.Unlock()
	if block {
		<-ctx.Done()
		return ports.RepoPermissions{}, ctx.Err()
	}
	if hasErr {
		return ports.RepoPermissions{}, err
	}
	return answer, nil
}

func (h *personCodeHost) questions() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.asked...)
}

// accessRoute is the route over the production CallerRepoAccess, a fresh
// repoaccess.Reader of host, and timeouts.
func (r *createSourceRig) accessRoute(host ports.SourceControl, timeouts platform.Timeouts) http.HandlerFunc {
	reader := repoaccess.New(host, timeouts, nil)
	return r.handlerWithAccess(NewCallerRepoAccess(reader, r.identities, callerAccessTestKey, timeouts.SessionCreateRepoAccessDeadline))
}

// setGitHubToken stores ciphertext as userID's GitHub access token.
func (r *createSourceRig) setGitHubToken(ctx context.Context, t *testing.T, userID pgtype.UUID, ciphertext []byte) {
	t.Helper()
	if _, err := r.pool.Exec(ctx, `UPDATE identities SET access_token_encrypted = $2 WHERE user_id = $1 AND provider = 'github'`, userID, ciphertext); err != nil {
		t.Fatalf("store github token: %v", err)
	}
}

// personWithToken is a user of role with a linked GitHub identity whose
// stored token is plaintext, as a request principal.
func (r *createSourceRig) personWithToken(ctx context.Context, t *testing.T, role sqlcgen.UserRole, plaintext string) (sqlcgen.User, principal) {
	t.Helper()
	user, auth, _ := r.personWithTokenAndCookie(ctx, t, role, plaintext)
	return user, principal{user: &auth}
}

// personWithTokenAndCookie is personWithToken with the user's principal
// and live session cookie returned apart.
func (r *createSourceRig) personWithTokenAndCookie(ctx context.Context, t *testing.T, role sqlcgen.UserRole, plaintext string) (sqlcgen.User, platform.AuthenticatedUser, string) {
	t.Helper()
	user, auth, cookie := r.newUser(ctx, t, role)
	ciphertext, err := platform.EncryptToken(callerAccessTestKey, []byte(plaintext))
	if err != nil {
		t.Fatalf("encrypt token: %v", err)
	}
	r.setGitHubToken(ctx, t, user.ID, ciphertext)
	return user, auth, cookie
}

// reposBody is a create request with no prompt (so no session actor is
// spawned) naming repos as "name=url" pairs, with key when not empty.
func reposBody(key string, repos ...string) string {
	elems := make([]string, len(repos))
	for i, nameURL := range repos {
		name, url, _ := strings.Cut(nameURL, "=")
		elems[i] = fmt.Sprintf(`{"name":%q,"url":%q,"branch":null}`, name, url)
	}
	body := `{"spawnSource":"web","title":null,"prompt":null,"repos":[` + strings.Join(elems, ",") + `],"modelId":null,"effort":null,"planMode":false`
	if key != "" {
		body += fmt.Sprintf(`,"idempotencyKey":%q`, key)
	}
	return body + "}"
}

// errorBody decodes a refusal's message.
func errorBody(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode error body %s: %v", body, err)
	}
	return e.Error
}

// writtenFor counts what a create by userID left behind: sessions, and
// audit rows by action.
type written struct {
	sessions, created, denied int
}

func (r *createSourceRig) writtenFor(ctx context.Context, t *testing.T, userID pgtype.UUID) written {
	t.Helper()
	return written{
		sessions: r.countRows(ctx, t, `SELECT count(*) FROM sessions WHERE created_by = $1`, userID),
		created:  r.countRows(ctx, t, `SELECT count(*) FROM audit_log WHERE action = 'session.create' AND actor_user_id = $1`, userID),
		denied:   r.countRows(ctx, t, `SELECT count(*) FROM audit_log WHERE action = 'session.repo_entitlement_denied' AND actor_user_id = $1`, userID),
	}
}

// deniedRowsFor is every session.repo_entitlement_denied row userID's
// creates wrote, as "repo reason spawn_source", oldest first.
func (r *createSourceRig) deniedRowsFor(ctx context.Context, t *testing.T, userID pgtype.UUID) []string {
	t.Helper()
	rows, err := r.pool.Query(ctx, `SELECT resource_type || ' ' || resource_id || ' ' || (detail_json->>'reason') || ' ' || (detail_json->>'spawn_source') FROM audit_log WHERE action = 'session.repo_entitlement_denied' AND actor_user_id = $1 ORDER BY id`, userID)
	if err != nil {
		t.Fatalf("query denials: %v", err)
	}
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			rows.Close()
			t.Fatalf("scan denial: %v", err)
		}
		out = append(out, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("denials: %v", err)
	}
	return out
}

// TestCreateSession_ReadableRepoAdmitted pins the default configuration:
// a plain member with a linked GitHub identity, creating a session on
// repositories this deployment knows and their account reads, through the
// session cookie and the real middleware, is admitted -- read without push
// included -- and the code host is asked once per repository, in request
// order, with that member's own token.
func TestCreateSession_ReadableRepoAdmitted(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	if err := rig.prSessions.EnsureRow(ctx, "acme/gadgets", 1); err != nil {
		t.Fatal(err)
	}
	host := newPersonCodeHost()
	host.grant("member-token", "acme/widgets", ports.RepoPermissions{Pull: true, Push: true})
	host.grant("member-token", "acme/gadgets", ports.RepoPermissions{Pull: true})
	route := rig.accessRoute(host, platform.DefaultTimeouts())

	member, _, cookie := rig.personWithTokenAndCookie(ctx, t, sqlcgen.UserRoleMember, "member-token")
	rec := rig.postTo(t, route, principal{cookie: cookie}, reposBody("", "widgets=https://github.com/acme/widgets", "gadgets=https://github.com/acme/gadgets"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if got := rig.writtenFor(ctx, t, member.ID); got != (written{sessions: 1, created: 1}) {
		t.Fatalf("written = %+v, want one session and its session.create row, no denial", got)
	}
	if got, want := strings.Join(host.questions(), ","), "member-token acme/widgets,member-token acme/gadgets"; got != want {
		t.Fatalf("code host asked %q, want %q", got, want)
	}
}

// TestCreateSession_UnreadableRepoRefused is the no-oracle table: a
// repository the caller's account cannot read gets one status, one body
// and one audit row, whether this deployment knows it or not, and nothing
// else is written. The same repository is asked about unknown, then
// known, by two members who cannot read it; every observable is compared.
func TestCreateSession_UnreadableRepoRefused(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	host := newPersonCodeHost() // nobody reads acme/private
	route := rig.accessRoute(host, platform.DefaultTimeouts())
	const url, fullName = "https://github.com/acme/private", "acme/private"

	type observed struct {
		status  int
		body    string
		written written
		denials []string
		asked   int
	}
	var seen []observed
	for _, tc := range []struct {
		name  string
		known bool
	}{{"unknown to this deployment", false}, {"known to this deployment", true}} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.known {
				if err := rig.prSessions.EnsureRow(ctx, fullName, 1); err != nil {
					t.Fatal(err)
				}
			}
			user, p := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "token-"+tc.name)
			before := deniedCount(ctx, t, "web", "not_readable")
			asked := len(host.questions())

			rec := rig.postTo(t, route, p, reposBody("", "private="+url))

			o := observed{status: rec.Code, body: errorBody(t, rec.Body.Bytes()), written: rig.writtenFor(ctx, t, user.ID), denials: rig.deniedRowsFor(ctx, t, user.ID), asked: len(host.questions()) - asked}
			if o.status != http.StatusForbidden || o.body != "repository not available to you: acme/private" {
				t.Fatalf("create = %d %q, want 403 \"repository not available to you: acme/private\"", o.status, o.body)
			}
			if o.written != (written{denied: 1}) {
				t.Fatalf("written = %+v, want only the denial's audit row", o.written)
			}
			if len(o.denials) != 1 || o.denials[0] != "repo acme/private not_readable web" {
				t.Fatalf("denial rows = %v, want [repo acme/private not_readable web]", o.denials)
			}
			if got := deniedCount(ctx, t, "web", "not_readable") - before; got != 1 {
				t.Fatalf("not_readable denials counted %d, want 1", got)
			}
			seen = append(seen, o)
		})
	}
	if len(seen) == 2 && fmt.Sprint(seen[0]) != fmt.Sprint(seen[1]) {
		t.Fatalf("an unknown and a known unreadable repository answered differently:\nunknown: %+v\nknown:   %+v", seen[0], seen[1])
	}
}

// TestCreateSession_CallerAccessZeroValues is the table of every input of
// the check at its zero or edge value: what the route answers, what is
// written, and whether the next identical attempt asks the code host again
// (nothing cached) -- none of them admits.
func TestCreateSession_CallerAccessZeroValues(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	const widgets = "widgets=https://github.com/acme/widgets"
	unchecked := "could not check your access to acme/widgets on GitHub; nothing was created"
	noIdentity := "starting a session on a repository needs a GitHub account linked to you; sign in with GitHub to link one, then retry"

	tests := []struct {
		name       string
		setup      func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal)
		body       string
		timeouts   func(*platform.Timeouts)
		wantStatus int
		wantBody   string
		want       written
		wantReason string // the denial's audit reason, "" for none
		wantAsked  int    // code host questions per attempt
		attempts   int
	}{
		{
			name: "no GitHub identity at all",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				user, err := rig.users.Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: fmt.Sprintf("oidc-%d@example.com", time.Now().UnixNano()), DisplayName: "OIDC only", Role: sqlcgen.UserRoleMember})
				if err != nil {
					t.Fatal(err)
				}
				return user, principal{user: &platform.AuthenticatedUser{ID: user.ID.String(), Role: string(sqlcgen.UserRoleMember), Email: user.PrimaryEmail}}
			},
			body: reposBody("", widgets), wantStatus: http.StatusForbidden, wantBody: noIdentity,
			want: written{denied: 1}, wantReason: "no_github_identity", attempts: 2,
		},
		{
			name: "an identity with no stored token",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				user, auth, _ := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
				return user, principal{user: &auth}
			},
			body: reposBody("", widgets), wantStatus: http.StatusForbidden, wantBody: noIdentity,
			want: written{denied: 1}, wantReason: "no_github_identity", attempts: 2,
		},
		{
			name: "a token that does not decrypt",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				user, auth, _ := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
				rig.setGitHubToken(ctx, t, user.ID, []byte("not a ciphertext of this key"))
				return user, principal{user: &auth}
			},
			body: reposBody("", widgets), wantStatus: http.StatusForbidden, wantBody: noIdentity,
			want: written{denied: 1}, wantReason: "no_github_identity", attempts: 2,
		},
		{
			name: "an empty token",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "")
			},
			body: reposBody("", widgets), wantStatus: http.StatusForbidden, wantBody: noIdentity,
			want: written{denied: 1}, wantReason: "no_github_identity", attempts: 2,
		},
		{
			name: "GitHub refuses the token (401): not cached",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.fail("revoked-token", "acme/widgets", fmt.Errorf("githubapi: http 401: Bad credentials: %w", ports.ErrAuthenticationFailed))
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "revoked-token")
			},
			body: reposBody("", widgets), wantStatus: http.StatusForbidden, wantBody: "GitHub refused your authorization; sign in with GitHub again",
			want: written{denied: 1}, wantReason: "token_refused", wantAsked: 1, attempts: 2,
		},
		{
			name: "a 5xx: 503, nothing written, not cached",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.fail("t-5xx", "acme/widgets", fmt.Errorf("githubapi: http 502: Bad Gateway: %w", ports.ErrCodeHostUnavailable))
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-5xx")
			},
			body: reposBody("", widgets), wantStatus: http.StatusServiceUnavailable, wantBody: unchecked,
			wantAsked: 1, attempts: 2,
		},
		{
			name: "a rate-limited 403: 503, nothing written, not cached",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.fail("t-rate", "acme/widgets", fmt.Errorf("githubapi: repo permissions: %w", ports.ErrRateLimited))
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-rate")
			},
			body: reposBody("", widgets), wantStatus: http.StatusServiceUnavailable, wantBody: unchecked,
			wantAsked: 1, attempts: 2,
		},
		{
			name: "a timeout: 503, nothing written, not cached",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.block = true
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-slow")
			},
			timeouts: func(tm *platform.Timeouts) { tm.RepoAccessCheckTimeout = 50 * time.Millisecond },
			body:     reposBody("", widgets), wantStatus: http.StatusServiceUnavailable, wantBody: unchecked,
			wantAsked: 1, attempts: 2,
		},
		{
			name: "a host other than the trusted one: today's refusal, GitHub not asked",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-host")
			},
			body: reposBody("", "widgets=https://gitlab.example/acme/widgets"), wantStatus: http.StatusForbidden,
			wantBody: "repository not entitled: https://gitlab.example/acme/widgets",
			want:     written{denied: 1}, wantReason: "unknown", attempts: 1,
		},
		{
			name: "a host other than the trusted one, for a caller with no GitHub identity: today's refusal",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				user, auth, _ := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
				return user, principal{user: &auth}
			},
			body: reposBody("", "widgets=https://gitlab.example/acme/widgets"), wantStatus: http.StatusForbidden,
			wantBody: "repository not entitled: https://gitlab.example/acme/widgets",
			want:     written{denied: 1}, wantReason: "unknown", attempts: 1,
		},
		{
			name: "an empty repository list: today's 400 at decoding, GitHub not asked",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				user, auth, _ := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
				return user, principal{user: &auth}
			},
			body: reposBody(""), wantStatus: http.StatusBadRequest, wantBody: "malformed request body", attempts: 1,
		},
		{
			name: "a full name differing only by case from a known one, read by the caller: today's refusal",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.grant("t-case-reader", "ACME/Widgets", ports.RepoPermissions{Pull: true})
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-case-reader")
			},
			body: reposBody("", "widgets=https://github.com/ACME/Widgets"), wantStatus: http.StatusForbidden,
			wantBody: "repository not entitled: ACME/Widgets",
			want:     written{denied: 1}, wantReason: "unknown", wantAsked: 1, attempts: 1,
		},
		{
			name: "a full name differing only by case from a known one, not read by the caller",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-case-outsider")
			},
			body: reposBody("", "widgets=https://github.com/ACME/Widgets"), wantStatus: http.StatusForbidden,
			wantBody: "repository not available to you: ACME/Widgets",
			want:     written{denied: 1}, wantReason: "not_readable", wantAsked: 1, attempts: 1,
		},
		{
			name: "two repositories with one checkout name",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.grant("t-dup", "acme/widgets", ports.RepoPermissions{Pull: true})
				host.grant("t-dup", "acme/gadgets", ports.RepoPermissions{Pull: true})
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-dup")
			},
			body: reposBody("", widgets, "widgets=https://github.com/acme/gadgets"), wantStatus: http.StatusBadRequest,
			wantBody: "repos[1].name: duplicates repos[0].name", wantAsked: 0, attempts: 1,
		},
		{
			name: "a malformed URL: today's 400 from validation, before GitHub is asked",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.grant("t-shape", "acme/widgets", ports.RepoPermissions{Pull: true})
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-shape")
			},
			body: reposBody("", widgets, "gadgets=http://github.com/acme/gadgets"), wantStatus: http.StatusBadRequest,
			wantBody: "repos[1].url: " + reposource.ValidateRepoURL("http://github.com/acme/gadgets").Error(), wantAsked: 0, attempts: 1,
		},
		{
			name: "a malformed URL, for a caller with no GitHub identity: the same 400",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				user, auth, _ := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
				return user, principal{user: &auth}
			},
			body: reposBody("", "gadgets=http://github.com/acme/gadgets"), wantStatus: http.StatusBadRequest,
			wantBody: "repos[0].url: " + reposource.ValidateRepoURL("http://github.com/acme/gadgets").Error(), wantAsked: 0, attempts: 1,
		},
		{
			name: "one repository named twice under two names: asked about once, admitted",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.grant("t-twice", "acme/widgets", ports.RepoPermissions{Pull: true})
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-twice")
			},
			body: reposBody("", widgets, "copy=https://github.com/acme/widgets"), wantStatus: http.StatusCreated,
			wantBody: "", want: written{sessions: 1, created: 1}, wantAsked: 1, attempts: 1,
		},
		{
			name: "the check's deadline passes during a question: 503, nothing written",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.block = true
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-deadline")
			},
			timeouts: func(tm *platform.Timeouts) { tm.SessionCreateRepoAccessDeadline = 50 * time.Millisecond },
			body:     reposBody("", widgets, "gadgets=https://github.com/acme/gadgets"), wantStatus: http.StatusServiceUnavailable, wantBody: unchecked,
			wantAsked: 1, attempts: 2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			host := newPersonCodeHost()
			timeouts := platform.DefaultTimeouts()
			if tc.timeouts != nil {
				tc.timeouts(&timeouts)
			}
			route := rig.accessRoute(host, timeouts)
			user, p := tc.setup(t, host)
			for attempt := 1; attempt <= tc.attempts; attempt++ {
				asked := len(host.questions())
				rec := rig.postTo(t, route, p, tc.body)
				if rec.Code != tc.wantStatus || errorBody(t, rec.Body.Bytes()) != tc.wantBody {
					t.Fatalf("attempt %d: create = %d %s, want %d %q", attempt, rec.Code, rec.Body.String(), tc.wantStatus, tc.wantBody)
				}
				if got := len(host.questions()) - asked; got != tc.wantAsked {
					t.Fatalf("attempt %d: code host asked %d times, want %d (an answer that is no answer is never cached)", attempt, got, tc.wantAsked)
				}
			}
			want := tc.want
			want.denied *= tc.attempts
			if got := rig.writtenFor(ctx, t, user.ID); got != want {
				t.Fatalf("written = %+v, want %+v", got, want)
			}
			if tc.wantReason != "" {
				for _, row := range rig.deniedRowsFor(ctx, t, user.ID) {
					if fields := strings.Fields(row); len(fields) != 4 || fields[2] != tc.wantReason {
						t.Fatalf("denial row %q, want reason %s", row, tc.wantReason)
					}
				}
			}
		})
	}
}

// TestCreateSession_BreakerOpenRefuses503 pins the breaker at the route:
// once the code host failed BreakerThreshold times, a create that misses
// the cache is refused 503 without asking it, and nothing is written.
func TestCreateSession_BreakerOpenRefuses503(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	host := newPersonCodeHost()
	route := rig.accessRoute(host, platform.DefaultTimeouts())
	failing, p := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-outage")
	host.fail("t-outage", "acme/widgets", fmt.Errorf("githubapi: http 503: %w", ports.ErrCodeHostUnavailable))
	for i := 0; i < repoaccess.BreakerThreshold; i++ {
		if rec := rig.postTo(t, route, p, reposBody("", "widgets=https://github.com/acme/widgets")); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("failure %d: %d %s, want 503", i, rec.Code, rec.Body.String())
		}
	}
	other, q := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-other")
	host.grant("t-other", "acme/widgets", ports.RepoPermissions{Pull: true})
	asked := len(host.questions())
	rec := rig.postTo(t, route, q, reposBody("", "widgets=https://github.com/acme/widgets"))
	if rec.Code != http.StatusServiceUnavailable || errorBody(t, rec.Body.Bytes()) != "could not check your access to acme/widgets on GitHub; nothing was created" {
		t.Fatalf("under an open breaker: %d %s, want the 503", rec.Code, rec.Body.String())
	}
	if len(host.questions()) != asked {
		t.Fatal("an open breaker must not ask the code host")
	}
	for _, id := range []pgtype.UUID{failing.ID, other.ID} {
		if got := rig.writtenFor(ctx, t, id); got != (written{}) {
			t.Fatalf("written = %+v, want nothing", got)
		}
	}
}

// TestCreateSession_OnlyTheCodeHostsOwnFailuresOpenTheBreaker drives the
// route through the production GitHub adapter, against a local server
// that answers per repository, and one reader shared as production shares
// it with the warm-boot image gate. A member naming, as often as they
// like, repositories GitHub answers 429, 414, 422 or a rate-limited 403
// for (each a 503, nothing written) or 451 for (a definitive refusal)
// never opens the breaker: another member's create is admitted, and the
// reader still asks the code host for a third person, as the image gate
// would. Only the code host's own failures count: the same member naming a
// repository GitHub answers 503 for opens it, which the same measurements
// then see.
func TestCreateSession_OnlyTheCodeHostsOwnFailuresOpenTheBreaker(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","permissions":{"pull":true,"push":true}}`))
		case "/repos/acme/answers-429":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/repos/acme/answers-414":
			w.WriteHeader(http.StatusRequestURITooLong)
		case "/repos/acme/answers-422":
			w.WriteHeader(http.StatusUnprocessableEntity)
		case "/repos/acme/answers-rate-limited":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case "/repos/acme/answers-451":
			w.WriteHeader(http.StatusUnavailableForLegalReasons)
		case "/repos/acme/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	reader := repoaccess.New(githubapi.New(server.Client(), server.URL), platform.DefaultTimeouts(), nil)
	route := rig.handlerWithAccess(NewCallerRepoAccess(reader, rig.identities, callerAccessTestKey, platform.DefaultTimeouts().SessionCreateRepoAccessDeadline))
	unchecked := func(repo string) string {
		return "could not check your access to acme/" + repo + " on GitHub; nothing was created"
	}
	// A fresh person each time, so no answer of theirs is cached.
	breakerOpenFor := func(user string) bool {
		_, err := reader.Permissions(ctx, user, "acme", "gadgets", func() (string, error) { return "their-token", nil })
		return errors.Is(err, repoaccess.ErrBreakerOpen)
	}

	_, member := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "member-token")
	for _, tc := range []struct {
		repo       string
		wantStatus int
		wantBody   string
	}{
		{"answers-429", http.StatusServiceUnavailable, unchecked("answers-429")},
		{"answers-414", http.StatusServiceUnavailable, unchecked("answers-414")},
		{"answers-422", http.StatusServiceUnavailable, unchecked("answers-422")},
		{"answers-rate-limited", http.StatusServiceUnavailable, unchecked("answers-rate-limited")},
		{"answers-451", http.StatusForbidden, "repository not available to you: acme/answers-451"},
	} {
		for i := 0; i < 3*repoaccess.BreakerThreshold; i++ {
			rec := rig.postTo(t, route, member, reposBody("", "r=https://github.com/acme/"+tc.repo))
			if rec.Code != tc.wantStatus || errorBody(t, rec.Body.Bytes()) != tc.wantBody {
				t.Fatalf("%s, attempt %d: %d %s, want %d %q", tc.repo, i, rec.Code, rec.Body.String(), tc.wantStatus, tc.wantBody)
			}
		}
	}
	_, other := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "other-token")
	if rec := rig.postTo(t, route, other, reposBody("", "widgets=https://github.com/acme/widgets")); rec.Code != http.StatusCreated {
		t.Fatalf("another member's create after those answers: %d %s, want 201", rec.Code, rec.Body.String())
	}
	if breakerOpenFor("someone-else") {
		t.Fatal("those answers opened the breaker the image gate shares")
	}

	// The code host's own failures do open it, and the measurements above
	// see it.
	for i := 0; i < repoaccess.BreakerThreshold; i++ {
		if rec := rig.postTo(t, route, member, reposBody("", "r=https://github.com/acme/down")); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("down, attempt %d: %d %s, want 503", i, rec.Code, rec.Body.String())
		}
	}
	_, third := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "third-token")
	if rec := rig.postTo(t, route, third, reposBody("", "widgets=https://github.com/acme/widgets")); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a create while the code host fails: %d %s, want 503", rec.Code, rec.Body.String())
	}
	if !breakerOpenFor("yet-someone-else") {
		t.Fatal("the code host's own failures did not open the breaker")
	}
}

// TestCreateSession_CallerAccessIsPerUser pins the cache key at the route:
// one member's readable answer, cached, never admits another member.
func TestCreateSession_CallerAccessIsPerUser(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	host := newPersonCodeHost()
	host.grant("reader-token", "acme/widgets", ports.RepoPermissions{Pull: true})
	route := rig.accessRoute(host, platform.DefaultTimeouts())

	_, reader := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "reader-token")
	if rec := rig.postTo(t, route, reader, reposBody("", "widgets=https://github.com/acme/widgets")); rec.Code != http.StatusCreated {
		t.Fatalf("reader: %d %s, want 201", rec.Code, rec.Body.String())
	}
	_, outsider := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "outsider-token")
	rec := rig.postTo(t, route, outsider, reposBody("", "widgets=https://github.com/acme/widgets"))
	if rec.Code != http.StatusForbidden || errorBody(t, rec.Body.Bytes()) != "repository not available to you: acme/widgets" {
		t.Fatalf("outsider right after the reader: %d %s, want 403 not available", rec.Code, rec.Body.String())
	}
	if got, want := strings.Join(host.questions(), ","), "reader-token acme/widgets,outsider-token acme/widgets"; got != want {
		t.Fatalf("code host asked %q, want %q", got, want)
	}
}

// TestCreateSession_ReplayNotRechecked pins the idempotency replay: it is
// answered before the access check and never re-checks it (the session
// was its creator's when created), and its key belongs to that creator
// alone -- another member sending the same key and body is checked like
// any create, and never obtains the first member's session.
func TestCreateSession_ReplayNotRechecked(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	const key = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"
	body := reposBody(key, "widgets=https://github.com/acme/widgets")

	host := newPersonCodeHost()
	host.grant("first-token", "acme/widgets", ports.RepoPermissions{Pull: true})
	host.grant("reader-token", "acme/widgets", ports.RepoPermissions{Pull: true})
	first, p := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "first-token")
	rec := rig.postTo(t, rig.accessRoute(host, platform.DefaultTimeouts()), p, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("first create: %d %s", rec.Code, rec.Body.String())
	}
	original := sessionFrom(t, rec)

	// The first member's access is gone, and a fresh reader has nothing
	// cached: a check would refuse. The replay is answered without one.
	revoked := newPersonCodeHost()
	revoked.grant("reader-token", "acme/widgets", ports.RepoPermissions{Pull: true})
	route := rig.accessRoute(revoked, platform.DefaultTimeouts())
	rec = rig.postTo(t, route, p, body)
	if rec.Code != http.StatusOK || sessionFrom(t, rec).Id != original.Id {
		t.Fatalf("replay: %d %s, want 200 with session %s", rec.Code, rec.Body.String(), original.Id)
	}
	if asked := revoked.questions(); len(asked) != 0 {
		t.Fatalf("the replay asked the code host %v, want nothing", asked)
	}

	// Another member who cannot read it, same key and body: refused.
	outsiderUser, outsider := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "outsider-token")
	rec = rig.postTo(t, route, outsider, body)
	if rec.Code != http.StatusForbidden || errorBody(t, rec.Body.Bytes()) != "repository not available to you: acme/widgets" {
		t.Fatalf("another member's replay of the key: %d %s, want 403 not available", rec.Code, rec.Body.String())
	}
	if got := rig.writtenFor(ctx, t, outsiderUser.ID); got.sessions != 0 {
		t.Fatalf("another member's replay wrote %d sessions", got.sessions)
	}

	// Another member who can read it, same key and body: a session of
	// their own.
	_, reader := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "reader-token")
	rec = rig.postTo(t, route, reader, body)
	if rec.Code != http.StatusCreated || sessionFrom(t, rec).Id == original.Id {
		t.Fatalf("a reader's create under the same key: %d %s, want 201 with a new session", rec.Code, rec.Body.String())
	}
	if got := rig.writtenFor(ctx, t, first.ID); got.sessions != 1 {
		t.Fatalf("the first member has %d sessions, want 1", got.sessions)
	}
}

// TestCreateSession_OtherSourcesUnchanged pins that every creation source
// other than POST /api/sessions -- Slack, Linear, a GitHub mention, an
// automation (no creator), a child session, a model probe -- creates
// through CreateSessionCore or CreateSessionOnTx as before: none of them passes the access check, so a
// creator with no GitHub identity at all still creates there.
func TestCreateSession_OtherSourcesUnchanged(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	creator, _, _ := rig.newUser(ctx, t, sqlcgen.UserRoleMember) // no stored token
	if _, err := rig.pool.Exec(ctx, `DELETE FROM identities WHERE user_id = $1`, creator.ID); err != nil {
		t.Fatal(err)
	}
	parent, cerr := CreateSessionCore(ctx, rig.pool, rig.sessions, rig.turns, rig.environments, rig.auditLog, rig.registry,
		restdtos.CreateSessionRequest{SpawnSource: restdtos.CreateSessionRequestSpawnSourceGithub, Repos: []restdtos.CreateSessionRequestReposElem{{Name: "widgets", Url: "https://github.com/acme/widgets"}}},
		pgtype.UUID{}, false, platform.RolloutModeOpen, rig.repoSettings, rig.prSessions)
	if cerr != nil {
		t.Fatalf("parent: %d %s", cerr.Status, cerr.Message)
	}

	repos := []restdtos.CreateSessionRequestReposElem{{Name: "widgets", Url: "https://github.com/acme/widgets"}}
	tests := []struct {
		name      string
		source    restdtos.CreateSessionRequestSpawnSource
		createdBy pgtype.UUID
		opts      []ChildSessionOptions
	}{
		{name: "slack", source: restdtos.CreateSessionRequestSpawnSourceSlack, createdBy: creator.ID},
		{name: "linear", source: restdtos.CreateSessionRequestSpawnSourceLinear, createdBy: creator.ID},
		{name: "a GitHub mention", source: restdtos.CreateSessionRequestSpawnSourceGithub, createdBy: creator.ID},
		{name: "an automation", source: restdtos.CreateSessionRequestSpawnSourceWeb, createdBy: pgtype.UUID{}},
		{name: "a child session", source: restdtos.CreateSessionRequestSpawnSourceGithub, createdBy: creator.ID, opts: []ChildSessionOptions{{ParentSessionID: parent.ID, SpawnDepth: 1}}},
	}
	// A model probe's session, as internal/app/modelprobe's runner creates
	// it: the probe repository an administrator named in Settings, no
	// creator, the entitlement resolved, then CreateSessionOnTx.
	t.Run("a model probe", func(t *testing.T) {
		req := restdtos.CreateSessionRequest{SpawnSource: restdtos.CreateSessionRequestSpawnSourceWeb, Repos: repos}
		entitlement, cerr := ResolveRepoEntitlement(ctx, rig.prSessions, rig.auditLog, pgtype.UUID{}, req)
		if cerr != nil {
			t.Fatalf("ResolveRepoEntitlement = %d %q", cerr.Status, cerr.Message)
		}
		tx, err := rig.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		created, _, cerr := CreateSessionOnTx(ctx, tx, rig.sessions, rig.turns, rig.environments, rig.auditLog, req, pgtype.UUID{}, false, platform.RolloutModeOpen, rig.repoSettings, entitlement)
		if cerr != nil {
			t.Fatalf("CreateSessionOnTx = %d %q, want a session", cerr.Status, cerr.Message)
		}
		if err := tx.Commit(ctx); err != nil || !created.ID.Valid {
			t.Fatalf("commit: %v, session %v", err, created.ID)
		}
	})
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			created, cerr := CreateSessionCore(ctx, rig.pool, rig.sessions, rig.turns, rig.environments, rig.auditLog, rig.registry,
				restdtos.CreateSessionRequest{SpawnSource: tc.source, Repos: repos}, tc.createdBy, false, platform.RolloutModeOpen, rig.repoSettings, rig.prSessions, tc.opts...)
			if cerr != nil {
				t.Fatalf("CreateSessionCore = %d %q, want a session", cerr.Status, cerr.Message)
			}
			if !created.ID.Valid {
				t.Fatal("no session created")
			}
		})
	}
}
