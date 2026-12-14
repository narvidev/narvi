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

// This file runs 000195 and 000196 through golang-migrate against real
// Postgres, each case in a database of its own migrated to the version
// before them first. 000195 adds sandboxes.counter_review_pin,
// counter_reviewer_model and counter_review_pin_gen; 000196 adds
// review_verdicts.counter_review_pin and counter_reviewer_model (technical
// plan §45.2, docs/DECISIONS.md decision 19). All nullable, no default, no
// backfill.
//
// It pins what the files' "Locks", "Rolling deploy" and "Rolling back"
// sections say: the columns and that no row is backfilled; the previous
// binary's own statements, copied below verbatim from the sqlc output it
// was built with; that each file's first statement takes ACCESS EXCLUSIVE
// on its one table, on a re-run over the columns too; that the two tables,
// locked in both orders by the control plane while the files run, make no
// deadlock with them -- where one file holding ACCESS EXCLUSIVE on either
// table while it waits for the other would close a cycle with one of the
// orders; the downs and `migrate force 194`.

const (
	sandboxCounterReviewPinMigration = 195
	verdictCounterReviewPinMigration = 196
)

// The previous binary's statements, as its sqlc output sent them.
const (
	pre195SandboxColumns = "id, session_id, gen, status, last_seen_at, created_at, updated_at, token_hash, provider_id, spawn_failure_count, last_spawn_failure_at, snapshot_id, pending_snapshot_message_id, pre_suspect_status, snapshot_suppressed_in_shadow, pending_push_suppressed_in_shadow, pending_push_cancelled, demotion_terminate_requested_at, agent_version, image_digest, image_decision_reason, image_decision_fingerprint, pr_delivery_started_at, boot_evidence_gen, booting_since, booting_since_gen, stop_retire_gen, prompt_receipt_gen, ready_seq, agent_max_frame_bytes, agent_max_frame_bytes_gen, lifetime_deadline_at, lifetime_seconds, lifetime_deadline_gen, review_checkout_gen, snapshot_provenance_id, snapshot_agent_protocol, snapshot_runtime_version, snapshot_minted_at, rotation_gen, rotation_message_id, rotation_started_at, snapshot_started_at, snapshot_start_message_id, heartbeat_ready_seq, heartbeats_since_ready, skip_repo_hooks_gen, skip_repo_hooks_told_gen, snapshot_skipped_repo_hooks_id, snapshot_conversation_id, snapshot_conversation_recorded_id, fresh_lineage_gen, snapshot_recap_owed_id, fresh_lineage_cause, control_plane_push_gen, snapshot_runtime_name, snapshot_runtime_name_recorded_id, ready_runtime_name, ready_runtime_name_gen"

	pre195GetSandbox = `-- name: GetSandbox :one
SELECT ` + pre195SandboxColumns + ` FROM sandboxes
WHERE session_id = $1
`

	// pre195SetSandboxPendingPush is the write a turn's completion makes
	// to the sandbox after it reads whether the attempt posted a verdict.
	pre195SetSandboxPendingPush = `-- name: SetSandboxPendingPush :one
UPDATE sandboxes
SET pending_push_suppressed_in_shadow = $2, pending_push_cancelled = false, updated_at = now()
WHERE session_id = $1
RETURNING ` + pre195SandboxColumns

	pre196GetLatestReviewVerdict = `-- name: GetLatestReviewVerdict :one
SELECT rv.id, rv.repo_full_name, rv.pr_number, rv.head_sha, rv.risk_level, rv.premise, rv.blast_radius, rv.files_changed, rv.tests_coverage, rv.docs_drift, rv.proposed_shippable, rv.shippable, rv.session_id, rv.created_at, rv.digest_summary, rv.digest_arch_decisions, rv.digest_stack_risks, rv.digest_unverified_limits, rv.digest_description_adequacy, rv.digest_adequacy_explanation, rv.digest_proposed_body, rv.review_path, rv.counter_review, rv.fact_check, rv.fact_check_killed, rv.digest_contested_points, rv.suppressed_in_shadow, rv.arch_decision_tags, rv.arch_decision_roots, rv.knowledge_mode, rv.knowledge_influenced, rv.base_ref, rv.base_sha, rv.ancestor_chain, rv.policy_version, rv.attempt_id, rv.additions_fact_check, rv.additions_fact_check_killed, rv.additions_check, rv.reported_risk_level FROM review_verdicts rv
LEFT JOIN turns t ON t.id = rv.attempt_id
WHERE rv.repo_full_name = $1 AND rv.pr_number = $2
ORDER BY COALESCE(t.created_at, rv.created_at) DESC, rv.created_at DESC, rv.id DESC
LIMIT 1
`

	// existsReviewVerdictForAttempt is ExistsReviewVerdictForAttempt, the
	// read a turn's completion and its deadline make of review_verdicts.
	existsReviewVerdictForAttempt = `-- name: ExistsReviewVerdictForAttempt :one
SELECT EXISTS(
    SELECT 1 FROM review_verdicts WHERE attempt_id = $1
) AS verdict_exists
`
)

// counterReviewPinColumns is which of the five columns are there, each
// nullable with no default.
func counterReviewPinColumns(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT table_name || '.' || column_name || ' ' || is_nullable || ' ' || data_type || ' ' || coalesce(column_default, 'no default')
		FROM information_schema.columns
		WHERE (table_name = 'sandboxes' AND column_name IN ('counter_review_pin', 'counter_reviewer_model', 'counter_review_pin_gen'))
		   OR (table_name = 'review_verdicts' AND column_name IN ('counter_review_pin', 'counter_reviewer_model'))
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		got = append(got, c)
	}
	iterErr := rows.Err()
	_ = rows.Close()
	if iterErr != nil {
		t.Fatal(iterErr)
	}
	return strings.Join(got, "; ")
}

const (
	counterReviewPinNone  = ""
	counterReviewPinAt195 = "sandboxes.counter_review_pin YES text no default; sandboxes.counter_review_pin_gen YES integer no default; sandboxes.counter_reviewer_model YES text no default"
	counterReviewPinAt196 = "review_verdicts.counter_review_pin YES text no default; review_verdicts.counter_reviewer_model YES text no default; " + counterReviewPinAt195
)

func assertCounterReviewPinColumns(ctx context.Context, t *testing.T, db *sql.DB, when, want string) {
	t.Helper()
	if got := counterReviewPinColumns(ctx, t, db); got != want {
		t.Fatalf("%s: columns %q, want %q", when, got, want)
	}
}

// seedSandboxAndVerdict writes a session, its sandbox at gen 1 and a
// verdict for acme/widgets#7, as a database the previous binary served
// holds them, and returns the session's id.
func seedSandboxAndVerdict(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	var sessionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('github') RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("seed a session: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sandboxes (session_id, gen, status) VALUES ($1, 1, 'ready')`, sessionID); err != nil {
		t.Fatalf("seed a sandbox: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed,
		tests_coverage, docs_drift, proposed_shippable, shippable, session_id)
		VALUES ('acme/widgets', 7, 'sha-7', 'low', 'ok', '[]'::jsonb, 1, 'adequate', 'none', 'auto', 'auto', $1)`, sessionID); err != nil {
		t.Fatalf("seed a verdict: %v", err)
	}
	return sessionID
}

// counterReviewPinValues is every sandbox's and verdict's five values, NULL
// as "NULL".
func counterReviewPinValues(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	var sandboxes, verdicts string
	if err := db.QueryRowContext(ctx, `SELECT coalesce(string_agg(coalesce(counter_review_pin, 'NULL') || ',' || coalesce(counter_reviewer_model, 'NULL') || ',' || coalesce(counter_review_pin_gen::text, 'NULL'), ';'), '')
		FROM sandboxes`).Scan(&sandboxes); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT coalesce(string_agg(coalesce(counter_review_pin, 'NULL') || ',' || coalesce(counter_reviewer_model, 'NULL'), ';'), '')
		FROM review_verdicts`).Scan(&verdicts); err != nil {
		t.Fatal(err)
	}
	return "sandboxes " + sandboxes + " | verdicts " + verdicts
}

func TestMigration000195_000196(t *testing.T) {
	ctx := context.Background()
	previous := versionBefore(t, sandboxCounterReviewPinMigration)
	if v := versionBefore(t, verdictCounterReviewPinMigration); v != sandboxCounterReviewPinMigration {
		t.Fatalf("the migration before %d is %d, want %d: the two files must run in turn", verdictCounterReviewPinMigration, v, sandboxCounterReviewPinMigration)
	}

	// The columns are added, nullable with no default, and no row is
	// backfilled: a gen and a verdict before the files read "not
	// recorded".
	t.Run("columns_no_backfill", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		assertCounterReviewPinColumns(ctx, t, db, fmt.Sprint("at ", previous), counterReviewPinNone)
		seedSandboxAndVerdict(ctx, t, db)
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(sandboxCounterReviewPinMigration); err != nil {
			t.Fatalf("up to %d: %v", sandboxCounterReviewPinMigration, err)
		}
		assertCounterReviewPinColumns(ctx, t, db, fmt.Sprint("at ", sandboxCounterReviewPinMigration), counterReviewPinAt195)
		if err := m.Migrate(verdictCounterReviewPinMigration); err != nil {
			t.Fatalf("up to %d: %v", verdictCounterReviewPinMigration, err)
		}
		assertCounterReviewPinColumns(ctx, t, db, fmt.Sprint("at ", verdictCounterReviewPinMigration), counterReviewPinAt196)
		if got, want := counterReviewPinValues(ctx, t, db), "sandboxes NULL,NULL,NULL | verdicts NULL,NULL"; got != want {
			t.Fatalf("values %q, want %q", got, want)
		}
		assertCleanVersion(t, connStr, verdictCounterReviewPinMigration)
	})

	// The previous binary, still running during a rolling deploy: its
	// statements name their columns, return the columns they were built
	// for, and write nothing into the new ones.
	t.Run("previous_binary_statements", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		sessionID := seedSandboxAndVerdict(ctx, t, db)
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(verdictCounterReviewPinMigration); err != nil {
			t.Fatalf("up to %d: %v", verdictCounterReviewPinMigration, err)
		}
		sandboxColumns := len(strings.Split(pre195SandboxColumns, ","))
		previousRow(ctx, t, db, sandboxColumns, pre195GetSandbox, sessionID)
		previousRow(ctx, t, db, sandboxColumns, pre195SetSandboxPendingPush, sessionID, false)
		previousRow(ctx, t, db, 40, pre196GetLatestReviewVerdict, "acme/widgets", 7)
		if got, want := counterReviewPinValues(ctx, t, db), "sandboxes NULL,NULL,NULL | verdicts NULL,NULL"; got != want {
			t.Fatalf("values %q after the previous binary's statements, want %q", got, want)
		}
	})

	// Each file's first statement takes ACCESS EXCLUSIVE on its one table,
	// on a fresh database and on a re-run over the columns after `migrate
	// force 194`; neither file names the other's table.
	t.Run("first_statement_takes_access_exclusive", func(t *testing.T) {
		files := []struct {
			name, table, other string
		}{
			{"000195_sandbox_counter_review_pin.up.sql", "sandboxes", "review_verdicts"},
			{"000196_review_verdicts_counter_review_pin.up.sql", "review_verdicts", "sandboxes"},
		}
		for _, f := range files {
			statements := migrationStatements(t, f.name)
			if len(statements) == 0 || !strings.HasPrefix(statements[0], "ALTER TABLE "+f.table+" ADD COLUMN IF NOT EXISTS") {
				t.Fatalf("%s's first statement is %q, want an ADD COLUMN on %s", f.name, statements, f.table)
			}
			for _, s := range statements {
				if !strings.HasPrefix(s, "ALTER TABLE "+f.table+" ") || strings.Contains(s, f.other) {
					t.Fatalf("%s's statement %q is not an ALTER of %s alone: one table per file", f.name, s, f.table)
				}
			}
		}

		for _, rerun := range []bool{false, true} {
			for i, f := range files {
				t.Run(fmt.Sprintf("%s rerun %v", f.table, rerun), func(t *testing.T) {
					connStr, db := migrationTestDatabase(ctx, t, previous)
					if rerun {
						m, mdb := newMigrate(t, connStr)
						if err := m.Migrate(verdictCounterReviewPinMigration); err != nil {
							t.Fatalf("up to %d: %v", verdictCounterReviewPinMigration, err)
						}
						if err := m.Force(int(previous)); err != nil {
							t.Fatalf("force %d: %v", previous, err)
						}
						_ = mdb.Close()
					} else if i == 1 {
						m, mdb := newMigrate(t, connStr)
						if err := m.Migrate(sandboxCounterReviewPinMigration); err != nil {
							t.Fatalf("up to %d: %v", sandboxCounterReviewPinMigration, err)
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
					first := migrationStatements(t, f.name)[0]
					if _, err := mig.ExecContext(ctx, first); err != nil {
						t.Fatalf("%s: %v", first, err)
					}
					if modes := heldModes(ctx, t, db, pid, f.table); !strings.Contains(modes, "AccessExclusiveLock") {
						t.Fatalf("locks held on %s after %q: %q, want ACCESS EXCLUSIVE", f.table, first, modes)
					}
					if modes := heldModes(ctx, t, db, pid, f.other); modes != "" {
						t.Fatalf("locks held on %s after %q: %q, want none", f.other, first, modes)
					}
				})
			}
		}
	})

	// The control plane locks the two tables in both orders while the
	// files run, and each order goes through. A turn's completion reads
	// the sandbox, then whether the attempt posted a verdict, then writes
	// the sandbox; a turn's deadline reads whether the attempt posted a
	// verdict, then the sandbox. Each holds its first lock when the
	// migration starts, waits until the migration waits (read from
	// pg_locks), then takes the rest. One file holding ACCESS EXCLUSIVE on
	// either table while it waits for the other would close a cycle with
	// one of the two (40P01).
	t.Run("both_table_orders_during_the_files", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			first  func(context.Context, *sql.Tx, string) error
			second func(context.Context, *sql.Tx, string) error
		}{
			{
				name: "sandboxes then review_verdicts then sandboxes",
				first: func(ctx context.Context, tx *sql.Tx, sessionID string) error {
					_, err := tx.ExecContext(ctx, pre195GetSandbox, sessionID)
					return err
				},
				second: func(ctx context.Context, tx *sql.Tx, sessionID string) error {
					if _, err := tx.ExecContext(ctx, existsReviewVerdictForAttempt, "00000000-0000-0000-0000-000000000000"); err != nil {
						return err
					}
					_, err := tx.ExecContext(ctx, pre195SetSandboxPendingPush, sessionID, false)
					return err
				},
			},
			{
				name: "review_verdicts then sandboxes",
				first: func(ctx context.Context, tx *sql.Tx, _ string) error {
					_, err := tx.ExecContext(ctx, existsReviewVerdictForAttempt, "00000000-0000-0000-0000-000000000000")
					return err
				},
				second: func(ctx context.Context, tx *sql.Tx, sessionID string) error {
					_, err := tx.ExecContext(ctx, pre195GetSandbox, sessionID)
					return err
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				connStr, db := migrationTestDatabase(ctx, t, previous)
				sessionID := seedSandboxAndVerdict(ctx, t, db)
				tx, _ := beginOnOwnConnection(ctx, t, db)
				if err := tc.first(ctx, tx, sessionID); err != nil {
					t.Fatalf("the first lock: %v", err)
				}
				m, mdb := newMigrate(t, connStr)
				defer func() { _ = mdb.Close() }()
				var migration errgroup.Group
				migration.Go(func() error { return m.Migrate(verdictCounterReviewPinMigration) })
				if !waitForLockWait(ctx, t, db, 0) {
					_ = tx.Rollback()
					t.Fatalf("the migration never waited behind the transaction; migrate = %v", migration.Wait())
				}
				secondCtx, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				secondErr := tc.second(secondCtx, tx, sessionID)
				commitErr := tx.Commit()
				migrationErr := migration.Wait()
				if secondErr != nil || commitErr != nil || migrationErr != nil {
					t.Fatalf("second lock = %v, commit = %v, migrate = %v; want each to go through (SQLSTATE 40P01 is a deadlock)", secondErr, commitErr, migrationErr)
				}
				assertCleanVersion(t, connStr, verdictCounterReviewPinMigration)
			})
		}
	})

	// The downs leave the database as the version before them left it,
	// and each runs again after the recorded version is forced back over
	// it; up again, every record is gone with its column.
	t.Run("downs", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		seedSandboxAndVerdict(ctx, t, db)
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(verdictCounterReviewPinMigration); err != nil {
			t.Fatalf("up to %d: %v", verdictCounterReviewPinMigration, err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE sandboxes SET counter_review_pin = 'same_family', counter_review_pin_gen = gen`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE review_verdicts SET counter_review_pin = 'same_family'`); err != nil {
			t.Fatal(err)
		}
		steps := []struct {
			name string
			run  func() error
			want string
		}{
			{"196 down", func() error { return m.Migrate(sandboxCounterReviewPinMigration) }, counterReviewPinAt195},
			{"196 down a second time, forced back over it", func() error {
				if err := m.Force(verdictCounterReviewPinMigration); err != nil {
					return err
				}
				return m.Migrate(sandboxCounterReviewPinMigration)
			}, counterReviewPinAt195},
			{"195 down", func() error { return m.Migrate(previous) }, counterReviewPinNone},
			{"195 down a second time, forced back over it", func() error {
				if err := m.Force(sandboxCounterReviewPinMigration); err != nil {
					return err
				}
				return m.Migrate(previous)
			}, counterReviewPinNone},
			{"up to 196 again", func() error { return m.Migrate(verdictCounterReviewPinMigration) }, counterReviewPinAt196},
		}
		for _, step := range steps {
			if err := step.run(); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			assertCounterReviewPinColumns(ctx, t, db, "after "+step.name, step.want)
		}
		if got, want := counterReviewPinValues(ctx, t, db), "sandboxes NULL,NULL,NULL | verdicts NULL,NULL"; got != want {
			t.Fatalf("values %q up again, want %q", got, want)
		}
		assertCleanVersion(t, connStr, verdictCounterReviewPinMigration)
	})

	// Rolling back: the previous binary cannot boot on 195 or 196; after
	// `migrate force 194` it boots and its statements work over the columns
	// left; this release's migrations then run again and keep every value.
	t.Run("rollback_force_194", func(t *testing.T) {
		for _, from := range []uint{sandboxCounterReviewPinMigration, verdictCounterReviewPinMigration} {
			t.Run(fmt.Sprint("from ", from), func(t *testing.T) {
				connStr, db := migrationTestDatabase(ctx, t, previous)
				sessionID := seedSandboxAndVerdict(ctx, t, db)
				m, mdb := newMigrate(t, connStr)
				defer func() { _ = mdb.Close() }()
				if err := m.Migrate(from); err != nil {
					t.Fatalf("up to %d: %v", from, err)
				}
				if _, err := db.ExecContext(ctx, `UPDATE sandboxes SET counter_review_pin = 'opposed', counter_reviewer_model = 'openai/gpt-5.6-fast', counter_review_pin_gen = gen`); err != nil {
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
				previousRow(ctx, t, db, len(strings.Split(pre195SandboxColumns, ",")), pre195SetSandboxPendingPush, sessionID, false)

				again, adb := newMigrate(t, connStr)
				defer func() { _ = adb.Close() }()
				if err := again.Migrate(verdictCounterReviewPinMigration); err != nil {
					t.Fatalf("this release's migrations after the rollback = %v, want them applied again", err)
				}
				assertCleanVersion(t, connStr, verdictCounterReviewPinMigration)
				assertCounterReviewPinColumns(ctx, t, db, "after the migrations ran again", counterReviewPinAt196)
				if got, want := counterReviewPinValues(ctx, t, db), "sandboxes opposed,openai/gpt-5.6-fast,1 | verdicts NULL,NULL"; got != want {
					t.Fatalf("values %q after the migrations ran again, want %q", got, want)
				}
			})
		}
	})
}
