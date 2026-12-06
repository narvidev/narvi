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

// This file runs the step_requires_outcome migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (technical plan §36.2). The up adds a NOT NULL
// boolean defaulting to false to every step definition, the built-ins
// included, with no rewrite of their values; the previous binary's step
// insert, which names its columns, takes the default; the previous binary
// cannot boot on it, and forcing the version back keeps the values; the
// down drops the column, guarded, and runs again once it is gone.

// stepRequiresOutcomeMigration is this migration's version.
const stepRequiresOutcomeMigration = 186

func TestMigrationStepRequiresOutcome_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, stepRequiresOutcomeMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	column := func() string {
		t.Helper()
		var shape string
		err := db.QueryRowContext(ctx, `SELECT data_type || '/' || is_nullable || '/' || COALESCE(column_default, '') FROM information_schema.columns
			WHERE table_name = 'workflow_step_definitions' AND column_name = 'requires_outcome'`).Scan(&shape)
		if err != nil {
			return ""
		}
		return shape
	}
	if got := column(); got != "" {
		t.Fatalf("requires_outcome exists at %d (%s), want none", previousVersion, got)
	}
	var steps int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM workflow_step_definitions sd JOIN workflow_definitions d ON d.id = sd.workflow_definition_id WHERE d.is_built_in`).Scan(&steps); err != nil || steps == 0 {
		t.Fatalf("built-in steps = %d (%v), want the seeded ones", steps, err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(stepRequiresOutcomeMigration); err != nil {
		t.Fatalf("up to %d: %v", stepRequiresOutcomeMigration, err)
	}
	if got, want := column(), "boolean/NO/false"; got != want {
		t.Fatalf("requires_outcome after the up = %q, want %q", got, want)
	}
	var mandated int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM workflow_step_definitions WHERE requires_outcome`).Scan(&mandated); err != nil || mandated != 0 {
		t.Fatalf("steps requiring an outcome after the up = %d (%v), want none: the built-ins stay false", mandated, err)
	}

	// The previous binary's step insert names its columns, and takes the
	// default.
	var defID, stepID string
	if err := db.QueryRowContext(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('request', 'migration-186', false, 1) RETURNING id::text`).Scan(&defID); err != nil {
		t.Fatalf("insert a definition: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template) VALUES ($1::uuid, 1, 'agent', '{{prompt}}') RETURNING id::text`, defID).Scan(&stepID); err != nil {
		t.Fatalf("the previous binary's step insert: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE workflow_step_definitions SET requires_outcome = true WHERE id = $1::uuid`, stepID); err != nil {
		t.Fatalf("mandate the step: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(stepRequiresOutcomeMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", stepRequiresOutcomeMigration, err, stepRequiresOutcomeMigration)
	}
	_ = pdb.Close()

	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(stepRequiresOutcomeMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", stepRequiresOutcomeMigration, err)
	}
	var kept bool
	if err := db.QueryRowContext(ctx, `SELECT requires_outcome FROM workflow_step_definitions WHERE id = $1::uuid`, stepID).Scan(&kept); err != nil || !kept {
		t.Fatalf("the step's mandate after the up ran again = %v (%v), want it kept", kept, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if got := column(); got != "" {
		t.Fatalf("requires_outcome still exists after the down: %s", got)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_step_requires_outcome.down.sql", stepRequiresOutcomeMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(stepRequiresOutcomeMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", stepRequiresOutcomeMigration, err)
	}
}
