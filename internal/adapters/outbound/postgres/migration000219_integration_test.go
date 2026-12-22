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

// repairScopeMigration is review_findings_repair_scope's version.
const repairScopeMigration = 219

// TestMigrationReviewFindingsRepairScope_UpAndDown runs the migration
// through golang-migrate against real Postgres, in a database of its own
// migrated to the version before it (§26.1): a finding and a history row
// that exist before it read every new column NULL; the previous binary's
// writes, naming none of them, leave them as they were; a class is stored
// with its version or neither (on both tables), and a locator only beside
// a pattern; the previous binary cannot boot on it; running the up again
// keeps the values; the down drops every column and constraint, keeps the
// rows, and runs again once they are gone.
func TestMigrationReviewFindingsRepairScope_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, repairScopeMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
		VALUES ('acme/repair-scope', 1, 'existing', 'high', 'a.go', 'A finding.')`); err != nil {
		t.Fatalf("insert the existing finding: %v", err)
	}
	var verdictID string
	if err := db.QueryRowContext(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
		VALUES ('acme/repair-scope', 1, 'sha-1', 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING id`).Scan(&verdictID); err != nil {
		t.Fatalf("insert the verdict: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity) VALUES ($1, 'existing', 'reported', 'high')`, verdictID); err != nil {
		t.Fatalf("insert the existing history row: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(repairScopeMigration); err != nil {
		t.Fatalf("up to %d: %v", repairScopeMigration, err)
	}
	read := func(hash string) string {
		t.Helper()
		var class, version, scope, locator *string
		if err := db.QueryRowContext(ctx, `SELECT defect_class, defect_class_version::text, repair_scope, repair_locator FROM review_findings WHERE identity_hash = $1`, hash).Scan(&class, &version, &scope, &locator); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		show := func(p *string) string {
			if p == nil {
				return "NULL"
			}
			return *p
		}
		return strings.Join([]string{show(class), show(version), show(scope), show(locator)}, ",")
	}
	if got := read("existing"); got != "NULL,NULL,NULL,NULL" {
		t.Errorf("after the up, the existing finding reads %s; want every column NULL", got)
	}
	var historyNulls bool
	if err := db.QueryRowContext(ctx, `SELECT defect_class IS NULL AND defect_class_version IS NULL AND repair_scope IS NULL FROM review_verdict_findings WHERE identity_hash = 'existing'`).Scan(&historyNulls); err != nil {
		t.Fatalf("read the existing history row: %v", err)
	}
	if !historyNulls {
		t.Error("after the up, the existing history row records a class or a scope")
	}

	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET defect_class = 'error_path', defect_class_version = 1, repair_scope = 'pattern', repair_locator = 'rg -n Ack' WHERE identity_hash = 'existing'`); err != nil {
		t.Fatalf("classify the existing finding: %v", err)
	}
	// The previous binary's re-report, which names none of the columns.
	if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
		VALUES ('acme/repair-scope', 1, 'existing', 'medium', 'a.go', 'A finding.')
		ON CONFLICT (repo_full_name, pr_number, identity_hash) DO UPDATE SET last_seen_at = now(), severity = EXCLUDED.severity`); err != nil {
		t.Fatalf("the previous binary's re-report: %v", err)
	}
	if got := read("existing"); got != "error_path,1,pattern,rg -n Ack" {
		t.Errorf("after the previous binary's re-report, the finding reads %s; want its class and scope kept", got)
	}

	for _, refused := range []struct {
		name, statement string
	}{
		{"a class without its version", `UPDATE review_findings SET defect_class_version = NULL WHERE identity_hash = 'existing'`},
		{"a version without a class", `UPDATE review_findings SET defect_class = NULL WHERE identity_hash = 'existing'`},
		{"a locator beside local", `UPDATE review_findings SET repair_scope = 'local' WHERE identity_hash = 'existing'`},
		{"a history row's class without its version", `UPDATE review_verdict_findings SET defect_class = 'error_path' WHERE identity_hash = 'existing'`},
	} {
		if _, err := db.ExecContext(ctx, refused.statement); err == nil {
			t.Errorf("%s was accepted, want the CHECK to refuse it", refused.name)
		}
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(repairScopeMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", repairScopeMigration, err, repairScopeMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(repairScopeMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if got := read("existing"); got != "error_path,1,pattern,rg -n Ack" {
		t.Errorf("running the up again changed the finding to %s", got)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema()
		AND table_name IN ('review_findings', 'review_verdict_findings') AND column_name IN ('defect_class', 'defect_class_version', 'repair_scope', 'repair_locator')`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Errorf("after the down, %d columns remain", columns)
	}
	var findings, history int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM review_findings), (SELECT count(*) FROM review_verdict_findings)`).Scan(&findings, &history); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if findings != 1 || history != 1 {
		t.Errorf("after the down, %d findings and %d history rows; want the rows kept", findings, history)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_repair_scope.down.sql", repairScopeMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the columns are gone: %v", err)
	}
	if err := m.Migrate(repairScopeMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
