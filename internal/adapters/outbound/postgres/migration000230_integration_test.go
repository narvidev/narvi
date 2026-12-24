//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/narvidev/narvi/migrations"
)

// turnsReviewModeMigration is turns_review_mode's version.
const turnsReviewModeMigration = 230

// TestMigrationTurnsReviewMode_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it: the turns that exist before it, and those the
// previous binary inserts after it, record no mode, a review attempt or not;
// a mode that disagrees with is_review_attempt is refused, a delta attempt
// among them, and a mode a later release adds is not; the previous binary
// cannot boot on it; running the up again keeps the values; the down,
// guarded, drops the column and its CHECK and keeps the turns.
func TestMigrationTurnsReviewMode_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, turnsReviewModeMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)
	var sessionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('github', '[]'::jsonb) RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	exec := func(what, query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	previousInsert := `INSERT INTO turns (session_id, status, is_review_attempt) VALUES ($1::uuid, 'completed', true), ($1::uuid, 'completed', false)`
	exec("insert the existing turns", previousInsert, sessionID)

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(turnsReviewModeMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	exec("the previous binary's turns", previousInsert, sessionID)
	count := func(where string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM turns WHERE `+where).Scan(&n); err != nil {
			t.Fatalf("count the turns with %s: %v", where, err)
		}
		return n
	}
	if n := count(`review_mode IS NULL`); n != 4 {
		t.Errorf("%d of the 4 turns record no mode; want all", n)
	}
	for _, tc := range []struct {
		mode    string
		attempt bool
		refused bool
	}{
		{"whole", true, false}, {"whole", false, true},
		{"narrowed", false, false}, {"narrowed", true, true},
		{"delta", false, false}, {"delta", true, true},
		{"a later mode", false, false}, {"a later mode", true, true},
	} {
		_, err := db.ExecContext(ctx, `INSERT INTO turns (session_id, status, is_review_attempt, review_mode) VALUES ($1::uuid, 'completed', $2, $3)`, sessionID, tc.attempt, tc.mode)
		var pgErr *pgconn.PgError
		if refused := errors.As(err, &pgErr) && pgErr.ConstraintName == "turns_review_mode_attempt"; refused != tc.refused || (err != nil && !refused) {
			t.Errorf("a turn of mode %q, attempt %v: %v; want refused %v", tc.mode, tc.attempt, err, tc.refused)
		}
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(turnsReviewModeMigration)) {
		t.Fatalf("the previous binary's boot = %v, want a refusal naming %d", err, turnsReviewModeMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(turnsReviewModeMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if n := count(`review_mode IS NOT NULL`); n != 4 {
		t.Errorf("running the up again kept %d of 4 modes", n)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down: %v", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'turns' AND column_name = 'review_mode')
		+ (SELECT count(*) FROM pg_constraint WHERE conname = 'turns_review_mode_attempt')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if n := count(`true`); left != 0 || n != 8 {
		t.Errorf("after the down, %d of the column and its CHECK remain and %d turns; want 0 and 8", left, n)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_turns_review_mode.down.sql", turnsReviewModeMigration))
	if err != nil {
		t.Fatal(err)
	}
	exec("the down, run again once the column is gone", string(down))
	if err := m.Migrate(turnsReviewModeMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
