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

// turnStepManifestsMigration is turn_step_manifests' version.
const turnStepManifestsMigration = 212

// TestMigrationTurnStepManifests_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it (technical plan §52.3): the up creates the table,
// its checks refuse a manifest that is not one, a session's delete takes
// its manifests along; the previous binary cannot boot on it; running the
// up again keeps the rows; the down drops the table, guarded, keeping the
// turns, and runs again.
func TestMigrationTurnStepManifests_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, turnStepManifestsMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	var sessionID, turnID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id`).Scan(&sessionID); err != nil {
		t.Fatalf("insert a session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status, prompt) VALUES ($1, 'processing', 'p') RETURNING id`, sessionID).Scan(&turnID); err != nil {
		t.Fatalf("insert a turn: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(turnStepManifestsMigration); err != nil {
		t.Fatalf("up to %d: %v", turnStepManifestsMigration, err)
	}

	insert := func(stepID, capture, keyID string) error {
		_, err := db.ExecContext(ctx, `INSERT INTO turn_step_manifests (session_id, step_id, turn_id, step_index, capture, segmented, rebased, entered, decision, key_id)
			VALUES ($1, $2, $3, 1, $4, true, true, '[]', '[{"class":"respond"}]', NULLIF($5, ''))`, sessionID, stepID, turnID, capture, keyID)
		return err
	}
	if err := insert("s1", "recorded", "0123456789abcdef"); err != nil {
		t.Fatalf("a manifest refused: %v", err)
	}
	for _, bad := range []struct{ name, stepID, capture, keyID string }{
		{"a capture that is not a word", "s2", "Recorded!", ""},
		{"a key id that is not one", "s3", "recorded", "not-a-key-id"},
		{"an empty step id", "", "recorded", ""},
		{"a replayed step", "s1", "recorded", ""},
	} {
		if err := insert(bad.stepID, bad.capture, bad.keyID); err == nil {
			t.Errorf("%s was stored", bad.name)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO turn_step_manifests (session_id, step_id, turn_id, step_index, capture, segmented, rebased, entered, decision) VALUES ($1, 's4', $2, 1, 'recorded', true, true, '{}', '[]')`, sessionID, turnID); err == nil {
		t.Errorf("entered that is not an array was stored")
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(turnStepManifestsMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", turnStepManifestsMigration, err, turnStepManifestsMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(turnStepManifestsMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM turn_step_manifests`); n != 1 {
		t.Errorf("running the up again left %d manifests; want 1 kept", n)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if n := count(`SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'turn_step_manifests'`); n != 0 {
		t.Errorf("after the down, the table remains")
	}
	if n := count(`SELECT count(*) FROM turns WHERE id = $1`, turnID); n != 1 {
		t.Errorf("after the down, %d turns remain; want the turn kept", n)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_turn_step_manifests.down.sql", turnStepManifestsMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the table is gone: %v", err)
	}
	if err := m.Migrate(turnStepManifestsMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
	if err := insert("s5", "recorded", ""); err != nil {
		t.Fatalf("after the up again, a manifest refused: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM sessions WHERE id = $1`, sessionID); err != nil {
		t.Fatalf("delete the session: %v", err)
	}
	if n := count(`SELECT count(*) FROM turn_step_manifests`); n != 0 {
		t.Errorf("a deleted session left %d manifests; want them gone with it", n)
	}
}
