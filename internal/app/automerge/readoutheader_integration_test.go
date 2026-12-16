//go:build integration

package automerge_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/app/ports"
)

// TestReadoutHeader_AutoMergeIgnoresIt is the exit criterion for the
// auto-merge worker: an armed repository's pull request is merged when its
// verdict's class is auto and left alone when it is needs_human, whatever
// the verdict's readout header columns (§26.1 item 1, migrations/000203)
// hold -- both empty, what the verdict's insert writes for an auto verdict,
// or a contrary story a reader of either column would act on.
func TestReadoutHeader_AutoMergeIgnoresIt(t *testing.T) {
	states := []struct {
		name, whyLine, blockers string
	}{
		{"both columns empty", "NULL", "NULL"},
		{"a why-line and no blocker", "'Bumps a patch version.'", "'[]'::jsonb"},
		{"no why-line and a block-level blocker", "''", `'[{"input":"risk_level","value":"high","level":"block"}]'::jsonb`},
	}
	for _, class := range []struct {
		shippable  string
		wantMerges int
	}{
		{"auto", 1},
		{"needs_human", 0},
	} {
		for i, state := range states {
			t.Run(class.shippable+"/"+state.name, func(t *testing.T) {
				rig := newAutomergeTestRig(t)
				ctx := context.Background()
				repoFullName := fmt.Sprintf("acme/automerge-readout-header-%s-%d", class.shippable, i)
				const prNumber = 297
				const head = "sha-297"
				htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, prNumber, head)
				if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
					t.Fatalf("arm auto-merge: %v", err)
				}
				if _, err := rig.pool.Exec(ctx, `UPDATE review_verdicts SET shippable = $3, why_line = `+state.whyLine+`, shippable_blockers = `+state.blockers+`
					WHERE repo_full_name = $1 AND pr_number = $2`, repoFullName, prNumber, class.shippable); err != nil {
					t.Fatalf("set the verdict's class and header: %v", err)
				}

				sc := &fakeAutoMergeSourceControl{
					prsByKey: map[string]ports.OpenPR{
						fmt.Sprintf("%s#%d", repoFullName, prNumber): {
							Owner: "acme", Repo: repoFullName[len("acme/"):], Number: prNumber, HTMLURL: htmlURL,
							HeadSHA: head, BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
						},
					},
					mergeSHA: "merged-commit-sha",
				}
				if err := rig.newWorker(t, sc).PumpOnce(ctx, time.Now()); err != nil {
					t.Fatalf("PumpOnce() error = %v", err)
				}
				if got := sc.mergeCallCount(); got != class.wantMerges {
					t.Errorf("MergePR call count = %d, want %d, as with both columns empty", got, class.wantMerges)
				}
			})
		}
	}
}
