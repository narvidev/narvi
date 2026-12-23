//go:build integration

package github_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	githubingress "github.com/narvidev/narvi/internal/adapters/inbound/github"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// TestGitHubIntegration_StoresTheAttemptsBundle opens a pull request's review
// session with a mention, re-reviews it with the label, and mentions the bot
// again, then opens another's, which cannot be read: the first two are review
// attempts, each stored with the bundle that renders the text its turn stores,
// and neither the follow-up nor the unread one is, so neither has a row.
func TestGitHubIntegration_StoresTheAttemptsBundle(t *testing.T) {
	const repo, pr, sender, model = "acme/stored", 933, int64(80000933), "anthropic/claude-opus-4-5"
	ctx := context.Background()
	head := strings.Repeat("a", 40)
	fetcher := &fakeReviewContextFetcher{
		// Five files changed and one in the diff: an input not read whole,
		// which routes the review deep, on the model named here.
		pr:   githubapi.PullRequest{HeadRef: "feature-x", HeadSHA: head, BaseRef: "main", DefaultBranch: "main", Title: "feat: retry", ChangedFiles: 5},
		diff: "diff --git a/x.go b/x.go\n+hello\n", resolveBranchSHA: strings.Repeat("b", 40),
	}
	rig := newTestRig(t, func(cfg *githubingress.Config) {
		cfg.PullRequests, cfg.DiffFetcher, cfg.ReReviewLabel = fetcher, fetcher, "run-review"
	})
	rig.coalescer.ReviewModelDeep = model
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, sender, sqlcgen.UserRoleMaintainer)
	mention := func(pr int, label string) []byte {
		return issueCommentBodyWithCommenter(repo, "stored", "https://github.com/"+repo+".git", pr, label, sender, "stored-user")
	}
	for i, delivery := range []struct {
		event   string
		body    []byte
		trigger string // "" for no attempt
		unread  error
	}{
		{"issue_comment", mention(pr, "first"), reviewattempt.TriggerMention, nil},
		{"pull_request", pullRequestLabeledBody(repo, "stored", "https://github.com/"+repo+".git", pr, "run-review", sender, "stored-user"), turn.RequestTriggerLabel, nil},
		{"issue_comment", mention(pr, "second"), "", nil},
		{"issue_comment", mention(pr+1, "third"), "", errors.New("502")},
	} {
		fetcher.prErr = delivery.unread
		if status := postWebhookEventType(t, rig, delivery.body, "delivery-stored-"+string(rune('a'+i)), delivery.event); status != http.StatusOK {
			t.Fatalf("delivery %d: status = %d", i, status)
		}
		var created sqlcgen.Turn
		if err := rig.pool.QueryRow(ctx, `SELECT t.id, t.prompt, t.is_review_attempt FROM turns t JOIN github_pr_sessions g ON g.session_id = t.session_id WHERE g.repo_full_name = $1 ORDER BY t.created_at DESC, t.id LIMIT 1`, repo).
			Scan(&created.ID, &created.Prompt, &created.IsReviewAttempt); err != nil {
			t.Fatalf("delivery %d: read its turn: %v", i, err)
		}
		var row sqlcgen.ReviewAttemptBundle
		err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) (err error) {
			row, err = narvipg.NewReviewAttemptBundleStore(tx).Get(ctx, created.ID)
			return err
		})
		if delivery.trigger == "" {
			if !errors.Is(err, pgx.ErrNoRows) || created.IsReviewAttempt || strings.Contains(*created.Prompt, "+hello") != (delivery.unread == nil) {
				t.Errorf("delivery %d, no attempt, stores %+v (%v), want no bundle and its text", i, row, err)
			}
			continue
		}
		if err != nil || row.Refused != nil {
			t.Fatalf("delivery %d: the attempt's row is %+v (%v), want a bundle", i, row, err)
		}
		if text, err := reviewattempt.StoredText(row); err != nil || text != *created.Prompt {
			t.Errorf("delivery %d: the stored bundle does not render the turn's text (%v)", i, err)
		}
		var b restdtos.ReviewEngineBundle
		if err := json.Unmarshal(row.Bundle, &b); err != nil || b.Head != head || string(b.Request.Trigger) != delivery.trigger || b.Models.Primary.Model != model {
			t.Errorf("delivery %d: the bundle is of %s, asked by %s, on %s (%v)", i, b.Head, b.Request.Trigger, b.Models.Primary.Model, err)
		}
	}
}
