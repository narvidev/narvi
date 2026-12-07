//go:build integration

package github_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	githubingress "github.com/narvidev/narvi/internal/adapters/inbound/github"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// TestGitHubIntegration_MentionPromptIsTheSharedComposition wires all three
// context fetchers into the mention lane (the label re-trigger takes the
// same path with a fixed base text) -- a learned false-positive pattern,
// an already-answered finding, and a prior verdict's architecture
// decision on another pull request -- and pins the persisted prompt to
// EXACTLY reviewcontext.ComposeReviewTurnPrompt over the three blocks,
// the comment, and the context the lane fetched with ApplyReviewDepth at
// the turn's depth; and, with no diff fetcher wired, to exactly
// PrependReviewBlocks over the same blocks. Dropping any block, in either
// branch, fails it.
func TestGitHubIntegration_MentionPromptIsTheSharedComposition(t *testing.T) {
	for _, withContext := range []bool{true, false} {
		t.Run(fmt.Sprintf("review context fetched=%v", withContext), func(t *testing.T) {
			ctx := context.Background()
			fetcher := &fakeReviewContextFetcher{
				pr:               githubapi.PullRequest{HeadRef: "feature-x", HeadSHA: "resolved-head-sha", BaseRef: "main", Title: "feat: retry", Body: "Adds a retry."},
				diff:             "diff --git a/internal/live.go b/internal/live.go\n+hello\n",
				resolveBranchSHA: "resolved-base-sha",
			}
			// The stores share the package's one test database with the
			// rig, as every pool newTestPool returns does.
			pool := newTestPool(t)
			falsePositives := narvipg.NewFalsePositivePatternStore(pool)
			findings := narvipg.NewReviewFindingStore(pool)
			verdicts := narvipg.NewReviewVerdictStore(pool)
			repoSettings := narvipg.NewRepoSettingsStore(pool)
			rig := newTestRig(t, func(cfg *githubingress.Config) {
				cfg.PullRequests = fetcher
				if withContext {
					cfg.DiffFetcher = fetcher
				}
				cfg.Outbound = platform.MustNewGitHubOutboundConfig("test-bot-token")
				cfg.FalsePositivePatterns = falsePositives
				cfg.ReviewFindings = findings
				cfg.ArchDecisions = verdicts
			})

			repoFullName := fmt.Sprintf("acme/shared-composition-%v", withContext)
			const prNumber = 912
			const commenterID = 80000912
			createLinkedGitHubUser(ctx, t, rig.users, rig.identities, commenterID, sqlcgen.UserRoleMaintainer)

			const advisoryReason = "A context-bounded loop is not unbounded."
			if _, _, err := falsePositives.Upsert(ctx, repoFullName, 1001, "issue_comment", advisoryReason, pgtype.UUID{}); err != nil {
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
			// A verdict stored in shadow mode is never read back as prior
			// knowledge: seed it with live egress on. The finding is
			// published after the promotion too: one only shadow saw is not
			// part of the live era, and the already-answered block leaves it
			// out (§30.8).
			if _, err := repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
				t.Fatalf("enable live egress: %v", err)
			}
			if _, err := findings.Upsert(ctx, finding); err != nil {
				t.Fatalf("seed review finding: %v", err)
			}
			decision := reviewpost.ArchDecision{Decision: "Retries live in one helper.", RejectedAlternative: "A loop per call site.", ConventionConformance: "Follows the timeout table."}
			const otherPR = prNumber + 100
			seedDeepVerdictWithArchDecisions(ctx, t, verdicts, repoSettings, repoFullName, otherPR, "sha-prior-verdict", []reviewpost.ArchDecision{decision})

			repoName := fmt.Sprintf("shared-composition-%v", withContext)
			body := issueCommentBodyWithCommenter(repoFullName, repoName, "https://github.com/"+repoFullName+".git", prNumber, "shared-composition", commenterID, "shared-user")
			if status := postWebhook(t, rig, body, fmt.Sprintf("delivery-shared-composition-%v", withContext)); status != http.StatusOK {
				t.Fatalf("status = %d, want %d", status, http.StatusOK)
			}
			var prompt string
			var depth *string
			if err := rig.pool.QueryRow(ctx, `SELECT t.prompt, t.review_depth FROM turns t JOIN github_pr_sessions g ON g.session_id = t.session_id WHERE g.repo_full_name = $1 AND g.pr_number = $2`, repoFullName, prNumber).Scan(&prompt, &depth); err != nil {
				t.Fatalf("query turn: %v", err)
			}

			comment := fmt.Sprintf("@%s please review (%s)", testBotHandleIntegration, "shared-composition")
			var fetched review.PreFetchedContext
			if withContext {
				if depth == nil {
					t.Fatal("turn has no review depth")
				}
				fetched = reviewcontext.Fetch(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), fetcher, platform.DefaultTimeouts(), "acme", repoName, prNumber, "test-bot-token", nil)
				fetched = reviewcontext.ApplyReviewDepth(fetched, domainreviewtriage.DefaultConfig(), domainreviewtriage.ReviewDepth(*depth))
			}
			want := reviewcontext.ReviewPromptBlocks{
				AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts([]reviewpost.ReconciledFinding{{
					IdentityHash: finding.IdentityHash, FilePath: finding.FilePath, Description: finding.Description, Status: reviewpost.FindingStatusOpen,
				}}, fetched.ChangedPaths, fetched.DiffTruncated),
				PriorDecisions: knowledge.RenderPriorDecisionsBlock([]knowledge.Candidate{{
					PRNumber: otherPR, Decision: decision.Decision, RejectedAlternative: decision.RejectedAlternative, ConventionConformance: decision.ConventionConformance,
				}}),
				Advisory: falsepositive.RenderAdvisoryBlock([]falsepositive.Pattern{{Reason: advisoryReason}}),
			}
			if want.AlreadyAnswered == "" || want.PriorDecisions == "" || want.Advisory == "" {
				t.Fatal("a wanted block rendered empty; the fixture proves nothing")
			}
			wantPrompt := reviewcontext.PrependReviewBlocks(want, comment)
			if withContext {
				wantPrompt = reviewcontext.ComposeReviewTurnPrompt(want, comment, fetched)
			}
			if prompt != wantPrompt {
				t.Errorf("prompt is not the shared composition of all three blocks: %s", firstDifference(prompt, wantPrompt))
			}
		})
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
