//go:build integration

package sessionactor

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// TestReviewRetriggerDebounceTimer_PromptIsTheSharedComposition wires all
// three context fetchers into the automatic re-review lane -- a learned
// false-positive pattern, an already-answered finding, and a prior
// verdict's architecture decision on another pull request -- and pins the
// persisted prompt to EXACTLY reviewcontext.ComposeReviewTurnPrompt over
// the three blocks, the lane's base text, and the context the lane
// fetched with ApplyReviewDepth at the turn's depth. Dropping any block,
// or composing anything else, fails it; the review bench hashes this same
// composition (internal/evalbench). The turn records the identities its
// block lists (turns.review_given_findings, §22.1.2's amendment).
func TestReviewRetriggerDebounceTimer_PromptIsTheSharedComposition(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newAutoRetriggerFixture(ctx, t, pool)
	if _, err := f.repoSettings.UpsertAutoRetriggerReviewToggle(ctx, f.repoFullName, true); err != nil {
		t.Fatalf("enable auto-retrigger-review: %v", err)
	}
	f.setPendingHeadSHA(ctx, t, "sha-pending-shared-composition")
	f.armDebounceTimer(ctx, t)

	const advisoryReason = "A context-bounded loop is not unbounded."
	if _, _, err := narvipg.NewFalsePositivePatternStore(pool).Upsert(ctx, f.repoFullName, 1001, "issue_comment", advisoryReason, pgtype.UUID{}); err != nil {
		t.Fatalf("seed false-positive pattern: %v", err)
	}
	finding := sqlcgen.UpsertReviewFindingParams{
		RepoFullName: f.repoFullName,
		PrNumber:     f.prNumber,
		IdentityHash: "abababababababababababababababababababababababababababababababab",
		Severity:     "medium",
		FilePath:     "internal/foo/bar.go",
		Description:  "The retry loop has no upper bound.",
	}
	if _, err := narvipg.NewReviewFindingStore(pool).Upsert(ctx, finding); err != nil {
		t.Fatalf("seed review finding: %v", err)
	}
	decision := reviewpost.ArchDecision{Decision: "Retries live in one helper.", RejectedAlternative: "A loop per call site.", ConventionConformance: "Follows the timeout table."}
	otherPR := f.prNumber + 100
	seedArchDecisionVerdict(ctx, t, pool, f.repoFullName, otherPR, decision)

	diffFetcher := &fakeReviewDiffFetcher{nextHeadSHA: "sha-live-shared", nextBaseRef: "main", nextDiff: "diff --git a/internal/foo/baz.go b/internal/foo/baz.go\n+changed\n"}
	r := newAutoRetriggerRegistry(ctx, t, pool, diffFetcher)
	fireDebounceTimer(ctx, t, r, f)

	turns, err := f.turns.ListForSession(ctx, f.sessionID)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	if len(turns) != 1 || turns[0].Prompt == nil || turns[0].ReviewDepth == nil {
		t.Fatalf("want one turn with a prompt and a review depth, got %+v", turns)
	}

	owner, repo, ok := reposource.SplitFullName(f.repoFullName)
	if !ok {
		t.Fatalf("split %q", f.repoFullName)
	}
	fetched := reviewcontext.Fetch(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), diffFetcher, platform.DefaultTimeouts(), owner, repo, f.prNumber, "test-token", nil)
	prCtx := reviewcontext.ApplyReviewDepth(fetched, domainreviewtriage.DefaultConfig(), domainreviewtriage.ReviewDepth(*turns[0].ReviewDepth))
	want := reviewcontext.ReviewPromptBlocks{
		AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts(reviewpost.MarkRetired([]reviewpost.ReconciledFinding{{
			IdentityHash: finding.IdentityHash, FilePath: finding.FilePath, Description: finding.Description, Status: reviewpost.FindingStatusOpen,
		}}, prCtx.ChangedPaths, prCtx.DiffTruncated)),
		PriorDecisions: knowledge.RenderPriorDecisionsBlock([]knowledge.Candidate{{
			PRNumber: otherPR, Decision: decision.Decision, RejectedAlternative: decision.RejectedAlternative, ConventionConformance: decision.ConventionConformance,
		}}),
		Advisory: falsepositive.RenderAdvisoryBlock([]falsepositive.Pattern{{Reason: advisoryReason}}),
	}
	if want.AlreadyAnswered == "" || want.PriorDecisions == "" || want.Advisory == "" {
		t.Fatal("a wanted block rendered empty; the fixture proves nothing")
	}
	if got, wantPrompt := *turns[0].Prompt, reviewcontext.ComposeReviewTurnPrompt(want, autoRetriggerPromptText, prCtx); got != wantPrompt {
		t.Errorf("prompt is not the shared composition of all three blocks: %s", firstDifference(got, wantPrompt))
	}
	// §22.1.2's amendment: the turn records the identities its block lists.
	if given := turns[0].ReviewGivenFindings; len(given) != 1 || given[0] != finding.IdentityHash {
		t.Errorf("turn's given set = %v, want [%s], the finding its already-answered block lists", given, finding.IdentityHash)
	}
}

// firstDifference names where got and want first differ, with a short
// window of each, rather than printing two whole prompts.
func firstDifference(got, want string) string {
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	window := func(s string) string {
		end := i + 120
		if end > len(s) {
			end = len(s)
		}
		return s[i:end]
	}
	return fmt.Sprintf("lengths %d and %d, first difference at byte %d: got %q, want %q", len(got), len(want), i, window(got), window(want))
}

// seedArchDecisionVerdict stores a deep verdict on prNumber carrying one
// architecture decision, which FetchPriorArchDecisions selects for any
// other pull request of the repository (its recency fallback).
func seedArchDecisionVerdict(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repoFullName string, prNumber int32, decision reviewpost.ArchDecision) {
	t.Helper()
	verdict := review.Verdict{
		RiskLevel:         review.RiskLevelLow,
		Premise:           review.PremiseStateOK,
		TestsCoverage:     review.TestsCoverageStateAdequate,
		DocsDrift:         review.DocsDriftStateNone,
		ProposedShippable: review.ProposedShippableAuto,
	}
	verdict.Shippable = review.ComputeShippable(verdict.RiskLevel, verdict.TestsCoverage, verdict.Premise, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone).Class()
	digest := reviewpost.Digest{
		Summary:             "A prior deep verdict.",
		DescriptionAdequacy: review.DescriptionAdequacyOK,
		AdequacyExplanation: "matches the diff",
		ArchDecisions:       []reviewpost.ArchDecision{decision},
	}
	if _, err := appreviewverdict.Insert(ctx, narvipg.NewReviewVerdictStore(pool), narvipg.NewRepoSettingsStore(pool), false, repoFullName, prNumber, "sha-prior-verdict", pgtype.UUID{}, verdict, digest, domainreviewtriage.DepthDeep, review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, reviewverdict.Context{}, pgtype.UUID{}, reviewverdict.CounterReviewRecord{}, appreviewverdict.Header{}, ""); err != nil {
		t.Fatalf("seed prior verdict with an architecture decision: %v", err)
	}
}
