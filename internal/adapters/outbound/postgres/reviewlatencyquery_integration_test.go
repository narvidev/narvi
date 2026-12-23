//go:build integration

package postgres_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestReviewLatencyQuery runs the shipped query over attempts of each kind:
// the times are the posted ones' alone, a request whose pull request moved
// is timed from when it was first made and counted once, and an attempt
// that ended with no verdict, one still open and one shadow mode kept
// unposted are each counted as what they are.
func TestReviewLatencyQuery(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile("../../../../deploy/observability/queries/review-latency.sql")
	if err != nil {
		t.Fatal(err)
	}
	pool := newTestPool(t)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(minutes float64) time.Time { return base.Add(time.Duration(minutes * float64(time.Minute))) }

	session := func() pgtype.UUID {
		t.Helper()
		s, err := postgres.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	type attempt struct {
		session              pgtype.UUID
		path, status, reason string
		moves                int
		asked, dispatched    float64
		notReview            bool
		posted               []float64 // the verdicts' instants
		shadow               bool
	}
	add := func(a attempt) {
		t.Helper()
		if !a.session.Valid {
			a.session = session()
		}
		var id pgtype.UUID
		if err := pool.QueryRow(ctx, `
			INSERT INTO turns (session_id, status, is_review_attempt, review_depth, end_reason, context_moves, created_at, dispatched_at)
			VALUES ($1, $2::text::turn_status, $3, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6::int, 0), $7, $8) RETURNING id`,
			a.session, a.status, !a.notReview, a.path, a.reason, a.moves, at(a.asked), at(a.dispatched)).Scan(&id); err != nil {
			t.Fatalf("insert attempt %+v: %v", a, err)
		}
		for _, posted := range a.posted {
			if _, err := pool.Exec(ctx, `
				INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, files_changed, tests_coverage, docs_drift,
					proposed_shippable, shippable, review_path, attempt_id, suppressed_in_shadow, created_at)
				VALUES ('acme/widgets', 1, 'sha', 'low', 'sound', 1, 'adequate', 'none', 'auto', 'auto', NULLIF($1, ''), $2, $3, $4)`,
				a.path, id, a.shadow, at(posted)); err != nil {
				t.Fatalf("insert verdict: %v", err)
			}
		}
	}

	// Light: 10, 20 and 60 minutes; the last posted twice, its first counts.
	add(attempt{path: "light", status: "completed", asked: 0, dispatched: 2, posted: []float64{10}})
	add(attempt{path: "light", status: "completed", asked: 0, dispatched: 4, posted: []float64{20}})
	add(attempt{path: "light", status: "completed", asked: 0, dispatched: 6, posted: []float64{60, 90}})
	add(attempt{path: "light", status: "failed", asked: 0, dispatched: 1})
	add(attempt{path: "light", status: "processing", asked: 0, dispatched: 1})
	add(attempt{path: "light", status: "completed", asked: 0, dispatched: 1, posted: []float64{5}, shadow: true})
	// Deep: one request, moved twice in the same session, answered 45
	// minutes after it was first made; the earlier moved requests of the
	// same session are another's.
	moved := session()
	add(attempt{session: moved, path: "deep", status: "failed", reason: "context_moved", asked: -600, dispatched: -599})
	add(attempt{session: moved, path: "deep", status: "failed", reason: "context_moved", asked: -500, dispatched: -499})
	add(attempt{session: moved, path: "deep", status: "failed", reason: "context_moved", asked: 0, dispatched: 1})
	add(attempt{session: moved, path: "deep", status: "failed", reason: "context_moved", moves: 1, asked: 5, dispatched: 6})
	add(attempt{session: moved, path: "deep", status: "completed", moves: 2, asked: 10, dispatched: 15, posted: []float64{45}})
	add(attempt{status: "failed", asked: 1, dispatched: 2})
	// Out of the population: outside the window, and no review attempt.
	add(attempt{path: "light", status: "completed", asked: -2000, dispatched: -1999, posted: []float64{-1000}})
	add(attempt{path: "light", status: "completed", asked: 600, dispatched: 601, posted: []float64{700}})
	add(attempt{path: "light", status: "completed", asked: 0, dispatched: 1, notReview: true})

	type row struct {
		Path                                           string
		Asked, Posted, Unanswered, Open, Suppressed    int64
		WaitedP50S, RanP50S, TotalP50S, TotalP90S, Max *int64
	}
	rows, err := pool.Query(ctx, strings.TrimSuffix(strings.TrimSpace(string(raw)), ";"), at(-1000), at(600))
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatalf("run review-latency.sql: %v", err)
	}
	minutes := func(m float64) *int64 { s := int64(m * 60); return &s }
	want := []row{
		{"deep", 1, 1, 0, 0, 0, minutes(15), minutes(30), minutes(45), minutes(45), minutes(45)},
		{"light", 6, 3, 1, 1, 1, minutes(4), minutes(16), minutes(20), minutes(52), minutes(60)},
		{"unknown", 1, 0, 1, 0, 0, nil, nil, nil, nil, nil},
	}
	if len(got) != len(want) {
		t.Fatalf("%d rows %+v, want %d", len(got), got, len(want))
	}
	value := func(v *int64) int64 {
		if v == nil {
			return -1
		}
		return *v
	}
	for i, w := range want {
		g := got[i]
		if g.Path != w.Path || g.Asked != w.Asked || g.Posted != w.Posted || g.Unanswered != w.Unanswered || g.Open != w.Open || g.Suppressed != w.Suppressed {
			t.Errorf("counts = %+v, want %+v", g, w)
		}
		for name, pair := range map[string][2]*int64{"waited p50": {g.WaitedP50S, w.WaitedP50S}, "ran p50": {g.RanP50S, w.RanP50S},
			"total p50": {g.TotalP50S, w.TotalP50S}, "total p90": {g.TotalP90S, w.TotalP90S}, "max": {g.Max, w.Max}} {
			if value(pair[0]) != value(pair[1]) {
				t.Errorf("%s: %s = %d s, want %d", g.Path, name, value(pair[0]), value(pair[1]))
			}
		}
	}
}
