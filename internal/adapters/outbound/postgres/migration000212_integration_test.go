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

// sessionRoutingMigration is session_routing's version.
const sessionRoutingMigration = 212

// TestMigrationSessionRouting_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§50.6): the table and the turns' columns
// appear, every existing turn reading NULL; the constraints keep a
// decision's shape; the previous binary cannot boot on it; running the up
// again keeps the values; the down drops both, and runs again.
func TestMigrationSessionRouting_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, sessionRoutingMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	var sessionID, turnID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id`).Scan(&sessionID); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status, prompt) VALUES ($1, 'pending', 'x') RETURNING id`, sessionID).Scan(&turnID); err != nil {
		t.Fatalf("insert turn: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(sessionRoutingMigration); err != nil {
		t.Fatalf("up to %d: %v", sessionRoutingMigration, err)
	}
	var mode *string
	if err := db.QueryRowContext(ctx, `SELECT router_mode FROM turns WHERE id = $1`, turnID).Scan(&mode); err != nil || mode != nil {
		t.Fatalf("an existing turn's router_mode = %v (err %v), want NULL", mode, err)
	}

	for _, tc := range []struct{ name, stmt string }{
		{"an unknown mode", `INSERT INTO session_routing (session_id, mode, reason, decided_at) VALUES ($1, 'auto', 'review', now())`},
		{"an unknown reason", `INSERT INTO session_routing (session_id, mode, reason, decided_at) VALUES ($1, 'shadow', 'whim', now())`},
		{"a reason with no decision time", `INSERT INTO session_routing (session_id, mode, reason) VALUES ($1, 'shadow', 'review')`},
		{"neither decided nor rating", `INSERT INTO session_routing (session_id, mode) VALUES ($1, 'shadow')`},
		{"an unknown level", `INSERT INTO session_routing (session_id, mode, reason, decided_at, level) VALUES ($1, 'shadow', 'rated', now(), 'XXL')`},
		{"an answer with no time", `INSERT INTO session_routing (session_id, mode, rating_started_at, answer) VALUES ($1, 'shadow', now(), 'answered')`},
		{"an unknown pick source", `INSERT INTO session_routing (session_id, mode, reason, decided_at, pick_source) VALUES ($1, 'shadow', 'rated', now(), 'guess')`},
		{"a negative cost", `INSERT INTO session_routing (session_id, mode, rating_started_at, cost_usd) VALUES ($1, 'shadow', now(), -1)`},
	} {
		if _, err := db.ExecContext(ctx, tc.stmt, sessionID); err == nil {
			t.Errorf("%s: accepted, want refused", tc.name)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO session_routing (session_id, mode, rater_model, rating_started_at) VALUES ($1, 'shadow', 'anthropic/rater-small', now())`, sessionID); err != nil {
		t.Fatalf("a rating in flight: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE turns SET router_mode = 'shadow', router_applied = false, router_reason = 'session_pick' WHERE id = $1`, turnID); err != nil {
		t.Fatalf("a turn record: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(sessionRoutingMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", sessionRoutingMigration, err, sessionRoutingMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(sessionRoutingMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM session_routing s JOIN turns t ON t.session_id = s.session_id WHERE t.router_reason = 'session_pick'`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("after the up ran again: %d rows (err %v), want the values kept", rows, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'turns' AND column_name LIKE 'router_%'`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	var table bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('session_routing') IS NOT NULL`).Scan(&table); err != nil {
		t.Fatalf("look up the table: %v", err)
	}
	if columns != 0 || table {
		t.Fatalf("after the down: %d router columns, table %v; want none", columns, table)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_session_routing.down.sql", sessionRoutingMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(sessionRoutingMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
