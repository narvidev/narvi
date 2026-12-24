//go:build integration

package github_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/adapters/inbound/github"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// firstReadHangs answers no read until the request that asked for it is
// cancelled, then answers every later one.
type firstReadHangs struct {
	asked chan struct{}
	hung  bool
}

func (r *firstReadHangs) GetPullRequest(ctx context.Context, _, _ string, _ int32, _ string) (githubapi.PullRequest, error) {
	if r.hung {
		return githubapi.PullRequest{}, errors.New("no pull request in this test")
	}
	r.hung = true
	close(r.asked)
	<-ctx.Done()
	return githubapi.PullRequest{}, ctx.Err()
}

// TestGitHubIntegration_AHungUpDeliveryCanBeRedelivered: GitHub closes the
// connection of a delivery that takes too long, which cancels the request.
// Nothing was created, so the claim is given back and the delivery, sent
// again, is processed.
func TestGitHubIntegration_AHungUpDeliveryCanBeRedelivered(t *testing.T) {
	ctx := context.Background()
	reads := &firstReadHangs{asked: make(chan struct{})}
	rig := newTestRig(t, func(cfg *github.Config) {
		cfg.PullRequests = reads
		cfg.Timeouts = platform.DefaultTimeouts()
	})
	const commenterID, deliveryID = 90000970, "delivery-hung-up"
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, commenterID, sqlcgen.UserRoleMember)
	body := issueCommentBodyWithCommenter("acme/hung-up", "hung-up", "https://github.com/acme/hung-up.git", 970, "please", commenterID, "octocat")

	sendCtx, hangUp := context.WithCancel(ctx)
	defer hangUp()
	req, err := http.NewRequestWithContext(sendCtx, http.MethodPost, rig.server.URL+"/webhooks/github", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hub-Signature-256", sign([]byte(testWebhookSecret), body))
	req.Header.Set("X-GitHub-Event", "issue_comment")
	req.Header.Set("X-GitHub-Delivery", deliveryID)
	go func() {
		<-reads.asked
		hangUp()
	}()
	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("the first delivery was answered %d, want the connection closed first", resp.StatusCode)
	}

	count := func(query string, args ...any) (n int) {
		t.Helper()
		if err := rig.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	claims := func() int {
		return count(`SELECT count(*) FROM webhook_deliveries WHERE provider = 'github' AND delivery_id = $1`, deliveryID)
	}
	for deadline := time.Now().Add(10 * time.Second); claims() != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the claim of a delivery nothing was done for is still held")
		}
	}
	if n := count(`SELECT count(*) FROM turns`); n != 0 {
		t.Fatalf("%d turns after the first delivery, want none", n)
	}

	if status := postWebhook(t, rig, body, deliveryID); status != http.StatusOK {
		t.Fatalf("the redelivery was answered %d, want 200", status)
	}
	if n := count(`SELECT count(*) FROM turns`); n != 1 {
		t.Fatalf("%d turns after the redelivery, want 1", n)
	}
	if claims() != 1 {
		t.Error("the redelivery's claim is not held, want it kept")
	}
}

// TestGitHubIntegration_AMentionCountedOrNotIsAnsweredOnce: the count of
// mentions comes after the turn, so failing to write it must not give the
// claim back, or a redelivery would create a second turn.
func TestGitHubIntegration_AMentionCountedOrNotIsAnsweredOnce(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	const commenterID = 90000971
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, commenterID, sqlcgen.UserRoleMember)
	mention := func(label string) []byte {
		return issueCommentBodyWithCommenter("acme/uncounted", "uncounted", "https://github.com/acme/uncounted.git", 971, label, commenterID, "octocat")
	}
	if status := postWebhook(t, rig, mention("first"), "delivery-uncounted-1"); status != http.StatusOK {
		t.Fatalf("the first mention was answered %d, want 200", status)
	}
	if _, err := rig.pool.Exec(ctx, `
		CREATE FUNCTION refuse_mention_count() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused by the test'; END $$;
		CREATE TRIGGER refuse_mention_count BEFORE UPDATE OF mention_count ON github_pr_sessions FOR EACH ROW EXECUTE FUNCTION refuse_mention_count();`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := rig.pool.Exec(context.Background(), `DROP FUNCTION refuse_mention_count() CASCADE`); err != nil {
			t.Error(err)
		}
	})

	for range 2 {
		if status := postWebhook(t, rig, mention("second"), "delivery-uncounted-2"); status != http.StatusOK {
			t.Fatalf("the second mention was answered %d, want 200", status)
		}
	}
	var turns, mentions int
	if err := rig.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM turns), (SELECT mention_count FROM github_pr_sessions WHERE pr_number = 971)`).Scan(&turns, &mentions); err != nil {
		t.Fatal(err)
	}
	if turns != 2 || mentions != 1 {
		t.Errorf("%d turns and %d mentions counted, want 2 turns, one a mention, and the first mention alone counted", turns, mentions)
	}
}
