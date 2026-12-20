//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/migrations"
)

// fixedHeadMigration is review_findings_fixed_head's version.
const fixedHeadMigration = 215

// TestMigrationReviewFindingsFixedHead_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§22.1.2's amendment): a finding that exists
// before it reads NULL; the previous binary's writes, naming no such column,
// leave it as it was; the previous binary cannot boot on it; running the up
// again keeps the values; the down sets every fixed finding back to open,
// keeps every other row and status, drops the column, guarded, and runs
// again.
func TestMigrationReviewFindingsFixedHead_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, fixedHeadMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	insert := func(hash string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_findings (repo_full_name, pr_number, identity_hash, severity, file_path, description)
			VALUES ('acme/fixed-head', 1, $1, 'high', 'a.go', 'A finding.')`, hash); err != nil {
			t.Fatalf("insert %s: %v", hash, err)
		}
	}
	insert("existing")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(fixedHeadMigration); err != nil {
		t.Fatalf("up to %d: %v", fixedHeadMigration, err)
	}
	read := func(hash string) (string, *string) {
		t.Helper()
		var status string
		var head *string
		if err := db.QueryRowContext(ctx, `SELECT status, fixed_head_sha FROM review_findings WHERE identity_hash = $1`, hash).Scan(&status, &head); err != nil {
			t.Fatalf("read %s: %v", hash, err)
		}
		return status, head
	}
	if status, head := read("existing"); status != "open" || head != nil {
		t.Errorf("after the up, the existing finding reads %s, %v; want open, NULL", status, head)
	}
	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET status = 'fixed', fixed_head_sha = 'sha-confirmed' WHERE identity_hash = 'existing'`); err != nil {
		t.Fatalf("confirm the existing finding: %v", err)
	}
	insert("previous-binary")
	// The previous binary's rebuttal write, which names no fixed_head_sha.
	if _, err := db.ExecContext(ctx, `UPDATE review_findings SET status = 'rebutted', rebuttal_text = 'Answered.', rebutted_at = now() WHERE identity_hash = 'previous-binary'`); err != nil {
		t.Fatalf("the previous binary's rebuttal: %v", err)
	}
	if status, head := read("previous-binary"); status != "rebutted" || head != nil {
		t.Errorf("the previous binary's rebuttal reads %s, %v; want rebutted, NULL", status, head)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(fixedHeadMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", fixedHeadMigration, err, fixedHeadMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(fixedHeadMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if status, head := read("existing"); status != "fixed" || head == nil || *head != "sha-confirmed" {
		t.Errorf("running the up again changed the confirmed finding to %s, %v; want fixed at sha-confirmed", status, head)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'review_findings' AND column_name = 'fixed_head_sha'`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Errorf("after the down, the column remains")
	}
	statusOf := func(hash string) string {
		t.Helper()
		var status string
		if err := db.QueryRowContext(ctx, `SELECT status FROM review_findings WHERE identity_hash = $1`, hash).Scan(&status); err != nil {
			t.Fatalf("read %s after the down: %v", hash, err)
		}
		return status
	}
	// The previous binary reads fixed as not blocking and never reopens it:
	// the down hands every confirmed fix back to open, and nothing else.
	if got := statusOf("existing"); got != "open" {
		t.Errorf("after the down, the confirmed finding reads %q; want open", got)
	}
	if got := statusOf("previous-binary"); got != "rebutted" {
		t.Errorf("after the down, the rebutted finding reads %q; want rebutted kept", got)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_findings_fixed_head.down.sql", fixedHeadMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the column is gone: %v", err)
	}
	if err := m.Migrate(fixedHeadMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestReviewFindingStatusWrites_FixedAndItsLapse pins the store's writes
// behind a confirmed fix and its lapse (§22.1.2's amendment): MarkFixed
// moves a finding only from the status and baselines the decision read,
// recording the confirming head; the already-answered read lists a fixed
// finding, so the next review checks it again; a restatement, a rebuttal
// and Reopen (guarded on its status) each end the confirmation and clear
// its head.
func TestReviewFindingStatusWrites_FixedAndItsLapse(t *testing.T) {
	ctx := context.Background()
	findings := narvipg.NewReviewFindingStore(newTestPool(t))
	const repo = "acme/fixed-writes"
	head := func(s string) *string { return &s }
	confirm := func(pr int32, from string, lastSeen, rebutted *string) bool {
		t.Helper()
		moved, err := findings.MarkFixed(ctx, sqlcgen.MarkReviewFindingFixedParams{RepoFullName: repo, PrNumber: pr, IdentityHash: refoundHash, FixedHeadSha: head("sha-confirmed"), FromStatus: from, LastSeenHeadSha: lastSeen, RebuttedHeadSha: rebutted})
		if err != nil {
			t.Fatalf("MarkFixed: %v", err)
		}
		return moved
	}
	row := func(pr int32) sqlcgen.ReviewFinding {
		t.Helper()
		r, err := findings.Get(ctx, repo, pr, refoundHash)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		return r
	}
	published := refoundPublication{head: head("sha-first"), severity: "high", rubric: 2, live: true}

	t.Run("guarded on the status and the baselines read", func(t *testing.T) {
		const pr = 1
		publishRefound(ctx, t, findings, repo, pr, refoundHash, published)
		for _, tc := range []struct {
			name               string
			from               string
			lastSeen, rebutted *string
		}{
			{"another status", "rebutted", head("sha-first"), nil},
			{"another last-seen head", "open", head("sha-other"), nil},
			{"no last-seen head", "open", nil, nil},
			{"a rebuttal head where none is recorded", "open", head("sha-first"), head("sha-first")},
		} {
			if confirm(pr, tc.from, tc.lastSeen, tc.rebutted) {
				t.Errorf("%s: MarkFixed moved the finding", tc.name)
			}
		}
		if r := row(pr); r.Status != "open" || r.FixedHeadSha != nil {
			t.Errorf("after refused writes, the finding reads %s, %v; want open, NULL", r.Status, r.FixedHeadSha)
		}
		if !confirm(pr, "open", head("sha-first"), nil) {
			t.Fatal("MarkFixed with what was read moved nothing")
		}
		if r := row(pr); r.Status != "fixed" || r.FixedHeadSha == nil || *r.FixedHeadSha != "sha-confirmed" {
			t.Errorf("after the confirmation, the finding reads %s, %v; want fixed at sha-confirmed", r.Status, r.FixedHeadSha)
		}
		listed, err := findings.ListOpenAndRebutted(ctx, repo, pr)
		if err != nil || len(listed) != 1 || listed[0].Status != "fixed" {
			t.Errorf("the already-answered read lists %d findings (%v), want the fixed one", len(listed), err)
		}
	})

	t.Run("a rebutted finding, guarded on its rebuttal head", func(t *testing.T) {
		const pr = 2
		publishRefound(ctx, t, findings, repo, pr, refoundHash, published)
		if _, err := findings.MarkRebuttedAt(ctx, repo, pr, refoundHash, "Answered.", pgtype.UUID{}, head("sha-rebutted")); err != nil {
			t.Fatalf("rebut: %v", err)
		}
		if confirm(pr, "rebutted", head("sha-first"), head("sha-other")) {
			t.Error("MarkFixed moved a rebuttal whose head moved")
		}
		if !confirm(pr, "rebutted", head("sha-first"), head("sha-rebutted")) {
			t.Fatal("MarkFixed with the rebuttal head read moved nothing")
		}
		if _, err := findings.MarkRebuttedAt(ctx, repo, pr, refoundHash, "Not a defect after all.", pgtype.UUID{}, head("sha-later")); err != nil {
			t.Fatalf("rebut again: %v", err)
		}
		if r := row(pr); r.Status != "rebutted" || r.FixedHeadSha != nil {
			t.Errorf("a rebuttal after the confirmation reads %s, %v; want rebutted, NULL", r.Status, r.FixedHeadSha)
		}
	})

	t.Run("a restatement reopens it", func(t *testing.T) {
		const pr = 3
		publishRefound(ctx, t, findings, repo, pr, refoundHash, published)
		if !confirm(pr, "open", head("sha-first"), nil) {
			t.Fatal("confirm: moved nothing")
		}
		publishRefound(ctx, t, findings, repo, pr, refoundHash, refoundPublication{head: head("sha-revert"), severity: "high", rubric: 2, live: true})
		if r := row(pr); r.Status != "open" || r.FixedHeadSha != nil {
			t.Errorf("a restatement reads %s, %v; want open, NULL", r.Status, r.FixedHeadSha)
		}
	})

	t.Run("Reopen, guarded on its status", func(t *testing.T) {
		const pr = 4
		publishRefound(ctx, t, findings, repo, pr, refoundHash, published)
		if !confirm(pr, "open", head("sha-first"), nil) {
			t.Fatal("confirm: moved nothing")
		}
		if moved, err := findings.Reopen(ctx, repo, pr, refoundHash, "fix_applied"); err != nil || moved {
			t.Errorf("Reopen from another status moved %v (%v), want nothing", moved, err)
		}
		if moved, err := findings.Reopen(ctx, repo, pr, refoundHash, "fixed"); err != nil || !moved {
			t.Errorf("Reopen from fixed moved %v (%v), want it moved", moved, err)
		}
		if r := row(pr); r.Status != "open" || r.FixedHeadSha != nil {
			t.Errorf("after Reopen, the finding reads %s, %v; want open, NULL", r.Status, r.FixedHeadSha)
		}
	})
}

// TestListFindingStatementHistory pins the history read behind the lapse
// and the confirmation (§22.1.2's amendment): for each identity asked, the
// heads of the pull request's verdicts that reported it (not those that
// only carried it over, nor another pull request's, nor those of the pull
// request with the same number in another repository), and whether one of
// its rows holds its first publication; an identity with no row is absent.
func TestListFindingStatementHistory(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	verdicts := narvipg.NewReviewVerdictStore(pool)
	const repo = "acme/statement-history"
	verdictIn := func(repo string, pr int32, head string) pgtype.UUID {
		t.Helper()
		var id pgtype.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
			VALUES ($1, $2, $3, 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING id`, repo, pr, head).Scan(&id); err != nil {
			t.Fatalf("insert the verdict at %s: %v", head, err)
		}
		return id
	}
	verdict := func(pr int32, head string) pgtype.UUID { return verdictIn(repo, pr, head) }
	row := func(v pgtype.UUID, hash, presence string, first bool) {
		t.Helper()
		if err := verdicts.InsertFinding(ctx, sqlcgen.InsertReviewVerdictFindingParams{VerdictID: v, IdentityHash: hash, Presence: presence, Severity: "high", FirstPublication: first}); err != nil {
			t.Fatalf("insert a history row: %v", err)
		}
	}
	v1, v2, v3 := verdict(1, "sha-1"), verdict(1, "sha-2"), verdict(1, "sha-3")
	other := verdict(2, "sha-other")
	row(v1, "a", "reported", true)
	row(v2, "a", "carried_over", false)
	row(v3, "a", "reported", false)
	row(v2, "b", "reported", false)
	row(other, "a", "reported", false)
	// The same pull request number in another repository: neither its heads
	// nor its first publication are this one's.
	elsewhere := verdictIn("acme/statement-history-elsewhere", 1, "sha-elsewhere")
	row(elsewhere, "a", "reported", false)
	row(elsewhere, "b", "reported", true)

	got, err := verdicts.ListFindingStatementHistory(ctx, repo, 1, []string{"a", "b", "c"})
	if err != nil {
		t.Fatalf("ListFindingStatementHistory: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("%d rows, want a and b only: %+v", len(got), got)
	}
	slices.Sort(got[0].StatedHeads)
	if got[0].IdentityHash != "a" || !slices.Equal(got[0].StatedHeads, []string{"sha-1", "sha-3"}) || !got[0].HistoryComplete {
		t.Errorf("a = %+v, want stated at sha-1 and sha-3, history complete", got[0])
	}
	if got[1].IdentityHash != "b" || !slices.Equal(got[1].StatedHeads, []string{"sha-2"}) || got[1].HistoryComplete {
		t.Errorf("b = %+v, want stated at sha-2, history incomplete", got[1])
	}
}
