//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

// This file runs the added_model_probes migration through golang-migrate
// against real Postgres, in a database of its own migrated to the version
// before it. The up creates the probe table, sessions.added_model_probe_id
// (its foreign key validated) and sandboxes.models_file_gen; the down
// drops them.
//
// It pins what the migration's header says: the open index lets one
// queued or running probe per model, revision and pin; the previous
// binary cannot boot once it is applied; forcing the version back keeps
// the probes and this release's migration runs again over them; the down
// drops every probe and both columns, and runs again once they are gone.

// addedModelProbesMigration is this migration's version.
const addedModelProbesMigration = 201

func TestMigrationAddedModelProbes_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, addedModelProbesMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	present := func() (table, sessionColumn, sandboxColumn bool) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT to_regclass('added_model_probes') IS NOT NULL,
			EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'sessions' AND column_name = 'added_model_probe_id'),
			EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'sandboxes' AND column_name = 'models_file_gen')`).
			Scan(&table, &sessionColumn, &sandboxColumn); err != nil {
			t.Fatalf("look up the schema: %v", err)
		}
		return table, sessionColumn, sandboxColumn
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM added_model_probes`).Scan(&n); err != nil {
			t.Fatalf("count added_model_probes: %v", err)
		}
		return n
	}

	if table, s, b := present(); table || s || b {
		t.Fatalf("at %d: table %v, sessions column %v, sandboxes column %v; want none", previousVersion, table, s, b)
	}
	var sessionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('web', '[]') RETURNING id`).Scan(&sessionID); err != nil {
		t.Fatalf("insert a session before the up: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(addedModelProbesMigration); err != nil {
		t.Fatalf("up to %d: %v", addedModelProbesMigration, err)
	}
	if table, s, b := present(); !table || !s || !b || count() != 0 {
		t.Fatalf("after the up: table %v, sessions column %v, sandboxes column %v, %d probes; want all three, empty", table, s, b, count())
	}
	var validated bool
	if err := db.QueryRowContext(ctx, `SELECT convalidated FROM pg_constraint WHERE conname = 'sessions_added_model_probe_id_fkey'`).Scan(&validated); err != nil || !validated {
		t.Fatalf("the sessions foreign key validated %v (%v), want validated", validated, err)
	}
	var existing *string
	if err := db.QueryRowContext(ctx, `SELECT added_model_probe_id::text FROM sessions WHERE id = $1`, sessionID).Scan(&existing); err != nil || existing != nil {
		t.Fatalf("an existing session's probe %v (%v), want none", existing, err)
	}

	var userID, modelID string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ('probes-migration@example.com', 'Admin', 'admin') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO added_models (runtime, provider, model_id, declared_efforts, default_effort, context_window,
		price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by)
		VALUES ('pi', 'anthropic', 'claude-next-1', ARRAY['medium'], 'medium', 200000, 2.5, 10, 0, 0, 'https://github.com/acme/widgets', $1, $1) RETURNING id`, userID).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	queue := func(pin, trigger string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO added_model_probes (added_model_id, revision, queued_for_version, trigger) VALUES ($1, 1, $2, $3)`, modelID, pin, trigger)
		return err
	}
	if err := queue("1.8.0", "added"); err != nil {
		t.Fatalf("queue a probe: %v", err)
	}
	if err := queue("1.8.0", "requested"); err == nil || !strings.Contains(err.Error(), "added_model_probes_one_open_idx") {
		t.Fatalf("a second open probe at the same revision and pin = %v, want the open index to refuse it", err)
	}
	if err := queue("1.9.0", "runtime_changed"); err != nil {
		t.Fatalf("a probe at another pin: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE added_model_probes SET status = 'passed' WHERE queued_for_version = '1.8.0'`); err != nil {
		t.Fatal(err)
	}
	if err := queue("1.8.0", "requested"); err != nil {
		t.Fatalf("a probe at a pin whose last one ended: %v", err)
	}
	for _, bad := range []string{
		`INSERT INTO added_model_probes (added_model_id, revision, queued_for_version, trigger) VALUES ('` + modelID + `', 1, 'p', 'later')`,
		`INSERT INTO added_model_probes (added_model_id, revision, queued_for_version, trigger, status) VALUES ('` + modelID + `', 1, 'p', 'added', 'active')`,
		`INSERT INTO added_model_probes (added_model_id, revision, queued_for_version, trigger) VALUES ('` + modelID + `', 0, 'p', 'added')`,
		`UPDATE sessions SET added_model_probe_id = gen_random_uuid() WHERE id = '` + sessionID + `'`,
	} {
		if _, err := db.ExecContext(ctx, bad); err == nil {
			t.Fatalf("%s succeeded, want a constraint to refuse it", bad)
		}
	}

	// The previous binary cannot boot.
	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(addedModelProbesMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", addedModelProbesMigration, err, addedModelProbesMigration)
	}
	_ = pdb.Close()

	// Rolling back with the probes kept, then deploying this release again.
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	previous, pdb = previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("the previous binary's boot after the force = %v, want no change", err)
	}
	_ = pdb.Close()
	again, adb := newMigrate(t, connStr)
	if err := again.Migrate(addedModelProbesMigration); err != nil {
		t.Fatalf("this release's migration after the rollback = %v, want it applied again", err)
	}
	_ = adb.Close()
	assertCleanVersion(t, connStr, addedModelProbesMigration)
	if n := count(); n != 3 {
		t.Fatalf("after the migration ran again: %d probes, want the three kept", n)
	}

	// Down: the table and both columns go; it runs again once they are
	// gone, and the up after it starts empty.
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if table, s, b := present(); table || s || b {
		t.Fatalf("after the down: table %v, sessions column %v, sandboxes column %v; want none", table, s, b)
	}
	for _, stmt := range []string{
		`ALTER TABLE sandboxes DROP COLUMN IF EXISTS models_file_gen`,
		`ALTER TABLE sessions DROP COLUMN IF EXISTS added_model_probe_id`,
		`DROP TABLE IF EXISTS added_model_probes`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("the down's statement again: %v", err)
		}
	}
	if err := m.Migrate(addedModelProbesMigration); err != nil {
		t.Fatalf("up to %d again: %v", addedModelProbesMigration, err)
	}
	if table, s, b := present(); !table || !s || !b || count() != 0 {
		t.Fatal("after up again: want the table and both columns present, no probe")
	}
}
