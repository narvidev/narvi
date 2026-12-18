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

// modelRouterMigration is model_router's version.
const modelRouterMigration = 210

// modelRouterSHA is a content digest whose version is rp-0123456789ab.
const modelRouterSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// TestMigrationModelRouter_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§50.1, §50.2): the one platform_settings row
// reads shadow, never changed, with no active version; the constraints
// keep the trigger's shape and a version's name tied to its digest; the
// previous binary's freeze write keeps working and leaves the trigger as
// it was; the previous binary cannot boot on it; running the up again
// keeps the values; the down drops the columns and the table, keeping the
// freeze, and runs again.
func TestMigrationModelRouter_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, modelRouterMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(modelRouterMigration); err != nil {
		t.Fatalf("up to %d: %v", modelRouterMigration, err)
	}

	var mode string
	var changed, active bool
	if err := db.QueryRowContext(ctx, `SELECT model_router_mode, model_router_mode_changed_at IS NOT NULL OR model_router_mode_changed_by IS NOT NULL OR model_router_mode_reason IS NOT NULL, model_router_parameters_id IS NOT NULL FROM platform_settings WHERE id = 1`).Scan(&mode, &changed, &active); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if mode != "shadow" || changed || active {
		t.Fatalf("after the up: mode %q, changed %v, active %v; want shadow, never changed, no active version", mode, changed, active)
	}

	var userID string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ('router-migration@example.com', 'Admin', 'admin') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	// Refused writes leave everything as it was.
	for _, tc := range []struct {
		name, stmt string
		args       []any
	}{
		{"an unknown mode", `UPDATE platform_settings SET model_router_mode = 'auto'`, nil},
		{"a change with no reason", `UPDATE platform_settings SET model_router_mode = 'off', model_router_mode_changed_at = now()`, nil},
		{"a change with a blank reason", `UPDATE platform_settings SET model_router_mode = 'off', model_router_mode_changed_at = now(), model_router_mode_reason = '  '`, nil},
		{"a reason with no time", `UPDATE platform_settings SET model_router_mode_reason = 'why'`, nil},
		{"a who with no time", `UPDATE platform_settings SET model_router_mode_changed_by = $1`, []any{userID}},
		{"a reason over 500 characters", `UPDATE platform_settings SET model_router_mode_changed_at = now(), model_router_mode_reason = repeat('x', 501)`, nil},
		{"a version not named by its digest", `INSERT INTO model_router_parameters (version, content_sha256, content) VALUES ('rp-ffffffffffff', $1, '{}')`, []any{modelRouterSHA}},
		{"a digest not 64 hexadecimal characters", `INSERT INTO model_router_parameters (version, content_sha256, content) VALUES ('rp-0123456789ab', '0123456789ab', '{}')`, nil},
		{"content that is not an object", `INSERT INTO model_router_parameters (version, content_sha256, content) VALUES ('rp-0123456789ab', $1, '[]')`, []any{modelRouterSHA}},
		{"a blank note", `INSERT INTO model_router_parameters (version, content_sha256, content, note) VALUES ('rp-0123456789ab', $1, '{}', ' ')`, []any{modelRouterSHA}},
		{"an active version that does not exist", `UPDATE platform_settings SET model_router_parameters_id = '00000000-0000-0000-0000-000000000001'`, nil},
	} {
		if _, err := db.ExecContext(ctx, tc.stmt, tc.args...); err == nil {
			t.Errorf("%s: accepted, want refused", tc.name)
		}
	}

	// Accepted writes: a change of the trigger, a version, and the version
	// made active.
	if _, err := db.ExecContext(ctx, `UPDATE platform_settings SET model_router_mode = 'off', model_router_mode_changed_at = now(), model_router_mode_changed_by = $1, model_router_mode_reason = 'quiet'`, userID); err != nil {
		t.Fatalf("change the trigger: %v", err)
	}
	var versionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO model_router_parameters (version, content_sha256, content, note, created_by) VALUES ('rp-0123456789ab', $1, '{"rater":{}}', 'first', $2) RETURNING id`, modelRouterSHA, userID).Scan(&versionID); err != nil {
		t.Fatalf("insert a version: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO model_router_parameters (version, content_sha256, content) VALUES ('rp-0123456789ab', $1, '{}')`, modelRouterSHA); err == nil {
		t.Error("a second version with the same digest: accepted, want refused")
	}
	if _, err := db.ExecContext(ctx, `UPDATE platform_settings SET model_router_parameters_id = $1`, versionID); err != nil {
		t.Fatalf("activate the version: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM model_router_parameters WHERE id = $1`, versionID); err == nil {
		t.Error("deleting the active version: accepted, want refused by the foreign key")
	}

	// The previous binary's freeze and unfreeze name only the freeze's
	// columns, and leave the trigger as it is.
	if _, err := db.ExecContext(ctx, `INSERT INTO platform_settings (id, autonomy_frozen, autonomy_frozen_at, autonomy_frozen_by, autonomy_freeze_reason, updated_at)
		VALUES (1, true, now(), $1, 'an incident', now())
		ON CONFLICT (id) DO UPDATE SET autonomy_frozen = true, autonomy_frozen_at = now(), autonomy_frozen_by = EXCLUDED.autonomy_frozen_by, autonomy_freeze_reason = EXCLUDED.autonomy_freeze_reason, updated_at = now()
		WHERE NOT platform_settings.autonomy_frozen`, userID); err != nil {
		t.Fatalf("the previous binary's freeze: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE platform_settings SET autonomy_frozen = false, autonomy_frozen_at = NULL, autonomy_frozen_by = NULL, autonomy_freeze_reason = NULL, updated_at = now() WHERE id = 1`); err != nil {
		t.Fatalf("the previous binary's unfreeze: %v", err)
	}
	readKept := func() (string, string, string) {
		t.Helper()
		var mode, reason, activeID string
		if err := db.QueryRowContext(ctx, `SELECT model_router_mode, model_router_mode_reason, model_router_parameters_id::text FROM platform_settings WHERE id = 1`).Scan(&mode, &reason, &activeID); err != nil {
			t.Fatalf("read the trigger: %v", err)
		}
		return mode, reason, activeID
	}
	if mode, reason, activeID := readKept(); mode != "off" || reason != "quiet" || activeID != versionID {
		t.Fatalf("after the previous binary's freeze: %q, %q, %q; want off, quiet and the version kept", mode, reason, activeID)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(modelRouterMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", modelRouterMigration, err, modelRouterMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(modelRouterMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if mode, reason, activeID := readKept(); mode != "off" || reason != "quiet" || activeID != versionID {
		t.Fatalf("running the up again: %q, %q, %q; want off, quiet and the version kept", mode, reason, activeID)
	}
	if _, err := db.ExecContext(ctx, `UPDATE platform_settings SET model_router_mode_reason = NULL`); err == nil {
		t.Error("after the up ran again, a change with no reason: accepted, want the shape kept")
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'platform_settings' AND column_name LIKE 'model_router%'`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	var table bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('model_router_parameters') IS NOT NULL`).Scan(&table); err != nil {
		t.Fatalf("look up the table: %v", err)
	}
	if columns != 0 || table {
		t.Fatalf("after the down: %d model_router columns, table %v; want none", columns, table)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM platform_settings WHERE id = 1 AND NOT autonomy_frozen`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("after the down, the freeze's row: %d (err %v), want it kept", rows, err)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_model_router.down.sql", modelRouterMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(modelRouterMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
	if mode, _, _ := func() (string, string, string) {
		var mode string
		if err := db.QueryRowContext(ctx, `SELECT model_router_mode FROM platform_settings WHERE id = 1`).Scan(&mode); err != nil {
			t.Fatalf("read the trigger: %v", err)
		}
		return mode, "", ""
	}(); mode != "shadow" {
		t.Fatalf("up after the down: mode %q, want the default, shadow", mode)
	}
}
