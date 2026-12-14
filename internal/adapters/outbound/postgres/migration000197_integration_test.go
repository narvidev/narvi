//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"

	"github.com/narvidev/narvi/migrations"
)

// This file runs the turn_unpriced_steps migration through golang-migrate
// against real Postgres, in a database of its own migrated to the version
// before it (technical plan §25.15). The up makes a step row's cost
// nullable and gives every turn a count of unpriced steps at zero, with no
// backfill; the previous binary's step-cost write and turn creation run
// against both; the down deletes the unpriced step rows, restores the NOT
// NULL and drops the count, and runs again once they are gone. It also
// pins the file's "Rolling back" section: the previous binary cannot boot
// on it, and forcing the version back keeps the record.

// turnUnpricedStepsMigration is this migration's version.
const turnUnpricedStepsMigration = 197

// previousRecordTurnStepCost is the previous binary's RecordTurnStepCost,
// as it sends it: the only statement of it that writes turn_step_costs.
const previousRecordTurnStepCost = `WITH target AS (
    SELECT t.id FROM turns AS t WHERE t.session_id = $1 AND t.status = 'processing'
), claimed AS (
    INSERT INTO turn_step_costs (session_id, turn_id, step_id, cost_usd)
    SELECT $1, target.id, $2, $3 FROM target
    ON CONFLICT (session_id, step_id) DO NOTHING
    RETURNING turn_id, cost_usd
)
UPDATE turns
SET cost_usd = COALESCE(turns.cost_usd, 0) + claimed.cost_usd
FROM claimed
WHERE turns.id = claimed.turn_id`

func TestMigrationTurnUnpricedSteps_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, turnUnpricedStepsMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	// shape reads turns.unpriced_steps' type, nullability and default ("" when
	// the column is absent) and whether turn_step_costs.cost_usd is nullable.
	shape := func() (count string, costNullable string) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT
				COALESCE((SELECT data_type || '/' || is_nullable || '/' || column_default FROM information_schema.columns
					WHERE table_name = 'turns' AND column_name = 'unpriced_steps'), ''),
				(SELECT is_nullable FROM information_schema.columns WHERE table_name = 'turn_step_costs' AND column_name = 'cost_usd')`,
		).Scan(&count, &costNullable); err != nil {
			t.Fatalf("read the columns: %v", err)
		}
		return count, costNullable
	}
	var sessionID, turnID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('web', '[]'::jsonb) RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert a session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status) VALUES ($1::uuid, 'processing') RETURNING id::text`, sessionID).Scan(&turnID); err != nil {
		t.Fatalf("insert a turn: %v", err)
	}
	if _, err := db.ExecContext(ctx, previousRecordTurnStepCost, sessionID, "priced-before", "0.50"); err != nil {
		t.Fatalf("the previous binary's step-cost write before the up: %v", err)
	}
	if count, nullable := shape(); count != "" || nullable != "NO" {
		t.Fatalf("at %d: unpriced_steps %q, cost_usd nullable %q; want no column and NOT NULL", previousVersion, count, nullable)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(turnUnpricedStepsMigration); err != nil {
		t.Fatalf("up to %d: %v", turnUnpricedStepsMigration, err)
	}
	if count, nullable := shape(); count != "integer/NO/0" || nullable != "YES" {
		t.Fatalf("after the up: unpriced_steps %q, cost_usd nullable %q; want integer/NO/0 and YES", count, nullable)
	}
	unpriced := func(id string) (n int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT unpriced_steps FROM turns WHERE id = $1::uuid`, id).Scan(&n); err != nil {
			t.Fatalf("read the turn's unpriced_steps: %v", err)
		}
		return n
	}
	if n := unpriced(turnID); n != 0 {
		t.Fatalf("an existing turn reads %d unpriced steps after the up, want 0: nothing is backfilled", n)
	}

	// The previous binary's statements run against the new shape: its
	// step-cost write, with a figure, and its turn creation, which names
	// its columns and so reads zero unpriced steps.
	if _, err := db.ExecContext(ctx, previousRecordTurnStepCost, sessionID, "priced-after", "0.25"); err != nil {
		t.Fatalf("the previous binary's step-cost write after the up: %v", err)
	}
	var created string
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status) VALUES ($1::uuid, 'pending') RETURNING id::text`, sessionID).Scan(&created); err != nil {
		t.Fatalf("the previous binary's turn creation: %v", err)
	}
	if n := unpriced(created); n != 0 {
		t.Fatalf("a turn the previous binary creates reads %d unpriced steps, want 0", n)
	}
	// This release's record of an unpriced step.
	if _, err := db.ExecContext(ctx, `WITH claimed AS (
			INSERT INTO turn_step_costs (session_id, turn_id, step_id, cost_usd) VALUES ($1::uuid, $2::uuid, 'unpriced', NULL) RETURNING turn_id)
		UPDATE turns SET unpriced_steps = turns.unpriced_steps + 1 FROM claimed WHERE turns.id = claimed.turn_id`, sessionID, turnID); err != nil {
		t.Fatalf("record an unpriced step: %v", err)
	}
	record := func() (stepRows, nullRows int, cost string) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM turn_step_costs WHERE turn_id = $1::uuid),
				(SELECT count(*) FROM turn_step_costs WHERE turn_id = $1::uuid AND cost_usd IS NULL),
				(SELECT cost_usd::float8::text FROM turns WHERE id = $1::uuid)`, turnID).Scan(&stepRows, &nullRows, &cost); err != nil {
			t.Fatalf("read the turn's record: %v", err)
		}
		return stepRows, nullRows, cost
	}
	if rows, nulls, cost := record(); rows != 3 || nulls != 1 || cost != "0.75" || unpriced(turnID) != 1 {
		t.Fatalf("after the up and the writes: %d step rows, %d NULL, cost %s, unpriced %d; want 3, 1, 0.75, 1", rows, nulls, cost, unpriced(turnID))
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(turnUnpricedStepsMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", turnUnpricedStepsMigration, err, turnUnpricedStepsMigration)
	}
	_ = pdb.Close()

	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(turnUnpricedStepsMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", turnUnpricedStepsMigration, err)
	}
	if rows, nulls, _ := record(); rows != 3 || nulls != 1 || unpriced(turnID) != 1 {
		t.Fatalf("after the up ran again: %d step rows, %d NULL, unpriced %d; want the record kept, 3, 1, 1", rows, nulls, unpriced(turnID))
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if count, nullable := shape(); count != "" || nullable != "NO" {
		t.Fatalf("after the down: unpriced_steps %q, cost_usd nullable %q; want no column and NOT NULL", count, nullable)
	}
	if rows, nulls, cost := record(); rows != 2 || nulls != 0 || cost != "0.75" {
		t.Fatalf("after the down: %d step rows, %d NULL, cost %s; want the unpriced row deleted and the priced ones and the cost kept: 2, 0, 0.75", rows, nulls, cost)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO turn_step_costs (session_id, turn_id, step_id, cost_usd) VALUES ($1::uuid, $2::uuid, 'null-after-down', NULL)`, sessionID, turnID); err == nil || !strings.Contains(err.Error(), "23502") {
		t.Fatalf("a NULL step cost after the down = %v, want a not-null violation (23502)", err)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_turn_unpriced_steps.down.sql", turnUnpricedStepsMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once its changes are gone: %v", err)
	}
	if err := m.Migrate(turnUnpricedStepsMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", turnUnpricedStepsMigration, err)
	}
	if n := unpriced(turnID); n != 0 {
		t.Fatalf("the turn's unpriced_steps after a down and an up = %d, want 0", n)
	}
}
