//go:build integration

package github_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	githubingress "github.com/narvidev/narvi/internal/adapters/inbound/github"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// TestGitHubIntegration_ReviewTurnsRecordTheGivenSet pins what the mention
// lane records of the already-answered block it composes into a turn's
// prompt (§22.1.2's amendment): the first mention's turn, a new session's
// (coalesce.go's WINNER branch), and a follow-up mention's turn on that
// session (the REUSE branch, through httpapi.CreateTurnForBot) each record
// the identities the block listed, in its order
// (turns.review_given_findings); a mention on a pull request with no
// finding records an empty set, never NULL.
func TestGitHubIntegration_ReviewTurnsRecordTheGivenSet(t *testing.T) {
	ctx := context.Background()
	fetcher := &fakeReviewContextFetcher{
		pr:               githubapi.PullRequest{HeadRef: "feature-x", HeadSHA: "resolved-head-sha", BaseRef: "main", Title: "feat: retry", Body: "Adds a retry."},
		diff:             "diff --git a/internal/live.go b/internal/live.go\n+hello\n",
		resolveBranchSHA: "resolved-base-sha",
	}
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	rig := newTestRig(t, func(cfg *githubingress.Config) {
		cfg.PullRequests = fetcher
		cfg.DiffFetcher = fetcher
		cfg.Outbound = platform.MustNewGitHubOutboundConfig("test-bot-token")
		cfg.ReviewFindings = findings
	})
	const commenterID = 80000913
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, commenterID, sqlcgen.UserRoleMaintainer)
	readGiven := func(repoFullName string, prNumber int32) [][]string {
		t.Helper()
		rows, err := rig.pool.Query(ctx, `SELECT t.review_given_findings FROM turns t JOIN github_pr_sessions g ON g.session_id = t.session_id WHERE g.repo_full_name = $1 AND g.pr_number = $2 ORDER BY t.created_at, t.id`, repoFullName, prNumber)
		if err != nil {
			t.Fatalf("query the turns: %v", err)
		}
		var out [][]string
		for rows.Next() {
			var given []string
			if err := rows.Scan(&given); err != nil {
				rows.Close()
				t.Fatalf("scan a turn: %v", err)
			}
			out = append(out, given)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the turns: %v", err)
		}
		return out
	}
	mention := func(repoName string, prNumber int, label string) {
		t.Helper()
		repoFullName := "acme/" + repoName
		body := issueCommentBodyWithCommenter(repoFullName, repoName, "https://github.com/"+repoFullName+".git", prNumber, label, commenterID, "given-user")
		if status := postWebhook(t, rig, body, "delivery-given-"+label); status != http.StatusOK {
			t.Fatalf("%s: status = %d, want %d", label, status, http.StatusOK)
		}
	}

	t.Run("a pull request with findings", func(t *testing.T) {
		const repoName, prNumber = "given-findings", 913
		repoFullName := "acme/" + repoName
		first := "abababababababababababababababababababababababababababababababab"
		second := "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
		for _, f := range []sqlcgen.UpsertReviewFindingParams{
			{RepoFullName: repoFullName, PrNumber: prNumber, IdentityHash: first, Severity: "medium", FilePath: "internal/live.go", Description: "The retry loop has no upper bound."},
			{RepoFullName: repoFullName, PrNumber: prNumber, IdentityHash: second, Severity: "high", FilePath: "internal/gone.go", Description: "Logs the token."},
		} {
			if _, err := findings.Upsert(ctx, f); err != nil {
				t.Fatalf("seed review finding: %v", err)
			}
		}
		mention(repoName, prNumber, "given-first")
		mention(repoName, prNumber, "given-follow-up")
		got := readGiven(repoFullName, prNumber)
		if len(got) != 2 {
			t.Fatalf("%d turns, want the first mention's and the follow-up's", len(got))
		}
		for i, given := range got {
			if want := []string{first, second}; !slices.Equal(given, want) {
				t.Errorf("turn %d records %v, want %v, the block's identities in its order", i+1, given, want)
			}
		}
	})

	t.Run("a pull request with none", func(t *testing.T) {
		const repoName, prNumber = "given-none", 914
		mention(repoName, prNumber, "given-none")
		got := readGiven("acme/"+repoName, prNumber)
		if len(got) != 1 || got[0] == nil || len(got[0]) != 0 {
			t.Errorf("turns record %#v, want one empty set (not NULL)", got)
		}
	})
}
