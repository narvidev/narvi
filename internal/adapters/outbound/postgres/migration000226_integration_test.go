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

// reviewDispatchRecordMigration is turns_review_dispatch_record's version.
const reviewDispatchRecordMigration = 226

// TestMigrationTurnsReviewDispatchRecord_UpAndDown runs the migration
// through golang-migrate against real Postgres, in a database of its own
// migrated to the version before it: a turn that exists before it, and one
// the previous binary inserts and dispatches after it, record nothing; the
// previous binary cannot boot on it; running the up again keeps the values;
// the down drops the four columns, guarded, keeping the turns.
func TestMigrationTurnsReviewDispatchRecord_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, reviewDispatchRecordMigration)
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
	dispatch := `INSERT INTO turns (session_id, status, prompt, dispatched_sandbox_gen) VALUES ($1::uuid, 'completed', 'review', 1)`
	exec("insert the existing turn", dispatch, sessionID)

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(reviewDispatchRecordMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	exec("the previous binary's turn", dispatch, sessionID)
	count := func(where string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM turns WHERE session_id = $1::uuid AND `+where, sessionID).Scan(&n); err != nil {
			t.Fatalf("count the turns with %s: %v", where, err)
		}
		return n
	}
	if n := count(`num_nulls(counter_review_pin, counter_reviewer_model, counter_review_gen, review_prompt_facts) = 4`); n != 2 {
		t.Errorf("%d of the 2 turns record nothing; want both", n)
	}
	recorded := `(counter_review_pin, counter_reviewer_model, counter_review_gen, review_prompt_facts) = ('opposed', 'openai/gpt-5.6-fast', 1, '{"severityRubric": 2}'::jsonb)`
	exec("record", `UPDATE turns SET counter_review_pin = 'opposed', counter_reviewer_model = 'openai/gpt-5.6-fast', counter_review_gen = 1, review_prompt_facts = '{"severityRubric": 2}'`)

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(reviewDispatchRecordMigration)) {
		t.Fatalf("the previous binary's boot = %v, want a refusal naming %d", err, reviewDispatchRecordMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(reviewDispatchRecordMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if n := count(recorded); n != 2 {
		t.Errorf("running the up again kept %d of 2 records", n)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down: %v", err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'turns'
		AND column_name IN ('counter_review_pin', 'counter_reviewer_model', 'counter_review_gen', 'review_prompt_facts')`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if n := count("prompt = 'review'"); columns != 0 || n != 2 {
		t.Errorf("after the down, %d of the columns remain and %d turns; want 0 and 2", columns, n)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_turns_review_dispatch_record.down.sql", reviewDispatchRecordMigration))
	if err != nil {
		t.Fatal(err)
	}
	exec("the down, run again once the columns are gone", string(down))
	if err := m.Migrate(reviewDispatchRecordMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
