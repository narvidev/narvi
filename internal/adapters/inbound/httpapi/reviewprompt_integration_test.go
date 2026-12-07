//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// TestRetriggerReview_PromptIsTheSharedComposition wires all three context
// fetchers into the manual re-review lane -- a learned false-positive
// pattern, an already-answered finding, and a prior verdict's
// architecture decision on another pull request -- and pins the persisted
// prompt to EXACTLY reviewcontext.ComposeReviewTurnPrompt over the three
// blocks, the lane's base text, and the context the lane fetched with
// ApplyReviewDepth at the turn's depth, under the repository's own
// light-path budget (1.25, written out). Dropping any block, rendering the
// default configuration instead of the repository's, or composing
// anything else, fails it; the review bench hashes this same composition
// (internal/evalbench).
func TestRetriggerReview_PromptIsTheSharedComposition(t *testing.T) {
	fetcher := &fakeReviewContextFetcher{
		diff: "diff --git a/internal/live.go b/internal/live.go\n--- a/internal/live.go\n+++ b/internal/live.go\n+hello\n",
		pr:   githubapi.PullRequest{HeadSHA: "resolved-head-sha", BaseRef: "main", Title: "feat: retry", Body: "Adds a retry."},
	}
	rig := newTestRig(t, func(r *testRig) {
		r.diffFetcher = fetcher
		r.outbound = platform.MustNewGitHubOutboundConfig("test-bot-token")
	})
	ctx := context.Background()
	owner, _ := rig.createAuthenticatedUser(ctx, t)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)

	const repoOwner, repoName = "acme", "shared-composition-repo"
	repoFullName := repoOwner + "/" + repoName
	const prNumber = int32(57)
	session := rig.createOwnedGitHubReviewSession(ctx, t, owner.ID, repoFullName, prNumber)

	const advisoryReason = "A context-bounded loop is not unbounded."
	if _, _, err := rig.falsePositivePatterns.Upsert(ctx, repoFullName, 1001, "issue_comment", advisoryReason, pgtype.UUID{}); err != nil {
		t.Fatalf("seed false-positive pattern: %v", err)
	}
	finding := sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName,
		PrNumber:     prNumber,
		IdentityHash: "abababababababababababababababababababababababababababababababab",
		Severity:     "medium",
		FilePath:     "internal/live.go",
		Description:  "The retry loop has no upper bound.",
		LiveSighting: true, // published by a live verdict
	}
	// A verdict stored while the repository is in shadow mode is never
	// read back as prior knowledge (suppressed_in_shadow): seed it live.
	// The finding is published after the promotion too: one only shadow
	// saw is not part of the live era, and the already-answered block
	// leaves it out (§30.8).
	if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
		t.Fatalf("enable live egress: %v", err)
	}
	if _, err := rig.reviewFindings.Upsert(ctx, finding); err != nil {
		t.Fatalf("seed review finding: %v", err)
	}
	decision := reviewpost.ArchDecision{Decision: "Retries live in one helper.", RejectedAlternative: "A loop per call site.", ConventionConformance: "Follows the timeout table."}
	otherPR := prNumber + 100
	verdict := review.Verdict{
		RiskLevel:         review.RiskLevelLow,
		Premise:           review.PremiseStateOK,
		TestsCoverage:     review.TestsCoverageStateAdequate,
		DocsDrift:         review.DocsDriftStateNone,
		ProposedShippable: review.ProposedShippableAuto,
	}
	verdict.Shippable = review.ComputeShippable(verdict.RiskLevel, verdict.TestsCoverage, verdict.Premise, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone).Class()
	digest := reviewpost.Digest{Summary: "A prior deep verdict.", DescriptionAdequacy: review.DescriptionAdequacyOK, AdequacyExplanation: "matches the diff", ArchDecisions: []reviewpost.ArchDecision{decision}}
	if _, err := appreviewverdict.Insert(ctx, rig.reviewVerdicts, rig.repoSettings, false, repoFullName, otherPR, "sha-prior-verdict", pgtype.UUID{}, verdict, digest, domainreviewtriage.DepthDeep, review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, reviewverdict.Context{}, pgtype.UUID{}); err != nil {
		t.Fatalf("seed prior verdict with an architecture decision: %v", err)
	}

	// The repository's own light-path budget, not the default 0.50: the
	// lane must render the configuration it resolved for this repository.
	lightBudget := 1.25
	if _, err := rig.repoSettings.UpsertReviewCostBudget(ctx, repoFullName, &lightBudget, nil); err != nil {
		t.Fatalf("set the repository's review cost budget: %v", err)
	}

	status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/review/retrigger", nil, nil, token)
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	var prompt string
	var depth *string
	var storedContext []byte
	if err := rig.pool.QueryRow(ctx, `SELECT prompt, review_depth, review_verdict_context FROM turns WHERE session_id = $1`, session.ID).Scan(&prompt, &depth, &storedContext); err != nil {
		t.Fatalf("query turn: %v", err)
	}
	// §30.8: the turn carries the era its already-answered block was read
	// with -- here the repository's promotion.
	var recorded reviewverdict.Context
	if err := json.Unmarshal(storedContext, &recorded); err != nil {
		t.Fatalf("decode the turn's review context: %v", err)
	}
	var promotedAt time.Time
	if err := rig.pool.QueryRow(ctx, `SELECT live_egress_promoted_at FROM repo_settings WHERE repo_full_name = $1`, repoFullName).Scan(&promotedAt); err != nil {
		t.Fatalf("read the promotion: %v", err)
	}
	if recorded.PreparedEra == nil || recorded.PreparedEra.LiveSince == nil || !recorded.PreparedEra.LiveSince.Equal(promotedAt) {
		t.Errorf("turn's prepared era = %+v, want the repository's promotion %v", recorded.PreparedEra, promotedAt)
	}
	if depth == nil || *depth != string(domainreviewtriage.DepthLight) {
		t.Fatalf("turn's review depth = %v, want light (a one-file diff with no deep signal)", depth)
	}

	fetched := reviewcontext.Fetch(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), fetcher, platform.DefaultTimeouts(), repoOwner, repoName, prNumber, "test-bot-token", nil)
	prCtx := reviewcontext.ApplyReviewDepth(fetched, domainreviewtriage.DefaultConfig(), domainreviewtriage.DepthLight)
	prCtx.ReviewCostBudgetUSD = 1.25
	want := reviewcontext.ReviewPromptBlocks{
		AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts([]reviewpost.ReconciledFinding{{
			IdentityHash: finding.IdentityHash, FilePath: finding.FilePath, Description: finding.Description, Status: reviewpost.FindingStatusOpen,
		}}, prCtx.ChangedPaths, prCtx.DiffTruncated),
		PriorDecisions: knowledge.RenderPriorDecisionsBlock([]knowledge.Candidate{{
			PRNumber: otherPR, Decision: decision.Decision, RejectedAlternative: decision.RejectedAlternative, ConventionConformance: decision.ConventionConformance,
		}}),
		Advisory: falsepositive.RenderAdvisoryBlock([]falsepositive.Pattern{{Reason: advisoryReason}}),
	}
	if want.AlreadyAnswered == "" || want.PriorDecisions == "" || want.Advisory == "" {
		t.Fatal("a wanted block rendered empty; the fixture proves nothing")
	}
	if wantPrompt := reviewcontext.ComposeReviewTurnPrompt(want, reviewcontext.ManualRetriggerPromptText, prCtx); prompt != wantPrompt {
		t.Errorf("prompt is not the shared composition of all three blocks: %s", firstDifference(prompt, wantPrompt))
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
