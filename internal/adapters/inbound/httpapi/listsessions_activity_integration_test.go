//go:build integration

// Integration tests for the sessions list carrying each session's activity
// (technical plan §43.20, §12.2 item 1) against a real Postgres: every row
// of GET /api/sessions carries Session.activity, equal to what GET
// /api/sessions/{sessionID}/status answers for the same session; the page
// and its facts are read in one read-only repeatable-read transaction, four
// statements whatever the page's size, the facts statement the very text
// the status route sends; and the single read and the create leave the key
// out. In package httpapi for the create's rig (createSourceRig,
// createsource_integration_test.go). Nothing here starts a session actor:
// turns are written through the store, and no create carries a prompt.
package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/inbound/auth"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/sessionactivity"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// listActivityRig mounts the list, the single read and the status route
// behind the real sign-in middleware, as controlplane mounts them, over the
// shared pool (sign-in) and a pool the routes read, which may be a traced
// one of the test's own.
type listActivityRig struct {
	pool    *pgxpool.Pool
	connStr string
	// reads is creatorReadRig's sign-in half: users and their cookies.
	reads  *creatorReadRig
	turns  *postgres.TurnStore
	plans  *postgres.PlanStore
	server *httptest.Server
}

func newListActivityRig(t *testing.T) *listActivityRig {
	t.Helper()
	reads := newCreatorReadRig(t)
	r := &listActivityRig{
		pool: reads.pool, connStr: reads.connStr, reads: reads,
		turns: postgres.NewTurnStore(reads.pool), plans: postgres.NewPlanStore(reads.pool),
	}
	r.server = httptest.NewServer(r.router(reads.pool))
	t.Cleanup(r.server.Close)
	return r
}

// router mounts the three reads over db; sign-in reads the shared pool.
func (r *listActivityRig) router(db *pgxpool.Pool) http.Handler {
	sessions := postgres.NewSessionStore(db)
	timeouts := platform.DefaultTimeouts()
	router := chi.NewRouter()
	router.Route("/api/sessions", func(rt chi.Router) {
		rt.Use(auth.Middleware(r.reads.userSessions, r.reads.users))
		rt.Get("/", ListSessions(db, sessions, timeouts))
		rt.Get("/{sessionID}", GetSession(sessions))
		rt.Get("/{sessionID}/status", GetSessionStatus(sessions, sessionactivity.NewWaiter(sessionactivity.ConfigFrom(timeouts)), timeouts))
	})
	return router
}

// turnTo moves a turn along legal edges of the turn machine (turn.Transition,
// the only authority on edges) from pending, stamping dispatched_at and
// completed_at as the session actor does.
func (r *listActivityRig) turnTo(ctx context.Context, t *testing.T, id pgtype.UUID, triggers ...turn.Trigger) {
	t.Helper()
	state := turn.StatePending
	for _, trig := range triggers {
		to, err := turn.Transition(state, trig)
		if err != nil {
			t.Fatalf("turn.Transition(%s, %s): %v", state, trig, err)
		}
		arg := sqlcgen.UpdateTurnStatusParams{ID: id, Status: sqlcgen.TurnStatus(to)}
		now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
		if to == turn.StateDispatched {
			arg.DispatchedAt = now
		}
		if turn.IsTerminal(to) {
			arg.CompletedAt = now
		}
		if _, err := r.turns.UpdateStatus(ctx, arg); err != nil {
			t.Fatalf("persist turn %s -> %s: %v", state, to, err)
		}
		state = to
	}
}

// newTurn queues a turn on session.
func (r *listActivityRig) newTurn(ctx context.Context, t *testing.T, session pgtype.UUID, planMode bool) pgtype.UUID {
	t.Helper()
	row, err := r.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session, Status: sqlcgen.TurnStatusPending, PlanMode: planMode})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	return row.ID
}

// derive writes the session's derived status, as the session actor does
// when a turn ends.
func (r *listActivityRig) derive(ctx context.Context, t *testing.T, session pgtype.UUID, status sqlcgen.SessionStatus, reason *sqlcgen.SessionFailureReason) {
	t.Helper()
	if _, err := r.reads.sessions.UpdateStatus(ctx, sqlcgen.UpdateSessionStatusParams{ID: session, Status: status, FailureReason: reason}); err != nil {
		t.Fatalf("derive the session's status: %v", err)
	}
}

// The edges a test turn takes from pending.
var (
	toRunning   = []turn.Trigger{turn.TriggerDispatch, turn.TriggerStartProcessing}
	toCompleted = []turn.Trigger{turn.TriggerDispatch, turn.TriggerStartProcessing, turn.TriggerComplete}
	toFailed    = []turn.Trigger{turn.TriggerDispatch, turn.TriggerStartProcessing, turn.TriggerFail}
	toCancelled = []turn.Trigger{turn.TriggerDispatch, turn.TriggerStartProcessing, turn.TriggerCancel}
)

// listActivityCase is one session the list and the status route read, the
// row's status and activity the plan names for it.
type listActivityCase struct {
	name       string
	seed       func(ctx context.Context, t *testing.T, r *listActivityRig, session pgtype.UUID)
	wantStatus string
	want       string // the row's activity, as canonical JSON
}

func listActivityCases() []listActivityCase {
	reason := func(v sqlcgen.SessionFailureReason) *sqlcgen.SessionFailureReason { return &v }
	return []listActivityCase{
		{
			name: "a first turn running",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toRunning...)
			},
			wantStatus: "created",
			want:       `{"activity":"running","awaiting":null,"lastRun":null}`,
		},
		{
			name: "a later turn running after a completed one",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toCompleted...)
				r.derive(ctx, t, s, sqlcgen.SessionStatusCompleted, nil)
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toRunning...)
			},
			wantStatus: "completed",
			want:       `{"activity":"running","awaiting":null,"lastRun":{"failureReason":null,"outcome":"completed"}}`,
		},
		{
			name: "a turn queued after a completed one",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toCompleted...)
				r.derive(ctx, t, s, sqlcgen.SessionStatusCompleted, nil)
				r.newTurn(ctx, t, s, false)
			},
			wantStatus: "completed",
			want:       `{"activity":"queued","awaiting":null,"lastRun":{"failureReason":null,"outcome":"completed"}}`,
		},
		{
			// A completed turn's push and pull request under way count only
			// while the delivery's stamp is within MCPStatusDeliveryWindow
			// of the snapshot: a bound the list reads from the same timeouts
			// as the status route.
			name: "a completed turn delivering its pull request",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toCompleted...)
				r.derive(ctx, t, s, sqlcgen.SessionStatusCompleted, nil)
				sandboxes := postgres.NewSandboxStore(r.pool)
				if _, err := sandboxes.Create(ctx, s); err != nil {
					t.Fatalf("create the sandbox: %v", err)
				}
				if err := sandboxes.StartPRDelivery(ctx, s); err != nil {
					t.Fatalf("stamp the delivery: %v", err)
				}
			},
			wantStatus: "completed",
			want:       `{"activity":"delivering","awaiting":null,"lastRun":{"failureReason":null,"outcome":"completed"}}`,
		},
		{
			name: "a plan awaiting approval after its turn completed",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				planTurn := r.newTurn(ctx, t, s, true)
				r.turnTo(ctx, t, planTurn, toCompleted...)
				if _, err := r.plans.Create(ctx, sqlcgen.CreatePlanParams{SessionID: s, TurnID: planTurn, Version: 1, Status: sqlcgen.PlanStatusAwaitingApproval}); err != nil {
					t.Fatalf("create plan: %v", err)
				}
				r.derive(ctx, t, s, sqlcgen.SessionStatusCompleted, nil)
			},
			wantStatus: "completed",
			want:       `{"activity":"awaiting_approval","awaiting":{"kind":"plan"},"lastRun":{"failureReason":null,"outcome":"completed"}}`,
		},
		{
			name: "a failed last run with its reason",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toFailed...)
				r.derive(ctx, t, s, sqlcgen.SessionStatusFailed, reason(sqlcgen.SessionFailureReasonTimeout))
			},
			wantStatus: "failed",
			want:       `{"activity":"finished","awaiting":null,"lastRun":{"failureReason":"timeout","outcome":"failed"}}`,
		},
		{
			name: "a cancelled last run",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toCancelled...)
				r.derive(ctx, t, s, sqlcgen.SessionStatusCancelled, reason(sqlcgen.SessionFailureReasonCancelled))
			},
			wantStatus: "cancelled",
			want:       `{"activity":"finished","awaiting":null,"lastRun":{"failureReason":"cancelled","outcome":"cancelled"}}`,
		},
		{
			// The session's recorded reason no longer describes the last
			// run alone: the status route gives none, and so must the list.
			name: "a turn queued after a failed one",
			seed: func(ctx context.Context, t *testing.T, r *listActivityRig, s pgtype.UUID) {
				r.turnTo(ctx, t, r.newTurn(ctx, t, s, false), toFailed...)
				r.derive(ctx, t, s, sqlcgen.SessionStatusFailed, reason(sqlcgen.SessionFailureReasonFailed))
				r.newTurn(ctx, t, s, false)
			},
			wantStatus: "failed",
			want:       `{"activity":"queued","awaiting":null,"lastRun":{"failureReason":null,"outcome":"failed"}}`,
		},
		{
			name:       "a session with no turn",
			seed:       func(context.Context, *testing.T, *listActivityRig, pgtype.UUID) {},
			wantStatus: "created",
			want:       `{"activity":"idle","awaiting":null,"lastRun":null}`,
		},
	}
}

// canonicalJSONOf re-encodes raw with sorted keys.
func canonicalJSONOf(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// statusChipOf is the status route's answer for session, read by cookie,
// reduced to what a row of the list carries: activity, awaiting.kind and
// lastRun's outcome and reason.
func statusChipOf(t *testing.T, server *httptest.Server, session, cookie string) string {
	t.Helper()
	code, body := creatorReadGet(t, server, "/api/sessions/"+session+"/status", cookie)
	if code != http.StatusOK {
		t.Fatalf("GET status of %s = %d %s, want 200", session, code, body)
	}
	var got struct {
		Activity string `json:"activity"`
		Awaiting *struct {
			Kind string `json:"kind"`
		} `json:"awaiting"`
		LastRun *struct {
			Outcome       string  `json:"outcome"`
			FailureReason *string `json:"failureReason"`
		} `json:"lastRun"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode status %s: %v", body, err)
	}
	chip := map[string]any{"activity": got.Activity, "awaiting": nil, "lastRun": nil}
	if got.Awaiting != nil {
		chip["awaiting"] = map[string]any{"kind": got.Awaiting.Kind}
	}
	if got.LastRun != nil {
		chip["lastRun"] = map[string]any{"outcome": got.LastRun.Outcome, "failureReason": got.LastRun.FailureReason}
	}
	raw, err := json.Marshal(chip)
	if err != nil {
		t.Fatal(err)
	}
	return canonicalJSONOf(t, raw)
}

// listRows reads the list at path as cookie, each row keyed by its id.
func listRows(t *testing.T, server *httptest.Server, path, cookie string) map[string]map[string]json.RawMessage {
	t.Helper()
	code, body := creatorReadGet(t, server, path, cookie)
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", path, code, body)
	}
	var list struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	rows := make(map[string]map[string]json.RawMessage, len(list.Sessions))
	for _, row := range list.Sessions {
		var id string
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatalf("a row with no id: %v", row)
		}
		rows[id] = row
	}
	return rows
}

// TestListSessions_EachRowCarriesTheStatusRoutesActivity: each row of GET
// /api/sessions carries the activity, awaiting.kind and lastRun the status
// route answers for the same session, for the creator listing their own
// sessions (filter=mine) and for a viewer listing every session
// (filter=all), who reads each one's status route under the same gate --
// whatever Session.status says: a first turn runs under created, a later
// one under completed.
func TestListSessions_EachRowCarriesTheStatusRoutesActivity(t *testing.T) {
	ctx := context.Background()
	r := newListActivityRig(t)
	creator, creatorCookie := r.reads.person(ctx, t, sqlcgen.UserRoleMember, "Ada Lovelace", true)
	_, viewerCookie := r.reads.person(ctx, t, sqlcgen.UserRoleViewer, "Grace Hopper", true)

	cases := listActivityCases()
	ids := make([]string, len(cases))
	for i, tc := range cases {
		session := r.reads.session(ctx, t, creator.ID)
		tc.seed(ctx, t, r, session)
		ids[i] = session.String()
	}

	for _, reader := range []struct{ name, path, cookie string }{
		{"the creator, filter=mine", "/api/sessions?filter=mine", creatorCookie},
		{"a viewer, filter=all", "/api/sessions?filter=all", viewerCookie},
	} {
		rows := listRows(t, r.server, reader.path, reader.cookie)
		for i, tc := range cases {
			t.Run(reader.name+"/"+tc.name, func(t *testing.T) {
				row, ok := rows[ids[i]]
				if !ok {
					t.Fatalf("the list does not hold session %s", ids[i])
				}
				var status string
				if err := json.Unmarshal(row["status"], &status); err != nil || status != tc.wantStatus {
					t.Fatalf("the row's status = %s, want %q (this case's premise)", row["status"], tc.wantStatus)
				}
				raw, present := row["activity"]
				if !present {
					t.Fatalf("the row carries no activity: %v", row)
				}
				got := canonicalJSONOf(t, raw)
				if got != tc.want {
					t.Fatalf("the row's activity = %s, want %s", got, tc.want)
				}
				if status := statusChipOf(t, r.server, ids[i], reader.cookie); got != status {
					t.Fatalf("the row's activity = %s, the status route answers %s", got, status)
				}
			})
		}
	}
}

// statementTrace is a pgx.QueryTracer that records each statement a pool
// sends, its arguments and the backend process that ran it (the
// connection's PID): two statements read one transaction's snapshot only if
// one connection sent both.
type statementTrace struct {
	mu   sync.Mutex
	sql  []string
	args [][]any
	pids []uint32
}

func (l *statementTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sql = append(l.sql, data.SQL)
	l.args = append(l.args, data.Args)
	l.pids = append(l.pids, conn.PgConn().PID())
	return ctx
}

func (l *statementTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *statementTrace) take() ([]string, [][]any, []uint32) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sql, args, pids := l.sql, l.args, l.pids
	l.sql, l.args, l.pids = nil, nil, nil
	return sql, args, pids
}

// TestListSessions_ReadsOneSnapshotInFourStatements: a page of one session
// and a page of 50 each send the same four statements, in order, on the
// routes' pool -- a BEGIN naming repeatable read and read only, the page,
// the facts of exactly the page's ids, COMMIT -- never one per row, all four
// on one connection, so the facts are read inside the transaction and at its
// snapshot; and the facts statement's text is the very one statement the
// status route sends for one session. The traced pool holds two
// connections, so a statement sent outside the transaction while it holds
// one runs on the other, under another PID. Sign-in reads the shared pool,
// so only the routes' own statements are counted.
func TestListSessions_ReadsOneSnapshotInFourStatements(t *testing.T) {
	ctx := context.Background()
	r := newListActivityRig(t)
	one, oneCookie := r.reads.person(ctx, t, sqlcgen.UserRoleMember, "One Session", true)
	fifty, fiftyCookie := r.reads.person(ctx, t, sqlcgen.UserRoleMember, "Fifty Sessions", true)
	onlySession := r.reads.session(ctx, t, one.ID)
	r.turnTo(ctx, t, r.newTurn(ctx, t, onlySession, false), toRunning...)
	for i := 0; i < 50; i++ {
		s := r.reads.session(ctx, t, fifty.ID)
		if i%3 == 0 {
			r.newTurn(ctx, t, s, false)
		}
	}

	cfg, err := pgxpool.ParseConfig(r.connStr)
	if err != nil {
		t.Fatal(err)
	}
	trace := &statementTrace{}
	cfg.ConnConfig.Tracer = trace
	cfg.MaxConns = 2
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	if err := traced.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(r.router(traced))
	t.Cleanup(server.Close)

	_, _, _ = trace.take()
	if code, body := creatorReadGet(t, server, "/api/sessions/"+onlySession.String()+"/status", oneCookie); code != http.StatusOK {
		t.Fatalf("GET status = %d %s", code, body)
	}
	statusSQL, _, _ := trace.take()
	if len(statusSQL) != 1 || !strings.HasPrefix(statusSQL[0], "-- name: GetSessionActivityFacts :many") {
		t.Fatalf("the status route sent %q, want the one facts statement", statusSQL)
	}

	for _, tc := range []struct {
		name   string
		cookie string
		size   int
	}{
		{name: "a page of one", cookie: oneCookie, size: 1},
		{name: "a page of 50", cookie: fiftyCookie, size: 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _ = trace.take()
			rows := listRows(t, server, "/api/sessions", tc.cookie)
			if len(rows) != tc.size {
				t.Fatalf("the page holds %d sessions, want %d", len(rows), tc.size)
			}
			sql, args, pids := trace.take()
			if len(sql) != 4 {
				t.Fatalf("sent %d statements, want 4 (BEGIN, the page, the facts, COMMIT): %q", len(sql), sql)
			}
			for i, pid := range pids {
				if pid != pids[0] {
					t.Fatalf("statement %d ran on backend %d, BEGIN on %d: the four statements must share the transaction's connection (PIDs %v)", i, pid, pids[0], pids)
				}
			}
			if begin := strings.ToLower(sql[0]); !strings.HasPrefix(begin, "begin") || !strings.Contains(begin, "isolation level repeatable read") || !strings.Contains(begin, "read only") {
				t.Fatalf("statement 0 = %q, want a BEGIN naming repeatable read and read only", sql[0])
			}
			if !strings.HasPrefix(sql[1], "-- name: ListSessions :many") {
				t.Fatalf("statement 1 = %q, want the page (ListSessions)", sql[1])
			}
			if sql[2] != statusSQL[0] {
				t.Fatalf("statement 2 is not the status route's facts statement:\n%s\nwant\n%s", sql[2], statusSQL[0])
			}
			if strings.ToLower(strings.TrimSpace(sql[3])) != "commit" {
				t.Fatalf("statement 3 = %q, want COMMIT", sql[3])
			}
			ids, ok := args[2][1].([]pgtype.UUID)
			if !ok {
				t.Fatalf("the facts statement's ids are %T, want []pgtype.UUID", args[2][1])
			}
			var named []string
			for _, id := range ids {
				named = append(named, id.String())
			}
			var listed []string
			for id, row := range rows {
				listed = append(listed, id)
				if _, present := row["activity"]; !present {
					t.Errorf("row %s carries no activity", id)
				}
			}
			slices.Sort(named)
			slices.Sort(listed)
			if !slices.Equal(named, listed) {
				t.Fatalf("the facts statement named %v, the page holds %v", named, listed)
			}
		})
	}
}

// TestGetSession_LeavesTheActivityOut: the single read, the twin of
// narvi_get_session, carries no activity key, whatever the session is
// doing: what one session is doing is its status route's to say.
func TestGetSession_LeavesTheActivityOut(t *testing.T) {
	ctx := context.Background()
	r := newListActivityRig(t)
	creator, cookie := r.reads.person(ctx, t, sqlcgen.UserRoleMember, "Ada Lovelace", true)
	idle := r.reads.session(ctx, t, creator.ID)
	running := r.reads.session(ctx, t, creator.ID)
	r.turnTo(ctx, t, r.newTurn(ctx, t, running, false), toRunning...)
	for _, session := range []pgtype.UUID{idle, running} {
		code, body := creatorReadGet(t, r.server, "/api/sessions/"+session.String(), cookie)
		if code != http.StatusOK {
			t.Fatalf("GET /api/sessions/%s = %d %s, want 200", session, code, body)
		}
		var wire map[string]json.RawMessage
		if err := json.Unmarshal(body, &wire); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		if _, ok := wire["id"]; !ok {
			t.Fatalf("%s is not a session", body)
		}
		if raw, present := wire["activity"]; present {
			t.Errorf("the single read of %s carries an activity key: %s", session, raw)
		}
	}
}

// TestCreateSession_LeavesTheActivityOut: POST /api/sessions, the twin of
// narvi_create_session, answers its 201 and a replay's 200 with no
// activity key. No prompt, so no session actor.
func TestCreateSession_LeavesTheActivityOut(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	_, _, cookie := rig.newUser(ctx, t, sqlcgen.UserRoleMember)
	body := reposBody("8d0f7780-8536-41ef-a55b-f18d2fa18f88", "widgets=https://github.com/"+createSourceRepo)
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
		if raw, present := wire["activity"]; present {
			t.Errorf("%s carries an activity key: %s", tc.name, raw)
		}
	}
}

// TestListSessions_AnswersAsBefore: who may list is unchanged -- 401 with
// no sign-in, 400 for a filter that is neither mine nor all, 500 when the
// read fails -- and every role lists.
func TestListSessions_AnswersAsBefore(t *testing.T) {
	ctx := context.Background()
	r := newListActivityRig(t)
	readers := r.reads.everyReader(ctx, t)
	closed, err := pgxpool.New(ctx, r.connStr)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	failing := httptest.NewServer(r.router(closed))
	t.Cleanup(failing.Close)

	cases := []struct {
		name   string
		server *httptest.Server
		path   string
		cookie string
		want   int
	}{
		{"no sign-in", r.server, "/api/sessions", "", http.StatusUnauthorized},
		{"a filter neither mine nor all", r.server, "/api/sessions?filter=team", readers[0].cookie, http.StatusBadRequest},
		{"a failed read", failing, "/api/sessions", readers[0].cookie, http.StatusInternalServerError},
	}
	for _, reader := range readers {
		for _, filter := range []string{"mine", "all"} {
			cases = append(cases, struct {
				name   string
				server *httptest.Server
				path   string
				cookie string
				want   int
			}{fmt.Sprintf("%s, filter=%s", reader.role, filter), r.server, "/api/sessions?filter=" + filter, reader.cookie, http.StatusOK})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if code, body := creatorReadGet(t, tc.server, tc.path, tc.cookie); code != tc.want {
				t.Fatalf("GET %s = %d %s, want %d", tc.path, code, body, tc.want)
			}
		})
	}
}
