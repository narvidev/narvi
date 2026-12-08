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
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/migrations"
)

// liveSeenAtMigration is review_findings_live_seen_at's version.
const liveSeenAtMigration = 188

// TestMigrationReviewFindingsLiveSeenAt_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it (§30.8, display only): the backfill marks every
// existing row as reported live, so none a live verdict showed can be
// hidden; the default, set after the backfill, marks the previous binary's
// inserts the same way; a row this version wrote unreported stays so when
// the file runs again; the previous binary cannot boot on it; the down drops
// the column, guarded, and runs again.
func TestMigrationReviewFindingsLiveSeenAt_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, liveSeenAtMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	insert := func(repo, hash string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
			VALUES ($1, 1, $2, 'high', 'a.go', 'A finding.')`, repo, hash); err != nil {
			t.Fatalf("insert %s: %v", hash, err)
		}
	}
	insert("acme/live", "existing-live-repo")
	insert("acme/shadow", "existing-shadow-repo")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(liveSeenAtMigration); err != nil {
		t.Fatalf("up to %d: %v", liveSeenAtMigration, err)
	}
	reportedLive := func(hash string) bool {
		t.Helper()
		var live bool
		if err := db.QueryRowContext(ctx, `SELECT live_seen_at IS NOT NULL FROM review_findings WHERE identity_hash = $1`, hash).Scan(&live); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return live
	}
	for _, hash := range []string{"existing-live-repo", "existing-shadow-repo"} {
		if !reportedLive(hash) {
			t.Errorf("after the up, the existing row %s is not marked reported live", hash)
		}
	}
	insert("acme/live", "previous-binary")
	if !reportedLive("previous-binary") {
		t.Error("the previous binary's insert did not take the default")
	}
	// A row this version writes for a suppressed verdict.
	if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description, live_seen_at)
		VALUES ('acme/shadow', 1, 'shadow-only', 'high', 'a.go', 'A finding.', NULL)`); err != nil {
		t.Fatalf("insert a shadow-only row: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(liveSeenAtMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", liveSeenAtMigration, err, liveSeenAtMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(liveSeenAtMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if reportedLive("shadow-only") {
		t.Error("running the up again marked a row this version wrote unreported as reported live")
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_live_seen_at.down.sql", liveSeenAtMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(liveSeenAtMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestUpsertReviewFinding_LiveReported pins the upsert's display column:
// only a live delivery marks a finding reported live, a later suppressed one
// never clears it, and no status is rewritten.
func TestUpsertReviewFinding_LiveReported(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	upsert := func(live bool) sqlcgen.ReviewFinding {
		t.Helper()
		row, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: "acme/live-reported", PrNumber: 5, IdentityHash: "h", Severity: "high", FilePath: "a.go", Description: "A finding.", LiveReported: live})
		if err != nil {
			t.Fatalf("upsert: %v", err)
		}
		return row
	}
	if row := upsert(false); row.LiveSeenAt.Valid {
		t.Error("a suppressed verdict's insert marked the finding reported live")
	}
	if _, err := findings.MarkRebutted(ctx, "acme/live-reported", 5, "h", "Answered.", pgtype.UUID{}); err != nil {
		t.Fatalf("rebut: %v", err)
	}
	row := upsert(true)
	if !row.LiveSeenAt.Valid || row.Status != "rebutted" {
		t.Errorf("a live verdict's re-report = live %v, status %q; want reported live, status kept", row.LiveSeenAt.Valid, row.Status)
	}
	if row := upsert(false); !row.LiveSeenAt.Valid {
		t.Error("a later suppressed verdict cleared the live mark")
	}
}
