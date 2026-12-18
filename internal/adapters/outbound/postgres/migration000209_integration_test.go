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
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/migrations"
)

// rebuttedHeadMigration is review_findings_rebutted_head's version.
const rebuttedHeadMigration = 209

// TestMigrationReviewFindingsRebuttedHead_UpAndDown runs the migration
// through golang-migrate against real Postgres, in a database of its own
// migrated to the version before it (§26.1): a rebuttal that exists before
// it reads NULL, a head never recorded; the previous binary's rebuttal,
// naming no head, leaves the column as it was; the previous binary cannot
// boot on it; running the up again keeps the values; the down drops the
// column, guarded, keeping the rebuttal, and runs again.
func TestMigrationReviewFindingsRebuttedHead_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, rebuttedHeadMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	insert := func(hash string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
			VALUES ('acme/rebutted-head', 1, $1, 'high', 'a.go', 'A finding.')`, hash); err != nil {
			t.Fatalf("insert %s: %v", hash, err)
		}
	}
	// The previous binary's rebuttal write, which names no head.
	previousRebut := func(hash string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE review_findings SET status = 'rebutted', rebuttal_text = 'Answered.', rebutted_at = now() WHERE identity_hash = $1`, hash); err != nil {
			t.Fatalf("rebut %s: %v", hash, err)
		}
	}
	insert("existing")
	previousRebut("existing")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(rebuttedHeadMigration); err != nil {
		t.Fatalf("up to %d: %v", rebuttedHeadMigration, err)
	}
	read := func(hash string) (string, *string) {
		t.Helper()
		var status string
		var head *string
		if err := db.QueryRowContext(ctx, `SELECT status, rebutted_head_sha FROM review_findings WHERE identity_hash = $1`, hash).Scan(&status, &head); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return status, head
	}
	if status, head := read("existing"); status != "rebutted" || head != nil {
		t.Errorf("after the up, the existing rebuttal reads %s, %v; want rebutted, NULL", status, head)
	}
	insert("previous-binary")
	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET rebutted_head_sha = 'sha-earlier' WHERE identity_hash = 'previous-binary'`); err != nil {
		t.Fatalf("set an earlier head: %v", err)
	}
	previousRebut("previous-binary")
	if status, head := read("previous-binary"); status != "rebutted" || head == nil || *head != "sha-earlier" {
		t.Errorf("the previous binary's rebuttal reads %s, %v; want rebutted, the earlier head left as it was", status, head)
	}

	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET rebutted_head_sha = 'sha-kept' WHERE identity_hash = 'existing'`); err != nil {
		t.Fatalf("set the head: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(rebuttedHeadMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", rebuttedHeadMigration, err, rebuttedHeadMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(rebuttedHeadMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if _, head := read("existing"); head == nil || *head != "sha-kept" {
		t.Errorf("running the up again changed a stored head to %v; want sha-kept kept", head)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'review_findings' AND column_name = 'rebutted_head_sha'`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Errorf("after the down, the column remains")
	}
	if status, _ := func() (string, error) {
		var s string
		err := db.QueryRowContext(ctx, `SELECT status FROM review_findings WHERE identity_hash = 'existing'`).Scan(&s)
		return s, err
	}(); status != "rebutted" {
		t.Errorf("after the down, the rebuttal reads %q; want rebutted kept", status)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_rebutted_head.down.sql", rebuttedHeadMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(rebuttedHeadMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestMarkRebuttedAt_RecordsAndRewritesTheHead pins the store's rebuttal
// write (§26.1): MarkRebuttedAt records the head it is given with the
// status and the rebuttal; every rebuttal rewrites it, to NULL when
// MarkRebutted, which knows no head, records it.
func TestMarkRebuttedAt_RecordsAndRewritesTheHead(t *testing.T) {
	ctx := context.Background()
	findings := narvipg.NewReviewFindingStore(newTestPool(t))
	const repo, pr, hash = "acme/rebutted-head-store", int32(1), "h"
	if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: repo, PrNumber: pr, IdentityHash: hash, Severity: "high", FilePath: "a.go", Description: "A finding."}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	head := "sha-latest"
	row, err := findings.MarkRebuttedAt(ctx, repo, pr, hash, "Answered at a head.", pgtype.UUID{}, &head)
	if err != nil || row.Status != "rebutted" || row.RebuttalText == nil || *row.RebuttalText != "Answered at a head." || row.RebuttedHeadSha == nil || *row.RebuttedHeadSha != head {
		t.Errorf("MarkRebuttedAt = status %s, text %v, head %v, %v; want rebutted, the text, %s", row.Status, row.RebuttalText, row.RebuttedHeadSha, err, head)
	}
	row, err = findings.MarkRebutted(ctx, repo, pr, hash, "Answered again.", pgtype.UUID{})
	if err != nil || row.Status != "rebutted" || row.RebuttedHeadSha != nil {
		t.Errorf("MarkRebutted = status %s, head %v, %v; want rebutted, the head rewritten to NULL", row.Status, row.RebuttedHeadSha, err)
	}
	if _, err := findings.MarkRebuttedAt(ctx, repo, pr, "absent", "No such finding.", pgtype.UUID{}, &head); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("MarkRebuttedAt on no finding = %v, want pgx.ErrNoRows", err)
	}
}
