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

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/migrations"
)

// verdictFindingsMigration is review_verdict_findings' version.
const verdictFindingsMigration = 207

// TestMigrationReviewVerdictFindings_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§21.5): a verdict that exists before it reads
// kind NULL, "recorded before the column", and has no history; the previous
// binary's insert, naming no kind, does the same; a history row needs a
// verdict and goes with it; the previous binary cannot boot on it; running
// the up again keeps the values; the down drops the table and the column,
// guarded, and runs again.
func TestMigrationReviewVerdictFindings_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, verdictFindingsMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	insertVerdict := func(head string) string {
		t.Helper()
		var id string
		if err := db.QueryRowContext(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
			VALUES ('acme/migration-207', 1, $1, 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING id`, head).Scan(&id); err != nil {
			t.Fatalf("insert the verdict at %s: %v", head, err)
		}
		return id
	}
	existing := insertVerdict("sha-existing")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(verdictFindingsMigration); err != nil {
		t.Fatalf("up to %d: %v", verdictFindingsMigration, err)
	}
	kind := func(id string) *string {
		t.Helper()
		var k *string
		if err := db.QueryRowContext(ctx, `SELECT kind FROM review_verdicts WHERE id = $1`, id).Scan(&k); err != nil {
			t.Fatalf("read the kind of %s: %v", id, err)
		}
		return k
	}
	history := func(id string) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM review_verdict_findings WHERE verdict_id = $1`, id).Scan(&n); err != nil {
			t.Fatalf("count the history of %s: %v", id, err)
		}
		return n
	}
	if k := kind(existing); k != nil || history(existing) != 0 {
		t.Errorf("after the up, the existing verdict reads kind %v with %d history rows; want NULL and none", k, history(existing))
	}
	previousBinary := insertVerdict("sha-previous-binary")
	if k := kind(previousBinary); k != nil {
		t.Errorf("the previous binary's verdict reads kind %q; want NULL", *k)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity) VALUES (gen_random_uuid(), 'h', 'reported', 'high')`); err == nil {
		t.Error("a history row for no verdict was accepted, want the foreign key to refuse it")
	}
	if _, err := db.ExecContext(ctx, `UPDATE review_verdicts SET kind = 'whole' WHERE id = $1`, existing); err != nil {
		t.Fatalf("set the kind: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity, status, standing, first_publication) VALUES ($1, 'h', 'reported', 'high', 'open', 'blocking', true)`, existing); err != nil {
		t.Fatalf("write a history row: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity) VALUES ($1, 'h', 'carried_over', 'high')`, existing); err == nil {
		t.Error("a second row for the same verdict and identity was accepted, want the primary key to refuse it")
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(verdictFindingsMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", verdictFindingsMigration, err, verdictFindingsMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(verdictFindingsMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if k := kind(existing); k == nil || *k != "whole" || history(existing) != 1 {
		t.Errorf("running the up again left kind %v and %d history rows; want whole and 1 kept", k, history(existing))
	}

	if _, err := db.ExecContext(ctx, `DELETE FROM review_verdicts WHERE id = $1`, existing); err != nil {
		t.Fatalf("delete the verdict: %v", err)
	}
	if history(existing) != 0 {
		t.Error("a deleted verdict's history remains, want it gone with the verdict")
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'review_verdicts' AND column_name = 'kind')
		+ (SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'review_verdict_findings')`).Scan(&left); err != nil {
		t.Fatalf("look for the column and the table: %v", err)
	}
	if left != 0 {
		t.Errorf("after the down, %d of the column and the table remain", left)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_verdict_findings.down.sql", verdictFindingsMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once both are gone: %v", err)
	}
	if err := m.Migrate(verdictFindingsMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestUpsertReviewFinding_ReportsInsert pins the upsert's inserted flag
// (§21.5): true on the call that created the row, false on every re-report
// of the same identity, whatever the re-report changes; Upsert returns the
// same row.
func TestUpsertReviewFinding_ReportsInsert(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	params := sqlcgen.UpsertReviewFindingParams{RepoFullName: "acme/upsert-inserted", PrNumber: 1, IdentityHash: "h", Severity: "high", FilePath: "a.go", Description: "A finding."}
	for i, want := range []bool{true, false, false} {
		if i == 2 {
			params.Severity = "low"
		}
		row, inserted, err := findings.UpsertPublication(ctx, params)
		if err != nil {
			t.Fatalf("publication %d: %v", i+1, err)
		}
		if inserted != want || row.IdentityHash != "h" || row.Severity != params.Severity {
			t.Errorf("publication %d: inserted %v, row %s at %s; want %v, h at %s", i+1, inserted, row.IdentityHash, row.Severity, want, params.Severity)
		}
	}
	row, err := findings.Upsert(ctx, params)
	if err != nil || row.IdentityHash != "h" || row.Severity != "low" {
		t.Errorf("Upsert = %s at %s (%v), want h at low", row.IdentityHash, row.Severity, err)
	}
}
