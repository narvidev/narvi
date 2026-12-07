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

// TestMigrationReviewFindingsLiveSeenAt_UpAndDown runs the migration
// through golang-migrate against real Postgres, in a database of its own
// migrated to the version before it (§30.8 as amended): the backfill
// marks live-sighted only the rows of a live repository last seen at or
// after its promotion; the default, set after the backfill, applies to the
// previous binary's insert and to no existing row; the previous binary
// cannot boot on it; forcing back and running the up again changes nothing
// already set; the down drops the column, guarded, and runs again.
func TestMigrationReviewFindingsLiveSeenAt_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, liveSeenAtMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`INSERT INTO repo_settings (repo_full_name, live_egress_enabled, live_egress_promoted_at) VALUES ('acme/live', true, now() - interval '1 hour')`)
	exec(`INSERT INTO repo_settings (repo_full_name, live_egress_enabled) VALUES ('acme/shadow', false)`)
	insert := func(repo, hash, lastSeen string) {
		t.Helper()
		exec(`INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description, last_seen_at)
			VALUES ($1, 1, $2, 'high', 'a.go', 'A finding.', now() - $3::interval)`, repo, hash, lastSeen)
	}
	insert("acme/live", "live-after", "10 minutes")
	insert("acme/live", "live-before", "2 hours")
	insert("acme/shadow", "shadow", "10 minutes")
	insert("acme/unknown", "no-settings", "10 minutes")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(liveSeenAtMigration); err != nil {
		t.Fatalf("up to %d: %v", liveSeenAtMigration, err)
	}
	liveSighted := func(hash string) bool {
		t.Helper()
		var sighted bool
		if err := db.QueryRowContext(ctx, `SELECT live_seen_at IS NOT NULL FROM review_findings WHERE identity_hash = $1`, hash).Scan(&sighted); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return sighted
	}
	for hash, want := range map[string]bool{"live-after": true, "live-before": false, "shadow": false, "no-settings": false} {
		if got := liveSighted(hash); got != want {
			t.Errorf("after the up, %s live-sighted = %v, want %v", hash, got, want)
		}
	}
	// The previous binary's insert names its columns and takes the default.
	insert("acme/live", "previous-binary", "0 minutes")
	if !liveSighted("previous-binary") {
		t.Error("the previous binary's insert did not take the default live sighting")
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
	if liveSighted("live-before") || !liveSighted("previous-binary") {
		t.Error("the up, run again, changed what was already set")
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

// TestUpsertReviewFinding_LiveSightingAndShadowRebuttal pins the upsert's
// live-era rules (§30.8): only a live sighting sets live_seen_at; a live
// sighting that brings a row into the live era clears a rebuttal recorded
// before the promotion, setting it back to open; a rebuttal recorded after
// the promotion, or a sighting that is not live, leaves the row as it was.
func TestUpsertReviewFinding_LiveSightingAndShadowRebuttal(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	const repo = "acme/live-sighting"
	upsert := func(hash string, live bool) sqlcgen.ReviewFinding {
		t.Helper()
		row, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: repo, PrNumber: 5, IdentityHash: hash, Severity: "high", FilePath: "a.go", Description: "Finding " + hash + ".", LiveSighting: live})
		if err != nil {
			t.Fatalf("upsert %s: %v", hash, err)
		}
		return row
	}
	if row := upsert("shadow-rebutted", false); row.LiveSeenAt.Valid {
		t.Error("a sighting that is not live set live_seen_at")
	}
	upsert("live-rebutted", false)
	if _, err := findings.MarkRebutted(ctx, repo, 5, "shadow-rebutted", "Answered in shadow.", pgtype.UUID{}); err != nil {
		t.Fatalf("rebut in shadow: %v", err)
	}
	if _, err := repoSettings.UpsertLiveEgressEnabled(ctx, repo, true); err != nil {
		t.Fatalf("promote: %v", err)
	}
	if _, err := findings.MarkRebutted(ctx, repo, 5, "live-rebutted", "Answered live.", pgtype.UUID{}); err != nil {
		t.Fatalf("rebut after the promotion: %v", err)
	}

	if row := upsert("shadow-rebutted", false); row.Status != "rebutted" || row.LiveSeenAt.Valid {
		t.Errorf("a shadow sighting after the promotion = status %q, live %v; want the row unchanged", row.Status, row.LiveSeenAt.Valid)
	}
	row := upsert("shadow-rebutted", true)
	if row.Status != "open" || row.RebuttalText != nil || row.RebuttedBy.Valid || row.RebuttedAt.Valid || !row.LiveSeenAt.Valid {
		t.Errorf("a live sighting of a row rebutted in shadow = %+v; want open, the rebuttal cleared, sighted live", row)
	}
	if row := upsert("live-rebutted", true); row.Status != "rebutted" || row.RebuttalText == nil {
		t.Errorf("a live sighting of a row rebutted after the promotion = status %q, text %v; want the rebuttal kept", row.Status, row.RebuttalText)
	}
	if row := upsert("shadow-rebutted", true); row.Status != "open" {
		t.Errorf("a second live sighting = status %q, want open", row.Status)
	}
}
