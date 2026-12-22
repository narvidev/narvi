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

// rethinkMigration is review_findings_rethink's version.
const rethinkMigration = 221

// TestMigrationReviewFindingsRethink_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it (§26.1): rows that exist before it read every new
// column NULL; the previous binary's re-report leaves an escalation as it
// was; a head is stored only with the finding it belongs to, and an
// escalation recorded only on a reported history row; the previous binary
// cannot boot on it; running the up again keeps the values; the down drops
// every column, keeps the rows and the head an applied fix recorded, and
// runs again once the columns are gone.
func TestMigrationReviewFindingsRethink_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, rethinkMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("insert the existing finding", `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
		VALUES ('acme/rethink', 1, 'existing', 'high', 'a.go', 'A finding.')`)
	var verdictID string
	if err := db.QueryRowContext(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
		VALUES ('acme/rethink', 1, 'sha-1', 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING id`).Scan(&verdictID); err != nil {
		t.Fatalf("insert the verdict: %v", err)
	}
	exec("insert the existing history rows", `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity) VALUES ($1, 'existing', 'reported', 'high'), ($1, 'carried', 'carried_over', 'high')`, verdictID)

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(rethinkMigration); err != nil {
		t.Fatalf("up to %d: %v", rethinkMigration, err)
	}
	read := func() string {
		t.Helper()
		var got string
		if err := db.QueryRowContext(ctx, `SELECT concat_ws(',', COALESCE(f.rethink_after_identity, 'NULL'), COALESCE(f.rethink_after_head_sha, 'NULL'), COALESCE(h.rethink_escalated::text, 'NULL'))
			FROM review_findings f JOIN review_verdict_findings h USING (identity_hash) WHERE identity_hash = 'existing'`).Scan(&got); err != nil {
			t.Fatalf("read the finding: %v", err)
		}
		return got
	}
	if got := read(); got != "NULL,NULL,NULL" {
		t.Errorf("after the up, the existing rows read %s; want every column NULL", got)
	}

	exec("escalate the finding", `UPDATE review_findings SET rethink_after_identity = 'earlier', rethink_after_head_sha = 'sha-fixed', status = 'fix_applied', fixed_head_sha = 'sha-applied' WHERE identity_hash = 'existing'`)
	exec("record the escalation", `UPDATE review_verdict_findings SET rethink_escalated = true WHERE identity_hash = 'existing'`)
	// The previous binary's re-report, which names none of the columns.
	exec("the previous binary's re-report", `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
		VALUES ('acme/rethink', 1, 'existing', 'medium', 'a.go', 'A finding.')
		ON CONFLICT (repo_full_name, pr_number, identity_hash) DO UPDATE SET last_seen_at = now(), severity = EXCLUDED.severity`)
	const kept = "earlier,sha-fixed,true"
	if got := read(); got != kept {
		t.Errorf("after the previous binary's re-report, the rows read %s; want %s", got, kept)
	}

	for _, refused := range []struct {
		name, statement string
	}{
		{"a head without its finding", `UPDATE review_findings SET rethink_after_identity = NULL WHERE identity_hash = 'existing'`},
		{"an escalation on a carried-over row", `UPDATE review_verdict_findings SET rethink_escalated = false WHERE identity_hash = 'carried'`},
	} {
		if _, err := db.ExecContext(ctx, refused.statement); err == nil {
			t.Errorf("%s was accepted, want the CHECK to refuse it", refused.name)
		}
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(rethinkMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", rethinkMigration, err, rethinkMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(rethinkMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if got := read(); got != kept {
		t.Errorf("running the up again changed the rows to %s", got)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var after string
	if err := db.QueryRowContext(ctx, `SELECT concat_ws(',',
		(SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND column_name IN ('rethink_after_identity', 'rethink_after_head_sha', 'rethink_escalated')),
		(SELECT count(*) FROM review_verdict_findings), (SELECT status || '@' || fixed_head_sha FROM review_findings))`).Scan(&after); err != nil {
		t.Fatalf("read after the down: %v", err)
	}
	if after != "0,2,fix_applied@sha-applied" {
		t.Errorf("after the down, columns, history rows and the finding read %s; want 0,2,fix_applied@sha-applied", after)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_rethink.down.sql", rethinkMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	exec("the down, run again once the columns are gone", string(down))
	if err := m.Migrate(rethinkMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestReviewFindingStore_SetRethink pins the write behind an escalation
// (§26.1): it marks only the publication at the verdict's head, with the
// earlier finding and its head, or no head when none was recorded; it
// leaves the scope, the severity and the status as they were; and the next
// publication clears it.
func TestReviewFindingStore_SetRethink(t *testing.T) {
	ctx := context.Background()
	findings := narvipg.NewReviewFindingStore(newTestPool(t))
	const repo, pr, hash = "acme/set-rethink", int32(1), "returning"
	ptr := func(s string) *string { return &s }
	publish := func(head *string) sqlcgen.ReviewFinding {
		t.Helper()
		row, _, err := findings.UpsertPublication(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: repo, PrNumber: pr, IdentityHash: hash, Severity: "medium", FilePath: "a.go", Description: "d",
			LastSeenHeadSha: head, DefectClass: ptr("error_path"), DefectClassVersion: func() *int32 { v := int32(1); return &v }(), RepairScope: ptr("local")})
		if err != nil {
			t.Fatalf("publish: %v", err)
		}
		return row
	}
	set := func(head, after *string) bool {
		t.Helper()
		moved, err := findings.SetRethink(ctx, sqlcgen.SetReviewFindingRethinkParams{RepoFullName: repo, PrNumber: pr, IdentityHash: hash, RethinkAfterIdentity: ptr("earlier"), RethinkAfterHeadSha: after, LastSeenHeadSha: head})
		if err != nil {
			t.Fatalf("SetRethink: %v", err)
		}
		return moved
	}
	for _, head := range []*string{ptr("sha-1"), nil} {
		before := publish(head)
		if before.RethinkAfterIdentity != nil || before.RethinkAfterHeadSha != nil {
			t.Fatalf("a publication kept the escalation %v at %v", before.RethinkAfterIdentity, before.RethinkAfterHeadSha)
		}
		if set(ptr("sha-elsewhere"), ptr("sha-fixed")) {
			t.Error("SetRethink marked a publication at another head")
		}
		for _, after := range []*string{ptr("sha-fixed"), nil} {
			if !set(head, after) {
				t.Fatal("SetRethink marked nothing at the publication's head")
			}
			got, err := findings.Get(ctx, repo, pr, hash)
			if err != nil {
				t.Fatalf("get the finding: %v", err)
			}
			if got.RethinkAfterIdentity == nil || *got.RethinkAfterIdentity != "earlier" || (got.RethinkAfterHeadSha == nil) != (after == nil) || (after != nil && *got.RethinkAfterHeadSha != *after) {
				t.Errorf("the finding names %v at %v, want earlier at %v", got.RethinkAfterIdentity, got.RethinkAfterHeadSha, after)
			}
			if got.Severity != before.Severity || got.Status != before.Status || *got.RepairScope != "local" || *got.DefectClass != "error_path" {
				t.Errorf("SetRethink changed the finding to %+v", got)
			}
		}
	}
	if row := publish(ptr("sha-2")); row.RethinkAfterIdentity != nil || row.RethinkAfterHeadSha != nil {
		t.Errorf("the next publication kept the escalation %v at %v", row.RethinkAfterIdentity, row.RethinkAfterHeadSha)
	}
}
