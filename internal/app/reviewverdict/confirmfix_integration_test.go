//go:build integration

package reviewverdict_test

import (
	"context"
	"reflect"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestApplyFindingStatuses pins the decision's writes in the verdict's
// transaction, through the real store (§22.1.2's amendment): a confirmation
// is written only when the status and the baselines the reads before the
// transaction judged are still those of the row; a read whose baseline
// moved since reads unread and confirms nothing; a verdict that is not
// whole confirms nothing; a fix applied at a head where the finding was
// stated lapses whatever the verdict's kind.
func TestApplyFindingStatuses(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	verdicts := narvipg.NewReviewVerdictStore(pool)
	const repo = "acme/apply-statuses"
	seed := func(t *testing.T, pr int32, hash string) {
		t.Helper()
		lastSeen := "sha-1"
		if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: repo, PrNumber: pr, IdentityHash: hash, Severity: "high", FilePath: "a.go", Description: "A finding.", LastSeenHeadSha: &lastSeen}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		var verdictID string
		if err := pool.QueryRow(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
			VALUES ($1, $2, 'sha-1', 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING id::text`, repo, pr).Scan(&verdictID); err != nil {
			t.Fatalf("seed the verdict: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity, first_publication) VALUES ($1::uuid, $2, 'reported', 'high', true)`, verdictID, hash); err != nil {
			t.Fatalf("seed the history: %v", err)
		}
	}
	apply := func(t *testing.T, pr int32, whole bool, head string, reads map[string]appreviewverdict.CodeRead, hash string) []reviewpost.StatusChange {
		t.Helper()
		stored, err := appreviewverdict.ReadStoredFindings(ctx, findings, repo, pr)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		changes, err := appreviewverdict.ApplyFindingStatuses(ctx, findings, verdicts, repo, pr, whole, head, stored, nil,
			[]reviewpost.MatchedOutcome{{IdentityHash: hash, Outcome: reviewpost.OutcomeFixed}}, reads)
		if err != nil {
			t.Fatalf("ApplyFindingStatuses: %v", err)
		}
		return changes
	}
	status := func(t *testing.T, pr int32, hash string) string {
		t.Helper()
		row, err := findings.Get(ctx, repo, pr, hash)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		return row.Status
	}
	changed := func(baselines ...string) map[string]appreviewverdict.CodeRead {
		return map[string]appreviewverdict.CodeRead{"f": {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusOpen, Baselines: baselines}}
	}

	for i, tc := range []struct {
		name  string
		whole bool
		reads map[string]appreviewverdict.CodeRead
		want  string
	}{
		{"the baselines read are the row's", true, changed("sha-1"), "fixed"},
		{"a baseline moved since the read", true, changed("sha-0"), "open"},
		{"read for another status", true, map[string]appreviewverdict.CodeRead{"f": {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusRebutted, Baselines: []string{"sha-1"}}}, "open"},
		{"never read", true, nil, "open"},
		{"not whole", false, changed("sha-1"), "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := int32(10 + i)
			seed(t, pr, "f")
			changes := apply(t, pr, tc.whole, "sha-2", tc.reads, "f")
			if got := status(t, pr, "f"); got != tc.want {
				t.Errorf("status = %s, want %s (changes %+v)", got, tc.want, changes)
			}
			wantChanges := []reviewpost.StatusChange(nil)
			if tc.want == "fixed" {
				wantChanges = []reviewpost.StatusChange{{IdentityHash: "f", From: reviewpost.FindingStatusOpen, To: reviewpost.FindingStatusFixed}}
			}
			if !reflect.DeepEqual(changes, wantChanges) {
				t.Errorf("changes = %+v, want %+v", changes, wantChanges)
			}
		})
	}

	t.Run("a fix applied lapses at a stated head, whatever the kind", func(t *testing.T) {
		const pr = 30
		seed(t, pr, "f")
		if _, err := findings.MarkFixApplied(ctx, repo, pr, "f"); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if changes := apply(t, pr, false, "sha-1", nil, "f"); len(changes) != 1 || status(t, pr, "f") != "open" {
			t.Errorf("changes %+v, status %s; want the lapse to open", changes, status(t, pr, "f"))
		}
	})
}
