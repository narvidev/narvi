//go:build integration

package turnguard_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// This file is technical plan §33.6 at the session guard: its two bounds
// are counted once per session, under the host turn_admitted -- an
// admission's in the caller's transaction (admit), a refusal's where every
// refusal path records it (Bound.record) -- driven through the paths
// production takes: a creation outside the session actor
// (CreateLockedTurn, then Guard.RecordRefusal once its transaction rolled
// back) and the actor's dispatch check (Bound.Admit and Bound.Record in
// one transaction). The tests run one after another: the counters are
// read as deltas.

// otelReader reads this binary's one meter provider, installed before any
// test builds a recorder: the case counters and session_guard_refused_total
// are taken from the global provider the first time they are used.
var otelReader *sdkmetric.ManualReader

func TestMain(m *testing.M) {
	otelReader = sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(otelReader))
	otel.SetMeterProvider(provider)
	code := m.Run()
	_ = provider.Shutdown(context.Background())
	os.Exit(code)
}

// metricSum is the sum of the named counter's points in scope whose labels
// include every one of match.
func metricSum(t *testing.T, scope, name string, match map[string]string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := otelReader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != scope {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is a %T, want an int64 sum", name, m.Data)
			}
			for _, p := range sum.DataPoints {
				matches := true
				for k, want := range match {
					if got, ok := p.Attributes.Value(attribute.Key(k)); !ok || got.AsString() != want {
						matches = false
					}
				}
				if matches {
					total += p.Value
				}
			}
		}
	}
	return total
}

// counted is what the counters read at turn_admitted: host cases, each
// bound's evaluations and refusals, and the guard's own per-event
// session_guard_refused_total.
type counted struct {
	hostCases, capEvaluated, capRefused, noProgressEvaluated, noProgressRefused, refusalEvents int64
}

func readCounted(t *testing.T) counted {
	t.Helper()
	host := string(guard.HostTurnAdmitted)
	bound := func(name string, key guard.Key, reason string) int64 {
		match := map[string]string{"host": host, "guard": string(key)}
		if reason != "" {
			match["reason"] = reason
		}
		return metricSum(t, "narvi/guardcount", name, match)
	}
	return counted{
		hostCases:           metricSum(t, "narvi/guardcount", "guard_host_cases_total", map[string]string{"host": host}),
		capEvaluated:        bound("guard_cases_evaluated_total", guard.SessionSpendCap, ""),
		capRefused:          bound("guard_cases_refused_total", guard.SessionSpendCap, string(sessionguard.ReasonSpendCap)),
		noProgressEvaluated: bound("guard_cases_evaluated_total", guard.SessionNoProgress, ""),
		noProgressRefused:   bound("guard_cases_refused_total", guard.SessionNoProgress, string(sessionguard.ReasonNoProgress)),
		refusalEvents:       metricSum(t, "narvi/turnguard", "session_guard_refused_total", map[string]string{}),
	}
}

func (c counted) minus(o counted) counted {
	return counted{
		c.hostCases - o.hostCases, c.capEvaluated - o.capEvaluated, c.capRefused - o.capRefused,
		c.noProgressEvaluated - o.noProgressEvaluated, c.noProgressRefused - o.noProgressRefused, c.refusalEvents - o.refusalEvents,
	}
}

// caseCounts is c without the per-event refusal counter: what the case
// record moves.
func (c counted) caseCounts() counted {
	c.refusalEvents = 0
	return c
}

// prNumber numbers the pull requests the sessions claim.
var prNumber atomic.Int64

// reviewSession creates a code-host review session claiming a pull request
// of repo: a refusal is told on it, and repo's cap, if any, applies to it.
// Nothing is capped and nothing spent. Its no-progress window opened at a
// fixed instant, so a refusal's text reads the same for every session.
func reviewSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repo string) pgtype.UUID {
	t.Helper()
	created, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create the session: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ($1, $2, $3)`, repo, prNumber.Add(1), created.ID); err != nil {
		t.Fatalf("claim the pull request: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = '2026-12-01 00:00:00+00' WHERE id = $1`, created.ID); err != nil {
		t.Fatalf("open the session's window: %v", err)
	}
	return created.ID
}

// capRepo sets repo's session spend cap: the one setting the spend cap
// needs to be evaluated at all, none being set by default.
func capRepo(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repo, usd string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO repo_settings (repo_full_name, session_spend_cap_usd) VALUES ($1, $2::numeric)
		ON CONFLICT (repo_full_name) DO UPDATE SET session_spend_cap_usd = EXCLUDED.session_spend_cap_usd`, repo, usd); err != nil {
		t.Fatalf("cap the repository: %v", err)
	}
}

// work stores n turns of sessionID completed in its no-progress window,
// each costing usd.
func work(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, n int, usd string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO turns (session_id, status, dispatched_at, completed_at, cost_usd)
		SELECT $1, 'completed', now(), now(), $3::numeric FROM generate_series(1, $2::int)`, sessionID, n, usd); err != nil {
		t.Fatalf("store the session's turns: %v", err)
	}
}

// pastTheBudget is turns enough to reach the default no-progress budget
// (platform.DefaultTimeouts().NoProgressMaxTurns, the owner's 40).
const pastTheBudget = 40

// createTurn asks for a turn of sessionID as a creation outside the session
// actor does (the release composition review's dispatch): the turn is
// created by CreateLockedTurn, admitted by g in that transaction, and a
// refusal, which rolls that transaction back, is recorded after it
// (Guard.RecordRefusal). It returns the turn, or the refusal.
func createTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, g *turnguard.Guard, sessionID pgtype.UUID, origin sessionguard.Origin) (sqlcgen.Turn, *sessionguard.Refusal) {
	t.Helper()
	prompt := "carry on"
	created, err := narvipg.NewLockedTurnCreator(pool).CreateLockedTurn(ctx,
		sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &prompt},
		g.Admitter(sessionID, origin, turnguard.StageCreate))
	var refusal *sessionguard.Refusal
	if errors.As(err, &refusal) {
		g.RecordRefusal(ctx, sessionID, refusal)
		return sqlcgen.Turn{}, refusal
	}
	if err != nil {
		t.Fatalf("create a turn: %v", err)
	}
	return created, nil
}

// atDispatch asks g for sessionID's queued turn about to be dispatched as
// the session actor does: in a transaction of its own that holds the
// session's row lock, the guard bound to it (Bound.Admit, OriginDispatch),
// a refusal recorded in it (Bound.Record), then one more write of the
// caller's own, and the commit -- or a rollback when commit is false.
func atDispatch(ctx context.Context, t *testing.T, pool *pgxpool.Pool, g *turnguard.Guard, sessionID pgtype.UUID, commit bool) *sessionguard.Refusal {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sessions := narvipg.NewSessionStore(pool).WithTx(tx)
	if _, err := sessions.GetActorEpochForUpdate(ctx, sessionID); err != nil {
		t.Fatalf("lock the session: %v", err)
	}
	b := g.WithTx(tx, nil)
	_, refusal, err := b.Admit(ctx, sessionID, sessionguard.OriginDispatch, turnguard.StageDispatch)
	if err != nil {
		t.Fatalf("ask the guard at dispatch: %v", err)
	}
	if refusal != nil {
		row, err := sessions.Get(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Record(ctx, row, refusal, true); err != nil {
			t.Fatalf("record the refusal: %v", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE sessions SET status = status WHERE id = $1`, sessionID); err != nil {
		t.Fatalf("the caller's own write after the guard: %v", err)
	}
	if commit {
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}
	return refusal
}

// caseOf is sessionID's case at turn_admitted: each guard recorded in it
// ("*" the host's own row), with its refusal's reason, "" when evaluated
// and not refused.
func caseOf(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT guard, coalesce(refused_reason, '') FROM guard_cases
		WHERE host = $1 AND subject_kind = 'session' AND subject_ref = $2 AND subject_rev = ''`, string(guard.HostTurnAdmitted), sessionID.String())
	if err != nil {
		t.Fatalf("read the case: %v", err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var p [2]string
		err := row.Scan(&p[0], &p[1])
		return p, err
	})
	if err != nil {
		t.Fatalf("read the case: %v", err)
	}
	out := map[string]string{}
	for _, p := range pairs {
		out[p[0]] = p[1]
	}
	return out
}

// TestCreateLockedTurn_EachBoundRefusesOnce drives each bound to refuse
// through a creation's production path, the one setting each needs named
// (a repository cap reached for guard.SessionSpendCap; the default budget's
// 40 turns, for an automation's turn, for guard.SessionNoProgress): the
// refusal, rolled back with its transaction, is recorded by
// Guard.RecordRefusal, so the session's case holds it with its reason and
// the counters show one refusal and one evaluation of that bound alone. A
// second refused turn of the same session is the same case: the counters
// stay at one, while session_guard_refused_total, which counts every
// refusal, reads two.
func TestCreateLockedTurn_EachBoundRefusesOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	g := turnguard.New(pool, nil, false).WithGuardCount(guardcount.NewRecorder(pool))

	for _, tc := range []struct {
		name   string
		reason sessionguard.Reason
		origin sessionguard.Origin
		seed   func(sessionID pgtype.UUID, repo string)
		want   map[string]string
		counts counted // once refused, the case counters' delta
	}{
		{
			name: "spend cap reached, a person's turn", reason: sessionguard.ReasonSpendCap, origin: sessionguard.OriginPerson,
			seed: func(sessionID pgtype.UUID, repo string) {
				capRepo(ctx, t, pool, repo, "1.00")
				work(ctx, t, pool, sessionID, 1, "1.000000")
			},
			want:   map[string]string{guard.HostCaseGuard: "", string(guard.SessionSpendCap): string(sessionguard.ReasonSpendCap)},
			counts: counted{hostCases: 1, capEvaluated: 1, capRefused: 1},
		},
		{
			name: "no-progress budget reached, an automation's turn", reason: sessionguard.ReasonNoProgress, origin: sessionguard.OriginAutomatic,
			seed: func(sessionID pgtype.UUID, _ string) {
				work(ctx, t, pool, sessionID, pastTheBudget, "0")
			},
			want:   map[string]string{guard.HostCaseGuard: "", string(guard.SessionNoProgress): string(sessionguard.ReasonNoProgress)},
			counts: counted{hostCases: 1, noProgressEvaluated: 1, noProgressRefused: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := "acme/refuses-" + string(tc.reason)
			sessionID := reviewSession(ctx, t, pool, repo)
			tc.seed(sessionID, repo)
			before := readCounted(t)

			for attempt := 1; attempt <= 2; attempt++ {
				created, refusal := createTurn(ctx, t, pool, g, sessionID, tc.origin)
				if refusal == nil || refusal.Reason != tc.reason {
					t.Fatalf("attempt %d: turn %v, refusal %+v; want refused %s", attempt, created.ID, refusal, tc.reason)
				}
				if got := caseOf(ctx, t, pool, sessionID); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("attempt %d: the session's case %v, want %v", attempt, got, tc.want)
				}
				delta := readCounted(t).minus(before)
				if got := delta.caseCounts(); got != tc.counts {
					t.Errorf("attempt %d: counted %+v, want %+v: one case however often it is refused", attempt, got, tc.counts)
				}
				if delta.refusalEvents != int64(attempt) {
					t.Errorf("attempt %d: session_guard_refused_total moved by %d, want %d: it counts every refusal", attempt, delta.refusalEvents, attempt)
				}
			}
		})
	}
}

// TestAdmit_EachSessionIsOneCase: an admission records the bounds it
// evaluated in the session's case -- the no-progress budget for an
// automation's turn, and the spend cap beside it once the session is
// capped -- once: the same session admitted again adds nothing, another
// session is another case. The case is written in the admission's own
// transaction, so an admission rolled back leaves none.
func TestAdmit_EachSessionIsOneCase(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	g := turnguard.New(pool, nil, false).WithGuardCount(guardcount.NewRecorder(pool))
	const repo, cappedRepo = "acme/admitted", "acme/admitted-capped"
	capRepo(ctx, t, pool, cappedRepo, "100.00")
	uncapped := map[string]string{guard.HostCaseGuard: "", string(guard.SessionNoProgress): ""}
	capped := map[string]string{guard.HostCaseGuard: "", string(guard.SessionSpendCap): "", string(guard.SessionNoProgress): ""}

	first, second, third := reviewSession(ctx, t, pool, repo), reviewSession(ctx, t, pool, repo), reviewSession(ctx, t, pool, cappedRepo)
	before := readCounted(t)
	for _, step := range []struct {
		name    string
		session pgtype.UUID
		want    map[string]string
		counts  counted // the delta since before, once admitted
	}{
		{"a session's first admission", first, uncapped, counted{hostCases: 1, noProgressEvaluated: 1}},
		{"the same session admitted again", first, uncapped, counted{hostCases: 1, noProgressEvaluated: 1}},
		{"another session", second, uncapped, counted{hostCases: 2, noProgressEvaluated: 2}},
		{"a capped session", third, capped, counted{hostCases: 3, capEvaluated: 1, noProgressEvaluated: 3}},
		{"the capped session admitted again", third, capped, counted{hostCases: 3, capEvaluated: 1, noProgressEvaluated: 3}},
	} {
		if created, refusal := createTurn(ctx, t, pool, g, step.session, sessionguard.OriginAutomatic); refusal != nil || !created.ID.Valid {
			t.Fatalf("%s: refusal %+v, want admitted", step.name, refusal)
		}
		if got := caseOf(ctx, t, pool, step.session); !reflect.DeepEqual(got, step.want) {
			t.Errorf("%s: the session's case %v, want %v", step.name, got, step.want)
		}
		if got := readCounted(t).minus(before); got != step.counts {
			t.Errorf("%s: counted %+v since the first admission, want %+v", step.name, got, step.counts)
		}
	}

	rolledBack := reviewSession(ctx, t, pool, repo)
	if refusal := atDispatch(ctx, t, pool, g, rolledBack, false); refusal != nil {
		t.Fatalf("an admission rolled back: refusal %+v, want admitted", refusal)
	}
	if got := caseOf(ctx, t, pool, rolledBack); len(got) != 0 {
		t.Errorf("an admission rolled back left the case %v, want none: the case lives in the admission's transaction", got)
	}
}

// TestAdmit_PersonOriginLeavesNoProgressUnevaluated: a person's act is
// never held to the no-progress budget, so its admission records the host's
// case and no evaluation of that bound -- even on a session past the
// budget -- and the spend cap alone once the session is capped.
func TestAdmit_PersonOriginLeavesNoProgressUnevaluated(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	g := turnguard.New(pool, nil, false).WithGuardCount(guardcount.NewRecorder(pool))
	capRepo(ctx, t, pool, "acme/person-capped", "100.00")

	for _, tc := range []struct {
		name   string
		repo   string
		want   map[string]string
		counts counted
	}{
		{"uncapped", "acme/person", map[string]string{guard.HostCaseGuard: ""}, counted{hostCases: 1}},
		{"capped", "acme/person-capped", map[string]string{guard.HostCaseGuard: "", string(guard.SessionSpendCap): ""}, counted{hostCases: 1, capEvaluated: 1}},
	} {
		sessionID := reviewSession(ctx, t, pool, tc.repo)
		work(ctx, t, pool, sessionID, pastTheBudget, "0")
		before := readCounted(t)
		if created, refusal := createTurn(ctx, t, pool, g, sessionID, sessionguard.OriginPerson); refusal != nil || !created.ID.Valid {
			t.Fatalf("%s: a person's turn past the budget: refusal %+v, want admitted", tc.name, refusal)
		}
		if got := caseOf(ctx, t, pool, sessionID); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the session's case %v, want %v", tc.name, got, tc.want)
		}
		if got := readCounted(t).minus(before); got != tc.counts {
			t.Errorf("%s: counted %+v, want %+v", tc.name, got, tc.counts)
		}
	}
}

// TestBound_RefusalInTheCallersTransactionIsOneCase: the session actor's
// refusal at dispatch is recorded in the actor's own transaction
// (Bound.Record), with the spend cap the decision evaluated beside a
// no-progress refusal, read again with the session's facts; a refusal at
// the next dispatch is the same case; a refusal whose transaction rolls
// back leaves no case.
func TestBound_RefusalInTheCallersTransactionIsOneCase(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	g := turnguard.New(pool, nil, false).WithGuardCount(guardcount.NewRecorder(pool))
	capRepo(ctx, t, pool, "acme/dispatch-capped", "100.00")

	sessionID := reviewSession(ctx, t, pool, "acme/dispatch-capped")
	work(ctx, t, pool, sessionID, pastTheBudget, "0")
	want := map[string]string{guard.HostCaseGuard: "", string(guard.SessionSpendCap): "", string(guard.SessionNoProgress): string(sessionguard.ReasonNoProgress)}
	before := readCounted(t)
	for dispatch := 1; dispatch <= 2; dispatch++ {
		if refusal := atDispatch(ctx, t, pool, g, sessionID, true); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
			t.Fatalf("dispatch %d: refusal %+v, want no_progress", dispatch, refusal)
		}
		if got := caseOf(ctx, t, pool, sessionID); !reflect.DeepEqual(got, want) {
			t.Errorf("dispatch %d: the session's case %v, want %v", dispatch, got, want)
		}
		if got, wantCounts := readCounted(t).minus(before).caseCounts(), (counted{hostCases: 1, capEvaluated: 1, noProgressEvaluated: 1, noProgressRefused: 1}); got != wantCounts {
			t.Errorf("dispatch %d: counted %+v, want %+v", dispatch, got, wantCounts)
		}
	}

	rolledBack := reviewSession(ctx, t, pool, "acme/dispatch-capped")
	work(ctx, t, pool, rolledBack, pastTheBudget, "0")
	if refusal := atDispatch(ctx, t, pool, g, rolledBack, false); refusal == nil {
		t.Fatal("a refusal rolled back: admitted, want refused")
	}
	if got := caseOf(ctx, t, pool, rolledBack); len(got) != 0 {
		t.Errorf("a refusal rolled back left the case %v, want none", got)
	}
}

// failingStore is a case store whose every record fails.
type failingStore struct{}

func (failingStore) Record(context.Context, narvipg.GuardCase) ([]narvipg.GuardCaseChange, error) {
	return nil, errors.New("guard_cases unavailable")
}

// observed is everything the guard answers and writes for one session,
// with ids and instants left out: what counting must never change.
type observed struct {
	Answer        string   // "admitted", or the refusal's reason
	Turns         []string // each turn's status and end reason, oldest first
	Session       string   // the session's status and progress mark
	Events        []string // each event's type and message, oldest first
	Outbox        []string // each outbox row's kind
	RefusalEvents int64    // session_guard_refused_total's delta
}

func observe(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, answer string, refusalEvents int64) observed {
	t.Helper()
	column := func(sql string) []string {
		t.Helper()
		rows, err := pool.Query(ctx, sql, sessionID)
		if err != nil {
			t.Fatalf("observe: %v", err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("observe: %v", err)
		}
		return out
	}
	o := observed{Answer: answer, RefusalEvents: refusalEvents}
	o.Turns = column(`SELECT status::text || '/' || coalesce(end_reason, '') FROM turns WHERE session_id = $1 ORDER BY created_at, id`)
	o.Events = column(`SELECT type || ': ' || coalesce(payload->>'message', '') FROM events WHERE session_id = $1 ORDER BY id`)
	o.Outbox = column(`SELECT kind::text FROM outbox WHERE session_id = $1 ORDER BY kind`)
	session := column(`SELECT status::text || '/' || coalesce(progress_observed_kind::text, '') FROM sessions WHERE id = $1`)
	if len(session) != 1 {
		t.Fatalf("observe: %d session rows", len(session))
	}
	o.Session = session[0]
	return o
}

// TestGuard_CountingNeverDecides: whether the recorder works, its store
// fails, a statement of its own fails inside the host's real transaction
// (guard_cases refusing every row), or there is none, the guard's answer
// and everything it and its caller write are the same -- an admission
// creates its turn, a refusal at creation records its warning and notice
// once that transaction rolled back, a refusal at dispatch records them in
// the caller's transaction, which then writes on and commits -- and only
// the working recorder leaves a case and moves the case counters.
func TestGuard_CountingNeverDecides(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	capRepo(ctx, t, pool, "acme/never-decides", "100.00")

	paths := []struct {
		name string
		seed func(pgtype.UUID)
		run  func(*turnguard.Guard, pgtype.UUID) string
		want map[string]string // the case a working recorder leaves
	}{
		{
			"an admission at creation", func(pgtype.UUID) {},
			func(g *turnguard.Guard, sessionID pgtype.UUID) string {
				if _, refusal := createTurn(ctx, t, pool, g, sessionID, sessionguard.OriginAutomatic); refusal != nil {
					return string(refusal.Reason)
				}
				return "admitted"
			},
			map[string]string{guard.HostCaseGuard: "", string(guard.SessionSpendCap): "", string(guard.SessionNoProgress): ""},
		},
		{
			"a refusal at creation", func(sessionID pgtype.UUID) { work(ctx, t, pool, sessionID, pastTheBudget, "0") },
			func(g *turnguard.Guard, sessionID pgtype.UUID) string {
				if _, refusal := createTurn(ctx, t, pool, g, sessionID, sessionguard.OriginAutomatic); refusal != nil {
					return string(refusal.Reason)
				}
				return "admitted"
			},
			map[string]string{guard.HostCaseGuard: "", string(guard.SessionSpendCap): "", string(guard.SessionNoProgress): string(sessionguard.ReasonNoProgress)},
		},
		{
			"a refusal at dispatch", func(sessionID pgtype.UUID) { work(ctx, t, pool, sessionID, pastTheBudget, "0") },
			func(g *turnguard.Guard, sessionID pgtype.UUID) string {
				if refusal := atDispatch(ctx, t, pool, g, sessionID, true); refusal != nil {
					return string(refusal.Reason)
				}
				return "admitted"
			},
			map[string]string{guard.HostCaseGuard: "", string(guard.SessionSpendCap): "", string(guard.SessionNoProgress): string(sessionguard.ReasonNoProgress)},
		},
	}
	recorders := []struct {
		name        string
		recorder    *guardcount.Recorder
		refuseCases bool // guard_cases refuses every row while the host runs
		records     bool
	}{
		{"no recorder", nil, false, false},
		{"a working recorder", guardcount.NewRecorder(pool), false, true},
		{"a store that fails", guardcount.NewRecorderWithStore(failingStore{}), false, false},
		{"a statement that fails in the transaction", guardcount.NewRecorder(pool), true, false},
	}

	for _, p := range paths {
		var baseline observed
		for i, rc := range recorders {
			g := turnguard.New(pool, nil, false).WithGuardCount(rc.recorder)
			sessionID := reviewSession(ctx, t, pool, "acme/never-decides")
			p.seed(sessionID)
			if rc.refuseCases {
				if _, err := pool.Exec(ctx, `ALTER TABLE guard_cases ADD CONSTRAINT guard_cases_refuse_every_row CHECK (false) NOT VALID`); err != nil {
					t.Fatalf("make guard_cases refuse every row: %v", err)
				}
			}
			before := readCounted(t)
			answer := p.run(g, sessionID)
			delta := readCounted(t).minus(before)
			if rc.refuseCases {
				if _, err := pool.Exec(ctx, `ALTER TABLE guard_cases DROP CONSTRAINT guard_cases_refuse_every_row`); err != nil {
					t.Fatalf("let guard_cases take rows again: %v", err)
				}
			}
			got := observe(ctx, t, pool, sessionID, answer, delta.refusalEvents)
			if i == 0 {
				baseline = got
			} else if !reflect.DeepEqual(got, baseline) {
				t.Errorf("%s, %s: the guard answered and wrote\n%+v\nwant, as with no recorder,\n%+v", p.name, rc.name, got, baseline)
			}
			wantCase, wantMoved := map[string]string{}, false
			if rc.records {
				wantCase, wantMoved = p.want, true
			}
			if gotCase := caseOf(ctx, t, pool, sessionID); !reflect.DeepEqual(gotCase, wantCase) {
				t.Errorf("%s, %s: the session's case %v, want %v", p.name, rc.name, gotCase, wantCase)
			}
			if moved := delta.caseCounts() != (counted{}); moved != wantMoved {
				t.Errorf("%s, %s: the case counters moved by %+v, want moved: %v", p.name, rc.name, delta.caseCounts(), wantMoved)
			}
		}
		if baseline.Answer == "" || (p.name != "an admission at creation" && len(baseline.Outbox) == 0) {
			t.Errorf("%s: the baseline %+v answered nothing or told nobody", p.name, baseline)
		}
	}
}

// TestRecordRefusal_AFailingFactsReadChangesNothing: the refusal's case is
// recorded after the session's facts are read again in the refusal
// record's own transaction; when that read fails there -- the automation
// cap's column gone while the record runs -- the refusal's warning and
// notice are recorded all the same, exactly as with no recorder, and no
// case is recorded or counted.
func TestRecordRefusal_AFailingFactsReadChangesNothing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	refuse := func(g *turnguard.Guard, breakTheRead bool) (pgtype.UUID, observed, counted) {
		t.Helper()
		sessionID := reviewSession(ctx, t, pool, "acme/facts-read")
		work(ctx, t, pool, sessionID, pastTheBudget, "0")
		before := readCounted(t)
		prompt := "carry on"
		_, err := narvipg.NewLockedTurnCreator(pool).CreateLockedTurn(ctx,
			sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &prompt},
			g.Admitter(sessionID, sessionguard.OriginAutomatic, turnguard.StageCreate))
		var refusal *sessionguard.Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("create a turn past the budget: %v, want a refusal", err)
		}
		if breakTheRead {
			if _, err := pool.Exec(ctx, `ALTER TABLE automations RENAME COLUMN session_spend_cap_usd TO session_spend_cap_usd_gone`); err != nil {
				t.Fatalf("break the facts read: %v", err)
			}
		}
		g.RecordRefusal(ctx, sessionID, refusal)
		if breakTheRead {
			if _, err := pool.Exec(ctx, `ALTER TABLE automations RENAME COLUMN session_spend_cap_usd_gone TO session_spend_cap_usd`); err != nil {
				t.Fatalf("mend the facts read: %v", err)
			}
		}
		delta := readCounted(t).minus(before)
		return sessionID, observe(ctx, t, pool, sessionID, string(refusal.Reason), delta.refusalEvents), delta
	}

	_, baseline, _ := refuse(turnguard.New(pool, nil, false), false)
	sessionID, got, delta := refuse(turnguard.New(pool, nil, false).WithGuardCount(guardcount.NewRecorder(pool)), true)
	if !reflect.DeepEqual(got, baseline) {
		t.Errorf("with the facts read failing, the guard answered and wrote\n%+v\nwant, as with no recorder,\n%+v", got, baseline)
	}
	if len(baseline.Events) == 0 || len(baseline.Outbox) == 0 {
		t.Errorf("the baseline %+v recorded no warning or no notice", baseline)
	}
	if c := caseOf(ctx, t, pool, sessionID); len(c) != 0 {
		t.Errorf("the session's case %v, want none: the read it needed failed", c)
	}
	if delta.caseCounts() != (counted{}) {
		t.Errorf("counted %+v, want nothing", delta.caseCounts())
	}
}
