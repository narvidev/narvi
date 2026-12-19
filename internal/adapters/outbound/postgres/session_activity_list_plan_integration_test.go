//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/sessionactor"
)

// factsListPlanSessions is how many sessions the facts plan test stores,
// and factsListPlanPage how many of them one read names: the sessions
// list's largest page (listSessionsMaxLimit).
const (
	factsListPlanSessions = 4000
	factsListPlanPage     = 200
)

// factsLookupRelations are the relations GetSessionActivityFacts' lateral
// lookups read: each is read through an index however many sessions a read
// names, never scanned whole.
var factsLookupRelations = []string{
	"turns", "plans", "workflow_runs", "workflow_step_runs", "workflow_definitions",
	"session_timers", "github_pr_sessions", "repo_settings", "release_manifest_pending", "release_manifest_checks_running",
	"workflow_advance_holds",
}

// factsProbeBuffers is about what one index probe reads (a descent and a
// heap page): a relation outside factsLookupRelations may be read whole --
// sessions, which the statement finds by the ids it names, and which on
// Postgres 16 a custom plan reads whole when the ids reach most of its
// pages, where each id costs a descent of sessions_pkey of its own;
// sandboxes, joined plainly, which a custom plan may hash;
// repo_entitlement_revocations, a handful of rows -- only while that costs
// less than probing it once per session named. A read that names one
// session never reads sessions whole: it finds its session by
// sessions_pkey, so a statement that cannot use that index fails there,
// whatever 200 ids cost.
const factsProbeBuffers = 3

// TestSessionActivityFacts_ManyIDsPlanOnIndexes: the facts statement over
// the list's largest page, 200 session ids among 4,000, reads each lateral
// lookup's relation through its index -- each lookup by session_id on its
// own index, the escalation's follow-up checks by key -- under a custom
// plan and under the generic plan
// pgx's statement cache lets Postgres settle on from a statement's sixth
// run; any other relation it reads whole costs less than one probe per
// session named; and the whole read costs no more buffers than the 200
// one-session reads the status route would make, each of which finds its
// session by sessions_pkey and reads each lookup's relation through its
// index. The plan's scans are logged, the evidence a reader asks for.
//
// Every relation the statement reads holds rows for every session, so that
// no lookup can be cheaper as a scan than on its index: each session a
// sandbox, five ended turns and on every other one an open one, three
// timers, a superseded plan and on every seventh an awaiting one, a
// workflow run with a step run (every fifth escalated, every sixth step
// awaiting a decision), a pull request claim, and on every tenth a release
// check pending, one running and a held workflow advance; beside them 500
// workflow definitions, 400 repository settings and 200 revocations. Then
// the tables are analyzed.
func TestSessionActivityFacts_ManyIDsPlanOnIndexes(t *testing.T) {
	ctx := context.Background()
	name, connStr := migratedDatabase(ctx, t, "factslist", latestMigration)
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
	exec("sessions", `
		INSERT INTO sessions (spawn_source, repos, spawn_depth)
		SELECT 'github', jsonb_build_array(jsonb_build_object('name', 'widgets', 'url', 'https://github.com/acme/facts-' || g || '.git', 'branch', NULL)), 0
		FROM generate_series(1, $1::int) g`, factsListPlanSessions)
	exec("sandboxes", `INSERT INTO sandboxes (session_id, gen, status) SELECT id, 1, 'ready' FROM sessions`)
	exec("ended turns", `
		INSERT INTO turns (session_id, status, created_at, dispatched_at, completed_at)
		SELECT s.id, k.status::turn_status, now() - make_interval(mins => k.age), now() - make_interval(mins => k.age), now() - make_interval(mins => k.age - 1)
		FROM sessions s CROSS JOIN (VALUES ('completed', 60), ('failed', 50), ('completed', 40), ('cancelled', 30), ('completed', 20)) AS k(status, age)`)
	exec("open turns", `
		INSERT INTO turns (session_id, status, created_at, dispatched_at)
		SELECT s.id, CASE WHEN n % 3 = 0 THEN 'processing'::turn_status ELSE 'pending'::turn_status END, now(),
		       CASE WHEN n % 3 = 0 THEN now() END
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM sessions) s
		WHERE n % 2 = 0`)
	exec("timers", `
		INSERT INTO session_timers (session_id, name, fires_at)
		SELECT s.id, k.name, now() + interval '1 hour'
		FROM sessions s CROSS JOIN (VALUES ('liveness_check'), ('inactivity'), ('review_retrigger_debounce')) AS k(name)`)
	exec("plans", `
		INSERT INTO plans (session_id, turn_id, version, status)
		SELECT DISTINCT ON (t.session_id) t.session_id, t.id, 1, 'superseded'
		FROM turns t ORDER BY t.session_id, t.created_at`)
	exec("awaiting plans", `
		INSERT INTO plans (session_id, turn_id, version, status)
		SELECT s.id, (SELECT t.id FROM turns t WHERE t.session_id = s.id LIMIT 1), 2, 'awaiting_approval'
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM sessions) s
		WHERE n % 7 = 0`)
	exec("workflow definitions", `
		INSERT INTO workflow_definitions (lane, name, is_built_in, version)
		SELECT 'request', 'facts-' || g, false, 1 FROM generate_series(1, 500) g`)
	exec("workflow step definitions", `
		INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template)
		SELECT id, 1, 'agent', '{{prompt}}' FROM workflow_definitions WHERE name LIKE 'facts-%'`)
	exec("workflow runs", `
		INSERT INTO workflow_runs (session_id, lane, workflow_definition_id, definition_version, status, created_at, updated_at)
		SELECT s.id, 'request', d.id, 1,
		       CASE WHEN s.n % 5 = 0 THEN 'needs_review'::workflow_run_status ELSE 'completed'::workflow_run_status END,
		       now() - interval '2 hours', now() - interval '90 minutes'
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM sessions) s
		JOIN (SELECT id, row_number() OVER (ORDER BY id) - 1 AS k FROM workflow_definitions WHERE name LIKE 'facts-%') d ON d.k = s.n % 500`)
	exec("workflow step runs", `
		INSERT INTO workflow_step_runs (workflow_run_id, step_definition_id, turn_id, status, created_at, updated_at)
		SELECT r.id, sd.id, (SELECT t.id FROM turns t WHERE t.session_id = r.session_id ORDER BY t.created_at LIMIT 1),
		       CASE WHEN r.n % 6 = 0 THEN 'awaiting_decision'::workflow_step_run_status ELSE 'completed'::workflow_step_run_status END,
		       now() - interval '2 hours', now() - interval '2 hours'
		FROM (SELECT id, session_id, workflow_definition_id, row_number() OVER (ORDER BY id) AS n FROM workflow_runs) r
		JOIN workflow_step_definitions sd ON sd.workflow_definition_id = r.workflow_definition_id`)
	exec("pull request claims", `
		INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id)
		SELECT 'acme/facts-' || (n % 400), n, id
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM sessions) s`)
	exec("repository settings", `
		INSERT INTO repo_settings (repo_full_name, auto_retrigger_review_enabled)
		SELECT 'acme/facts-' || g, g % 2 = 0 FROM generate_series(0, 399) g`)
	exec("revocations", `
		INSERT INTO repo_entitlement_revocations (repo_full_name, reason)
		SELECT 'acme/facts-' || g, 'plan test' FROM generate_series(0, 399, 2) g`)
	exec("release checks pending", `
		INSERT INTO release_manifest_pending (session_id, owner, repo, pr_number, base_ref, head_ref)
		SELECT id, 'acme', 'facts', n, 'main', 'release'
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM sessions) s WHERE n % 10 = 0`)
	exec("release checks running", `
		INSERT INTO release_manifest_checks_running (pending_id, session_id)
		SELECT gen_random_uuid(), id
		FROM (SELECT id, row_number() OVER (ORDER BY id) AS n FROM sessions) s WHERE n % 10 = 5`)
	exec("held advances", `
		INSERT INTO workflow_advance_holds (workflow_run_id, step_run_id, session_id, held_at)
		SELECT r.id, sr.id, r.session_id, now()
		FROM (SELECT id, session_id, row_number() OVER (ORDER BY id) AS n FROM workflow_runs) r
		JOIN workflow_step_runs sr ON sr.workflow_run_id = r.id
		WHERE r.n % 10 = 3`)
	exec("analyze", `ANALYZE`)

	rows, err := pool.Query(ctx, `SELECT id FROM sessions ORDER BY id OFFSET 1000 LIMIT $1`, factsListPlanPage)
	if err != nil {
		t.Fatalf("pick the page: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	if err != nil {
		t.Fatalf("pick the page: %v", err)
	}
	if len(ids) != factsListPlanPage {
		t.Fatalf("picked %d sessions, want %d", len(ids), factsListPlanPage)
	}
	literals := make([]string, len(ids))
	for i, id := range ids {
		literals[i] = fmt.Sprintf("'%s'::uuid", id.String())
	}
	args := fmt.Sprintf("%d, ARRAY[%s]", sessionactor.ReviewAutoRetriggerBudget, strings.Join(literals, ", "))

	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(mode, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			sessions := narvipg.NewSessionStore(nil).WithTx(tx)
			// Eight runs, so pgx's statement cache prepares the statement
			// on this connection and crosses Postgres's five custom plans.
			for i := 0; i < 8; i++ {
				facts, err := sessions.ActivityFactsFor(ctx, ids, sessionactor.ReviewAutoRetriggerBudget)
				if err != nil {
					t.Fatalf("ActivityFactsFor: %v", err)
				}
				if len(facts) != factsListPlanPage {
					t.Fatalf("ActivityFactsFor read %d rows, want one per session named, %d", len(facts), factsListPlanPage)
				}
			}
			if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = "+mode); err != nil {
				t.Fatalf("set plan_cache_mode: %v", err)
			}
			plan := explainPlan(ctx, t, tx, "GetSessionActivityFacts", args)
			scans, buffers, err := planScans(plan, "")
			if err != nil {
				t.Fatalf("read the plan: %v\n%s", err, plan)
			}
			var lines []string
			for _, s := range scans {
				lines = append(lines, s.String())
				if s.Node != "Seq Scan" {
					continue
				}
				if slices.Contains(factsLookupRelations, s.Relation) {
					t.Errorf("%s scans %s whole, a lookup's relation: %s", mode, s.Relation, s)
				} else if s.Buffers > float64(factsProbeBuffers*len(ids)) {
					t.Errorf("%s scans %s whole for more than probing it once per session named would read (%d buffers): %s", mode, s.Relation, factsProbeBuffers*len(ids), s)
				}
			}
			var singles float64
			for _, id := range ids {
				oneScans, one, err := planScans(explainPlan(ctx, t, tx, "GetSessionActivityFacts", fmt.Sprintf("%d, ARRAY['%s'::uuid]", sessionactor.ReviewAutoRetriggerBudget, id.String())), "")
				if err != nil {
					t.Fatalf("read a one-session plan: %v", err)
				}
				for _, s := range oneScans {
					if s.Node == "Seq Scan" && (s.Relation == "sessions" || slices.Contains(factsLookupRelations, s.Relation)) {
						t.Fatalf("%s: the read of session %s alone scans %s whole: %s", mode, id.String(), s.Relation, s)
					}
				}
				singles += one
			}
			if buffers > singles {
				t.Errorf("%s: the 200 sessions' facts read %.0f buffers in one statement, over the %.0f their 200 one-session reads do", mode, buffers, singles)
			}
			t.Logf("%s, %d ids, %.0f buffers (their %d one-session reads: %.0f):\n%s", mode, len(ids), buffers, len(ids), singles, strings.Join(lines, "\n"))
		})
	}
}

// TestSessionActivityFactsFor_OneRowPerSessionNamed: the read over a list
// of ids returns one row per session that exists, each the very row the
// one-session read returns for it (but for observed_at, each statement's
// own instant), none for an id no session has, and none for an empty list.
func TestSessionActivityFactsFor_OneRowPerSessionNamed(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)

	idle := createTestSession(ctx, t, pool)
	busy := createTestSession(ctx, t, pool)
	ended := createTestSession(ctx, t, pool)
	for _, tc := range []struct {
		session pgtype.UUID
		status  sqlcgen.TurnStatus
	}{{busy, sqlcgen.TurnStatusPending}, {busy, sqlcgen.TurnStatusProcessing}, {ended, sqlcgen.TurnStatusFailed}} {
		if _, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: tc.session, Status: tc.status}); err != nil {
			t.Fatalf("create %s turn: %v", tc.status, err)
		}
	}
	unknown := pgtype.UUID{Bytes: [16]byte{0xde, 0xad}, Valid: true}

	rows, err := sessions.ActivityFactsFor(ctx, []pgtype.UUID{ended, unknown, idle, busy}, sessionactor.ReviewAutoRetriggerBudget)
	if err != nil {
		t.Fatalf("ActivityFactsFor: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("read %d rows, want one per session that exists, 3", len(rows))
	}
	for _, row := range rows {
		one, err := sessions.ActivityFacts(ctx, row.SessionID, sessionactor.ReviewAutoRetriggerBudget)
		if err != nil {
			t.Fatalf("ActivityFacts(%s): %v", row.SessionID.String(), err)
		}
		row.ObservedAt, one.ObservedAt = pgtype.Timestamptz{}, pgtype.Timestamptz{}
		if !reflect.DeepEqual(row, one) {
			t.Errorf("session %s: the list's row %+v, the one-session read's %+v", row.SessionID.String(), row, one)
		}
	}

	none, err := sessions.ActivityFactsFor(ctx, []pgtype.UUID{}, sessionactor.ReviewAutoRetriggerBudget)
	if err != nil || len(none) != 0 {
		t.Fatalf("ActivityFactsFor(no id) = %d rows, %v; want none", len(none), err)
	}
}
