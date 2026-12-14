//go:build integration

package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// This file is a session's last observable progress as the code host's
// webhook meets it (technical plan §40.3's amendment): an HMAC-verified
// merge marks the build session that opened the pull request and the
// review session claiming it, at the code host's closed_at; a forged
// delivery and a close without a merge mark nothing; and a linked person's
// mention on an existing review session is a person's act, which resumes
// it.

// progressEpoch is the instant a test rewinds a session's mark to.
var progressEpoch = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

func rewindProgress(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = $2, progress_observed_kind = 'session_started' WHERE id = $1`, sessionID, progressEpoch); err != nil {
		t.Fatalf("rewind the session's mark: %v", err)
	}
}

func readProgress(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (time.Time, string) {
	t.Helper()
	var at time.Time
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, sessionID).Scan(&at, &kind); err != nil {
		t.Fatalf("read the session's mark: %v", err)
	}
	if kind == nil {
		return at, ""
	}
	return at, *kind
}

// mergeProgressSessions creates a build session whose 'pr' artifact is
// repo#number's page and a review session claiming repo#number, both
// rewound to progressEpoch.
func mergeProgressSessions(ctx context.Context, t *testing.T, rig testRig, repo string, number int32) (build, review pgtype.UUID, url string) {
	t.Helper()
	url = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	sessions := narvipg.NewSessionStore(rig.pool)
	b, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, Repos: []byte(`[{"url": "https://github.com/` + repo + `.git"}]`)})
	if err != nil {
		t.Fatalf("create the build session: %v", err)
	}
	if _, err := narvipg.NewArtifactStore(rig.pool).Create(ctx, sqlcgen.CreateArtifactParams{SessionID: b.ID, Type: sqlcgen.ArtifactTypePr, Url: url, Metadata: []byte(`{}`)}); err != nil {
		t.Fatalf("record the build session's pull request: %v", err)
	}
	r, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub, Repos: []byte(`[]`)})
	if err != nil {
		t.Fatalf("create the review session: %v", err)
	}
	prSessions := narvipg.NewGitHubPRSessionStore(rig.pool)
	if err := prSessions.EnsureRow(ctx, repo, number); err != nil {
		t.Fatal(err)
	}
	if err := prSessions.SetSessionID(ctx, repo, number, r.ID); err != nil {
		t.Fatal(err)
	}
	rewindProgress(ctx, t, rig.pool, b.ID)
	rewindProgress(ctx, t, rig.pool, r.ID)
	return b.ID, r.ID, url
}

// mergeClosedBody is a real-shaped `pull_request` "closed" delivery.
func mergeClosedBody(t *testing.T, repo string, number int32, url string, merged bool, closedAt time.Time) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"action":     "closed",
		"repository": map[string]any{"full_name": repo},
		"pull_request": map[string]any{
			"number":    number,
			"merged":    merged,
			"closed_at": closedAt.Format(time.RFC3339),
			"html_url":  url,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// TestProgressMark_MergeWebhookMarksBuildAndReviewSessions (the webhook's
// half; the store's is in internal/adapters/outbound/postgres): a delivery
// whose signature does not verify marks nothing; the verified merge marks
// the build session that opened the pull request (by its URL) and the
// review session claiming it, at the code host's closed_at, kind
// pr_merged.
func TestProgressMark_MergeWebhookMarksBuildAndReviewSessions(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	const repo = "acme/progress-webhook"
	build, review, url := mergeProgressSessions(ctx, t, rig, repo, 21)
	closedAt := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	body := mergeClosedBody(t, repo, 21, url, true, closedAt)

	forged, err := http.NewRequest(http.MethodPost, rig.server.URL+"/webhooks/github", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	forged.Header.Set("X-Hub-Signature-256", sign([]byte("not-the-secret"), body))
	forged.Header.Set("X-GitHub-Event", "pull_request")
	forged.Header.Set("X-GitHub-Delivery", "delivery-progress-forged")
	resp, err := http.DefaultClient.Do(forged)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a forged delivery: status %d, want 401", resp.StatusCode)
	}
	for _, id := range []pgtype.UUID{build, review} {
		if at, kind := readProgress(ctx, t, rig.pool, id); !at.Equal(progressEpoch) || kind != "session_started" {
			t.Fatalf("after a forged merge: mark %v %q, want it unmoved", at, kind)
		}
	}

	if status := postWebhookEventType(t, rig, body, "delivery-progress-merge", "pull_request"); status != http.StatusOK {
		t.Fatalf("the merge: status %d, want 200", status)
	}
	for name, id := range map[string]pgtype.UUID{"the build session": build, "the review session": review} {
		if at, kind := readProgress(ctx, t, rig.pool, id); !at.Equal(closedAt) || kind != "pr_merged" {
			t.Errorf("%s: mark %v %q, want the code host's closed_at %v, pr_merged", name, at, kind, closedAt)
		}
	}
}

// TestProgressMark_WebhookCloseWithoutMergeDoesNot: a pull request closed
// without a merge is recorded as such on its claim, and moves neither its
// build session's mark nor its review session's.
func TestProgressMark_WebhookCloseWithoutMergeDoesNot(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	const repo = "acme/progress-closed"
	build, review, url := mergeProgressSessions(ctx, t, rig, repo, 22)

	body := mergeClosedBody(t, repo, 22, url, false, time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC))
	if status := postWebhookEventType(t, rig, body, "delivery-progress-closed", "pull_request"); status != http.StatusOK {
		t.Fatalf("the close: status %d, want 200", status)
	}
	var merged *bool
	if err := rig.pool.QueryRow(ctx, `SELECT pr_merged FROM github_pr_sessions WHERE repo_full_name = $1 AND pr_number = 22`, repo).Scan(&merged); err != nil {
		t.Fatal(err)
	}
	if merged == nil || *merged {
		t.Fatalf("pr_merged = %v, want false recorded: the delivery was handled", merged)
	}
	for _, id := range []pgtype.UUID{build, review} {
		if at, kind := readProgress(ctx, t, rig.pool, id); !at.Equal(progressEpoch) || kind != "session_started" {
			t.Fatalf("after a close without a merge: mark %v %q, want it unmoved", at, kind)
		}
	}
}

// TestProgressMark_CodeHostMentionIsAResumption: a linked person's mention
// of the bot on a pull request whose review session exists is a person's
// act the session guard admits, so it resumes the session
// (person_resumed), in the transaction that creates its turn.
func TestProgressMark_CodeHostMentionIsAResumption(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	const repo = "acme/progress-mention"
	const commenterID = 80000404
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, commenterID, sqlcgen.UserRoleMaintainer)

	first := issueCommentBodyWithCommenter(repo, "progress-mention", "https://github.com/"+repo+".git", 404, "first", commenterID, "mention-user")
	if status := postWebhook(t, rig, first, "delivery-progress-mention-1"); status != http.StatusOK {
		t.Fatalf("first mention: status %d, want 200", status)
	}
	var sessionID pgtype.UUID
	if err := rig.pool.QueryRow(ctx, `SELECT session_id FROM github_pr_sessions WHERE repo_full_name = $1 AND pr_number = 404`, repo).Scan(&sessionID); err != nil {
		t.Fatalf("read the review session: %v", err)
	}
	if _, kind := readProgress(ctx, t, rig.pool, sessionID); kind != "session_started" {
		t.Fatalf("a new session's kind = %q, want session_started: its first turn is admitted with it, not resumed", kind)
	}
	rewindProgress(ctx, t, rig.pool, sessionID)

	second := issueCommentBodyWithCommenter(repo, "progress-mention", "https://github.com/"+repo+".git", 404, "second", commenterID, "mention-user")
	if status := postWebhook(t, rig, second, "delivery-progress-mention-2"); status != http.StatusOK {
		t.Fatalf("second mention: status %d, want 200", status)
	}
	var turns int
	var newest time.Time
	if err := rig.pool.QueryRow(ctx, `SELECT count(*), max(created_at) FROM turns WHERE session_id = $1`, sessionID).Scan(&turns, &newest); err != nil {
		t.Fatal(err)
	}
	if turns != 2 {
		t.Fatalf("turns = %d, want the second mention's turn", turns)
	}
	if at, kind := readProgress(ctx, t, rig.pool, sessionID); kind != "person_resumed" || !at.Equal(newest) {
		t.Fatalf("after a person's mention: mark %v %q, want person_resumed at its turn's creation %v", at, kind, newest)
	}
}
