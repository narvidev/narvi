//go:build integration

package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	githubingress "github.com/narvidev/narvi/internal/adapters/inbound/github"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewtriage "github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// TestGitHubIntegration_ComposesWithTheDeploymentsWiring re-reviews a pull
// request by its label, the delivery alone naming its stack, and pins that
// the attempt is composed with what this lane is wired with and that stack.
func TestGitHubIntegration_ComposesWithTheDeploymentsWiring(t *testing.T) {
	ctx := context.Background()
	fetcher := &fakeReviewContextFetcher{
		// Five files changed and one in the diff: an input not read whole,
		// which routes the review deep.
		pr:               githubapi.PullRequest{HeadRef: "feature-x", HeadSHA: "resolved-head-sha", BaseRef: "main", Title: "feat: retry", ChangedFiles: 5},
		diff:             "diff --git a/x.go b/x.go\n+hello\n",
		resolveBranchSHA: "resolved-base-sha",
	}
	// The stores share the package's one test database with the rig.
	pool := newTestPool(t)
	rig := newTestRig(t, func(cfg *githubingress.Config) {
		cfg.PullRequests, cfg.DiffFetcher = fetcher, fetcher
		cfg.ReReviewLabel = "run-review"
		cfg.ArchDecisions = narvipg.NewReviewVerdictStore(pool)
		cfg.KnowledgeRanker = ownRanker{}
	})
	rig.coalescer.ReviewModelDeep = wiredDeepModel
	rig.coalescer.ReviewTriage = appreviewtriage.Deps{RepoSettings: narvipg.NewRepoSettingsStore(rig.pool), ReviewVerdicts: narvipg.NewReviewVerdictStore(rig.pool), Artifacts: narvipg.NewArtifactStore(rig.pool), Sessions: narvipg.NewSessionStore(rig.pool)}

	const repo, pr, sender = "acme/wired", 931, 80000931
	createLinkedGitHubUser(ctx, t, rig.users, rig.identities, sender, sqlcgen.UserRoleMaintainer)
	narviAuthored(ctx, t, rig.pool, repo, pr)
	var delivery map[string]any
	if err := json.Unmarshal(pullRequestLabeledBody(repo, "wired", "https://github.com/"+repo+".git", pr, "run-review", sender, "wired-user"), &delivery); err != nil {
		t.Fatal(err)
	}
	delivery["pull_request"].(map[string]any)["stack"] = map[string]any{"position": 2, "size": 3, "base": map[string]any{"ref": "trunk", "sha": "cafebabe"}}
	body, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}
	if status := postWebhookEventType(t, rig, body, "delivery-wired", "pull_request"); status != http.StatusOK {
		t.Fatalf("status = %d, want %d", status, http.StatusOK)
	}

	var sessionID pgtype.UUID
	var prompt string
	if err := rig.pool.QueryRow(ctx, `SELECT t.session_id, t.prompt FROM turns t JOIN github_pr_sessions g ON g.session_id = t.session_id WHERE g.repo_full_name = $1`, repo).Scan(&sessionID, &prompt); err != nil {
		t.Fatalf("read the review turn: %v", err)
	}
	if !strings.Contains(prompt, "position: 2 of 3") || !strings.Contains(prompt, "cafebabe") {
		t.Error("the prompt does not show the stack the delivery named")
	}
	assertDeploymentsWiring(ctx, t, rig.pool, sessionID)
}

// ownRanker is a deployment's own knowledge ranker, with no opinion.
type ownRanker struct{}

func (ownRanker) Name() string { return "own-ranker" }

func (ownRanker) Score(context.Context, knowledge.Query, []knowledge.Candidate) ([]float64, error) {
	return nil, nil
}

// assertDeploymentsWiring fails unless the one turn of sessionID was
// composed with the deployment's deep model, its ranker, and the provenance
// of the pull request.
func assertDeploymentsWiring(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	var model *string
	var depth, decisions []byte
	if err := pool.QueryRow(ctx, `SELECT model_id, review_depth_decision, review_knowledge_decision FROM turns WHERE session_id = $1`, sessionID).Scan(&model, &depth, &decisions); err != nil {
		t.Fatalf("read the review turn: %v", err)
	}
	if model == nil || *model != wiredDeepModel {
		t.Errorf("the deep review runs on %v, want the deployment's deep model", model)
	}
	var decided domainreviewtriage.DecisionRecord
	if err := json.Unmarshal(depth, &decided); err != nil || !decided.NarviAuthored || decided.AuthoringModel != wiredAuthoringModel {
		t.Errorf("the depth decision records %s (%v), want a pull request %s wrote", depth, err, wiredAuthoringModel)
	}
	var shown knowledge.InjectedRecord
	if err := json.Unmarshal(decisions, &shown); err != nil || shown.Ranker != "own-ranker" {
		t.Errorf("the prior decisions are recorded as %s (%v), want ordered by the deployment's ranker", decisions, err)
	}
}

const (
	wiredDeepModel      = "anthropic/claude-opus-4-5"
	wiredAuthoringModel = "openai/gpt-5.6"
)

// narviAuthored records repo's pull request as one a session of
// wiredAuthoringModel opened.
func narviAuthored(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repo string, pr int32) {
	t.Helper()
	model := wiredAuthoringModel
	author, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, BuildModelID: &model})
	if err != nil {
		t.Fatalf("create the authoring session: %v", err)
	}
	if _, err := narvipg.NewArtifactStore(pool).Create(ctx, sqlcgen.CreateArtifactParams{SessionID: author.ID, Type: sqlcgen.ArtifactTypePr, Url: fmt.Sprintf("https://github.com/%s/pull/%d", repo, pr), Metadata: []byte("{}")}); err != nil {
		t.Fatalf("record its pull request: %v", err)
	}
}
