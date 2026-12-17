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
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/migrations"
)

// couldNotReadMigration is review_findings_could_not_read's version.
const couldNotReadMigration = 205

// TestMigrationReviewFindingsCouldNotRead_UpAndDown runs the migration
// through golang-migrate against real Postgres, in a database of its own
// migrated to the version before it (§26.1): a row that exists before it
// reads both columns NULL, so it names nothing the reviewer could not read
// and its standing is unchanged; the previous binary's insert, naming
// neither column, does the same; the CHECK refuses a kind without a
// reference and a reference without a kind; the previous binary cannot
// boot on it; running the up again keeps the values; the down drops both
// columns and the constraint, guarded, and runs again.
func TestMigrationReviewFindingsCouldNotRead_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, couldNotReadMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	insert := func(hash string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
			VALUES ('acme/could-not-read', 1, $1, 'high', 'a.go', 'A finding.')`, hash); err != nil {
			t.Fatalf("insert %s: %v", hash, err)
		}
	}
	insert("existing")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(couldNotReadMigration); err != nil {
		t.Fatalf("up to %d: %v", couldNotReadMigration, err)
	}
	read := func(hash string) (kind, reference *string) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT could_not_read_kind, could_not_read_reference FROM review_findings WHERE identity_hash = $1`, hash).Scan(&kind, &reference); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return kind, reference
	}
	if kind, reference := read("existing"); kind != nil || reference != nil {
		t.Errorf("after the up, the existing row reads %v, %v; want both NULL", kind, reference)
	}
	insert("previous-binary")
	if kind, reference := read("previous-binary"); kind != nil || reference != nil {
		t.Errorf("the previous binary's insert reads %v, %v; want both NULL", kind, reference)
	}
	for _, set := range []string{
		`could_not_read_kind = 'runtime_setting'`,
		`could_not_read_reference = 'RETRY_LIMIT'`,
	} {
		if _, err := db.ExecContext(ctx, `UPDATE review_findings SET `+set+` WHERE identity_hash = 'existing'`); err == nil {
			t.Errorf("SET %s alone was accepted, want the CHECK to refuse one column without the other", set)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET could_not_read_kind = 'runtime_setting', could_not_read_reference = 'RETRY_LIMIT' WHERE identity_hash = 'existing'`); err != nil {
		t.Fatalf("set both columns: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(couldNotReadMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", couldNotReadMigration, err, couldNotReadMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(couldNotReadMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if kind, reference := read("existing"); kind == nil || *kind != "runtime_setting" || reference == nil || *reference != "RETRY_LIMIT" {
		t.Errorf("running the up again changed a stored row to %v, %v; want runtime_setting, RETRY_LIMIT kept", kind, reference)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'review_findings' AND column_name IN ('could_not_read_kind', 'could_not_read_reference')`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Errorf("after the down, %d of the two columns remain", columns)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_could_not_read.down.sql", couldNotReadMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the columns are gone: %v", err)
	}
	if err := m.Migrate(couldNotReadMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestUpsertReviewFinding_CouldNotReadFollowsLatest pins the upsert's two
// columns (§26.1): they follow the finding's latest publication, like
// severity -- named, then named otherwise, then named nothing -- and the
// store reads them back into StoredFinding.CouldNotRead, which decides the
// standing. No status is rewritten.
func TestUpsertReviewFinding_CouldNotReadFollowsLatest(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	str := func(s string) *string { return &s }
	publish := func(kind, reference *string) sqlcgen.ReviewFinding {
		t.Helper()
		row, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
			RepoFullName: "acme/could-not-read-latest", PrNumber: 9, IdentityHash: "h", Severity: "high", FilePath: "a.go", Description: "A finding.",
			CouldNotReadKind: kind, CouldNotReadReference: reference,
		})
		if err != nil {
			t.Fatalf("upsert: %v", err)
		}
		return row
	}
	for _, step := range []struct {
		name         string
		kind, ref    *string
		wantStanding reviewpost.Standing
		want         *reviewpost.CouldNotRead
	}{
		{"named: a dependency's source", str("dependency_source"), str("example.com/client@v1.4.0"), reviewpost.StandingCouldNotRead, &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadDependencySource, Reference: "example.com/client@v1.4.0"}},
		{"named otherwise: an external service", str("external_service"), str("https://billing.example.com"), reviewpost.StandingCouldNotRead, &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadExternalService, Reference: "https://billing.example.com"}},
		{"named nothing: blocking again", nil, nil, reviewpost.StandingBlocking, nil},
	} {
		row := publish(step.kind, step.ref)
		got := appreviewverdict.StoredFindingsFromRows([]sqlcgen.ReviewFinding{row})[0]
		if row.Status != "open" {
			t.Errorf("%s: status %q, want open", step.name, row.Status)
		}
		if (got.CouldNotRead == nil) != (step.want == nil) || (got.CouldNotRead != nil && *got.CouldNotRead != *step.want) {
			t.Errorf("%s: CouldNotRead = %+v, want %+v", step.name, got.CouldNotRead, step.want)
		}
		if got.Standing() != step.wantStanding {
			t.Errorf("%s: Standing() = %q, want %q", step.name, got.Standing(), step.wantStanding)
		}
	}
}
