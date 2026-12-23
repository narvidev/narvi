//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// sandboxHistoryMigration is the sandbox history's version.
const sandboxHistoryMigration = 223

// TestMigrationSandboxHistory_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§51.5): the statement the previous binary
// supersedes a gen with still runs and leaves no row, so the gen after it
// has no known beginning; the previous binary cannot boot on it; running
// the up again keeps the rows; the down drops the rows whose beginning is
// unknown and both columns, and the up runs again after it.
func TestMigrationSandboxHistory_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, sandboxHistoryMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)
	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(sandboxHistoryMigration); err != nil {
		t.Fatalf("up to %d: %v", sandboxHistoryMigration, err)
	}

	var sessionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id`).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	exec := func(what, query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// archive is this release's own insert, reduced to what the columns take.
	archive := func(gen int, began sql.NullString) {
		t.Helper()
		exec("archive a gen", `INSERT INTO sandbox_history (session_id, gen, status, created_at, last_seen_at, replaced_by)
			VALUES ($1, $2, 'stopped', $3::timestamptz, now(), 'restore')`, sessionID, gen, began)
	}
	count := func(where string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sandbox_history WHERE `+where).Scan(&n); err != nil {
			t.Fatalf("count the history: %v", err)
		}
		return n
	}

	exec("create the sandbox", `INSERT INTO sandboxes (session_id, gen, status) VALUES ($1, 1, 'stopped')`, sessionID)
	exec("the previous binary's claim", `INSERT INTO sandboxes (session_id, gen, status) VALUES ($1, 1, 'spawning')
		ON CONFLICT (session_id) DO UPDATE SET gen = sandboxes.gen + 1, status = 'spawning', last_seen_at = now()`, sessionID)
	if n := count("true"); n != 0 {
		t.Fatalf("%d history rows after the previous binary's claim, want none", n)
	}
	archive(1, sql.NullString{String: "2026-12-01 12:00:00+00", Valid: true})
	archive(3, sql.NullString{})
	if n := count("created_at IS NULL AND replaced_by = 'restore'"); n != 1 {
		t.Fatalf("%d gens with no known beginning, want 1", n)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(sandboxHistoryMigration)) {
		t.Fatalf("the previous binary's boot on version %d: %v, want a refusal naming it", sandboxHistoryMigration, err)
	}
	_ = pdb.Close()

	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(sandboxHistoryMigration); err != nil {
		t.Fatalf("up again over the kept columns: %v", err)
	}
	if n := count("replaced_by = 'restore'"); n != 2 {
		t.Fatalf("%d rows after the second up, want both kept", n)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if n := count("true"); n != 1 {
		t.Fatalf("%d rows after the down, want the one whose beginning is known", n)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_name = 'sandbox_history' AND column_name IN ('replaced_by', 'last_seen_at')`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("%d of the columns left after the down (err %v), want none", columns, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sandbox_history (session_id, gen, status) VALUES ($1, 9, 'stopped')`, sessionID); err == nil {
		t.Fatal("after the down a gen with no beginning was accepted, want created_at NOT NULL again")
	}
	if err := m.Migrate(sandboxHistoryMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
