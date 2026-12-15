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

// This file runs the automation_model_holds migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it. The up adds automations.model_id, NULL on
// every existing automation, and creates the hold table; the down drops
// them.
//
// It pins what the migration's header says: one open hold per automation,
// a later spell a new row; a hold resolves no earlier than it opened; the
// previous binary cannot boot once it is applied; forcing the version
// back keeps the models and the spells and this release's migration runs
// again over them; the down drops the table and the column, and runs
// again once they are gone.

// automationModelHoldsMigration is this migration's version.
const automationModelHoldsMigration = 202

func TestMigrationAutomationModelHolds_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, automationModelHoldsMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	present := func() (table, column bool) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT to_regclass('automation_model_holds') IS NOT NULL,
			EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'automations' AND column_name = 'model_id')`).
			Scan(&table, &column); err != nil {
			t.Fatalf("look up the schema: %v", err)
		}
		return table, column
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM automation_model_holds`).Scan(&n); err != nil {
			t.Fatalf("count automation_model_holds: %v", err)
		}
		return n
	}

	if table, column := present(); table || column {
		t.Fatalf("at %d: table %v, column %v; want neither", previousVersion, table, column)
	}
	var automationID string
	if err := db.QueryRowContext(ctx, `INSERT INTO automations (name, repos, trigger_type, trigger_config, env_vars)
		VALUES ('before the up', '[]', 'manual', '{}', '[]') RETURNING id`).Scan(&automationID); err != nil {
		t.Fatalf("insert an automation before the up: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(automationModelHoldsMigration); err != nil {
		t.Fatalf("up to %d: %v", automationModelHoldsMigration, err)
	}
	if table, column := present(); !table || !column || count() != 0 {
		t.Fatalf("after the up: table %v, column %v, %d holds; want both, empty", table, column, count())
	}
	var model *string
	if err := db.QueryRowContext(ctx, `SELECT model_id FROM automations WHERE id = $1`, automationID).Scan(&model); err != nil || model != nil {
		t.Fatalf("an existing automation's model %v (%v), want none: the runtime's default", model, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE automations SET model_id = 'anthropic/claude-next-1' WHERE id = $1`, automationID); err != nil {
		t.Fatalf("set a model: %v", err)
	}

	open := func() error {
		_, err := db.ExecContext(ctx, `INSERT INTO automation_model_holds (automation_id, model_id, reason, pin) VALUES ($1, 'anthropic/claude-next-1', 'probe_pending', '1.8.0')`, automationID)
		return err
	}
	if err := open(); err != nil {
		t.Fatalf("open a hold: %v", err)
	}
	if err := open(); err == nil || !strings.Contains(err.Error(), "automation_model_holds_one_open_idx") {
		t.Fatalf("a second open hold = %v, want the open index to refuse it", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO automation_model_holds (automation_id, model_id, reason, pin) VALUES ($1, 'anthropic/claude-next-1', 'probe_pending', '1.8.0')
		ON CONFLICT (automation_id) WHERE resolved_at IS NULL DO NOTHING`, automationID); err != nil {
		t.Fatalf("the fan-out's open while one is open = %v, want it a no-op", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE automation_model_holds SET resolved_at = now() WHERE automation_id = $1`, automationID); err != nil {
		t.Fatal(err)
	}
	if err := open(); err != nil {
		t.Fatalf("a later spell's hold: %v", err)
	}
	for _, bad := range []string{
		`INSERT INTO automation_model_holds (automation_id, model_id, reason, pin) VALUES (gen_random_uuid(), 'm', 'r', 'p')`,
		`INSERT INTO automation_model_holds (automation_id, model_id, reason, pin, opened_at, resolved_at) VALUES ('` + automationID + `', 'm', 'r', 'p', now(), now() - interval '1 second')`,
		`INSERT INTO automation_model_holds (automation_id, reason, pin) VALUES ('` + automationID + `', 'r', 'p')`,
	} {
		if _, err := db.ExecContext(ctx, bad); err == nil {
			t.Fatalf("%s succeeded, want a constraint to refuse it", bad)
		}
	}

	// The previous binary cannot boot.
	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(automationModelHoldsMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", automationModelHoldsMigration, err, automationModelHoldsMigration)
	}
	_ = pdb.Close()

	// Rolling back with the models and spells kept, then deploying this
	// release again.
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	previous, pdb = previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("the previous binary's boot after the force = %v, want no change", err)
	}
	_ = pdb.Close()
	again, adb := newMigrate(t, connStr)
	if err := again.Migrate(automationModelHoldsMigration); err != nil {
		t.Fatalf("this release's migration after the rollback = %v, want it applied again", err)
	}
	_ = adb.Close()
	assertCleanVersion(t, connStr, automationModelHoldsMigration)
	if err := db.QueryRowContext(ctx, `SELECT model_id FROM automations WHERE id = $1`, automationID).Scan(&model); err != nil || model == nil || *model != "anthropic/claude-next-1" {
		t.Fatalf("after the migration ran again: model %v (%v), want the one kept", model, err)
	}
	if n := count(); n != 2 {
		t.Fatalf("after the migration ran again: %d holds, want the two kept", n)
	}

	// Down: the table and the column go; it runs again once they are
	// gone, and the up after it starts empty.
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if table, column := present(); table || column {
		t.Fatalf("after the down: table %v, column %v; want neither", table, column)
	}
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS automation_model_holds`,
		`ALTER TABLE automations DROP COLUMN IF EXISTS model_id`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("the down's statement again: %v", err)
		}
	}
	if err := m.Migrate(automationModelHoldsMigration); err != nil {
		t.Fatalf("up to %d again: %v", automationModelHoldsMigration, err)
	}
	if table, column := present(); !table || !column || count() != 0 {
		t.Fatal("after up again: want the table and the column present, no hold")
	}
}
