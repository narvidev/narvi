//go:build integration

// Integration tests for the session read naming its creator (technical
// plan §13.3, §6.3) against a real Postgres: GET /api/sessions/{sessionID}
// carries Session.creator to every role that may read a session, null when
// no person is named; the list and the create leave the key out; the read
// takes one statement; and the gate the read shares with GET
// /api/sessions/{sessionID}/turns answers as before. In package httpapi for
// the create's rig (createSourceRig, createsource_integration_test.go).
// Nothing here starts a session actor: no request carries a prompt.
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// creatorReadRig mounts the reads that pass the session read gate or carry
// a Session -- the list, the single read and the turns -- behind the real
// sign-in middleware, as controlplane mounts them, on the shared pool.
type creatorReadRig struct {
	pool         *pgxpool.Pool
	connStr      string
	users        *postgres.UserStore
	userSessions *postgres.UserSessionStore
	sessions     *postgres.SessionStore
	server       *httptest.Server
}

func newCreatorReadRig(t *testing.T) *creatorReadRig {
	t.Helper()
	pool, connStr := IntegrationTestPoolAndConnStr(t)
	r := &creatorReadRig{
		pool: pool, connStr: connStr,
		users: postgres.NewUserStore(pool), userSessions: postgres.NewUserSessionStore(pool), sessions: postgres.NewSessionStore(pool),
	}
	r.server = httptest.NewServer(r.router(r.sessions, postgres.NewTurnStore(pool)))
	t.Cleanup(r.server.Close)
	return r
}

// router mounts the reads over sessions and turns, which may be a pool of
// the test's own; sign-in always reads the shared pool.
func (r *creatorReadRig) router(sessions *postgres.SessionStore, turns *postgres.TurnStore) http.Handler {
	router := chi.NewRouter()
	router.Route("/api/sessions", func(rt chi.Router) {
		rt.Use(auth.Middleware(r.userSessions, r.users))
		rt.Get("/", ListSessions(sessions))
		rt.Get("/{sessionID}", GetSession(sessions))
		rt.Get("/{sessionID}/turns", ListSessionTurns(sessions, turns))
	})
	return router
}

// creatorReadSeq keeps every user this file creates unique.
var creatorReadSeq atomic.Int64

// person creates a user of role named name. signedIn gives them a live
// sign-in session and returns its cookie, "" otherwise: a person with no
// sign-in session cannot mint a socket token, so is connected to no
// session's socket.
func (r *creatorReadRig) person(ctx context.Context, t *testing.T, role sqlcgen.UserRole, name string, signedIn bool) (sqlcgen.User, string) {
	t.Helper()
	email := fmt.Sprintf("creator-read-%d-%d@example.com", time.Now().UnixNano(), creatorReadSeq.Add(1))
	user, err := r.users.Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: email, DisplayName: name, Role: role})
	if err != nil {
		t.Fatalf("create user %q: %v", name, err)
	}
	if !signedIn {
		return user, ""
	}
	token, err := platform.GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.userSessions.Create(ctx, sqlcgen.CreateUserSessionParams{
		UserID: user.ID, TokenHash: platform.HashToken(token),
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("create user session: %v", err)
	}
	return user, token
}

func (r *creatorReadRig) session(ctx context.Context, t *testing.T, createdBy pgtype.UUID) pgtype.UUID {
	t.Helper()
	row, err := r.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: createdBy, Repos: []byte("[]")})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return row.ID
}

func (r *creatorReadRig) exec(ctx context.Context, t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// get reads path from server with cookie ("" for none) and returns the
// status and the body.
func creatorReadGet(t *testing.T, server *httptest.Server, path, cookie string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: platform.AuthSessionCookieName, Value: cookie})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return resp.StatusCode, body
}

// creatorReader is one person who may read a session, by role.
type creatorReader struct {
	role   sqlcgen.UserRole
	cookie string
}

func (r *creatorReadRig) everyReader(ctx context.Context, t *testing.T) []creatorReader {
	t.Helper()
	var readers []creatorReader
	for _, role := range []sqlcgen.UserRole{sqlcgen.UserRoleAdmin, sqlcgen.UserRoleMaintainer, sqlcgen.UserRoleMember, sqlcgen.UserRoleViewer} {
		_, cookie := r.person(ctx, t, role, "Reader "+string(role), true)
		readers = append(readers, creatorReader{role: role, cookie: cookie})
	}
	return readers
}

// TestGetSession_NamesItsCreator: every role that may read a session, a
// viewer included, reads its creator's user id and display name, and
// nothing else of their account, whether or not the creator is signed in
// (and so whether or not they could be connected to the session's socket),
// when their account is disabled, and under the name their account reads
// now; and reads null, the key present, for a session no person started and
// for one whose creator was deleted.
func TestGetSession_NamesItsCreator(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	readers := r.everyReader(ctx, t)

	signedIn, _ := r.person(ctx, t, sqlcgen.UserRoleMember, "Ada Lovelace", true)
	signedOut, _ := r.person(ctx, t, sqlcgen.UserRoleMember, "Grace Hopper", false)
	disabled, _ := r.person(ctx, t, sqlcgen.UserRoleMaintainer, "Edsger Dijkstra", true)
	renamed, _ := r.person(ctx, t, sqlcgen.UserRoleAdmin, "Barbara Old", false)
	deleted, _ := r.person(ctx, t, sqlcgen.UserRoleMember, "Alan Turing", false)

	type want struct {
		user sqlcgen.User
		name string
	}
	cases := []struct {
		name    string
		session pgtype.UUID
		creator *want // nil: null
		email   string
	}{
		{name: "a creator signed in", session: r.session(ctx, t, signedIn.ID), creator: &want{signedIn, "Ada Lovelace"}, email: signedIn.PrimaryEmail},
		{name: "a creator not signed in, so not connected", session: r.session(ctx, t, signedOut.ID), creator: &want{signedOut, "Grace Hopper"}, email: signedOut.PrimaryEmail},
		{name: "a disabled creator", session: r.session(ctx, t, disabled.ID), creator: &want{disabled, "Edsger Dijkstra"}, email: disabled.PrimaryEmail},
		{name: "a creator renamed since", session: r.session(ctx, t, renamed.ID), creator: &want{renamed, "Barbara Liskov"}, email: renamed.PrimaryEmail},
		{name: "a session no person started", session: r.session(ctx, t, pgtype.UUID{})},
		{name: "a session whose creator was deleted", session: r.session(ctx, t, deleted.ID), email: deleted.PrimaryEmail},
	}
	r.exec(ctx, t, `UPDATE users SET disabled = true WHERE id = $1`, disabled.ID)
	r.exec(ctx, t, `UPDATE users SET display_name = 'Barbara Liskov' WHERE id = $1`, renamed.ID)
	r.exec(ctx, t, `DELETE FROM users WHERE id = $1`, deleted.ID)

	for _, reader := range readers {
		for _, tc := range cases {
			t.Run(string(reader.role)+"/"+tc.name, func(t *testing.T) {
				status, body := creatorReadGet(t, r.server, "/api/sessions/"+tc.session.String(), reader.cookie)
				if status != http.StatusOK {
					t.Fatalf("GET = %d %s, want 200", status, body)
				}
				var wire map[string]json.RawMessage
				if err := json.Unmarshal(body, &wire); err != nil {
					t.Fatalf("decode %s: %v", body, err)
				}
				raw, present := wire["creator"]
				if !present {
					t.Fatalf("no creator key in %s", body)
				}
				if tc.creator == nil {
					if string(raw) != "null" || string(wire["createdBy"]) != "null" {
						t.Fatalf("creator = %s, createdBy = %s, want both null", raw, wire["createdBy"])
					}
				} else {
					var got map[string]string
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatalf("decode creator %s: %v", raw, err)
					}
					wantID := tc.creator.user.ID.String()
					if len(got) != 2 || got["userId"] != wantID || got["displayName"] != tc.creator.name {
						t.Fatalf("creator = %s, want exactly {userId: %s, displayName: %q}", raw, wantID, tc.creator.name)
					}
					if string(wire["createdBy"]) != fmt.Sprintf("%q", wantID) {
						t.Fatalf("createdBy = %s, want %q", wire["createdBy"], wantID)
					}
				}
				if tc.email != "" && bytes.Contains(body, []byte(tc.email)) {
					t.Fatalf("the body carries the creator's email %q: %s", tc.email, body)
				}
			})
		}
	}
}

// TestListSessions_LeavesTheCreatorOut: GET /api/sessions, the twin of
// narvi_list_sessions, carries no creator key on any row, named or not.
func TestListSessions_LeavesTheCreatorOut(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	creator, cookie := r.person(ctx, t, sqlcgen.UserRoleAdmin, "Ada Lovelace", true)
	named, unnamed := r.session(ctx, t, creator.ID), r.session(ctx, t, pgtype.UUID{})

	status, body := creatorReadGet(t, r.server, "/api/sessions?filter=all", cookie)
	if status != http.StatusOK {
		t.Fatalf("GET /api/sessions = %d %s, want 200", status, body)
	}
	var list struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	seen := map[string]bool{}
	for _, row := range list.Sessions {
		var id string
		_ = json.Unmarshal(row["id"], &id)
		seen[id] = true
		if _, present := row["creator"]; present {
			t.Errorf("session %s carries a creator key on the list: %s", id, row["creator"])
		}
	}
	if !seen[named.String()] || !seen[unnamed.String()] {
		t.Fatalf("the list %s does not hold both sessions %s and %s", body, named, unnamed)
	}
}

// TestCreateSession_LeavesTheCreatorOut: POST /api/sessions, the twin of
// narvi_create_session, answers its 201 and a replay's 200 with no creator
// key. No prompt, so no session actor.
func TestCreateSession_LeavesTheCreatorOut(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	_, _, cookie := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
	body := reposBody("7c9e6679-7425-40de-944b-e07fc1f90ae7", "widgets=https://github.com/"+createSourceRepo)
	for _, tc := range []struct {
		name string
		want int
	}{
		{name: "the create", want: http.StatusCreated},
		{name: "its replay", want: http.StatusOK},
	} {
		rec := rig.post(t, principal{cookie: cookie}, body)
		if rec.Code != tc.want {
			t.Fatalf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
			t.Fatalf("%s: decode %s: %v", tc.name, rec.Body.String(), err)
		}
		if _, ok := wire["id"]; !ok {
			t.Fatalf("%s: %s is not a session", tc.name, rec.Body.String())
		}
		if raw, present := wire["creator"]; present {
			t.Errorf("%s carries a creator key: %s", tc.name, raw)
		}
	}
}

// TestSessionReadGate_AnswersAsBefore: the gate GET /api/sessions/{sessionID}
// shares with GET /api/sessions/{sessionID}/turns gives both routes the same
// answers it gave before the read named its creator -- 400 for a malformed
// id, 404 for an unknown one, 500 for a failed read, 401 to no sign-in and
// to a disabled account, 200 to every role -- and the turns route's body
// carries no creator.
func TestSessionReadGate_AnswersAsBefore(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	readers := r.everyReader(ctx, t)
	creator, _ := r.person(ctx, t, sqlcgen.UserRoleMember, "Ada Lovelace", false)
	session := r.session(ctx, t, creator.ID)
	disabledReader, disabledCookie := r.person(ctx, t, sqlcgen.UserRoleAdmin, "Disabled Reader", true)
	r.exec(ctx, t, `UPDATE users SET disabled = true WHERE id = $1`, disabledReader.ID)

	// A read that fails: the reads go to a pool already closed, sign-in
	// to the shared one.
	closed, err := pgxpool.New(ctx, r.connStr)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	failing := httptest.NewServer(r.router(postgres.NewSessionStore(closed), postgres.NewTurnStore(closed)))
	t.Cleanup(failing.Close)

	member := readers[2]
	if member.role != sqlcgen.UserRoleMember {
		t.Fatalf("readers[2] is %s, want member", member.role)
	}
	type answer struct {
		server *httptest.Server
		id     string
		cookie string
		status int
		error  string // "" for no error body checked
	}
	cases := []struct {
		name string
		answer
	}{
		{"a malformed id", answer{r.server, "not-a-uuid", member.cookie, http.StatusBadRequest, "malformed session id"}},
		{"an unknown id", answer{r.server, "00000000-0000-0000-0000-000000000000", member.cookie, http.StatusNotFound, "session not found"}},
		{"a failed read", answer{failing, session.String(), member.cookie, http.StatusInternalServerError, "internal error"}},
		{"no sign-in", answer{r.server, session.String(), "", http.StatusUnauthorized, ""}},
		{"a disabled account", answer{r.server, session.String(), disabledCookie, http.StatusUnauthorized, ""}},
	}
	for _, reader := range readers {
		cases = append(cases, struct {
			name string
			answer
		}{"read as " + string(reader.role), answer{r.server, session.String(), reader.cookie, http.StatusOK, ""}})
	}
	for _, route := range []string{"", "/turns"} {
		for _, tc := range cases {
			t.Run("GET /api/sessions/{sessionID}"+route+"/"+tc.name, func(t *testing.T) {
				status, body := creatorReadGet(t, tc.server, "/api/sessions/"+tc.id+route, tc.cookie)
				if status != tc.status {
					t.Fatalf("status = %d %s, want %d", status, body, tc.status)
				}
				if tc.error != "" {
					var e struct {
						Error string `json:"error"`
					}
					if err := json.Unmarshal(body, &e); err != nil || e.Error != tc.error {
						t.Fatalf("body = %s, want the error %q", body, tc.error)
					}
				}
				if route == "/turns" && strings.Contains(string(body), `"creator"`) {
					t.Fatalf("the turns route carries a creator: %s", body)
				}
			})
		}
	}
}

// statementLog is a pgx.QueryTracer that records each statement a pool
// sends.
type statementLog struct {
	mu  sync.Mutex
	sql []string
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sql = append(l.sql, data.SQL)
	return ctx
}

func (l *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *statementLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.sql
	l.sql = nil
	return out
}

// TestGetSession_ReadsItsCreatorInOneStatement: the single read sends one
// statement, the session and its creator together, as it sent one before
// (GetSession); the turns route, sharing the gate, still reads the session
// alone, then its turns. Sign-in reads the shared pool, so only the
// routes' own statements are counted.
func TestGetSession_ReadsItsCreatorInOneStatement(t *testing.T) {
	ctx := context.Background()
	r := newCreatorReadRig(t)
	creator, cookie := r.person(ctx, t, sqlcgen.UserRoleViewer, "Ada Lovelace", true)
	session := r.session(ctx, t, creator.ID)

	cfg, err := pgxpool.ParseConfig(r.connStr)
	if err != nil {
		t.Fatal(err)
	}
	log := &statementLog{}
	cfg.ConnConfig.Tracer = log
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	if err := traced.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(r.router(postgres.NewSessionStore(traced), postgres.NewTurnStore(traced)))
	t.Cleanup(server.Close)

	for _, tc := range []struct {
		route string
		want  []string // each statement's sqlc name, in order
	}{
		{route: "", want: []string{"-- name: GetSessionWithCreator :one"}},
		{route: "/turns", want: []string{"-- name: GetSession :one", "-- name: ListSessionTurns :many"}},
	} {
		t.Run("GET /api/sessions/{sessionID}"+tc.route, func(t *testing.T) {
			_ = log.take()
			status, body := creatorReadGet(t, server, "/api/sessions/"+session.String()+tc.route, cookie)
			if status != http.StatusOK {
				t.Fatalf("status = %d %s, want 200", status, body)
			}
			got := log.take()
			if len(got) != len(tc.want) {
				t.Fatalf("sent %d statements, want %d (%v): %q", len(got), len(tc.want), tc.want, got)
			}
			for i, name := range tc.want {
				if !strings.HasPrefix(got[i], name) {
					t.Fatalf("statement %d = %q, want %s", i, got[i], name)
				}
			}
		})
	}
}
