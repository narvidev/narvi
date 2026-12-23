//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/narvidev/narvi/migrations"
)

// reviewAttemptBundlesMigration is review_attempt_bundles' version.
const reviewAttemptBundlesMigration = 228

// TestMigrationReviewAttemptBundles_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it: a row is a whole bundle or a refusal, never half of
// one, and goes with its turn; the previous binary cannot boot on it;
// running the up again keeps the rows; the down, guarded, drops the table and
// keeps the turns.
func TestMigrationReviewAttemptBundles_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, reviewAttemptBundlesMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)
	exec := func(what, query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const turns = 3
	exec("insert the turns", fmt.Sprintf(`WITH s AS (INSERT INTO sessions (spawn_source, repos) VALUES ('github', '[]'::jsonb) RETURNING id)
		INSERT INTO turns (session_id, status, prompt) SELECT s.id, 'completed', 'review ' || n FROM s, generate_series(1, %d) n`, turns))

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(reviewAttemptBundlesMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	insert := func(prompt, columns, values string) string {
		return fmt.Sprintf(`INSERT INTO review_attempt_bundles (turn_id, %s) SELECT id, %s FROM turns WHERE prompt = '%s'`, columns, values, prompt)
	}
	exec("a bundle", insert("review 1", "envelope, bundle, sha256", `'{"",""}', '{}', 'aa'`))
	exec("a refusal", insert("review 2", "refused, cuts", `'no_head', '{"alreadyAnswered": 1}'`))
	for what, query := range map[string]string{
		"a row that is neither":       insert("review 3", "cuts", `NULL`),
		"a bundle with no digest":     insert("review 3", "envelope, bundle", `'{"",""}', '{}'`),
		"a refusal with its envelope": insert("review 3", "refused, envelope", `'no_head', '{"",""}'`),
		"a second row for a turn":     insert("review 2", "refused", `'no_head'`),
	} {
		if _, err := db.ExecContext(ctx, query); err == nil {
			t.Errorf("%s is accepted", what)
		}
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(reviewAttemptBundlesMigration)) {
		t.Fatalf("the previous binary's boot = %v, want a refusal naming %d", err, reviewAttemptBundlesMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(reviewAttemptBundlesMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if n := count("review_attempt_bundles"); n != 2 {
		t.Errorf("running the up again kept %d of 2 rows", n)
	}
	exec("delete a turn", `DELETE FROM turns WHERE prompt = 'review 1'`)
	if n := count("review_attempt_bundles"); n != 1 {
		t.Errorf("%d rows once a turn is deleted, want its own gone", n)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down: %v", err)
	}
	var gone bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('review_attempt_bundles') IS NULL`).Scan(&gone); err != nil || !gone || count("turns") != turns-1 {
		t.Errorf("after the down, table gone %v (%v), %d turns", gone, err, count("turns"))
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_attempt_bundles.down.sql", reviewAttemptBundlesMigration))
	if err != nil {
		t.Fatal(err)
	}
	exec("the down, run again once the table is gone", string(down))
	if err := m.Migrate(reviewAttemptBundlesMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
