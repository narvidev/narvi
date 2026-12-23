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
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/migrations"
)

// lastSeenHeadMigration is review_findings_last_seen_head's version.
const lastSeenHeadMigration = 206

// TestMigrationReviewFindingsLastSeenHead_UpAndDown runs the migration
// through golang-migrate against real Postgres, in a database of its own
// migrated to the version before it (§22.1.2's amendment): a row that
// exists before it reads NULL, an unknown head; the previous binary's
// insert, naming no head, does the same; the previous binary cannot boot
// on it; running the up again keeps the values; the down drops the column,
// guarded, and runs again.
func TestMigrationReviewFindingsLastSeenHead_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, lastSeenHeadMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	insert := func(hash string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
			VALUES ('acme/last-seen-head', 1, $1, 'high', 'a.go', 'A finding.')`, hash); err != nil {
			t.Fatalf("insert %s: %v", hash, err)
		}
	}
	insert("existing")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(lastSeenHeadMigration); err != nil {
		t.Fatalf("up to %d: %v", lastSeenHeadMigration, err)
	}
	read := func(hash string) *string {
		t.Helper()
		var head *string
		if err := db.QueryRowContext(ctx, `SELECT last_seen_head_sha FROM review_findings WHERE identity_hash = $1`, hash).Scan(&head); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return head
	}
	if head := read("existing"); head != nil {
		t.Errorf("after the up, the existing row reads %q; want NULL", *head)
	}
	insert("previous-binary")
	if head := read("previous-binary"); head != nil {
		t.Errorf("the previous binary's insert reads %q; want NULL", *head)
	}
	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET last_seen_head_sha = 'sha-kept' WHERE identity_hash = 'existing'`); err != nil {
		t.Fatalf("set the head: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(lastSeenHeadMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", lastSeenHeadMigration, err, lastSeenHeadMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(lastSeenHeadMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if head := read("existing"); head == nil || *head != "sha-kept" {
		t.Errorf("running the up again changed a stored head to %v; want sha-kept kept", head)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'review_findings' AND column_name = 'last_seen_head_sha'`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Errorf("after the down, the column remains")
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_last_seen_head.down.sql", lastSeenHeadMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(lastSeenHeadMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// refoundPublication is one verdict's publication of the finding the
// restated-after-fix tests follow: the head its turn was reviewed at (nil
// when the turn recorded none), its severity and rubric, whether it names
// what the reviewer could not read, and whether the verdict was delivered
// live.
type refoundPublication struct {
	head         *string
	severity     string
	rubric       int32
	couldNotRead bool
	live         bool
}

// refoundFinding is the description, file and identity the
// restated-after-fix tests publish.
const (
	refoundFile        = "internal/queue/drain.go"
	refoundDescription = "Drops the last message on shutdown."
	refoundHash        = "refound-finding"
)

// publishRefound upserts p for repo#pr through the store, as the verdict
// endpoint does.
func publishRefound(ctx context.Context, t *testing.T, findings *narvipg.ReviewFindingStore, repo string, pr int32, hash string, p refoundPublication) sqlcgen.ReviewFinding {
	t.Helper()
	params := sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repo, PrNumber: pr, IdentityHash: hash,
		Severity: p.severity, FilePath: refoundFile, Description: refoundDescription,
		LiveReported:    p.live,
		SeverityRubric:  p.rubric,
		RubricBlocking:  reviewpost.RatedBlockingUnderRubric(review.RiskLevel(p.severity), int(p.rubric)),
		LastSeenHeadSha: p.head,
	}
	if p.couldNotRead {
		kind, reference := string(reviewpost.CouldNotReadDependencySource), "example.com/queue@v2.1.0"
		params.CouldNotReadKind, params.CouldNotReadReference = &kind, &reference
	}
	row, err := findings.Upsert(ctx, params)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	return row
}

// TestUpsertReviewFinding_RestatedAfterFixLanded is the rule of
// §22.1.2's amendment through the real store: a verdict that restates a
// finding whose fix landed (fix_applied by apply-suggestion, fix_merged by
// the sentinel fix) returns it to open and records its head, live or in
// shadow, and the live tally the inbox, the Merge click and the worker read
// counts it again, by the same standing rules as a fresh finding (the
// rubric's sticky blocking, what the reviewer could not read); a fix that
// has not landed (fix_pending, fix_open), a fix recorded and never
// committed (fix_recorded, already blocking) and a rebuttal are kept; a
// verdict that restates another finding leaves the fixed one as it was;
// every re-report records its head, NULL when its turn recorded none.
func TestUpsertReviewFinding_RestatedAfterFixLanded(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	const repo = "acme/refound-finding"
	head := func(s string) *string { return &s }
	first := refoundPublication{head: head("sha-first"), severity: "medium", rubric: 2, live: true}
	restated := refoundPublication{head: head("sha-after-revert"), severity: "medium", rubric: 2, live: true}

	// Each reach brings the finding from open to its status through the
	// store's own writes, as the endpoints and workers that own them do.
	applied := func(t *testing.T, pr int32, _ pgtype.UUID) {
		if _, err := findings.MarkFixApplied(ctx, repo, pr, refoundHash, ""); err != nil {
			t.Fatalf("apply the suggestion: %v", err)
		}
	}
	recorded := func(t *testing.T, pr int32, _ pgtype.UUID) {
		if _, err := findings.MarkFixRecorded(ctx, repo, pr, refoundHash); err != nil {
			t.Fatalf("record the suggestion in shadow: %v", err)
		}
	}
	rebutted := func(t *testing.T, pr int32, _ pgtype.UUID) {
		if _, err := findings.MarkRebutted(ctx, repo, pr, refoundHash, "Drained by the caller.", pgtype.UUID{}); err != nil {
			t.Fatalf("rebut: %v", err)
		}
	}
	pending := func(t *testing.T, pr int32, child pgtype.UUID) {
		if _, err := findings.MarkFixPending(ctx, repo, pr, refoundHash, child); err != nil {
			t.Fatalf("claim the sentinel fix: %v", err)
		}
	}
	fixOpen := func(t *testing.T, pr int32, child pgtype.UUID) {
		pending(t, pr, child)
		if _, err := findings.MarkFixOpen(ctx, child, 900+pr); err != nil {
			t.Fatalf("open the fix pull request: %v", err)
		}
	}
	merged := func(t *testing.T, pr int32, child pgtype.UUID) {
		fixOpen(t, pr, child)
		if rows, err := findings.MarkFixMergedByFixSession(ctx, child); err != nil || len(rows) != 1 {
			t.Fatalf("merge the fix: %d rows, %v", len(rows), err)
		}
	}
	stayOpen := func(*testing.T, int32, pgtype.UUID) {}
	// confirmed: a later whole review confirmed the fix (§22.1.2), the
	// verdict endpoint's guarded write.
	confirmed := func(t *testing.T, pr int32, _ pgtype.UUID) {
		fixedHead, lastSeen := "sha-confirmed", "sha-first"
		if moved, err := findings.MarkFixed(ctx, sqlcgen.MarkReviewFindingFixedParams{RepoFullName: repo, PrNumber: pr, IdentityHash: refoundHash, FixedHeadSha: &fixedHead, FromStatus: "open", LastSeenHeadSha: &lastSeen}); err != nil || !moved {
			t.Fatalf("confirm the fix: moved %v, %v", moved, err)
		}
	}

	for i, tc := range []struct {
		name  string
		reach func(*testing.T, int32, pgtype.UUID)
		// restate is the later verdict's publication of the finding; nil
		// when that verdict restates another finding only.
		restate          *refoundPublication
		wantStatus       reviewpost.FindingStatus
		wantHead         *string
		wantStanding     reviewpost.Standing
		wantBlocking     int
		wantCouldNotRead int
	}{
		{"applied, restated by a live verdict", applied, &restated, reviewpost.FindingStatusOpen, head("sha-after-revert"), reviewpost.StandingBlocking, 1, 0},
		{"applied, restated by a verdict delivered in shadow", applied, &refoundPublication{head: head("sha-after-revert"), severity: "medium", rubric: 2}, reviewpost.FindingStatusOpen, head("sha-after-revert"), reviewpost.StandingBlocking, 1, 0},
		{"merged by the sentinel fix, restated", merged, &restated, reviewpost.FindingStatusOpen, head("sha-after-revert"), reviewpost.StandingBlocking, 1, 0},
		{"applied, restated by a turn that recorded no head", applied, &refoundPublication{severity: "medium", rubric: 2, live: true}, reviewpost.FindingStatusOpen, nil, reviewpost.StandingBlocking, 1, 0},
		{"applied, restated low after a rubric-rated medium: blocking stays sticky", applied, &refoundPublication{head: head("sha-after-revert"), severity: "low", rubric: 2, live: true}, reviewpost.FindingStatusOpen, head("sha-after-revert"), reviewpost.StandingBlocking, 1, 0},
		{"applied, restated naming what the reviewer could not read", applied, &refoundPublication{head: head("sha-after-revert"), severity: "medium", rubric: 2, couldNotRead: true, live: true}, reviewpost.FindingStatusOpen, head("sha-after-revert"), reviewpost.StandingCouldNotRead, 0, 1},
		{"the sentinel fix claimed, not landed", pending, &restated, reviewpost.FindingStatusFixPending, head("sha-after-revert"), reviewpost.StandingResolved, 0, 0},
		{"the sentinel fix pull request open, not landed", fixOpen, &restated, reviewpost.FindingStatusFixOpen, head("sha-after-revert"), reviewpost.StandingResolved, 0, 0},
		{"recorded in shadow, never committed", recorded, &restated, reviewpost.FindingStatusFixRecorded, head("sha-after-revert"), reviewpost.StandingBlocking, 1, 0},
		{"rebutted", rebutted, &restated, reviewpost.FindingStatusRebutted, head("sha-after-revert"), reviewpost.StandingDismissed, 0, 0},
		{"never fixed", stayOpen, &restated, reviewpost.FindingStatusOpen, head("sha-after-revert"), reviewpost.StandingBlocking, 1, 0},
		{"applied, a later verdict restating another finding only", applied, nil, reviewpost.FindingStatusFixApplied, head("sha-first"), reviewpost.StandingResolved, 1, 0},
		{"confirmed fixed, restated", confirmed, &restated, reviewpost.FindingStatusOpen, head("sha-after-revert"), reviewpost.StandingBlocking, 1, 0},
		{"confirmed fixed, a later verdict restating another finding only", confirmed, nil, reviewpost.FindingStatusFixed, head("sha-first"), reviewpost.StandingResolved, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := int32(i + 1)
			child := createTestSession(ctx, t, pool)
			publishRefound(ctx, t, findings, repo, pr, refoundHash, first)
			tc.reach(t, pr, child)

			if tc.restate != nil {
				publishRefound(ctx, t, findings, repo, pr, refoundHash, *tc.restate)
			} else {
				publishRefound(ctx, t, findings, repo, pr, "another-finding", restated)
			}

			row, err := findings.Get(ctx, repo, pr, refoundHash)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if row.Status != string(tc.wantStatus) {
				t.Errorf("status = %q, want %q", row.Status, tc.wantStatus)
			}
			if (row.LastSeenHeadSha == nil) != (tc.wantHead == nil) || (row.LastSeenHeadSha != nil && *row.LastSeenHeadSha != *tc.wantHead) {
				t.Errorf("last_seen_head_sha = %v, want %v", optionalHead(row.LastSeenHeadSha), optionalHead(tc.wantHead))
			}
			if got := appreviewverdict.StoredFindingsFromRows([]sqlcgen.ReviewFinding{row})[0].Standing(); got != tc.wantStanding {
				t.Errorf("standing = %q, want %q", got, tc.wantStanding)
			}
			tally, err := appreviewverdict.CountOpenFindings(ctx, findings, repo, pr)
			if err != nil {
				t.Fatalf("count the open findings: %v", err)
			}
			cnr := tally.Open.CouldNotRead
			if tally.Blocking() != tc.wantBlocking || cnr.High+cnr.Medium+cnr.Low != tc.wantCouldNotRead {
				t.Errorf("live tally = blocking %d, could not read %+v; want %d and %d", tally.Blocking(), cnr, tc.wantBlocking, tc.wantCouldNotRead)
			}
		})
	}
}

// TestUpsertReviewFinding_LateFixWriteKeepsTheReopen pins the status
// guards below the upsert after a reopen: once a verdict restating a
// finding the sentinel fix merged has returned it to open, a late write
// for that same fix session (its pull request opened, its merge recorded)
// matches no row and leaves the finding open and blocking.
func TestUpsertReviewFinding_LateFixWriteKeepsTheReopen(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	const repo, pr = "acme/refound-late-write", int32(1)
	head := "sha-after-revert"
	child := createTestSession(ctx, t, pool)

	publishRefound(ctx, t, findings, repo, pr, refoundHash, refoundPublication{severity: "high", live: true})
	if _, err := findings.MarkFixPending(ctx, repo, pr, refoundHash, child); err != nil {
		t.Fatalf("claim the sentinel fix: %v", err)
	}
	if _, err := findings.MarkFixOpen(ctx, child, 77); err != nil {
		t.Fatalf("open the fix pull request: %v", err)
	}
	if rows, err := findings.MarkFixMergedByFixSession(ctx, child); err != nil || len(rows) != 1 {
		t.Fatalf("merge the fix: %d rows, %v", len(rows), err)
	}
	if row := publishRefound(ctx, t, findings, repo, pr, refoundHash, refoundPublication{head: &head, severity: "high", live: true}); row.Status != string(reviewpost.FindingStatusOpen) {
		t.Fatalf("after the restating verdict, status = %q, want open", row.Status)
	}

	if _, err := findings.MarkFixOpen(ctx, child, 77); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a late fix-open write for the old fix session = %v, want pgx.ErrNoRows", err)
	}
	if rows, err := findings.MarkFixMergedByFixSession(ctx, child); err != nil || len(rows) != 0 {
		t.Errorf("a late merge write for the old fix session moved %d rows (%v), want none", len(rows), err)
	}
	row, err := findings.Get(ctx, repo, pr, refoundHash)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if row.Status != string(reviewpost.FindingStatusOpen) || row.LastSeenHeadSha == nil || *row.LastSeenHeadSha != head {
		t.Errorf("after the late writes, status %q at head %v; want open at %q", row.Status, optionalHead(row.LastSeenHeadSha), head)
	}
	tally, err := appreviewverdict.CountOpenFindings(ctx, findings, repo, pr)
	if err != nil || tally.Open.High != 1 {
		t.Errorf("live tally = %+v (%v), want one high blocking", tally.Open, err)
	}
}

// optionalHead reads an optional head for a failure message.
func optionalHead(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
