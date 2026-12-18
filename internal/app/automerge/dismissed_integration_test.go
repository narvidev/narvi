//go:build integration

package automerge_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/guard"
)

// TestAutoMerge_DismissedFindingHoldsTheWorker drives the real worker
// (§26.1, §21.2): with auto-merge armed, two candidates that are otherwise
// eligible at their head, one with a finding a person rebutted there, the
// other with none. Over two ticks the worker merges the second and never
// the first: the dismissed finding holds it, counted at the host
// auto_merge_tick as dismissed_findings evaluated and refused once, for a
// person.
func TestAutoMerge_DismissedFindingHoldsTheWorker(t *testing.T) {
	rig := newAutomergeTestRig(t)
	rig.guardCount = guardcount.NewRecorder(rig.pool)
	ctx := context.Background()
	const repoFullName = "acme/automerge-dismissed"
	const heldKey, clearKey = repoFullName + "#31", repoFullName + "#32"

	heldURL := rig.seedEligiblePR(ctx, t, repoFullName, 31, "sha-31")
	clearURL := rig.seedEligiblePR(ctx, t, repoFullName, 32, "sha-32")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("arm auto-merge: %v", err)
	}
	findings := narvipg.NewReviewFindingStore(rig.pool)
	if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName, PrNumber: 31, IdentityHash: "dismissed",
		Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.",
	}); err != nil {
		t.Fatalf("seed the finding: %v", err)
	}
	head := "sha-31"
	if _, err := findings.MarkRebuttedAt(ctx, repoFullName, 31, "dismissed", "The value is redacted before this call.", pgtype.UUID{}, &head); err != nil {
		t.Fatalf("rebut the finding: %v", err)
	}
	pr := func(number int, htmlURL, headSHA string) ports.OpenPR {
		return ports.OpenPR{
			Owner: "acme", Repo: "automerge-dismissed", Number: number, HTMLURL: htmlURL,
			HeadSHA: headSHA, BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
		}
	}
	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{heldKey: pr(31, heldURL, "sha-31"), clearKey: pr(32, clearURL, "sha-32")},
		mergeSHA: "merged-commit-sha",
	}
	worker := rig.newWorker(t, sc)

	dismissed := string(guard.CriterionDismissedFindings)
	evaluated0 := tickCounter(t, "guard_cases_evaluated_total", map[string]string{"guard": dismissed})
	refused0 := tickCounter(t, "guard_cases_refused_total", map[string]string{"guard": dismissed, "reason": string(autoapproval.CriterionKindNeedsPerson)})
	for range 2 {
		if err := worker.PumpOnce(ctx, time.Now()); err != nil {
			t.Fatalf("PumpOnce() error = %v", err)
		}
	}
	sc.mu.Lock()
	var merged []int
	for _, call := range sc.mergeCalls {
		merged = append(merged, call.Number)
	}
	sc.mu.Unlock()
	if len(merged) == 0 || slices.Contains(merged, 31) {
		t.Fatalf("MergePR called for %v, want the candidate with no dismissed finding (#32) and never #31", merged)
	}
	var reasons []string
	rows, err := rig.pool.Query(ctx, `SELECT guard, COALESCE(refused_reason, '') FROM guard_cases WHERE host = 'auto_merge_tick' AND subject_ref = $1 AND guard = $2`, heldKey, dismissed)
	if err != nil {
		t.Fatalf("read the held candidate's case: %v", err)
	}
	for rows.Next() {
		var g, reason string
		if err := rows.Scan(&g, &reason); err != nil {
			rows.Close()
			t.Fatalf("scan a case row: %v", err)
		}
		reasons = append(reasons, reason)
	}
	rows.Close()
	if len(reasons) != 1 || reasons[0] != string(autoapproval.CriterionKindNeedsPerson) {
		t.Errorf("the held candidate's dismissed_findings case rows %v, want one, refused for needs_person", reasons)
	}
	evaluated := tickCounter(t, "guard_cases_evaluated_total", map[string]string{"guard": dismissed}) - evaluated0
	refused := tickCounter(t, "guard_cases_refused_total", map[string]string{"guard": dismissed, "reason": string(autoapproval.CriterionKindNeedsPerson)}) - refused0
	if evaluated != 2 || refused != 1 {
		t.Errorf("dismissed_findings counted evaluated %d, refused %d; want 2 (one case per candidate) and 1 (the held one), each once over two ticks", evaluated, refused)
	}
}
