//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"golang.org/x/sync/errgroup"
)

// This file runs 000193 and 000194 through golang-migrate against real
// Postgres, each case in a database of its own migrated to the version
// before them first. 000193 adds automations.agent_runtime, backfills
// 'opencode', sets the default 'opencode' and NOT NULL (technical plan
// §45.3, docs/DECISIONS.md decision 13); 000194 adds
// automation_runs.failure_reason, nullable.
//
// It pins what the files' "Locks", "Rolling deploy" and "Rolling back"
// sections say: the previous binary's own statements, copied below
// verbatim from the sqlc output it was built with; an older insert open
// when 000193 starts; NOT NULL; the downs and `migrate force 192`; that
// 000193's first statement takes ACCESS EXCLUSIVE, on a re-run over the
// column too; that the strike accounting's row locks make no deadlock with
// 000193; and why the two columns are two files -- a statement that locks
// automation_runs then automations, and a transaction that locks an
// automation then reads automation_runs, each go through while the files
// run, where one file holding ACCESS EXCLUSIVE on either table while it
// waits for the other would close a cycle with one of them.

const (
	automationRuntimeMigration = 193
	runFailureReasonMigration  = 194
)

// The previous binary's statements, as its sqlc output sent them.
const (
	pre193AutomationColumns = "id, name, prompt, repos, status, consecutive_failures, created_by, created_at, updated_at, trigger_type, trigger_config, webhook_token_hash, last_cron_fired_at, sandbox_path_scope, sandbox_mock_configured, sandbox_contracts_path, env_vars, last_run_at, last_run_status, artifact_summary, creator_unauthorized_since, session_spend_cap_usd"

	// pre193CreateAutomation is CreateAutomation ($1 name, $2 prompt, $3
	// repos, $4 creator, $5 trigger type, $6 trigger config, $7 webhook
	// token hash, $8 path scope, $9 mock configured, $10 contracts path,
	// $11 env vars).
	pre193CreateAutomation = `-- name: CreateAutomation :one

INSERT INTO automations (
    name, prompt, repos, created_by,
    trigger_type, trigger_config, webhook_token_hash,
    sandbox_path_scope, sandbox_mock_configured, sandbox_contracts_path,
    env_vars
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING ` + pre193AutomationColumns

	pre193LockAutomationForUpdate = `-- name: LockAutomationForUpdate :one
SELECT ` + pre193AutomationColumns + ` FROM automations
WHERE id = $1
FOR UPDATE`

	pre193ApplyFailureStrike = `-- name: ApplyFailureStrike :one
UPDATE automations
SET consecutive_failures = $2,
    status = $3,
    updated_at = now()
WHERE id = $1
RETURNING ` + pre193AutomationColumns

	pre194AutomationRunColumns = "id, invocation_id, automation_id, target, session_id, status, started_at, running_at, completed_at, created_at"

	// pre194CreateAutomationRun is CreateAutomationRun ($1 invocation, $2
	// automation, $3 target, $4 status, $5 session).
	pre194CreateAutomationRun = `-- name: CreateAutomationRun :one

INSERT INTO automation_runs (invocation_id, automation_id, target, session_id, status)
VALUES ($1, $2, $3, $5, $4)
RETURNING ` + pre194AutomationRunColumns

	// listRunHealthForAutomations is ListRunHealthForAutomations, which
	// the spend-cap and runtime writes run after locking the automation.
	listRunHealthForAutomations = `-- name: ListRunHealthForAutomations :many
SELECT
    automation_id,
    count(*) FILTER (WHERE status = 'succeeded') AS succeeded_runs,
    count(*) FILTER (WHERE status IN ('succeeded', 'failed')) AS terminal_runs
FROM automation_runs
WHERE automation_id = ANY($1::uuid[])
  AND status IN ('succeeded', 'failed')
GROUP BY automation_id`

	// getAutomationEnvVarsForSession is GetAutomationEnvVarsForSession,
	// which locks automation_runs, then automations, in one statement.
	getAutomationEnvVarsForSession = `-- name: GetAutomationEnvVarsForSession :one
SELECT automations.env_vars
FROM automation_runs
JOIN automations ON automations.id = automation_runs.automation_id
WHERE automation_runs.session_id = $1
ORDER BY automation_runs.created_at
LIMIT 1`
)

// The shapes of automations.agent_runtime automationRuntimeShape reads.
const (
	automationRuntimeAbsent = "no column"
	automationRuntimeAt193  = `nullable NO, default "'opencode'::text"`
)

// automationRuntimeShape reads automations.agent_runtime's nullability and
// default, and whether automation_runs.failure_reason is there.
func automationRuntimeShape(ctx context.Context, t *testing.T, db *sql.DB) (runtime string, failureReason bool) {
	t.Helper()
	var nullable, def string
	err := db.QueryRowContext(ctx, `SELECT is_nullable, coalesce(column_default, '') FROM information_schema.columns
		WHERE table_name = 'automations' AND column_name = 'agent_runtime'`).Scan(&nullable, &def)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		runtime = automationRuntimeAbsent
	case err != nil:
		t.Fatalf("read automations.agent_runtime: %v", err)
	default:
		runtime = fmt.Sprintf("nullable %s, default %q", nullable, def)
	}
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
		WHERE table_name = 'automation_runs' AND column_name = 'failure_reason' AND is_nullable = 'YES')`).Scan(&failureReason); err != nil {
		t.Fatalf("read automation_runs.failure_reason: %v", err)
	}
	return runtime, failureReason
}

// assertAutomationShape fails unless the two columns read as want.
func assertAutomationShape(ctx context.Context, t *testing.T, db *sql.DB, when, wantRuntime string, wantFailureReason bool) {
	t.Helper()
	runtime, failureReason := automationRuntimeShape(ctx, t, db)
	if runtime != wantRuntime || failureReason != wantFailureReason {
		t.Fatalf("%s: agent_runtime %s, failure_reason there %v; want %s and %v", when, runtime, failureReason, wantRuntime, wantFailureReason)
	}
}

// previousAutomationInsert runs the previous binary's insert of an
// automation named name, and returns its id.
func previousAutomationInsert(ctx context.Context, t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	previousRow(ctx, t, db, len(strings.Split(pre193AutomationColumns, ",")), pre193CreateAutomation,
		name, nil, []byte(`[{"name":"widgets","url":"https://github.com/acme/widgets"}]`), nil, "manual", []byte(`{}`), nil, nil, false, nil, []byte(`[]`))
	return automationID(ctx, t, db, name)
}

// automationID is the id of the automation named name.
func automationID(ctx context.Context, t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var id string
	if err := db.QueryRowContext(ctx, `SELECT id::text FROM automations WHERE name = $1`, name).Scan(&id); err != nil {
		t.Fatalf("read automation %q: %v", name, err)
	}
	return id
}

// automationRuntimes reads every automation's runtime by name.
func automationRuntimes(ctx context.Context, t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT name, coalesce(agent_runtime, 'NULL') FROM automations`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var name, runtime string
		if err := rows.Scan(&name, &runtime); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		got[name] = runtime
	}
	iterErr := rows.Err()
	_ = rows.Close()
	if iterErr != nil {
		t.Fatal(iterErr)
	}
	return got
}

func assertAutomationRuntimes(ctx context.Context, t *testing.T, db *sql.DB, when string, want map[string]string) {
	t.Helper()
	got := automationRuntimes(ctx, t, db)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: automations run on %v, want %v", when, got, want)
	}
}

// heldModes is the lock modes pid holds on table, granted, sorted.
func heldModes(ctx context.Context, t *testing.T, db *sql.DB, pid int, table string) string {
	t.Helper()
	var modes string
	if err := db.QueryRowContext(ctx, `SELECT coalesce(string_agg(l.mode, ',' ORDER BY l.mode), '')
		FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
		WHERE c.relname = $2 AND l.pid = $1 AND l.granted`, pid, table).Scan(&modes); err != nil {
		t.Fatalf("read pg_locks: %v", err)
	}
	return modes
}

func TestMigration000193_000194(t *testing.T) {
	ctx := context.Background()
	previous := versionBefore(t, automationRuntimeMigration)
	if v := versionBefore(t, runFailureReasonMigration); v != automationRuntimeMigration {
		t.Fatalf("the migration before %d is %d, want %d: the two files must run in turn", runFailureReasonMigration, v, automationRuntimeMigration)
	}

	// Every automation already there is backfilled with opencode, the
	// column becomes NOT NULL with the default opencode, and 000194 adds
	// failure_reason, nullable.
	t.Run("backfill_default_not_null", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		assertAutomationShape(ctx, t, db, fmt.Sprint("at ", previous), automationRuntimeAbsent, false)
		previousAutomationInsert(ctx, t, db, "nightly")
		previousAutomationInsert(ctx, t, db, "weekly")

		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(automationRuntimeMigration); err != nil {
			t.Fatalf("up to %d: %v", automationRuntimeMigration, err)
		}
		assertAutomationShape(ctx, t, db, fmt.Sprint("at ", automationRuntimeMigration), automationRuntimeAt193, false)
		assertAutomationRuntimes(ctx, t, db, fmt.Sprint("at ", automationRuntimeMigration), map[string]string{"nightly": "opencode", "weekly": "opencode"})
		if err := m.Migrate(runFailureReasonMigration); err != nil {
			t.Fatalf("up to %d: %v", runFailureReasonMigration, err)
		}
		assertAutomationShape(ctx, t, db, fmt.Sprint("at ", runFailureReasonMigration), automationRuntimeAt193, true)
		assertCleanVersion(t, connStr, runFailureReasonMigration)
	})

	// The previous binary, still running during a rolling deploy: its
	// automation insert names no runtime and gets opencode, its run insert
	// names no reason and records none, and its strike accounting runs --
	// each statement returning the columns it was built for.
	t.Run("previous_binary_statements", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(runFailureReasonMigration); err != nil {
			t.Fatalf("up to %d: %v", runFailureReasonMigration, err)
		}
		id := previousAutomationInsert(ctx, t, db, "during the deploy")
		assertAutomationRuntimes(ctx, t, db, "after the previous binary's insert", map[string]string{"during the deploy": "opencode"})

		var invocationID string
		if err := db.QueryRowContext(ctx, `INSERT INTO automation_invocations (automation_id, targets, total_runs) VALUES ($1, '[]'::jsonb, 1) RETURNING id::text`, id).Scan(&invocationID); err != nil {
			t.Fatalf("seed an invocation: %v", err)
		}
		previousRow(ctx, t, db, len(strings.Split(pre194AutomationRunColumns, ",")), pre194CreateAutomationRun,
			invocationID, id, []byte(`[{"name":"widgets","url":"https://github.com/acme/widgets"}]`), "failed", nil)
		var reasons int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM automation_runs WHERE failure_reason IS NOT NULL`).Scan(&reasons); err != nil || reasons != 0 {
			t.Fatalf("runs with a failure reason = %d (%v), want none from the previous binary", reasons, err)
		}

		tx, _ := beginOnOwnConnection(ctx, t, db)
		if _, err := tx.ExecContext(ctx, pre193LockAutomationForUpdate, id); err != nil {
			t.Fatalf("the previous binary's lock: %v", err)
		}
		if _, err := tx.ExecContext(ctx, pre193ApplyFailureStrike, id, 1, "active"); err != nil {
			t.Fatalf("the previous binary's strike: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})

	// After 000193 no automation can hold NULL: an insert naming NULL and
	// an update to NULL are refused (23502).
	t.Run("null_runtime_refused", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		previousAutomationInsert(ctx, t, db, "kept")
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(automationRuntimeMigration); err != nil {
			t.Fatalf("up to %d: %v", automationRuntimeMigration, err)
		}
		_, err := db.ExecContext(ctx, `INSERT INTO automations (name, repos, agent_runtime) VALUES ('null', '[]'::jsonb, NULL)`)
		if got := sqlState(err); got != "23502" {
			t.Fatalf("an insert naming NULL = %v (SQLSTATE %q), want 23502", err, got)
		}
		_, err = db.ExecContext(ctx, `UPDATE automations SET agent_runtime = NULL WHERE name = 'kept'`)
		if got := sqlState(err); got != "23502" {
			t.Fatalf("an update to NULL = %v (SQLSTATE %q), want 23502", err, got)
		}
		assertAutomationRuntimes(ctx, t, db, "after the refusals", map[string]string{"kept": "opencode"})
	})

	// An older binary has an automation insert open when 000193 starts.
	// The ADD COLUMN waits for it to commit, and the UPDATE, which scans
	// after, writes opencode into it: 000193 leaves no automation NULL.
	t.Run("older_insert_open_during_000193", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		older, _ := beginOnOwnConnection(ctx, t, db)
		if _, err := older.ExecContext(ctx, pre193CreateAutomation, "open", nil, []byte(`[]`), nil, "manual", []byte(`{}`), nil, nil, false, nil, []byte(`[]`)); err != nil {
			t.Fatalf("the older binary's insert: %v", err)
		}
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		var migration errgroup.Group
		migration.Go(func() error { return m.Migrate(automationRuntimeMigration) })
		if !waitForLockWait(ctx, t, db, 0) {
			_ = older.Rollback()
			t.Fatalf("000193 never waited behind the older binary's open insert; migrate = %v", migration.Wait())
		}
		if err := older.Commit(); err != nil {
			t.Fatalf("commit the older binary's insert: %v", err)
		}
		if err := migration.Wait(); err != nil {
			t.Fatalf("up to %d with an insert open: %v", automationRuntimeMigration, err)
		}
		assertAutomationRuntimes(ctx, t, db, fmt.Sprint("at ", automationRuntimeMigration), map[string]string{"open": "opencode"})
		assertCleanVersion(t, connStr, automationRuntimeMigration)
	})

	// 000193's first statement takes ACCESS EXCLUSIVE on automations, so
	// nothing after it waits or upgrades a lock -- on a fresh database,
	// and on a re-run over the column after `migrate force 192`, where the
	// ADD COLUMN adds nothing but still takes the lock first. Its UPDATE
	// comes after it, and neither file names the other's table.
	t.Run("first_statement_takes_access_exclusive", func(t *testing.T) {
		statements := migrationStatements(t, "000193_automations_agent_runtime.up.sql")
		if len(statements) == 0 || !strings.HasPrefix(statements[0], "ALTER TABLE automations ADD COLUMN IF NOT EXISTS agent_runtime") {
			t.Fatalf("000193's first statement is %q, want its ADD COLUMN", statements)
		}
		for i, s := range statements {
			if strings.HasPrefix(s, "UPDATE") && i == 0 {
				t.Fatalf("000193 updates rows before any ALTER: %q", statements)
			}
			if strings.Contains(s, "automation_runs") {
				t.Fatalf("000193's statement %q names automation_runs: one table per file", s)
			}
		}
		for _, s := range migrationStatements(t, "000194_automation_runs_failure_reason.up.sql") {
			if strings.Contains(strings.ReplaceAll(s, "automation_runs", ""), "automations") {
				t.Fatalf("000194's statement %q names automations: one table per file", s)
			}
		}

		for _, rerun := range []bool{false, true} {
			t.Run(fmt.Sprint("rerun ", rerun), func(t *testing.T) {
				connStr, db := migrationTestDatabase(ctx, t, previous)
				previousAutomationInsert(ctx, t, db, "existing")
				if rerun {
					m, mdb := newMigrate(t, connStr)
					if err := m.Migrate(runFailureReasonMigration); err != nil {
						t.Fatalf("up to %d: %v", runFailureReasonMigration, err)
					}
					if err := m.Force(int(previous)); err != nil {
						t.Fatalf("force %d: %v", previous, err)
					}
					_ = mdb.Close()
				}
				conn, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				mig, err := conn.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = mig.Rollback() }()
				var pid int
				if err := mig.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				if _, err := mig.ExecContext(ctx, statements[0]); err != nil {
					t.Fatalf("%s: %v", statements[0], err)
				}
				if modes := heldModes(ctx, t, db, pid, "automations"); !strings.Contains(modes, "AccessExclusiveLock") {
					t.Fatalf("locks held on automations after %q: %q, want ACCESS EXCLUSIVE", statements[0], modes)
				}
			})
		}
	})

	// The strike accounting locks automations while 000193 runs: one
	// transaction holds "second" (LockAutomationForUpdate) when 000193
	// starts, and another asks for "first" once it waits. 000193 takes its
	// ACCESS EXCLUSIVE lock before any row lock, so the second transaction
	// queues behind the file; the first applies its strike (an UPDATE of
	// the row it holds, granted ahead of the queued ALTER) and commits, and
	// the file and the second transaction go through. The order of events
	// is read from pg_locks.
	t.Run("strike_row_locks_during_000193", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		first := previousAutomationInsert(ctx, t, db, "first")
		second := previousAutomationInsert(ctx, t, db, "second")

		holder, _ := beginOnOwnConnection(ctx, t, db)
		if _, err := holder.ExecContext(ctx, pre193LockAutomationForUpdate, second); err != nil {
			t.Fatalf("the first transaction locks second: %v", err)
		}
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		var migration errgroup.Group
		migration.Go(func() error { return m.Migrate(runFailureReasonMigration) })
		if !waitForLockWait(ctx, t, db, 0) {
			_ = holder.Rollback()
			t.Fatalf("000193 never waited behind the first transaction; migrate = %v", migration.Wait())
		}

		other, otherPID := beginOnOwnConnection(ctx, t, db)
		otherCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		var otherLock errgroup.Group
		otherLock.Go(func() error {
			_, err := other.ExecContext(otherCtx, pre193LockAutomationForUpdate, first)
			return err
		})
		waited := waitForLockWait(ctx, t, db, otherPID)
		strikeCtx, cancelStrike := context.WithTimeout(ctx, time.Minute)
		defer cancelStrike()
		_, strikeErr := holder.ExecContext(strikeCtx, pre193ApplyFailureStrike, second, 1, "active")
		if err := holder.Commit(); err != nil {
			t.Fatalf("the first transaction's commit: %v", err)
		}
		otherErr := otherLock.Wait()
		_ = other.Rollback()
		migrationErr := migration.Wait()
		if !waited {
			t.Fatalf("the second transaction never waited for first; lock = %v, migrate = %v", otherErr, migrationErr)
		}
		if strikeErr != nil || otherErr != nil || migrationErr != nil {
			t.Fatalf("strike accounting while 000193 runs: strike = %v, lock = %v, migrate = %v; want each to go through (SQLSTATE 40P01 is a deadlock)", strikeErr, otherErr, migrationErr)
		}
		assertCleanVersion(t, connStr, runFailureReasonMigration)
		assertAutomationRuntimes(ctx, t, db, fmt.Sprint("at ", runFailureReasonMigration), map[string]string{"first": "opencode", "second": "opencode"})
	})

	// The control plane locks the two tables in both orders while the
	// files run, and each order goes through. A statement that locks
	// automation_runs, then automations (GetAutomationEnvVarsForSession,
	// the session guard's read) in a transaction that already read
	// automation_runs; and a transaction that locks an automation, then
	// reads automation_runs (the spend-cap and runtime writes' run
	// health). Each holds its first lock when the migration starts, waits
	// until the migration waits, then takes its second. One file holding
	// ACCESS EXCLUSIVE on either table while it waits for the other would
	// close a cycle with one of the two (40P01).
	t.Run("both_table_orders_during_the_files", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			first  func(context.Context, *sql.Tx, string) error
			second func(context.Context, *sql.Tx, string) error
		}{
			{
				name: "automation_runs then automations",
				first: func(ctx context.Context, tx *sql.Tx, _ string) error {
					_, err := tx.ExecContext(ctx, `SELECT count(*) FROM automation_runs`)
					return err
				},
				second: func(ctx context.Context, tx *sql.Tx, _ string) error {
					_, err := tx.ExecContext(ctx, getAutomationEnvVarsForSession, "00000000-0000-0000-0000-000000000000")
					return err
				},
			},
			{
				name: "an automation then automation_runs",
				first: func(ctx context.Context, tx *sql.Tx, id string) error {
					_, err := tx.ExecContext(ctx, pre193LockAutomationForUpdate, id)
					return err
				},
				second: func(ctx context.Context, tx *sql.Tx, id string) error {
					_, err := tx.ExecContext(ctx, listRunHealthForAutomations, "{"+id+"}")
					return err
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				connStr, db := migrationTestDatabase(ctx, t, previous)
				id := previousAutomationInsert(ctx, t, db, "existing")
				tx, _ := beginOnOwnConnection(ctx, t, db)
				if err := tc.first(ctx, tx, id); err != nil {
					t.Fatalf("the first lock: %v", err)
				}
				m, mdb := newMigrate(t, connStr)
				defer func() { _ = mdb.Close() }()
				var migration errgroup.Group
				migration.Go(func() error { return m.Migrate(runFailureReasonMigration) })
				if !waitForLockWait(ctx, t, db, 0) {
					_ = tx.Rollback()
					t.Fatalf("the migration never waited behind the transaction; migrate = %v", migration.Wait())
				}
				secondCtx, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				secondErr := tc.second(secondCtx, tx, id)
				commitErr := tx.Commit()
				migrationErr := migration.Wait()
				if secondErr != nil || commitErr != nil || migrationErr != nil {
					t.Fatalf("second lock = %v, commit = %v, migrate = %v; want each to go through (SQLSTATE 40P01 is a deadlock)", secondErr, commitErr, migrationErr)
				}
				assertCleanVersion(t, connStr, runFailureReasonMigration)
			})
		}
	})

	// The downs leave the database as the version before them left it,
	// and each runs again after the recorded version is forced back over
	// it; up again, every automation reads opencode, its pin gone with the
	// column.
	t.Run("downs", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		previousAutomationInsert(ctx, t, db, "pinned")
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(runFailureReasonMigration); err != nil {
			t.Fatalf("up to %d: %v", runFailureReasonMigration, err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE automations SET agent_runtime = 'pi'`); err != nil {
			t.Fatal(err)
		}
		steps := []struct {
			name          string
			run           func() error
			runtime       string
			failureReason bool
		}{
			{"194 down", func() error { return m.Migrate(automationRuntimeMigration) }, automationRuntimeAt193, false},
			{"194 down a second time, forced back over it", func() error {
				if err := m.Force(runFailureReasonMigration); err != nil {
					return err
				}
				return m.Migrate(automationRuntimeMigration)
			}, automationRuntimeAt193, false},
			{"193 down", func() error { return m.Migrate(previous) }, automationRuntimeAbsent, false},
			{"193 down a second time, forced back over it", func() error {
				if err := m.Force(automationRuntimeMigration); err != nil {
					return err
				}
				return m.Migrate(previous)
			}, automationRuntimeAbsent, false},
			{"up to 194 again", func() error { return m.Migrate(runFailureReasonMigration) }, automationRuntimeAt193, true},
		}
		for _, step := range steps {
			if err := step.run(); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			assertAutomationShape(ctx, t, db, "after "+step.name, step.runtime, step.failureReason)
		}
		assertAutomationRuntimes(ctx, t, db, "up again", map[string]string{"pinned": "opencode"})
		assertCleanVersion(t, connStr, runFailureReasonMigration)
	})

	// Rolling back: the previous binary cannot boot on 193 or 194; after
	// `migrate force 192` it boots and its insert works over the columns
	// left; this release's migrations then run again and keep every value,
	// a pin and a reason included.
	t.Run("rollback_force_192", func(t *testing.T) {
		for _, from := range []uint{automationRuntimeMigration, runFailureReasonMigration} {
			t.Run(fmt.Sprint("from ", from), func(t *testing.T) {
				connStr, db := migrationTestDatabase(ctx, t, previous)
				m, mdb := newMigrate(t, connStr)
				defer func() { _ = mdb.Close() }()
				if err := m.Migrate(from); err != nil {
					t.Fatalf("up to %d: %v", from, err)
				}
				id := previousAutomationInsert(ctx, t, db, "pinned")
				if _, err := db.ExecContext(ctx, `UPDATE automations SET agent_runtime = 'pi' WHERE id = $1`, id); err != nil {
					t.Fatal(err)
				}
				previousMigrate, pdb := previousBinaryMigrate(t, connStr, int(previous))
				if err := previousMigrate.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(from)) {
					t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", from, err, from)
				}
				_ = pdb.Close()

				if err := m.Force(int(previous)); err != nil {
					t.Fatalf("force %d: %v", previous, err)
				}
				previousMigrate, pdb = previousBinaryMigrate(t, connStr, int(previous))
				if err := previousMigrate.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
					t.Fatalf("the previous binary's boot after force %d = %v, want no change", previous, err)
				}
				_ = pdb.Close()
				previousAutomationInsert(ctx, t, db, "after the rollback")
				want := map[string]string{"pinned": "pi", "after the rollback": "opencode"}
				assertAutomationRuntimes(ctx, t, db, "after the rollback", want)

				again, adb := newMigrate(t, connStr)
				defer func() { _ = adb.Close() }()
				if err := again.Migrate(runFailureReasonMigration); err != nil {
					t.Fatalf("this release's migrations after the rollback = %v, want them applied again", err)
				}
				assertCleanVersion(t, connStr, runFailureReasonMigration)
				assertAutomationShape(ctx, t, db, "after the migrations ran again", automationRuntimeAt193, true)
				assertAutomationRuntimes(ctx, t, db, "after the migrations ran again", want)
			})
		}
	})
}
