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

// This file runs the platform_switch_off migration through golang-migrate
// against real Postgres, in a database of its own migrated to the version
// before it. The up creates the table of runtime offs (technical plan
// §40.2's amendment), empty; the down drops it.
//
// It pins the shape the table keeps -- a known switch, a reason of 1 to
// 500 characters, one row per switch, an administrator's deletion leaving
// the off in place -- and what the migration's "Rolling back" section
// says: the previous binary cannot boot once it is applied; forcing the
// version back keeps the rows, and this release's migration runs again
// over them; the down drops them, every runtime off lifted.

// platformSwitchOffMigration is this migration's version.
const platformSwitchOffMigration = 183

func TestMigrationPlatformSwitchOff_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, platformSwitchOffMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	hasTable := func() bool {
		t.Helper()
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass('platform_switch_off') IS NOT NULL`).Scan(&exists); err != nil {
			t.Fatalf("look up the table: %v", err)
		}
		return exists
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform_switch_off`).Scan(&n); err != nil {
			t.Fatalf("count platform_switch_off: %v", err)
		}
		return n
	}

	if hasTable() {
		t.Fatalf("platform_switch_off exists at %d, want it absent", previousVersion)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(platformSwitchOffMigration); err != nil {
		t.Fatalf("up to %d: %v", platformSwitchOffMigration, err)
	}
	if !hasTable() || count() != 0 {
		t.Fatalf("after the up: table %v, want it present and empty: nothing is off until an administrator acts", hasTable())
	}

	var userID string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ('switch-migration@example.com', 'Admin', 'admin') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	for _, tc := range []struct {
		name, stmt string
		args       []any
		constraint string
	}{
		{"an unknown switch", `INSERT INTO platform_switch_off (switch, reason) VALUES ('outbound_slack', 'why')`, nil, "platform_switch_off_known"},
		{"no reason", `INSERT INTO platform_switch_off (switch) VALUES ('mcp')`, nil, "reason"},
		{"a blank reason", `INSERT INTO platform_switch_off (switch, reason) VALUES ('mcp', '   ')`, nil, "platform_switch_off_reason"},
		{"a reason over 500 characters", `INSERT INTO platform_switch_off (switch, reason) VALUES ('mcp', $1)`, []any{strings.Repeat("x", 501)}, "platform_switch_off_reason"},
	} {
		if _, err := db.ExecContext(ctx, tc.stmt, tc.args...); err == nil || !strings.Contains(err.Error(), tc.constraint) {
			t.Fatalf("%s = %v, want %s to refuse it", tc.name, err, tc.constraint)
		}
	}
	for _, sw := range []string{"ingress_slack", "ingress_linear", "ingress_github", "outbound_github", "mcp", "mcp_cimd", "mcp_dcr"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO platform_switch_off (switch, turned_off_by, reason) VALUES ($1, $2, $3)`, sw, userID, strings.Repeat("y", 500)); err != nil {
			t.Fatalf("turn %s off: %v", sw, err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO platform_switch_off (switch, reason) VALUES ('mcp', 'again')`); err == nil || !strings.Contains(err.Error(), "platform_switch_off_pkey") {
		t.Fatalf("a second row for one switch = %v, want the primary key to refuse it", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("delete the administrator: %v", err)
	}
	var orphaned int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform_switch_off WHERE turned_off_by IS NULL`).Scan(&orphaned); err != nil || orphaned != 7 {
		t.Fatalf("offs with no one on record after the deletion = %d (err %v), want all seven kept", orphaned, err)
	}

	// The previous binary cannot boot.
	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(platformSwitchOffMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", platformSwitchOffMigration, err, platformSwitchOffMigration)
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
	if err := again.Migrate(platformSwitchOffMigration); err != nil {
		t.Fatalf("this release's migration after the rollback = %v, want it applied again", err)
	}
	_ = adb.Close()
	assertCleanVersion(t, connStr, platformSwitchOffMigration)
	if n := count(); n != 7 {
		t.Fatalf("after the migration ran again: %d rows, want the seven kept", n)
	}

	// Down: the table goes, every runtime off with it; it runs again once
	// the table is gone.
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if hasTable() {
		t.Fatal("platform_switch_off still exists after the down")
	}
	if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS platform_switch_off`); err != nil {
		t.Fatalf("the down's statement again: %v", err)
	}
	if err := m.Migrate(platformSwitchOffMigration); err != nil {
		t.Fatalf("up to %d again: %v", platformSwitchOffMigration, err)
	}
	if !hasTable() || count() != 0 {
		t.Fatal("after up again: want the table present and empty")
	}
}
