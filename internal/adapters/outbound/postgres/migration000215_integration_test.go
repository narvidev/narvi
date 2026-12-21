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

// modeGenerationMigration is the model router mode generation's version.
const modeGenerationMigration = 215

// TestMigrationModeGeneration_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§50.5): the trigger reads generation 0; a
// session considered before the trigger last changed reads -1, one
// considered at or after it 0, as the instants said; a row written with
// no generation (the previous binary's) reads -1; the previous binary
// cannot boot on it; running the up again keeps the values, giving the
// previous binary's row what the first run gave such a row; the down
// drops both columns, and runs again.
func TestMigrationModeGeneration_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, modeGenerationMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	session := func() string {
		t.Helper()
		var id string
		if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id`).Scan(&id); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		return id
	}
	before, after := session(), session()
	if _, err := db.ExecContext(ctx, `INSERT INTO platform_settings (id) VALUES (1) ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatalf("seed the settings row: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE platform_settings SET model_router_mode = 'enforcing', model_router_mode_changed_at = now() - interval '1 hour', model_router_mode_reason = 'a test flip' WHERE id = 1`); err != nil {
		t.Fatalf("flip the trigger: %v", err)
	}
	for id, considered := range map[string]string{before: "now() - interval '2 hours'", after: "now() - interval '30 minutes'"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO session_routing (session_id, mode, rater_model, rating_started_at, considered_at) VALUES ($1, 'enforcing', 'anthropic/rater-small', now(), `+considered+`)`, id); err != nil {
			t.Fatalf("seed a consideration: %v", err)
		}
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(modeGenerationMigration); err != nil {
		t.Fatalf("up to %d: %v", modeGenerationMigration, err)
	}
	generations := func() (trigger, beforeGen, afterGen int64) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT model_router_mode_generation FROM platform_settings WHERE id = 1`).Scan(&trigger); err != nil {
			t.Fatalf("read the trigger's generation: %v", err)
		}
		for id, g := range map[string]*int64{before: &beforeGen, after: &afterGen} {
			if err := db.QueryRowContext(ctx, `SELECT mode_generation FROM session_routing WHERE session_id = $1`, id).Scan(g); err != nil {
				t.Fatalf("read a session's generation: %v", err)
			}
		}
		return trigger, beforeGen, afterGen
	}
	if trigger, b, a := generations(); trigger != 0 || b != -1 || a != 0 {
		t.Fatalf("after the up: trigger %d, considered before the flip %d, after it %d; want 0, -1, 0", trigger, b, a)
	}
	previousWrite := session()
	if _, err := db.ExecContext(ctx, `INSERT INTO session_routing (session_id, mode, rater_model, rating_started_at) VALUES ($1, 'enforcing', 'anthropic/rater-small', now())`, previousWrite); err != nil {
		t.Fatalf("a consideration naming no generation: %v", err)
	}
	var g int64
	if err := db.QueryRowContext(ctx, `SELECT mode_generation FROM session_routing WHERE session_id = $1`, previousWrite).Scan(&g); err != nil || g != -1 {
		t.Fatalf("a consideration naming no generation reads %d (err %v), want -1", g, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE platform_settings SET model_router_mode_generation = 7 WHERE id = 1`); err != nil {
		t.Fatalf("count changes: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(modeGenerationMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", modeGenerationMigration, err, modeGenerationMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(modeGenerationMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if trigger, b, a := generations(); trigger != 7 || b != -1 || a != 0 {
		t.Fatalf("after the up ran again: trigger %d, sessions %d and %d; want 7, -1, 0 kept", trigger, b, a)
	}
	// The previous binary's row, considered since the trigger last
	// changed, reads what the first run gave such a row: 0, never the
	// trigger's 7.
	if err := db.QueryRowContext(ctx, `SELECT mode_generation FROM session_routing WHERE session_id = $1`, previousWrite).Scan(&g); err != nil || g != 0 {
		t.Fatalf("the previous binary's row after the up ran again reads %d (err %v), want 0", g, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND column_name IN ('model_router_mode_generation', 'mode_generation')`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Fatalf("after the down: %d generation columns, want none", columns)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_model_router_mode_generation.down.sql", modeGenerationMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(modeGenerationMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
