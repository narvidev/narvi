//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/migrations"
)

// This file runs 000191 and 000192 through golang-migrate against real
// Postgres, each case in a database of its own migrated to the version
// before them first. Together they make sessions.agent_runtime NOT NULL
// (technical plan §45.3, docs/DECISIONS.md): 000191 sets the default
// 'opencode', adds a NOT VALID CHECK and backfills 'opencode' under the
// lock its first ALTER took; 000192 validates the CHECK, sets NOT NULL and
// drops the CHECK.
//
// It pins what the files' "Rolling deploy" and "Rolling back" sections say
// of the two binaries that can run beside them -- the previous one (000190),
// whose insert names a runtime, and one older than 000190, whose insert
// names none -- with their own statements, copied below verbatim from the
// sqlc output each was built with; the downs; and the lock profiles: an
// actor's row lock on a session 000191 backfills makes no deadlock with
// it, and no read or write of sessions waits while 000192 validates.

const (
	sessionRuntimeBackfillMigration = 191
	sessionRuntimeNotNullMigration  = 192
)

// The previous binary's (000190's) statements, as its sqlc output sent
// them. A binary older than 000190 sends pre190CreateSession
// (migration000190_integration_test.go).
const (
	pre191SessionColumns = pre190SessionColumns + ", agent_runtime"

	// pre191CreateSession is CreateSession ($1 title, $2 spawn source, $3
	// creator, $4 repos, ... $13 request digest, $14 agent runtime).
	pre191CreateSession = `-- name: CreateSession :one

INSERT INTO sessions (title, spawn_source, created_by, repos, environment_id, provenance_tag, build_model_id, build_effort, parent_session_id, spawn_depth, epistemic_check_enabled, create_idempotency_key, create_request_sha256, agent_runtime)
VALUES ($1, $2, $3, COALESCE($4, '[]'::jsonb), $5, $6, $7, $8, $9, COALESCE($10, 0), $11, $12, $13, $14)
RETURNING ` + pre191SessionColumns
)

// actorEpochForUpdate is GetSessionActorEpochForUpdate, copied verbatim
// from queries/sessions.sql: the statement every transactional write of a
// session actor starts with.
const actorEpochForUpdate = `SELECT actor_epoch FROM sessions
WHERE id = $1
FOR UPDATE`

// The shapes of sessions.agent_runtime agentRuntimeShape reads at each
// version.
const (
	shapeAt190 = `nullable YES, default "", no check`
	shapeAt191 = `nullable YES, default "'opencode'::text", not valid check`
	shapeAt192 = `nullable NO, default "'opencode'::text", no check`
)

// agentRuntimeShape reads sessions.agent_runtime's nullability and default,
// and whether 000191's CHECK is there and validated.
func agentRuntimeShape(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	var nullable, def string
	if err := db.QueryRowContext(ctx, `SELECT is_nullable, coalesce(column_default, '') FROM information_schema.columns
		WHERE table_name = 'sessions' AND column_name = 'agent_runtime'`).Scan(&nullable, &def); err != nil {
		t.Fatalf("read sessions.agent_runtime: %v", err)
	}
	check := "no check"
	var valid bool
	err := db.QueryRowContext(ctx, `SELECT convalidated FROM pg_constraint
		WHERE conrelid = 'sessions'::regclass AND conname = 'sessions_agent_runtime_not_null'`).Scan(&valid)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		t.Fatalf("read sessions_agent_runtime_not_null: %v", err)
	case valid:
		check = "valid check"
	default:
		check = "not valid check"
	}
	return fmt.Sprintf("nullable %s, default %q, %s", nullable, def, check)
}

// sessionRuntimes reads every session's runtime by title, "NULL" for none.
func sessionRuntimes(ctx context.Context, t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT title, coalesce(agent_runtime, 'NULL') FROM sessions`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var title, runtime string
		if err := rows.Scan(&title, &runtime); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		got[title] = runtime
	}
	iterErr := rows.Err()
	_ = rows.Close()
	if iterErr != nil {
		t.Fatal(iterErr)
	}
	return got
}

func assertSessionRuntimes(ctx context.Context, t *testing.T, db *sql.DB, when string, want map[string]string) {
	t.Helper()
	got := sessionRuntimes(ctx, t, db)
	if len(got) != len(want) {
		t.Fatalf("%s: sessions %v, want %v", when, got, want)
	}
	for title, runtime := range want {
		if got[title] != runtime {
			t.Fatalf("%s: session %q runs on %q, want %q (all: %v)", when, title, got[title], runtime, got)
		}
	}
}

// olderBinaryInsert runs the insert of a binary older than 000190, which
// names no runtime.
func olderBinaryInsert(ctx context.Context, t *testing.T, db *sql.DB, title string) {
	t.Helper()
	previousRow(ctx, t, db, len(strings.Split(pre190SessionColumns, ",")), pre190CreateSession, title, "web", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
}

// previousBinaryInsert runs the previous binary's insert, which names
// runtime.
func previousBinaryInsert(ctx context.Context, t *testing.T, db *sql.DB, title string, runtime any) {
	t.Helper()
	previousRow(ctx, t, db, len(strings.Split(pre191SessionColumns, ",")), pre191CreateSession, title, "web", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, runtime)
}

// sqlState is err's SQLSTATE, "" when it carries none.
func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// migrationStatements is the named embedded migration's statements, in
// order: its comment lines dropped, split on semicolons (none of these
// files has one inside a statement).
func migrationStatements(t *testing.T, name string) []string {
	t.Helper()
	data, err := fs.ReadFile(migrations.FS, name)
	if err != nil {
		t.Fatal(err)
	}
	var code strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			code.WriteString(line + "\n")
		}
	}
	var statements []string
	for _, s := range strings.Split(code.String(), ";") {
		if s = strings.TrimSpace(s); s != "" {
			statements = append(statements, s)
		}
	}
	return statements
}

// waitForLockWait polls pg_locks until a backend of db's database waits
// for a lock: the backend pid, or any when pid is 0. It reports false
// after 20 seconds.
func waitForLockWait(ctx context.Context, t *testing.T, db *sql.DB, pid int) bool {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
			WHERE NOT l.granted AND a.datname = current_database() AND ($1::int = 0 OR l.pid = $1::int))`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		if waiting {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// beginOnOwnConnection opens a transaction on a connection of its own, and
// returns it with its backend's pid.
func beginOnOwnConnection(ctx context.Context, t *testing.T, db *sql.DB) (*sql.Tx, int) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	var pid int
	if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// withLockTimeout is connStr with a lock_timeout of two seconds on every
// connection it opens, so a statement that waits for a lock fails
// (SQLSTATE 55P03) rather than hangs.
func withLockTimeout(t *testing.T, connStr string) string {
	t.Helper()
	u, err := url.Parse(connStr)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("lock_timeout", "2s")
	u.RawQuery = q.Encode()
	return u.String()
}

func TestMigration000191_000192(t *testing.T) {
	ctx := context.Background()
	previous := versionBefore(t, sessionRuntimeBackfillMigration)
	if v := versionBefore(t, sessionRuntimeNotNullMigration); v != sessionRuntimeBackfillMigration {
		t.Fatalf("the migration before %d is %d, want %d: the two files must run in turn", sessionRuntimeNotNullMigration, v, sessionRuntimeBackfillMigration)
	}

	// Every session inserted before 000190 has NULL, and is backfilled with
	// opencode by 000191 itself, before 000192 runs; a runtime a session
	// already records is kept.
	t.Run("backfill", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		if got := agentRuntimeShape(ctx, t, db); got != shapeAt190 {
			t.Fatalf("at %d: %s, want %s", previous, got, shapeAt190)
		}
		olderBinaryInsert(ctx, t, db, "before 000190")
		previousBinaryInsert(ctx, t, db, "pi", "pi")
		previousBinaryInsert(ctx, t, db, "opencode", "opencode")
		assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", previous), map[string]string{"before 000190": "NULL", "pi": "pi", "opencode": "opencode"})

		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		if err := m.Migrate(sessionRuntimeBackfillMigration); err != nil {
			t.Fatalf("up to %d: %v", sessionRuntimeBackfillMigration, err)
		}
		if got := agentRuntimeShape(ctx, t, db); got != shapeAt191 {
			t.Fatalf("at %d: %s, want %s", sessionRuntimeBackfillMigration, got, shapeAt191)
		}
		want := map[string]string{"before 000190": "opencode", "pi": "pi", "opencode": "opencode"}
		assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", sessionRuntimeBackfillMigration), want)
		if err := m.Migrate(sessionRuntimeNotNullMigration); err != nil {
			t.Fatalf("up to %d: %v", sessionRuntimeNotNullMigration, err)
		}
		if got := agentRuntimeShape(ctx, t, db); got != shapeAt192 {
			t.Fatalf("at %d: %s, want %s", sessionRuntimeNotNullMigration, got, shapeAt192)
		}
		assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", sessionRuntimeNotNullMigration), want)
		assertCleanVersion(t, connStr, sessionRuntimeNotNullMigration)
	})

	// A binary older than 000190 has an insert open when 000191 starts.
	// 000191's first ALTER waits for it to commit, and its UPDATE, which
	// scans after, writes opencode into the row: 000191 leaves no session
	// NULL, and 000192 applies over it.
	t.Run("older_insert_open_during_000191", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		older, _ := beginOnOwnConnection(ctx, t, db)
		if _, err := older.ExecContext(ctx, pre190CreateSession, "open", "web", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			t.Fatalf("the older binary's insert: %v", err)
		}

		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		var migration errgroup.Group
		migration.Go(func() error { return m.Migrate(sessionRuntimeBackfillMigration) })
		if !waitForLockWait(ctx, t, db, 0) {
			_ = older.Rollback()
			t.Fatalf("000191 never waited behind the older binary's open insert; migrate = %v", migration.Wait())
		}
		if err := older.Commit(); err != nil {
			t.Fatalf("commit the older binary's insert: %v", err)
		}
		if err := migration.Wait(); err != nil {
			t.Fatalf("up to %d with an insert open: %v", sessionRuntimeBackfillMigration, err)
		}
		assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", sessionRuntimeBackfillMigration), map[string]string{"open": "opencode"})
		if err := m.Migrate(sessionRuntimeNotNullMigration); err != nil {
			t.Fatalf("up to %d: %v", sessionRuntimeNotNullMigration, err)
		}
		assertCleanVersion(t, connStr, sessionRuntimeNotNullMigration)
	})

	// Session actors lock sessions created before 000190 while 000191 runs:
	// one holds "second" (its GetSessionActorEpochForUpdate), and once
	// 000191 waits, another asks for "first". 000191 takes its ACCESS
	// EXCLUSIVE lock before its UPDATE locks any row, so the second actor
	// queues behind the file, and the actors and the file all go through.
	// Were the UPDATE first, it would hold "first" and wait for "second",
	// the actor asking for "first" would hold a lock on sessions while it
	// waits for the UPDATE, and the ALTER would wait for that lock: a cycle,
	// in which Postgres aborts the file or the actor (40P01). The order of
	// events is read from pg_locks, and either way the outcome is certain.
	t.Run("actor_row_locks_during_000191", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		olderBinaryInsert(ctx, t, db, "first")
		olderBinaryInsert(ctx, t, db, "second")
		ids := map[string]string{}
		var order []string
		rows, err := db.QueryContext(ctx, `SELECT title, id::text FROM sessions ORDER BY ctid`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var title, id string
			if err := rows.Scan(&title, &id); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			ids[title] = id
			order = append(order, title)
		}
		iterErr := rows.Err()
		_ = rows.Close()
		if iterErr != nil {
			t.Fatal(iterErr)
		}
		if fmt.Sprint(order) != "[first second]" {
			t.Fatalf("sessions in heap order %v, want [first second]: a scan of sessions must meet first before second", order)
		}

		holder, _ := beginOnOwnConnection(ctx, t, db)
		var epoch int64
		if err := holder.QueryRowContext(ctx, actorEpochForUpdate, ids["second"]).Scan(&epoch); err != nil {
			t.Fatalf("the first actor locks second: %v", err)
		}
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		var migration errgroup.Group
		migration.Go(func() error { return m.Migrate(sessionRuntimeBackfillMigration) })
		if !waitForLockWait(ctx, t, db, 0) {
			_ = holder.Rollback()
			t.Fatalf("000191 never waited behind the first actor; migrate = %v", migration.Wait())
		}

		actor, actorPID := beginOnOwnConnection(ctx, t, db)
		actorCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		var actorWrite errgroup.Group
		actorWrite.Go(func() error {
			var actorEpoch int64
			return actor.QueryRowContext(actorCtx, actorEpochForUpdate, ids["first"]).Scan(&actorEpoch)
		})
		waited := waitForLockWait(ctx, t, db, actorPID)
		if err := holder.Commit(); err != nil {
			t.Fatalf("the first actor's commit: %v", err)
		}
		actorErr := actorWrite.Wait()
		_ = actor.Rollback()
		migrationErr := migration.Wait()
		if !waited {
			t.Fatalf("the second actor never waited for first; actor = %v, migrate = %v", actorErr, migrationErr)
		}
		if actorErr != nil || migrationErr != nil {
			t.Fatalf("an actor locking first while 000191 runs: actor = %v, migrate = %v; want both to go through (SQLSTATE 40P01 is a deadlock)", actorErr, migrationErr)
		}
		assertCleanVersion(t, connStr, sessionRuntimeBackfillMigration)
		assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", sessionRuntimeBackfillMigration), map[string]string{"first": "opencode", "second": "opencode"})
	})

	// The previous binary, still running during a rolling deploy, names
	// the runtime on every insert: its sessions record it, at 000191 and
	// at 000192.
	t.Run("previous_binary_insert_records_its_runtime", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		want := map[string]string{}
		for _, version := range []uint{sessionRuntimeBackfillMigration, sessionRuntimeNotNullMigration} {
			if err := m.Migrate(version); err != nil {
				t.Fatalf("up to %d: %v", version, err)
			}
			for _, runtime := range []string{"pi", "opencode"} {
				title := fmt.Sprintf("%s at %d", runtime, version)
				previousBinaryInsert(ctx, t, db, title, runtime)
				want[title] = runtime
			}
			assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", version), want)
		}
	})

	// A binary older than 000190 names no runtime: its insert gets the
	// default, opencode, the runtime it runs, at 000191 and at 000192.
	t.Run("older_insert_gets_opencode", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		want := map[string]string{}
		for _, version := range []uint{sessionRuntimeBackfillMigration, sessionRuntimeNotNullMigration} {
			if err := m.Migrate(version); err != nil {
				t.Fatalf("up to %d: %v", version, err)
			}
			title := fmt.Sprint("older at ", version)
			olderBinaryInsert(ctx, t, db, title)
			want[title] = "opencode"
			assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", version), want)
		}
	})

	// An insert or update writing NULL is refused: by 000191's CHECK
	// (23514), then by NOT NULL (23502).
	t.Run("null_insert_refused", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		previousBinaryInsert(ctx, t, db, "kept", "pi")
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		for _, tc := range []struct {
			version   uint
			wantState string
		}{
			{version: sessionRuntimeBackfillMigration, wantState: "23514"},
			{version: sessionRuntimeNotNullMigration, wantState: "23502"},
		} {
			if err := m.Migrate(tc.version); err != nil {
				t.Fatalf("up to %d: %v", tc.version, err)
			}
			_, err := db.ExecContext(ctx, pre191CreateSession, "null", "web", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			if got := sqlState(err); got != tc.wantState {
				t.Fatalf("at %d: an insert naming NULL = %v (SQLSTATE %q), want SQLSTATE %s", tc.version, err, got, tc.wantState)
			}
			_, err = db.ExecContext(ctx, `UPDATE sessions SET agent_runtime = NULL WHERE title = 'kept'`)
			if got := sqlState(err); got != tc.wantState {
				t.Fatalf("at %d: an update to NULL = %v (SQLSTATE %q), want SQLSTATE %s", tc.version, err, got, tc.wantState)
			}
			assertSessionRuntimes(ctx, t, db, fmt.Sprint("at ", tc.version), map[string]string{"kept": "pi"})
		}
		if got := agentRuntimeShape(ctx, t, db); got != shapeAt192 {
			t.Fatalf("at %d: %s, want %s", sessionRuntimeNotNullMigration, got, shapeAt192)
		}
	})

	// 000192's down leaves the database as 000191 left it, so its up runs
	// again; 000191's down leaves it as 000190 did. Every value stays. Each
	// down runs again after the recorded version is forced back over it.
	t.Run("downs", func(t *testing.T) {
		connStr, db := migrationTestDatabase(ctx, t, previous)
		olderBinaryInsert(ctx, t, db, "before 000190")
		previousBinaryInsert(ctx, t, db, "pi", "pi")
		m, mdb := newMigrate(t, connStr)
		defer func() { _ = mdb.Close() }()
		want := map[string]string{"before 000190": "opencode", "pi": "pi"}
		steps := []struct {
			name   string
			run    func() error
			want   string
			reruns bool
		}{
			{name: "up to 192", run: func() error { return m.Migrate(sessionRuntimeNotNullMigration) }, want: shapeAt192},
			{name: "192 down", run: func() error { return m.Migrate(sessionRuntimeBackfillMigration) }, want: shapeAt191},
			{name: "192 up again over its down", run: func() error { return m.Migrate(sessionRuntimeNotNullMigration) }, want: shapeAt192},
			{name: "192 down again", run: func() error { return m.Migrate(sessionRuntimeBackfillMigration) }, want: shapeAt191},
			{name: "192 down a second time, forced back over it", run: func() error {
				if err := m.Force(sessionRuntimeNotNullMigration); err != nil {
					return err
				}
				return m.Migrate(sessionRuntimeBackfillMigration)
			}, want: shapeAt191},
			{name: "191 down", run: func() error { return m.Migrate(previous) }, want: shapeAt190},
			{name: "191 down a second time, forced back over it", run: func() error {
				if err := m.Force(sessionRuntimeBackfillMigration); err != nil {
					return err
				}
				return m.Migrate(previous)
			}, want: shapeAt190},
			{name: "up to 192 again", run: func() error { return m.Migrate(sessionRuntimeNotNullMigration) }, want: shapeAt192},
		}
		for _, step := range steps {
			if err := step.run(); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			if got := agentRuntimeShape(ctx, t, db); got != step.want {
				t.Fatalf("after %s: %s, want %s", step.name, got, step.want)
			}
			assertSessionRuntimes(ctx, t, db, "after "+step.name, want)
		}
		assertCleanVersion(t, connStr, sessionRuntimeNotNullMigration)
	})

	// Rolling back: the previous binary cannot boot on 191 or 192; after
	// `migrate force 190` it boots, and its insert and an older binary's
	// work over the columns as left; this release's migrations then run
	// again, keeping every value.
	t.Run("rollback_force_190", func(t *testing.T) {
		for _, from := range []uint{sessionRuntimeBackfillMigration, sessionRuntimeNotNullMigration} {
			t.Run(fmt.Sprint("from ", from), func(t *testing.T) {
				connStr, db := migrationTestDatabase(ctx, t, previous)
				previousBinaryInsert(ctx, t, db, "pi", "pi")
				m, mdb := newMigrate(t, connStr)
				defer func() { _ = mdb.Close() }()
				if err := m.Migrate(from); err != nil {
					t.Fatalf("up to %d: %v", from, err)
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
				previousBinaryInsert(ctx, t, db, "pi after the rollback", "pi")
				olderBinaryInsert(ctx, t, db, "older after the rollback")
				want := map[string]string{"pi": "pi", "pi after the rollback": "pi", "older after the rollback": "opencode"}
				assertSessionRuntimes(ctx, t, db, "after the rollback", want)

				again, adb := newMigrate(t, connStr)
				defer func() { _ = adb.Close() }()
				if err := again.Migrate(sessionRuntimeNotNullMigration); err != nil {
					t.Fatalf("this release's migrations after the rollback = %v, want them applied again", err)
				}
				assertCleanVersion(t, connStr, sessionRuntimeNotNullMigration)
				if got := agentRuntimeShape(ctx, t, db); got != shapeAt192 {
					t.Fatalf("after the migrations ran again: %s, want %s", got, shapeAt192)
				}
				assertSessionRuntimes(ctx, t, db, "after the migrations ran again", want)
			})
		}
	})

	// The lock profile of 000192: while it validates, it holds SHARE UPDATE
	// EXCLUSIVE on sessions and nothing stronger, so a read, an insert and
	// an update of sessions on another connection go through at once. Its
	// statements run one by one in a transaction of the test's, which
	// holds each lock it took until it ends. Once SET NOT NULL has run,
	// ACCESS EXCLUSIVE is held and the same read waits (it times out), so
	// the probe can see a wait. The control runs 000191's statements and
	// 000192's up to its VALIDATE in one transaction, as one file would:
	// the read waits through the validation, which is why 000192 is a file
	// of its own.
	t.Run("validate_blocks_no_reader", func(t *testing.T) {
		notNull := migrationStatements(t, "000192_sessions_agent_runtime_not_null.up.sql")
		backfill := migrationStatements(t, "000191_sessions_agent_runtime_backfill.up.sql")
		validate, setNotNull := -1, -1
		for i, s := range notNull {
			switch {
			case strings.HasPrefix(s, "ALTER TABLE sessions VALIDATE CONSTRAINT"):
				validate = i
			case strings.HasPrefix(s, "ALTER TABLE sessions ALTER COLUMN agent_runtime SET NOT NULL"):
				setNotNull = i
			}
		}
		if validate < 0 || setNotNull != validate+1 {
			t.Fatalf("000192's statements %q: want VALIDATE CONSTRAINT then SET NOT NULL", notNull)
		}

		for _, tc := range []struct {
			name       string
			from       uint
			statements []string
			blocked    bool
		}{
			{name: "000192", from: sessionRuntimeBackfillMigration, statements: notNull[:validate+1]},
			{name: "control, one file", from: previous, statements: append(append([]string{}, backfill...), notNull[:validate+1]...), blocked: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				connStr, db := migrationTestDatabase(ctx, t, tc.from)
				previousBinaryInsert(ctx, t, db, "existing", "pi")
				probe, err := sql.Open("pgx", withLockTimeout(t, connStr))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = probe.Close() }()
				// probeSessions reads, inserts into and updates sessions on
				// a connection of its own, and returns the first error.
				probeSessions := func(title string) error {
					var n int
					if err := probe.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n); err != nil {
						return fmt.Errorf("read: %w", err)
					}
					if _, err := probe.ExecContext(ctx, pre191CreateSession, title, "web", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "pi"); err != nil {
						return fmt.Errorf("insert: %w", err)
					}
					if _, err := probe.ExecContext(ctx, `UPDATE sessions SET updated_at = now() WHERE title = 'existing'`); err != nil {
						return fmt.Errorf("update: %w", err)
					}
					return nil
				}
				if err := probeSessions("before"); err != nil {
					t.Fatalf("the probe with no migration running: %v", err)
				}

				migConn, err := db.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = migConn.Close() }()
				mig, err := migConn.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = mig.Rollback() }()
				var pid int
				if err := mig.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				for _, s := range tc.statements {
					if _, err := mig.ExecContext(ctx, s); err != nil {
						t.Fatalf("%s: %v", s, err)
					}
				}
				held := func() string {
					t.Helper()
					var modes string
					if err := db.QueryRowContext(ctx, `SELECT coalesce(string_agg(l.mode, ',' ORDER BY l.mode), '')
						FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
						WHERE c.relname = 'sessions' AND l.pid = $1 AND l.granted`, pid).Scan(&modes); err != nil {
						t.Fatalf("read pg_locks: %v", err)
					}
					return modes
				}

				err = probeSessions("during")
				if !tc.blocked {
					if modes := held(); strings.Contains(modes, "AccessExclusiveLock") || !strings.Contains(modes, "ShareUpdateExclusiveLock") {
						t.Fatalf("locks held on sessions after VALIDATE: %s, want SHARE UPDATE EXCLUSIVE and nothing as strong as ACCESS EXCLUSIVE", modes)
					}
					if err != nil {
						t.Fatalf("a read, insert and update of sessions while 000192 validates: %v, want each to go through", err)
					}
					// The probe sees a wait: once SET NOT NULL has run, the
					// read times out.
					if _, err := mig.ExecContext(ctx, notNull[setNotNull]); err != nil {
						t.Fatalf("%s: %v", notNull[setNotNull], err)
					}
					var n int
					err = probe.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n)
				}
				if got := sqlState(err); got != "55P03" {
					t.Fatalf("a read of sessions while ACCESS EXCLUSIVE is held = %v (SQLSTATE %q), want a lock timeout (55P03)", err, got)
				}
			})
		}
	})
}
