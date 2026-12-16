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
	"github.com/narvidev/narvi/internal/domain/provenance"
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
		within     time.Duration // when not zero, each attempt answers within it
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
			wantAsked: 1, attempts: 2, within: platform.DefaultTimeouts().RepoAccessCheckTimeout / 2,
		},
		{
			name: "a readable repository, then another of the same owner the caller cannot read: refused on the second",
			setup: func(t *testing.T, host *personCodeHost) (sqlcgen.User, principal) {
				host.grant("t-same-owner", "acme/widgets", ports.RepoPermissions{Pull: true, Push: true})
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-same-owner")
			},
			body: reposBody("", widgets, "private=https://github.com/acme/private"), wantStatus: http.StatusForbidden,
			wantBody: "repository not available to you: acme/private",
			want:     written{denied: 1}, wantReason: "not_readable", wantAsked: 2, attempts: 1,
		},
		{
			name: "an owner of 200 000 characters: 400 before GitHub is asked",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-long-owner")
			},
			body: reposBody("", "r=https://github.com/"+strings.Repeat("a", 200000)+"/r"), wantStatus: http.StatusBadRequest,
			wantBody: "repos[0].url: the owner must be 1 to 39 letters, digits, hyphens or underscores", wantAsked: 0, attempts: 2,
		},
		{
			name: "a percent-encoded name of a repository this deployment knows: 400 before GitHub is asked",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-encoded-known")
			},
			body: reposBody("", "r=https://github.com/acme/%77idgets"), wantStatus: http.StatusBadRequest,
			wantBody: "repos[0].url: the repository path must hold no percent-encoded byte", wantAsked: 0, attempts: 1,
		},
		{
			name: "a percent-encoded name of a repository this deployment does not know: the same 400",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				return rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-encoded-unknown")
			},
			body: reposBody("", "r=https://github.com/acme/%77hatever"), wantStatus: http.StatusBadRequest,
			wantBody: "repos[0].url: the repository path must hold no percent-encoded byte", wantAsked: 0, attempts: 1,
		},
		{
			name: "a name GitHub could not hold, for a caller with no GitHub identity: the same 400",
			setup: func(t *testing.T, _ *personCodeHost) (sqlcgen.User, principal) {
				user, auth, _ := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
				return user, principal{user: &auth}
			},
			body: reposBody("", "r=https://github.com/acme/.."), wantStatus: http.StatusBadRequest,
			wantBody: `repos[0].url: the repository name must be 1 to 100 letters, digits, dots, hyphens or underscores, and neither "." nor ".."`, wantAsked: 0, attempts: 1,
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
				started := time.Now()
				rec := rig.postTo(t, route, p, tc.body)
				if elapsed := time.Since(started); tc.within != 0 && elapsed > tc.within {
					t.Fatalf("attempt %d answered after %v, want within %v", attempt, elapsed, tc.within)
				}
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
// once the code host failed BreakerThreshold times on the warm-boot image
// gate's questions (the only ones that count), a create that misses the
// cache is refused 503 without asking it, and nothing is written.
func TestCreateSession_BreakerOpenRefuses503(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	host := newPersonCodeHost()
	reader := repoaccess.New(host, platform.DefaultTimeouts(), nil)
	route := rig.handlerWithAccess(NewCallerRepoAccess(reader, rig.identities, callerAccessTestKey, platform.DefaultTimeouts().SessionCreateRepoAccessDeadline))
	host.fail("gate-token", "acme/down", fmt.Errorf("githubapi: http 503: %w", ports.ErrCodeHostUnavailable))
	for i := 0; i < repoaccess.BreakerThreshold; i++ {
		if _, err := reader.Permissions(ctx, "session-creator", "acme", "down", func() (string, error) { return "gate-token", nil }); !errors.Is(err, repoaccess.ErrNoAnswer) {
			t.Fatalf("image gate failure %d: %v, want ErrNoAnswer", i, err)
		}
	}
	member, p := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "t-member")
	host.grant("t-member", "acme/widgets", ports.RepoPermissions{Pull: true})
	asked := len(host.questions())
	rec := rig.postTo(t, route, p, reposBody("", "widgets=https://github.com/acme/widgets"))
	if rec.Code != http.StatusServiceUnavailable || errorBody(t, rec.Body.Bytes()) != "could not check your access to acme/widgets on GitHub; nothing was created" {
		t.Fatalf("under an open breaker: %d %s, want the 503", rec.Code, rec.Body.String())
	}
	if len(host.questions()) != asked {
		t.Fatal("an open breaker must not ask the code host")
	}
	if got := rig.writtenFor(ctx, t, member.ID); got != (written{}) {
		t.Fatalf("written = %+v, want nothing", got)
	}
}

// githubBehaviours is a local GitHub that answers GET
// /repos/acme/{repo} by the repository's name: "widgets" and "gadgets"
// readable, "private" not, "conn-cut" drops the connection, "answers-5xx"
// a 500, "answers-502" a 502, "answers-503" a 503, "truncated" a 200
// whose body ends early, "slow" outlasts the reader's own question
// timeout, and "answers-429", "answers-414", "answers-422",
// "answers-rate-limited", "answers-451" what they say. hits counts the
// questions it was asked, by repository.
type githubBehaviours struct {
	mu   sync.Mutex
	hits map[string]int
}

func (g *githubBehaviours) count(repo string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hits[repo]
}

func (g *githubBehaviours) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimPrefix(r.URL.Path, "/repos/acme/")
	g.mu.Lock()
	g.hits[repo]++
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch repo {
	case "widgets", "gadgets":
		_, _ = w.Write([]byte(`{"full_name":"acme/` + repo + `","permissions":{"pull":true,"push":true}}`))
	case "conn-cut":
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	case "answers-5xx":
		w.WriteHeader(http.StatusInternalServerError)
	case "answers-502":
		w.WriteHeader(http.StatusBadGateway)
	case "answers-503":
		w.WriteHeader(http.StatusServiceUnavailable)
	case "truncated":
		w.Header().Set("Content-Length", "400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"full_name":"acme/trunc`))
	case "slow":
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	case "answers-429":
		w.WriteHeader(http.StatusTooManyRequests)
	case "answers-414":
		w.WriteHeader(http.StatusRequestURITooLong)
	case "answers-422":
		w.WriteHeader(http.StatusUnprocessableEntity)
	case "answers-rate-limited":
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	case "answers-451":
		w.WriteHeader(http.StatusUnavailableForLegalReasons)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestCreateSession_NothingTheCodeHostDoesMovesTheBreaker drives the route
// through the production GitHub adapter, against a local server, and one
// reader shared as production shares it with the warm-boot image gate.
// Whatever the code host does with a question about a repository a
// member names -- drops the connection, answers a 5xx, ends a body early,
// outlasts the question's timeout, rate-limits, answers about the request
// alone, refuses -- and however often, the breaker the image gate and
// every other member see does not move: another member's create is asked
// and admitted, and the image gate's own question is asked and answered.
//
// The control, for each behaviour that is the code host's own failure:
// the same behaviour on the image gate's own questions opens the breaker,
// which the same measurements then see -- so the route's questions above
// did reach it, and were not counted.
func TestCreateSession_NothingTheCodeHostDoesMovesTheBreaker(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	timeouts := platform.DefaultTimeouts()
	timeouts.RepoAccessCheckTimeout = 200 * time.Millisecond
	unchecked := func(repo string) string {
		return "could not check your access to acme/" + repo + " on GitHub; nothing was created"
	}
	gateToken := func() (string, error) { return "gate-token", nil }

	for _, tc := range []struct {
		repo           string
		wantStatus     int
		wantBody       string
		hostOwnFailure bool // counts on the image gate's questions
	}{
		{"conn-cut", http.StatusServiceUnavailable, unchecked("conn-cut"), true},
		{"answers-5xx", http.StatusServiceUnavailable, unchecked("answers-5xx"), true},
		{"answers-502", http.StatusServiceUnavailable, unchecked("answers-502"), true},
		{"answers-503", http.StatusServiceUnavailable, unchecked("answers-503"), true},
		{"truncated", http.StatusServiceUnavailable, unchecked("truncated"), true},
		{"slow", http.StatusServiceUnavailable, unchecked("slow"), true},
		{"answers-429", http.StatusServiceUnavailable, unchecked("answers-429"), false},
		{"answers-414", http.StatusServiceUnavailable, unchecked("answers-414"), false},
		{"answers-422", http.StatusServiceUnavailable, unchecked("answers-422"), false},
		{"answers-rate-limited", http.StatusServiceUnavailable, unchecked("answers-rate-limited"), false},
		{"answers-451", http.StatusForbidden, "repository not available to you: acme/answers-451", false},
		{"private", http.StatusForbidden, "repository not available to you: acme/private", false},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			github := &githubBehaviours{hits: map[string]int{}}
			server := httptest.NewServer(github)
			t.Cleanup(server.Close)
			reader := repoaccess.New(githubapi.New(server.Client(), server.URL), timeouts, nil)
			route := rig.handlerWithAccess(NewCallerRepoAccess(reader, rig.identities, callerAccessTestKey, timeouts.SessionCreateRepoAccessDeadline))

			// The member names the repository again and again, each time
			// as a fresh person, so no answer is served from the cache.
			for i := 0; i < 3*repoaccess.BreakerThreshold; i++ {
				_, member := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, fmt.Sprintf("member-%s-%d", tc.repo, i))
				rec := rig.postTo(t, route, member, reposBody("", "r=https://github.com/acme/"+tc.repo))
				if rec.Code != tc.wantStatus || errorBody(t, rec.Body.Bytes()) != tc.wantBody {
					t.Fatalf("attempt %d: %d %s, want %d %q", i, rec.Code, rec.Body.String(), tc.wantStatus, tc.wantBody)
				}
			}
			if got := github.count(tc.repo); got < 3*repoaccess.BreakerThreshold {
				t.Fatalf("the code host was asked about acme/%s %d times, want every attempt to reach it", tc.repo, got)
			}

			// Another member: asked, and admitted.
			_, other := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "other-"+tc.repo)
			if rec := rig.postTo(t, route, other, reposBody("", "widgets=https://github.com/acme/widgets")); rec.Code != http.StatusCreated {
				t.Fatalf("another member's create afterwards: %d %s, want 201", rec.Code, rec.Body.String())
			}
			if got := github.count("widgets"); got != 1 {
				t.Fatalf("the code host was asked about acme/widgets %d times, want 1", got)
			}
			// The image gate: asked, and answered.
			if a, err := reader.Permissions(ctx, "gate-user-"+tc.repo, "acme", "gadgets", gateToken); err != nil || !a.Permissions.Pull || a.Cached {
				t.Fatalf("the image gate's question afterwards: %+v, %v; want a fresh readable answer", a, err)
			}

			if !tc.hostOwnFailure {
				return
			}
			// The control: the same behaviour on the image gate's own
			// questions opens the breaker.
			for i := 0; i < repoaccess.BreakerThreshold; i++ {
				if _, err := reader.Permissions(ctx, fmt.Sprintf("gate-%d", i), "acme", tc.repo, gateToken); !errors.Is(err, repoaccess.ErrNoAnswer) {
					t.Fatalf("control, image gate question %d: %v, want ErrNoAnswer", i, err)
				}
			}
			_, third := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, "third-"+tc.repo)
			if rec := rig.postTo(t, route, third, reposBody("", "gadgets=https://github.com/acme/gadgets")); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("control: a create once the image gate saw %d failures: %d %s, want 503", repoaccess.BreakerThreshold, rec.Code, rec.Body.String())
			}
			if got := github.count("gadgets"); got != 1 {
				t.Fatalf("control: the code host was asked about acme/gadgets %d times, want only the image gate's first question", got)
			}
		})
	}

	// An answer to a create resets nothing either: with the count one short
	// of the threshold from the image gate's questions, creates the code
	// host answers -- readable, not readable -- leave it there, and the
	// image gate's next failure opens the breaker.
	t.Run("an answer to a create resets no count", func(t *testing.T) {
		github := &githubBehaviours{hits: map[string]int{}}
		server := httptest.NewServer(github)
		t.Cleanup(server.Close)
		reader := repoaccess.New(githubapi.New(server.Client(), server.URL), timeouts, nil)
		route := rig.handlerWithAccess(NewCallerRepoAccess(reader, rig.identities, callerAccessTestKey, timeouts.SessionCreateRepoAccessDeadline))
		for i := 0; i < repoaccess.BreakerThreshold-1; i++ {
			_, _ = reader.Permissions(ctx, fmt.Sprintf("gate-%d", i), "acme", "answers-503", gateToken)
		}
		for i, repo := range []string{"widgets", "private", "gadgets"} {
			_, member := rig.personWithToken(ctx, t, sqlcgen.UserRoleMember, fmt.Sprintf("answered-%d", i))
			if rec := rig.postTo(t, route, member, reposBody("", "r=https://github.com/acme/"+repo)); rec.Code != http.StatusCreated && rec.Code != http.StatusForbidden {
				t.Fatalf("create on acme/%s: %d %s, want an answer", repo, rec.Code, rec.Body.String())
			}
		}
		_, _ = reader.Permissions(ctx, "gate-last", "acme", "answers-503", gateToken)
		if _, err := reader.Permissions(ctx, "gate-after", "acme", "widgets", gateToken); !errors.Is(err, repoaccess.ErrBreakerOpen) {
			t.Fatalf("after %d image gate failures around answered creates: %v, want ErrBreakerOpen", repoaccess.BreakerThreshold, err)
		}
	})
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
// automation (no creator), a child session, a model probe, a sentinel
// autofix -- creates through CreateSessionCore or CreateSessionOnTx as
// before: none of them passes the access check, so a creator with no
// GitHub identity at all still creates there.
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
	// A sentinel autofix's child session, as internal/app/outboxworker's
	// sentinelAutoFixNotifier creates it: the origin pull request's base
	// repository, no creator, its entitlement resolved by
	// ResolveGitHubRepoEntitlement, then CreateSessionOnTx under the
	// review session it fixes.
	t.Run("a sentinel autofix", func(t *testing.T) {
		req := restdtos.CreateSessionRequest{SpawnSource: restdtos.CreateSessionRequestSpawnSourceGithub, Repos: repos}
		entitlement, cerr := ResolveGitHubRepoEntitlement(ctx, rig.prSessions, rig.auditLog, pgtype.UUID{}, req, createSourceRepo)
		if cerr != nil {
			t.Fatalf("ResolveGitHubRepoEntitlement = %d %q", cerr.Status, cerr.Message)
		}
		tx, err := rig.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		tag := provenance.SentinelAutoFix
		created, _, cerr := CreateSessionOnTx(ctx, tx, rig.sessions, rig.turns, rig.environments, rig.auditLog, req, pgtype.UUID{}, false, platform.RolloutModeOpen, rig.repoSettings, entitlement,
			ChildSessionOptions{ParentSessionID: parent.ID, SpawnDepth: 1, ProvenanceTag: &tag})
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
