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

// This file runs the added_models migration through golang-migrate against
// real Postgres, in a database of its own migrated to the version before
// it. The up creates the table of models added in Settings (technical plan
// §45.3), empty; the down drops it.
//
// It pins what the migration's "Rolling back" section says: the previous
// binary cannot boot once it is applied; forcing the version back keeps
// the rows, and this release's migration runs again over them; the down
// drops them, every added model with them, and runs again once they are
// gone. The table's CHECKs are pinned on the migrated schema by
// addedmodel_store_integration_test.go.

// addedModelsMigration is this migration's version.
const addedModelsMigration = 200

func TestMigrationAddedModels_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, addedModelsMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	hasTable := func() bool {
		t.Helper()
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass('added_models') IS NOT NULL`).Scan(&exists); err != nil {
			t.Fatalf("look up the table: %v", err)
		}
		return exists
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM added_models`).Scan(&n); err != nil {
			t.Fatalf("count added_models: %v", err)
		}
		return n
	}

	if hasTable() {
		t.Fatalf("added_models exists at %d, want it absent", previousVersion)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(addedModelsMigration); err != nil {
		t.Fatalf("up to %d: %v", addedModelsMigration, err)
	}
	if !hasTable() || count() != 0 {
		t.Fatalf("after the up: table %v, want it present and empty: no model is added until an administrator adds one", hasTable())
	}

	var userID string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ('added-models-migration@example.com', 'Admin', 'admin') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	insert := func(modelID string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO added_models (runtime, provider, model_id, declared_efforts, default_effort, context_window,
			price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by)
			VALUES ('pi', 'anthropic', $1, ARRAY['medium'], 'medium', 200000, 2.5, 10, 0, 0, 'https://github.com/acme/widgets', $2, $2)`, modelID, userID)
		return err
	}
	for _, id := range []string{"claude-next-1", "claude-next-2"} {
		if err := insert(id); err != nil {
			t.Fatalf("add %s: %v", id, err)
		}
	}
	var revision int
	var price string
	if err := db.QueryRowContext(ctx, `SELECT revision, price_input::text FROM added_models WHERE model_id = 'claude-next-1'`).Scan(&revision, &price); err != nil || revision != 1 || price != "2.500000" {
		t.Fatalf("a new row reads revision %d, input %q (err %v); want revision 1 and the price at six decimals", revision, price, err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, userID); err == nil {
		t.Fatal("deleting the administrator who set a model's prices succeeded, want the foreign key to keep them on record")
	}

	// The previous binary cannot boot.
	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(addedModelsMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", addedModelsMigration, err, addedModelsMigration)
	}
	_ = pdb.Close()

	// Rolling back with the rows kept, then deploying this release again.
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	previous, pdb = previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("the previous binary's boot after the force = %v, want no change", err)
	}
	_ = pdb.Close()
	again, adb := newMigrate(t, connStr)
	if err := again.Migrate(addedModelsMigration); err != nil {
		t.Fatalf("this release's migration after the rollback = %v, want it applied again", err)
	}
	_ = adb.Close()
	assertCleanVersion(t, connStr, addedModelsMigration)
	if n := count(); n != 2 {
		t.Fatalf("after the migration ran again: %d rows, want the two kept", n)
	}

	// Down: the table goes, every added model with it; it runs again once
	// the table is gone.
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if hasTable() {
		t.Fatal("added_models still exists after the down")
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS added_models`); err != nil {
		t.Fatalf("the down's statement again: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("deleting the administrator once the table is gone: %v", err)
	}
	if err := m.Migrate(addedModelsMigration); err != nil {
		t.Fatalf("up to %d again: %v", addedModelsMigration, err)
	}
	if !hasTable() || count() != 0 {
		t.Fatal("after up again: want the table present and empty")
	}
}
