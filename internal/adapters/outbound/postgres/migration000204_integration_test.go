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
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/migrations"
)

// severityRubricMigration is review_findings_severity_rubric's version.
const severityRubricMigration = 204

// TestMigrationReviewFindingsSeverityRubric_UpAndDown runs the migration
// through golang-migrate against real Postgres, in a database of its own
// migrated to the version before it (§26.1): a row that exists before it
// reads severity_rubric 0 and rubric_blocking false, so its low severity
// keeps blocking; the previous binary's insert, naming neither column,
// takes the same defaults; a negative version is refused; the previous
// binary cannot boot on it; running the up again keeps the values; the
// down drops both columns, guarded, and runs again.
func TestMigrationReviewFindingsSeverityRubric_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, severityRubricMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	insert := func(hash string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
			VALUES ('acme/rubric', 1, $1, 'low', 'a.go', 'A finding.')`, hash); err != nil {
			t.Fatalf("insert %s: %v", hash, err)
		}
	}
	insert("existing")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(severityRubricMigration); err != nil {
		t.Fatalf("up to %d: %v", severityRubricMigration, err)
	}
	read := func(hash string) (rubric int, blocking bool) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT severity_rubric, rubric_blocking FROM review_findings WHERE identity_hash = $1`, hash).Scan(&rubric, &blocking); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return rubric, blocking
	}
	if rubric, blocking := read("existing"); rubric != 0 || blocking {
		t.Errorf("after the up, the existing row reads rubric %d, blocking %v; want 0, false (rated before the rubric)", rubric, blocking)
	}
	insert("previous-binary")
	if rubric, blocking := read("previous-binary"); rubric != 0 || blocking {
		t.Errorf("the previous binary's insert reads rubric %d, blocking %v; want the defaults 0, false", rubric, blocking)
	}
	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET severity_rubric = -1 WHERE identity_hash = 'existing'`); err == nil {
		t.Error("a negative severity_rubric was accepted, want the CHECK to refuse it")
	}
	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET severity_rubric = 1, rubric_blocking = true WHERE identity_hash = 'existing'`); err != nil {
		t.Fatalf("set the columns: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(severityRubricMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", severityRubricMigration, err, severityRubricMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(severityRubricMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if rubric, blocking := read("existing"); rubric != 1 || !blocking {
		t.Errorf("running the up again changed a stored row to rubric %d, blocking %v; want 1, true kept", rubric, blocking)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'review_findings' AND column_name IN ('severity_rubric', 'rubric_blocking')`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Errorf("after the down, %d of the two columns remain", columns)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_severity_rubric.down.sql", severityRubricMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the columns are gone: %v", err)
	}
	if err := m.Migrate(severityRubricMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestUpsertReviewFinding_SeverityRubricSticky pins the upsert's two
// columns (§26.1) and what the standing reads from them: the rubric
// version follows the latest publication, like severity; rubric_blocking
// is ORed in and never cleared, so a finding published high under the
// rubric and then low keeps blocking, a coverage finding included; a
// finding published high before the rubric and then low under it is
// optional; a server-built finding that names neither column publishes at
// rubric 0 and leaves the flag as it was. No status is rewritten.
func TestUpsertReviewFinding_SeverityRubricSticky(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	publish := func(hash string, kind *string, severity string, rubric int32, blocking bool) sqlcgen.ReviewFinding {
		t.Helper()
		row, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
			RepoFullName: "acme/rubric-sticky", PrNumber: 7, IdentityHash: hash, SentinelKind: kind, Severity: severity, FilePath: "a.go", Description: "A finding " + hash + ".",
			SeverityRubric: rubric, RubricBlocking: blocking,
		})
		if err != nil {
			t.Fatalf("upsert %s: %v", hash, err)
		}
		return row
	}
	standing := func(row sqlcgen.ReviewFinding) reviewpost.Standing {
		return appreviewverdict.StoredFindingsFromRows([]sqlcgen.ReviewFinding{row})[0].Standing()
	}

	type publication struct {
		severity string
		rubric   int32
	}
	coverage := "coverage"
	tests := []struct {
		name         string
		kind         *string
		publications []publication
		wantSeverity string
		wantRubric   int32
		wantBlocking bool
		wantStanding reviewpost.Standing
	}{
		{"low under the rubric: optional", nil, []publication{{"low", 1}}, "low", 1, false, reviewpost.StandingOptional},
		{"high then low under the rubric: sticky, blocking", nil, []publication{{"high", 1}, {"low", 1}}, "low", 1, true, reviewpost.StandingBlocking},
		{"high before the rubric, then low under it: optional", nil, []publication{{"high", 0}, {"low", 1}}, "low", 1, false, reviewpost.StandingOptional},
		{"low under the rubric, then low before it: rated before the rubric, blocking", nil, []publication{{"low", 1}, {"low", 0}}, "low", 0, false, reviewpost.StandingBlocking},
		{"medium under the rubric, then a server-built publication: the flag kept", nil, []publication{{"medium", 1}, {"low", 0}}, "low", 0, true, reviewpost.StandingBlocking},
		{"coverage low under the rubric: a suggestion", &coverage, []publication{{"low", 1}}, "low", 1, false, reviewpost.StandingSuggestion},
		{"coverage high then low under the rubric: sticky, blocking", &coverage, []publication{{"high", 1}, {"low", 1}}, "low", 1, true, reviewpost.StandingBlocking},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hash := fmt.Sprintf("h%d", i)
			var row sqlcgen.ReviewFinding
			for _, p := range tc.publications {
				row = publish(hash, tc.kind, p.severity, p.rubric, reviewpost.RatedBlockingUnderRubric(review.RiskLevel(p.severity), int(p.rubric)))
			}
			if row.Severity != tc.wantSeverity || row.SeverityRubric != tc.wantRubric || row.RubricBlocking != tc.wantBlocking || row.Status != "open" {
				t.Errorf("row = severity %q, rubric %d, blocking %v, status %q; want %q, %d, %v, open", row.Severity, row.SeverityRubric, row.RubricBlocking, row.Status, tc.wantSeverity, tc.wantRubric, tc.wantBlocking)
			}
			if got := standing(row); got != tc.wantStanding {
				t.Errorf("Standing() = %q, want %q", got, tc.wantStanding)
			}
		})
	}
}
