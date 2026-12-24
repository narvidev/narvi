//go:build integration

package github_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	githubingress "github.com/narvidev/narvi/internal/adapters/inbound/github"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// asksReview is a comment's delivery whose text is said, then the command a
// verdict recommends.
func asksReview(said string, delivery []byte) []byte {
	return regexp.MustCompile(`(@\S+) please review \([^)]*\)`).ReplaceAll(delivery, []byte(said+"$1 review"))
}

// TestGitHubIntegration_StoresTheAttemptsBundle opens a pull request's review
// session with a mention, re-reviews it with the label, asks the bot a
// question, then for a review again, in a comment that also says to skip most
// of it, and opens another's, which cannot be
// read: the two mentions that ask for a whole review and the label are review
// attempts, each stored with the bundle that renders the text its turn
// stores, and neither the question nor the unread one is, so each is narrowed
// and has no row. The comment's words beside the command stay out of the
// review's prompt, where they would narrow it, and on its turn.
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
		{"issue_comment", asksReview("Only look at the README. ", mention(pr, "again")), reviewattempt.TriggerMention, nil},
		{"issue_comment", mention(pr+1, "third"), "", errors.New("502")},
	} {
		fetcher.prErr = delivery.unread
		if status := postWebhookEventType(t, rig, delivery.body, "delivery-stored-"+string(rune('a'+i)), delivery.event); status != http.StatusOK {
			t.Fatalf("delivery %d: status = %d", i, status)
		}
		var created sqlcgen.Turn
		if err := rig.pool.QueryRow(ctx, `SELECT t.id, t.prompt, t.is_review_attempt, t.review_mode, t.request_text FROM turns t JOIN github_pr_sessions g ON g.session_id = t.session_id WHERE g.repo_full_name = $1 ORDER BY t.created_at DESC, t.id LIMIT 1`, repo).
			Scan(&created.ID, &created.Prompt, &created.IsReviewAttempt, &created.ReviewMode, &created.RequestText); err != nil {
			t.Fatalf("delivery %d: read its turn: %v", i, err)
		}
		wantMode := turn.ReviewModeWhole
		if delivery.trigger == "" {
			wantMode = turn.ReviewModeNarrowed
		}
		if created.ReviewMode == nil || *created.ReviewMode != string(wantMode) {
			t.Errorf("delivery %d: its turn records the mode %v, want %s", i, created.ReviewMode, wantMode)
		}
		if bytes.Contains(delivery.body, []byte("README")) {
			if strings.Contains(*created.Prompt, "README") || !strings.HasPrefix(*created.Prompt, reviewcontext.MentionReviewPromptText) {
				t.Errorf("delivery %d: a whole review's prompt opens with the comment's words: %.120q", i, *created.Prompt)
			}
			if created.RequestText == nil || !strings.HasPrefix(*created.RequestText, "Only look at the README. @") {
				t.Errorf("delivery %d: the turn records the words %v, want the comment's", i, created.RequestText)
			}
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

// conventionsHost is a code host whose files are counted, and never answered
// when silent.
type conventionsHost struct {
	*fakeReviewContextFetcher
	silent bool
	asked  atomic.Int32
}

func (h *conventionsHost) GetTextFile(ctx context.Context, _, _, _, _, _ string, _ int) (githubapi.TextFile, bool, error) {
	h.asked.Add(1)
	if h.silent {
		<-ctx.Done()
		return githubapi.TextFile{}, false, ctx.Err()
	}
	return githubapi.TextFile{}, false, nil
}

// TestGitHubIntegration_ConventionsAreAnAttemptsAlone pins who has the
// repository's conventions files read: a mention or a label that will create
// a review attempt, by somebody who may ask for one, and nobody else. A code
// host that never answers for them costs the attempt its bundle, never its
// review. Each attempt is a light one, on the deployment's default for pi.
func TestGitHubIntegration_ConventionsAreAnAttemptsAlone(t *testing.T) {
	const repo, maintainer, member, stranger, other, piModel = "acme/conventions", int64(80000941), int64(80000942), int64(80000943), int64(80000944), "openai/gpt-5.6"
	ctx := context.Background()
	host := &conventionsHost{fakeReviewContextFetcher: &fakeReviewContextFetcher{
		pr:   githubapi.PullRequest{HeadRef: "feature-x", HeadSHA: strings.Repeat("a", 40), BaseRef: "main", DefaultBranch: "main", Title: "feat: retry", ChangedFiles: 1},
		diff: "diff --git a/x.go b/x.go\n+hello\n", resolveBranchSHA: strings.Repeat("b", 40),
	}}
	rig := newTestRig(t, func(cfg *githubingress.Config) {
		cfg.PullRequests, cfg.DiffFetcher, cfg.ReReviewLabel = host, host, "run-review"
		cfg.Timeouts = platform.DefaultTimeouts()
		cfg.Timeouts.GitHubConventionsTimeout = 100 * time.Millisecond
	})
	offer, err := platform.Config{AgentRuntimeDefault: agentruntime.OpenCode, PiDefaultModel: piModel}.RuntimeOffer()
	if err != nil {
		t.Fatal(err)
	}
	rig.coalescer.Sessions = rig.coalescer.Sessions.WithRuntimeOffer(offer)
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, maintainer, sqlcgen.UserRoleMaintainer)
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, member, sqlcgen.UserRoleMember)
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, other, sqlcgen.UserRoleMember)

	for i, tc := range []struct {
		name    string
		pr      int
		label   bool
		review  bool // the mention asks for a whole review
		sender  int64
		silent  bool
		read    bool   // the conventions are
		turns   int    // the deployment then has
		refused string // the newest turn's attempt is, "-" for no attempt
	}{
		{name: "a stranger's mention", pr: 941, sender: stranger},
		{name: "a first mention", pr: 941, sender: member, read: true, turns: 1},
		{name: "a follow-up, by somebody who may ask for a review", pr: 941, sender: maintainer, turns: 2, refused: "-"},
		{name: "a label by a member", pr: 941, label: true, sender: member, turns: 2, refused: "-"},
		{name: "a label by a maintainer", pr: 941, label: true, sender: maintainer, read: true, turns: 3},
		{name: "a review asked for by a member who never joined", pr: 941, review: true, sender: other, turns: 3},
		{name: "a review asked for by the member who opened the session", pr: 941, review: true, sender: member, read: true, turns: 4},
		{name: "a first mention, the host silent", pr: 942, sender: member, silent: true, read: true, turns: 5, refused: "conventions_unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host.silent = tc.silent
			host.asked.Store(0)
			event, body := "issue_comment", issueCommentBodyWithCommenter(repo, "conventions", "https://github.com/"+repo+".git", tc.pr, tc.name, tc.sender, "someone")
			if tc.review {
				body = asksReview("", body)
			}
			if tc.label {
				event, body = "pull_request", pullRequestLabeledBody(repo, "conventions", "https://github.com/"+repo+".git", tc.pr, "run-review", tc.sender, "someone")
			}
			if status := postWebhookEventType(t, rig, body, "delivery-conventions-"+string(rune('a'+i)), event); status != http.StatusOK {
				t.Fatalf("status = %d", status)
			}
			if read := host.asked.Load() > 0; read != tc.read {
				t.Errorf("conventions files read: %v, want %v", read, tc.read)
			}
			var turns int
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM turns`).Scan(&turns); err != nil || turns != tc.turns {
				t.Fatalf("%d turns (%v), want %d", turns, err, tc.turns)
			}
			if turns == 0 {
				return
			}
			var attempt bool
			var refused, model *string
			if err := rig.pool.QueryRow(ctx, `SELECT b.turn_id IS NOT NULL, b.refused, convert_from(b.bundle, 'UTF8')::jsonb #>> '{models,primary,model}'
				FROM turns t LEFT JOIN review_attempt_bundles b ON b.turn_id = t.id ORDER BY t.created_at DESC, t.id LIMIT 1`).Scan(&attempt, &refused, &model); err != nil {
				t.Fatal(err)
			}
			switch {
			case attempt == (tc.refused == "-"):
				t.Errorf("the newest turn has a row: %v", attempt)
			case tc.refused == "" && (refused != nil || model == nil || *model != piModel):
				t.Errorf("the attempt is refused %v, on %v; want its bundle, on %s", refused, model, piModel)
			case tc.refused != "" && tc.refused != "-" && (refused == nil || *refused != tc.refused):
				t.Errorf("the attempt is refused %v, want %s", refused, tc.refused)
			}
		})
	}
}
