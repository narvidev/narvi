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

// factCheckCorroboratedMigration is review_verdicts_fact_check_corroborated's
// version.
const factCheckCorroboratedMigration = 210

// TestMigrationFactCheckCorroborated_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it (§21.5, §26.6): a verdict that exists before it
// reads NULL, not measured; the previous binary's insert, naming no such
// column, stores NULL; the previous binary cannot boot on it; running the
// up again keeps the stored values; the down drops the column, guarded,
// keeping the verdicts, and runs again.
func TestMigrationFactCheckCorroborated_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, factCheckCorroboratedMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	// The previous binary's verdict insert, which names no such column.
	insert := func(head string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable, fact_check, fact_check_killed)
			VALUES ('acme/fact-check-corroborated', 1, $1, 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto', 'done', 0)`, head); err != nil {
			t.Fatalf("insert %s: %v", head, err)
		}
	}
	insert("sha-existing")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(factCheckCorroboratedMigration); err != nil {
		t.Fatalf("up to %d: %v", factCheckCorroboratedMigration, err)
	}
	read := func(head string) (string, *bool) {
		t.Helper()
		var factCheck string
		var corroborated *bool
		if err := db.QueryRowContext(ctx, `SELECT fact_check, fact_check_corroborated FROM review_verdicts WHERE head_sha = $1`, head).Scan(&factCheck, &corroborated); err != nil {
			t.Fatalf("read %s: %v", head, err)
		}
		return factCheck, corroborated
	}
	if factCheck, corroborated := read("sha-existing"); factCheck != "done" || corroborated != nil {
		t.Errorf("after the up, the existing verdict reads %s, %v; want done, NULL", factCheck, corroborated)
	}
	insert("sha-previous-binary")
	if _, corroborated := read("sha-previous-binary"); corroborated != nil {
		t.Errorf("the previous binary's verdict reads %v; want NULL, not measured", *corroborated)
	}

	if _, err := db.ExecContext(ctx, `UPDATE review_verdicts SET fact_check_corroborated = true WHERE head_sha = 'sha-existing'`); err != nil {
		t.Fatalf("set a value: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(factCheckCorroboratedMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", factCheckCorroboratedMigration, err, factCheckCorroboratedMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(factCheckCorroboratedMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if _, corroborated := read("sha-existing"); corroborated == nil || !*corroborated {
		t.Errorf("running the up again changed a stored value to %v; want true kept", corroborated)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'review_verdicts' AND column_name = 'fact_check_corroborated'`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Errorf("after the down, the column remains")
	}
	var verdicts int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM review_verdicts WHERE repo_full_name = 'acme/fact-check-corroborated'`).Scan(&verdicts); err != nil {
		t.Fatalf("count verdicts: %v", err)
	}
	if verdicts != 2 {
		t.Errorf("after the down, %d verdicts remain; want 2 kept", verdicts)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_verdicts_fact_check_corroborated.down.sql", factCheckCorroboratedMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(factCheckCorroboratedMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
