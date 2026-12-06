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

// This file runs the review_verdicts_reported_risk_level migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (technical plan §26.2 as amended).
// The up adds a nullable TEXT column with no default, leaving every row
// that exists NULL; the previous binary's verdict insert, which names its
// columns, leaves it NULL; the previous binary cannot boot on it, and
// forcing the version back keeps the values; the down drops it, guarded,
// and runs again once it is gone. It also pins the two query changes
// the derived risk makes beside it: a re-reported finding's severity follows its
// latest publication, and reported_risk_level round-trips through the
// store.

// reportedRiskLevelMigration is this migration's version.
const reportedRiskLevelMigration = 187

func TestMigrationReviewVerdictsReportedRiskLevel_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, reportedRiskLevelMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	column := func() string {
		t.Helper()
		var shape string
		err := db.QueryRowContext(ctx, `SELECT data_type || '/' || is_nullable || '/' || COALESCE(column_default, '') FROM information_schema.columns
			WHERE table_name = 'review_verdicts' AND column_name = 'reported_risk_level'`).Scan(&shape)
		if err != nil {
			return ""
		}
		return shape
	}
	insertPrevious := func(headSHA, risk string) {
		t.Helper()
		// The previous binary's insert, as it names its columns.
		if _, err := db.ExecContext(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
			VALUES ('acme/migration-187', 1, $1, $2, 'ok', '[]', 1, 'adequate', 'none', 'auto', 'needs_human')`, headSHA, risk); err != nil {
			t.Fatalf("the previous binary's verdict insert: %v", err)
		}
	}
	if got := column(); got != "" {
		t.Fatalf("reported_risk_level exists at %d (%s), want none", previousVersion, got)
	}
	insertPrevious("sha-before", "medium")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(reportedRiskLevelMigration); err != nil {
		t.Fatalf("up to %d: %v", reportedRiskLevelMigration, err)
	}
	if got, want := column(), "text/YES/"; got != want {
		t.Fatalf("reported_risk_level after the up = %q, want %q", got, want)
	}
	var nulls int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM review_verdicts WHERE reported_risk_level IS NULL AND risk_level = 'medium'`).Scan(&nulls); err != nil || nulls != 1 {
		t.Fatalf("existing rows with a NULL reported_risk_level = %d (%v), want the one row, its risk_level untouched", nulls, err)
	}

	insertPrevious("sha-during-rollout", "low")
	if _, err := db.ExecContext(ctx, `UPDATE review_verdicts SET reported_risk_level = 'low', risk_level = 'high' WHERE head_sha = 'sha-before'`); err != nil {
		t.Fatalf("record a raised verdict: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(reportedRiskLevelMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", reportedRiskLevelMigration, err, reportedRiskLevelMigration)
	}
	_ = pdb.Close()

	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(reportedRiskLevelMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", reportedRiskLevelMigration, err)
	}
	var kept string
	if err := db.QueryRowContext(ctx, `SELECT reported_risk_level FROM review_verdicts WHERE head_sha = 'sha-before'`).Scan(&kept); err != nil || kept != "low" {
		t.Fatalf("reported_risk_level after the up ran again = %q (%v), want it kept", kept, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if got := column(); got != "" {
		t.Fatalf("reported_risk_level still exists after the down: %s", got)
	}
	var risk string
	if err := db.QueryRowContext(ctx, `SELECT risk_level FROM review_verdicts WHERE head_sha = 'sha-before'`).Scan(&risk); err != nil || risk != "high" {
		t.Fatalf("risk_level after the down = %q (%v), want the derived risk kept", risk, err)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_verdicts_reported_risk_level.down.sql", reportedRiskLevelMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(reportedRiskLevelMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", reportedRiskLevelMigration, err)
	}
}

// TestUpsertReviewFinding_SeverityFollowsLatestPublication pins the
// latest-publication severity rule (§26.1) at the query: a re-report of the same identity overwrites
// severity, in either direction, and still preserves the finding's status.
func TestUpsertReviewFinding_SeverityFollowsLatestPublication(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	const repo = "acme/severity-latest"
	upsert := func(severity string) sqlcgen.ReviewFinding {
		t.Helper()
		row, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
			RepoFullName: repo, PrNumber: 7, IdentityHash: "hash-severity",
			Severity: severity, FilePath: "a.go", Description: "A finding.",
		})
		if err != nil {
			t.Fatalf("upsert at %s: %v", severity, err)
		}
		return row
	}

	if got := upsert("low").Severity; got != "low" {
		t.Fatalf("first publication severity = %q, want low", got)
	}
	if got := upsert("high").Severity; got != "high" {
		t.Errorf("re-report at high: severity = %q, want high", got)
	}
	if _, err := findings.MarkFixRecorded(ctx, repo, 7, "hash-severity"); err != nil {
		t.Fatalf("mark fix_recorded: %v", err)
	}
	row := upsert("medium")
	if row.Severity != "medium" {
		t.Errorf("re-report at medium: severity = %q, want medium", row.Severity)
	}
	if row.Status != "fix_recorded" {
		t.Errorf("status after the re-report = %q, want fix_recorded preserved", row.Status)
	}
}

// TestReviewVerdict_ReportedRiskLevelRoundTrips pins the insert column:
// the reviewer's own risk is stored beside the derived one, and a NULL is
// stored when none is given.
func TestReviewVerdict_ReportedRiskLevelRoundTrips(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	verdicts := narvipg.NewReviewVerdictStore(pool)
	low := "low"
	for _, tc := range []struct {
		name     string
		reported *string
	}{
		{"raised from low", &low},
		{"none given", nil},
	} {
		row, err := verdicts.Insert(ctx, sqlcgen.InsertReviewVerdictParams{
			RepoFullName: "acme/reported-risk", PrNumber: 3, HeadSha: "sha-" + tc.name,
			RiskLevel: "high", Premise: "ok", BlastRadius: []byte("[]"), FilesChanged: 1,
			TestsCoverage: "adequate", DocsDrift: "none", ProposedShippable: "auto", Shippable: "needs_human",
			ArchDecisionTags: []byte(`[]`), ArchDecisionRoots: []byte(`[]`), AncestorChain: []byte(`[]`),
			ReportedRiskLevel: tc.reported,
		})
		if err != nil {
			t.Fatalf("%s: insert: %v", tc.name, err)
		}
		if row.RiskLevel != "high" {
			t.Errorf("%s: risk_level = %q, want high", tc.name, row.RiskLevel)
		}
		switch {
		case tc.reported == nil && row.ReportedRiskLevel != nil:
			t.Errorf("%s: reported_risk_level = %q, want NULL", tc.name, *row.ReportedRiskLevel)
		case tc.reported != nil && (row.ReportedRiskLevel == nil || *row.ReportedRiskLevel != *tc.reported):
			t.Errorf("%s: reported_risk_level = %v, want %q", tc.name, row.ReportedRiskLevel, *tc.reported)
		}
	}
}

// TestListWithLiveEra_CarriesThePromotionFence pins the one read behind a
// PR's open findings (§26.1, §30.8): every finding of the PR, each with its
// repository's live era -- none while the repository has no settings row or
// is in shadow, the promotion's moment once promoted, none again after a
// demotion.
func TestListWithLiveEra_CarriesThePromotionFence(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	const repo = "acme/live-era-read"
	if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: repo, PrNumber: 4, IdentityHash: "h", Severity: "low", FilePath: "a.go", Description: "A finding."}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	era := func() (bool, int) {
		t.Helper()
		rows, err := findings.ListWithLiveEra(ctx, repo, 4)
		if err != nil {
			t.Fatalf("ListWithLiveEra: %v", err)
		}
		if len(rows) != 1 {
			return false, len(rows)
		}
		return rows[0].LiveEraSince.Valid, 1
	}
	if valid, n := era(); valid || n != 1 {
		t.Errorf("no settings row: era valid %v over %d rows, want none over 1", valid, n)
	}
	promoted, err := repoSettings.UpsertLiveEgressEnabled(ctx, repo, true)
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	rows, err := findings.ListWithLiveEra(ctx, repo, 4)
	if err != nil || len(rows) != 1 || !rows[0].LiveEraSince.Valid || !rows[0].LiveEraSince.Time.Equal(promoted.LiveEgressPromotedAt.Time) {
		t.Errorf("promoted: rows %+v (%v), want the promotion's moment %v", rows, err, promoted.LiveEgressPromotedAt.Time)
	}
	if _, err := repoSettings.UpsertLiveEgressEnabled(ctx, repo, false); err != nil {
		t.Fatalf("demote: %v", err)
	}
	if valid, _ := era(); valid {
		t.Error("demoted: era still set, want none")
	}
}
