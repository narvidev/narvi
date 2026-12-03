//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"

	"github.com/narvidev/narvi/migrations"
)

// This file runs the sandbox_fresh_lineage_cause migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it. The up adds one nullable text column to every
// sandbox with no backfill, fresh_lineage_cause, so a sandbox that exists
// when it runs reads as marked by no retirement (technical plan §35.5); the
// down drops it, guarded, and runs again once it is gone. It also pins
// what the file's "Rolling back" section says: the previous binary cannot
// boot on it, and forcing the version back keeps the column and its value
// for this release's next deploy.

// freshLineageCauseMigration is this migration's version.
const freshLineageCauseMigration = 181

func TestMigrationSandboxFreshLineageCause_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, freshLineageCauseMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	column := func() (exists, nullable bool, dataType string) {
		t.Helper()
		var isNullable string
		err := db.QueryRowContext(ctx, `SELECT is_nullable, data_type FROM information_schema.columns
			WHERE table_name = 'sandboxes' AND column_name = 'fresh_lineage_cause'`).Scan(&isNullable, &dataType)
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, ""
		}
		if err != nil {
			t.Fatalf("read the column: %v", err)
		}
		return true, isNullable == "YES", dataType
	}
	var sessionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('web', '[]'::jsonb) RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert a session: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sandboxes (session_id) VALUES ($1::uuid)`, sessionID); err != nil {
		t.Fatalf("insert a sandbox: %v", err)
	}
	value := func() sql.NullString {
		t.Helper()
		var cause sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT fresh_lineage_cause FROM sandboxes WHERE session_id = $1::uuid`, sessionID).Scan(&cause); err != nil {
			t.Fatalf("read the sandbox's fresh_lineage_cause: %v", err)
		}
		return cause
	}
	if exists, _, _ := column(); exists {
		t.Fatalf("fresh_lineage_cause exists at %d, want it absent", previousVersion)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(freshLineageCauseMigration); err != nil {
		t.Fatalf("up to %d: %v", freshLineageCauseMigration, err)
	}
	if exists, nullable, dataType := column(); !exists || !nullable || dataType != "text" {
		t.Fatalf("fresh_lineage_cause after the up: exists %v, nullable %v, type %q; want a nullable text", exists, nullable, dataType)
	}
	if cause := value(); cause.Valid {
		t.Fatalf("an existing sandbox's fresh_lineage_cause after the up = %v, want NULL: nothing is backfilled", cause)
	}
	if _, err := db.ExecContext(ctx, `UPDATE sandboxes SET fresh_lineage_gen = gen, fresh_lineage_cause = 'checkout_retired' WHERE session_id = $1::uuid`, sessionID); err != nil {
		t.Fatalf("mark the sandbox: %v", err)
	}

	// The previous binary cannot boot on this version.
	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(freshLineageCauseMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", freshLineageCauseMigration, err, freshLineageCauseMigration)
	}
	_ = pdb.Close()

	// Rolling back with the column kept: force the previous version; this
	// release's migration, run again, keeps the column and its value.
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(freshLineageCauseMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", freshLineageCauseMigration, err)
	}
	if cause := value(); cause.String != "checkout_retired" {
		t.Fatalf("the sandbox's fresh_lineage_cause after the up ran again = %v, want the value kept", cause)
	}

	// The down drops the column, and runs again once it is gone.
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if exists, _, _ := column(); exists {
		t.Fatal("fresh_lineage_cause still exists after the down")
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_sandbox_fresh_lineage_cause.down.sql", freshLineageCauseMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(freshLineageCauseMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", freshLineageCauseMigration, err)
	}
	if cause := value(); cause.Valid {
		t.Fatalf("the sandbox's fresh_lineage_cause after a down and an up = %v, want NULL", cause)
	}
}
