//go:build integration

package automerge_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
)

// TestPumpOnce_Armed_VerdictRecordedBeforeTheFindingAwareClassNeverMerges
// pins the first bump of the eligibility policy version (technical plan
// §21.1) on the unattended path: an armed repository's candidate whose
// auto verdict was recorded at version 1 -- classed before its class
// counted open findings and contested points (§26.1) -- is refused for the
// earlier policy and never merged, and records no outcome; the same
// candidate recorded under the current policy merges. The refused version
// is the literal 1, never relative to CurrentPolicyVersion, so undoing the
// bump fails here.
func TestPumpOnce_Armed_VerdictRecordedBeforeTheFindingAwareClassNeverMerges(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()

	for i, tc := range []struct {
		name       string
		policy     int
		wantMerges int
	}{
		{"recorded before the finding-aware class", 1, 0},
		{"recorded before a finding's standing decided what it holds", 2, 0},
		{"recorded under the current policy", autoapproval.CurrentPolicyVersion, 1},
	} {
		n := int32(41 + i)
		t.Run(tc.name, func(t *testing.T) {
			repo := fmt.Sprintf("automerge-policy-bump-%d", n)
			repoFullName := "acme/" + repo
			head := fmt.Sprintf("sha-%d", n)
			htmlURL := rig.seedEligiblePRAtPolicy(ctx, t, repoFullName, n, head, tc.policy)
			if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
				t.Fatalf("upsert auto-approval settings: %v", err)
			}
			sc := &fakeAutoMergeSourceControl{
				prsByKey: map[string]ports.OpenPR{
					fmt.Sprintf("%s#%d", repoFullName, n): {
						Owner: "acme", Repo: repo, Number: int(n), HTMLURL: htmlURL,
						HeadSHA: head, BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
					},
				},
				mergeSHA: "merged-commit-sha",
			}

			// The worker's own re-validation, called as the worker calls
			// it, names why: the earlier policy, nothing else.
			res, err := decisioninbox.RevalidateForAutoMerge(ctx, rig.deps(sc).DecisionInbox, sc, decisioninbox.NewRequiredChecksMemo(), repoFullName, int(n), "bot-token")
			ok, reason := res.OK, res.Reason
			if err != nil {
				t.Fatalf("RevalidateForAutoMerge() error = %v, want nil", err)
			}
			if wantOK := tc.wantMerges == 1; ok != wantOK {
				t.Fatalf("RevalidateForAutoMerge() ok = %v (%q), want %v", ok, reason, wantOK)
			}
			if want := ": " + string(autoapproval.ReasonPolicyVersionMismatch); !ok && !strings.HasSuffix(reason, want) {
				t.Fatalf("RevalidateForAutoMerge() reason = %q, want it to end with %q", reason, want)
			}

			worker := rig.newWorker(t, sc)
			if err := worker.PumpOnce(ctx, time.Now()); err != nil {
				t.Fatalf("PumpOnce() error = %v, want nil", err)
			}
			if got := sc.mergeCallCount(); got != tc.wantMerges {
				t.Fatalf("MergePR call count = %d, want %d", got, tc.wantMerges)
			}
			total, _, err := narvipg.NewAutoApprovalOutcomeStore(rig.pool).CountInWindow(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
			if err != nil {
				t.Fatalf("count auto-approval outcomes: %v", err)
			}
			if total != int64(tc.wantMerges) {
				t.Errorf("outcomes recorded = %d, want %d: only a merge records one", total, tc.wantMerges)
			}
		})
	}
}
