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

// This file runs the sandbox_control_plane_push_gen migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it. The up adds a nullable integer with no
// backfill, so an existing sandbox reads NULL -- unable to push through
// the control plane until its next ready (technical plan §30.4); the down
// drops it, guarded, and runs again once it is gone. It pins what the
// file's "Rolling deploy" and "Rolling back" sections say: the previous
// binary's RecordSandboxReady leaves the column as it is, the previous
// binary cannot boot on it, and forcing the version back keeps the column
// and its values.

// controlPlanePushMigration is this migration's version.
const controlPlanePushMigration = 182

// recordSandboxReadyBefore182 is RecordSandboxReady as the release before
// 000182 sends it ($1 promptReceipt, $2 reviewCheckout, $3 skipRepoHooks,
// $4 maxFrameBytes, $5 session, $6 gen).
const recordSandboxReadyBefore182 = `-- name: RecordSandboxReady :exec
UPDATE sandboxes
SET ready_seq = ready_seq + 1,
    prompt_receipt_gen = CASE WHEN $1::boolean THEN gen ELSE NULL END,
    review_checkout_gen = CASE WHEN $2::boolean THEN gen ELSE NULL END,
    skip_repo_hooks_gen = CASE WHEN $3::boolean THEN gen ELSE NULL END,
    agent_max_frame_bytes = $4::integer,
    agent_max_frame_bytes_gen = CASE WHEN $4::integer IS NULL THEN NULL ELSE gen END,
    updated_at = now()
WHERE session_id = $5 AND gen = $6::integer
`

func TestMigrationSandboxControlPlanePushGen_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, controlPlanePushMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	column := func() (exists, nullable bool, dataType string) {
		t.Helper()
		var isNullable string
		err := db.QueryRowContext(ctx, `SELECT is_nullable, data_type FROM information_schema.columns
			WHERE table_name = 'sandboxes' AND column_name = 'control_plane_push_gen'`).Scan(&isNullable, &dataType)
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
	value := func() sql.NullInt64 {
		t.Helper()
		var got sql.NullInt64
		if err := db.QueryRowContext(ctx, `SELECT control_plane_push_gen FROM sandboxes WHERE session_id = $1::uuid`, sessionID).Scan(&got); err != nil {
			t.Fatalf("read the sandbox's control_plane_push_gen: %v", err)
		}
		return got
	}
	if exists, _, _ := column(); exists {
		t.Fatalf("control_plane_push_gen exists at %d, want it absent", previousVersion)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(controlPlanePushMigration); err != nil {
		t.Fatalf("up to %d: %v", controlPlanePushMigration, err)
	}
	if exists, nullable, dataType := column(); !exists || !nullable || dataType != "integer" {
		t.Fatalf("control_plane_push_gen after the up: exists %v, nullable %v, type %q; want a nullable integer", exists, nullable, dataType)
	}
	if got := value(); got.Valid {
		t.Fatalf("an existing sandbox's control_plane_push_gen = %d after the up, want NULL: nothing is backfilled", got.Int64)
	}

	// This release records the capability; the previous binary's ready of
	// the same gen, which never names the column, leaves it as it is.
	if _, err := db.ExecContext(ctx, `UPDATE sandboxes SET control_plane_push_gen = gen WHERE session_id = $1::uuid`, sessionID); err != nil {
		t.Fatalf("record the capability: %v", err)
	}
	if _, err := db.ExecContext(ctx, recordSandboxReadyBefore182, false, false, false, nil, sessionID, 1); err != nil {
		t.Fatalf("the previous binary records a ready: %v", err)
	}
	if got := value(); !got.Valid || got.Int64 != 1 {
		t.Fatalf("control_plane_push_gen after the previous binary's ready = %+v, want 1, kept", got)
	}

	// The previous binary cannot boot on this version.
	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(controlPlanePushMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", controlPlanePushMigration, err, controlPlanePushMigration)
	}
	_ = pdb.Close()

	// Rolling back with the column kept: force the previous version; this
	// release's migration, run again, keeps the column and its value.
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(controlPlanePushMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", controlPlanePushMigration, err)
	}
	if got := value(); !got.Valid {
		t.Fatal("the sandbox's control_plane_push_gen after the up ran again = NULL, want its value kept")
	}

	// The down drops the column, and runs again once it is gone.
	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if exists, _, _ := column(); exists {
		t.Fatal("control_plane_push_gen still exists after the down")
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_sandbox_control_plane_push_gen.down.sql", controlPlanePushMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(controlPlanePushMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", controlPlanePushMigration, err)
	}
	if got := value(); got.Valid {
		t.Fatalf("the sandbox's control_plane_push_gen after a down and an up = %d, want NULL", got.Int64)
	}
}
