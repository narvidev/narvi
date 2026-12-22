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

// agentConfigsMigration is agent_configs' version.
const agentConfigsMigration = 215

// TestMigrationAgentConfigs_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§27.2): the table appears empty and holds the
// closed shape's top level; the previous binary cannot boot on it; running
// the up again keeps the rows; the down drops the table, and runs again.
func TestMigrationAgentConfigs_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, agentConfigsMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(agentConfigsMigration); err != nil {
		t.Fatalf("up to %d: %v", agentConfigsMigration, err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agent_configs`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("agent_configs after the up: %d rows (err %v), want an empty table", rows, err)
	}
	for _, tc := range []struct{ name, stmt string }{
		{"an unknown top-level key", `INSERT INTO agent_configs (scope, document) VALUES ('global', '{"provider":{}}')`},
		{"a document not an object", `INSERT INTO agent_configs (scope, document) VALUES ('global', '[]')`},
		{"an unknown scope", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('automation', 'a1', '{}')`},
		{"a global row with a target", `INSERT INTO agent_configs (scope, scope_target_id, document) VALUES ('global', 'e1', '{}')`},
	} {
		if _, err := db.ExecContext(ctx, tc.stmt); err == nil {
			t.Errorf("%s: accepted, want refused", tc.name)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO agent_configs (scope, document) VALUES ('global', '{"instructions":["kept"]}')`); err != nil {
		t.Fatalf("a global document: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(agentConfigsMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", agentConfigsMigration, err, agentConfigsMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(agentConfigsMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM agent_configs WHERE document->'instructions'->>0 = 'kept'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("after the up ran again: %d rows (err %v), want the document kept", rows, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var table bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('agent_configs') IS NOT NULL`).Scan(&table); err != nil || table {
		t.Fatalf("after the down: table %v (err %v), want none", table, err)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_agent_configs.down.sql", agentConfigsMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(agentConfigsMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
