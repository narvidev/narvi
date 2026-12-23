//go:build integration

package github_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	githubingress "github.com/narvidev/narvi/internal/adapters/inbound/github"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/platform"
)

// TestGitHubIntegration_ReviewOfTextPostgresRefuses proves a review turn is
// created whatever bytes the pull request holds, from the code host's
// response to the turn's row: the real adapter reads a fake GitHub, and
// the real ingress stores the turn. Postgres refuses invalid UTF-8 and
// NUL, so before they were converted these pull requests got no review at
// all (the webhook answered 500 and no turn existed), or, for the path, a
// review that had lost its prior decisions, whose read takes the changed
// paths' roots.
func TestGitHubIntegration_ReviewOfTextPostgresRefuses(t *testing.T) {
	const plainDiff = "diff --git a/menu.txt b/menu.txt\n--- a/menu.txt\n+++ b/menu.txt\n@@ -0,0 +1 @@\n+hello\n"
	const plainPR = `{"title":"Add the menu","body":"The menu.","head":{"ref":"feature-x","sha":"head-sha","repo":{"full_name":"REPO"}},"base":{"ref":"main"},"changed_files":1,"additions":1}`

	tests := []struct {
		name    string
		comment string // added to the comment that asks for the review
		pr      string
		diff    string
		want    []string // what the stored prompt must hold
	}{
		{
			name: "a Latin-1 file",
			pr:   plainPR,
			diff: strings.Replace(plainDiff, "+hello", "+caf\xe9 cr\xe8me", 1),
			want: []string{"+caf\uFFFD cr\uFFFDme\n"},
		},
		{
			name: "a file with a NUL",
			pr:   plainPR,
			diff: strings.Replace(plainDiff, "+hello", "+hel\x00lo", 1),
			want: []string{"+hel\uFFFDlo\n"},
		},
		{
			name: "a Latin-1 path, which git writes with octal escapes",
			pr:   plainPR,
			diff: "diff --git \"a/d\\351/x.go\" \"b/d\\351/x.go\"\n--- \"a/d\\351/x.go\"\n+++ \"b/d\\351/x.go\"\n@@ -0,0 +1 @@\n+hello\n",
			want: []string{`+++ "b/d\351/x.go"`},
		},
		{
			name:    "a NUL in the comment, the title, the body and the branch names",
			comment: "careful\x00ly",
			pr: strings.NewReplacer("the menu", `the\u0000 menu`, "The menu", `The\u0000 menu`,
				"feature-x", `feature\u0000-x`, `"main"`, `"main\u0000"`).Replace(plainPR),
			diff: plainDiff,
			want: []string{"please review (careful\uFFFDly)", "Add the\uFFFD menu", "+hello\n"},
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			repoName := fmt.Sprintf("storable-text-%d", i)
			repoFullName := "acme/" + repoName
			prNumber := 940 + i

			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch path := strings.TrimPrefix(r.URL.Path, "/repos/"+repoFullName); {
				case path == fmt.Sprintf("/pulls/%d", prNumber):
					_, _ = w.Write([]byte(strings.ReplaceAll(tt.pr, "REPO", repoFullName)))
				case path == "/commits/main":
					_, _ = w.Write([]byte(`{"sha":"base-sha"}`))
				case strings.HasPrefix(path, "/compare/"):
					_, _ = w.Write([]byte(tt.diff))
				default:
					http.NotFound(w, r)
				}
			}))
			defer host.Close()
			adapter := githubapi.New(host.Client(), host.URL)

			pool := newTestPool(t)
			verdicts := narvipg.NewReviewVerdictStore(pool)
			repoSettings := narvipg.NewRepoSettingsStore(pool)
			// A verdict stored in shadow mode is never read back.
			if _, err := repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
				t.Fatalf("enable live egress: %v", err)
			}
			const priorDecision = "Retries live in one helper."
			seedDeepVerdictWithArchDecisions(ctx, t, verdicts, repoSettings, repoFullName, int32(prNumber+100), "sha-prior", []reviewpost.ArchDecision{{Decision: priorDecision, RejectedAlternative: "none", ConventionConformance: "yes"}})
			rig := newTestRig(t, func(cfg *githubingress.Config) {
				cfg.PullRequests = adapter
				cfg.DiffFetcher = adapter
				cfg.Outbound = platform.MustNewGitHubOutboundConfig("test-bot-token")
				cfg.ArchDecisions = verdicts
				// The real adapter honours the lane's deadlines, which the
				// rig leaves at zero for its fakes.
				cfg.Timeouts = platform.DefaultTimeouts()
			})
			commenterID := int64(80000940 + i)
			createLinkedGitHubUser(ctx, t, rig.users, rig.identities, commenterID, sqlcgen.UserRoleMaintainer)

			body := issueCommentBodyWithCommenter(repoFullName, repoName, "https://github.com/"+repoFullName+".git", prNumber, tt.comment, commenterID, "a-user")
			if status := postWebhook(t, rig, body, "delivery-"+repoName); status != http.StatusOK {
				t.Fatalf("webhook status = %d, want %d", status, http.StatusOK)
			}

			var prompt, depthDecision string
			if err := rig.pool.QueryRow(ctx, `SELECT t.prompt, t.review_depth_decision::text FROM turns t JOIN github_pr_sessions g ON g.session_id = t.session_id WHERE g.repo_full_name = $1 AND g.pr_number = $2`, repoFullName, prNumber).Scan(&prompt, &depthDecision); err != nil {
				t.Fatalf("read the review turn: %v", err)
			}
			for _, want := range append(tt.want, priorDecision) {
				if !strings.Contains(prompt, want) {
					t.Errorf("the stored prompt does not hold %q:\n%s", want, prompt)
				}
			}
			if !strings.Contains(depthDecision, `"inputRead": "complete"`) {
				t.Errorf("the routing record does not say the input was read in full: %s", depthDecision)
			}
		})
	}
}
