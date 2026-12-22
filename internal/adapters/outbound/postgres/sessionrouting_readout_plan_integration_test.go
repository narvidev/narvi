//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/platform"
)

// TestSessionRoutingReadout_PlansOnIndexes: the model router's readout
// reads session_routing through the indexes migrations/000220 adds, and
// turns through its session index, never a scan of either table (technical
// plan §50.6). Over 100,000 sessions, 70,000 under one version, 58,000 of
// them before the window, 30,000 under another, one in twenty labelled, each
// with five turns, which record a pick in every other session, then analyzed
// -- a table that has kept a few months of sessions, of which the readout
// reads a tenth: the version's sessions are a backward range of
// session_routing_parameters_considered_idx, stopped by the readout's bound,
// and so are the sessions whose turns it counts, each one's turns a probe of
// turns_session_id_dispatched_message_id_idx; the labelled sessions a
// backward range of session_routing_labelled_considered_idx. Each statement
// is planned for its arguments and without them, since a connection that has
// run it a few times may keep the second plan. The plans' scans are logged,
// the evidence a reader asks for.
func TestSessionRoutingReadout_PlansOnIndexes(t *testing.T) {
	ctx := context.Background()
	name, connStr := migratedDatabase(ctx, t, "routingreadout", latestMigration)
	pool, err := narvipg.NewPoolWithMaxConns(ctx, connStr, 1)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(pool.Close)

	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("store %s: %v", what, err)
		}
	}
	version := func(instruction string) pgtype.UUID {
		t.Helper()
		var id pgtype.UUID
		if err := pool.QueryRow(ctx, `
			WITH c AS (SELECT jsonb_build_object('rater', jsonb_build_object('model', 'anthropic/rater-small', 'instruction', $1::text, 'maxInputChars', 8000)) AS content),
			     h AS (SELECT content, encode(sha256(convert_to(content::text, 'UTF8')), 'hex') AS sha FROM c)
			INSERT INTO model_router_parameters (version, content_sha256, content)
			SELECT 'rp-' || left(sha, 12), sha, content FROM h RETURNING id`, instruction).Scan(&id); err != nil {
			t.Fatalf("store a version: %v", err)
		}
		return id
	}
	read, other := version("Rate the work."), version("Rate the work again.")
	// Autovacuum stays off the measured tables, so every run reads its plans
	// in one state, the one a busy table is in between two vacuums, its
	// visibility map unset, rather than in whichever a worker that happened
	// by left it.
	for _, table := range []string{"sessions", "session_routing", "turns"} {
		exec("autovacuum off "+table, `ALTER TABLE `+table+` SET (autovacuum_enabled = false)`)
	}
	exec("sessions", `INSERT INTO sessions (spawn_source) SELECT 'web' FROM generate_series(1, 100000)`)
	exec("routing", `
		INSERT INTO session_routing (session_id, mode, parameters_id, considered_at, reason, decided_at, rater_model, rating_started_at,
			answered_at, answer, latency_ms, raw_distribution, late, level, pick_model, pick_effort, pick_source, label_level, labelled_at)
		SELECT id, 'shadow', CASE WHEN g <= 70000 THEN $1::uuid ELSE $2::uuid END,
			CASE WHEN g <= 58000 THEN now() - interval '60 days' - make_interval(secs => g) ELSE now() - make_interval(secs => g) END,
			'rated', now(), 'anthropic/rater-small', now(), now(), 'answered', 10, '{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}', false, 'XS',
			'anthropic/claude-fable-5', 'low', 'level',
			CASE WHEN g % 20 = 0 THEN 'XS' END, CASE WHEN g % 20 = 0 THEN now() END
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS g FROM sessions) s`, read, other)
	exec("turns", `
		INSERT INTO turns (session_id, status, router_mode, router_applied, router_reason, router_pick_model, router_parameters_id, router_ran_model)
		SELECT r.session_id, 'pending', 'shadow', false, 'session_pick',
			CASE WHEN s.g % 2 = 0 THEN 'anthropic/claude-fable-5' END, r.parameters_id, 'anthropic/claude-fable-5'
		FROM session_routing r JOIN (SELECT id, row_number() OVER (ORDER BY id) AS g FROM sessions) s ON s.id = r.session_id
		CROSS JOIN generate_series(1, 5)`)
	exec("statistics", `ANALYZE sessions, session_routing, turns, model_router_parameters`)

	since := time.Now().Add(-30 * 24 * time.Hour)
	store := narvipg.NewSessionRoutingStore(pool)
	rows, err := store.Readout(ctx, read, since, platform.MaxModelRouterReadoutSessions+1)
	if err != nil || len(rows) != 10001 {
		t.Fatalf("Readout: %d rows (err %v), want 10,001 of the version's 12,000 within the window", len(rows), err)
	}
	labelled, err := store.LabelledRatings(ctx, since, platform.MaxModelRouterReadoutLabels+1)
	if err != nil || len(labelled) != 2100 {
		t.Fatalf("LabelledRatings: %d rows (err %v), want the 2,100 labelled within the window", len(labelled), err)
	}
	picks, err := store.TurnPicks(ctx, read, since, platform.MaxModelRouterReadoutSessions)
	if err != nil || picks.WithPick != 25000 || picks.RanPick != 25000 {
		t.Fatalf("TurnPicks: %+v (err %v), want the 25,000 picks of the newest 10,000 sessions' turns, each run", picks, err)
	}

	sinceArg := "'" + since.Format(time.RFC3339Nano) + "'::timestamptz"
	for _, tc := range []struct {
		statement, args string
		// indexes are those the statement reads its tables through.
		indexes []string
	}{
		{
			"ListSessionRoutingReadout", fmt.Sprintf("'%s'::uuid, %s, %d", read.String(), sinceArg, platform.MaxModelRouterReadoutSessions+1),
			[]string{"session_routing_parameters_considered_idx"},
		},
		{
			"ListLabelledSessionRatings", fmt.Sprintf("%s, %d", sinceArg, platform.MaxModelRouterReadoutLabels+1),
			[]string{"session_routing_labelled_considered_idx"},
		},
		{
			"CountSessionRoutingTurnPicks", fmt.Sprintf("'%s'::uuid, %s, %d", read.String(), sinceArg, platform.MaxModelRouterReadoutSessions),
			[]string{"session_routing_parameters_considered_idx", "turns_session_id_dispatched_message_id_idx"},
		},
	} {
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			t.Run(tc.statement+"/"+mode, func(t *testing.T) {
				exec(mode, "SET plan_cache_mode = "+mode)
				plan := explainPlan(ctx, t, pool, tc.statement, tc.args)
				// Every scan, a bitmap heap scan's bitmap index scan included,
				// which names its index and no relation.
				scans, buffers, err := planScans(plan, "")
				if err != nil {
					t.Fatalf("read the plan: %v\n%s", err, plan)
				}
				t.Logf("%.0f buffers", buffers)
				read := map[string]bool{}
				for _, scan := range scans {
					t.Logf("%s", scan)
					if scan.Node == "Seq Scan" && (scan.Relation == "session_routing" || scan.Relation == "turns") {
						t.Fatalf("%s scans %s whole: %s\n%s", tc.statement, scan.Relation, scan, plan)
					}
					read[scan.Index] = true
				}
				for _, index := range tc.indexes {
					if !read[index] {
						t.Fatalf("%s does not read %s: %v\n%s", tc.statement, index, scans, plan)
					}
				}
			})
		}
	}
}
