//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

// TestReviewRetriggerDebounceTimer_ComposesWithTheDeploymentsWiring pins that
// an automatic re-review is composed with what this registry is wired with;
// an owed request's re-run is composed by the same function.
func TestReviewRetriggerDebounceTimer_ComposesWithTheDeploymentsWiring(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newAutoRetriggerFixture(ctx, t, pool)
	if _, err := f.repoSettings.UpsertAutoRetriggerReviewToggle(ctx, f.repoFullName, true); err != nil {
		t.Fatalf("enable auto-retrigger-review: %v", err)
	}
	f.setPendingHeadSHA(ctx, t, "sha-pending-wired")
	f.armDebounceTimer(ctx, t)
	narviAuthored(ctx, t, pool, f.repoFullName, f.prNumber)

	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false, RegistryOptions{
		// Five files changed and one in the diff: an input not read whole,
		// which routes the review deep.
		ReviewDiffFetcher: &fakeReviewDiffFetcher{nextHeadSHA: "sha-live-wired", nextBaseRef: "main", nextDiff: "diff --git a/x.go b/x.go\n+hello\n", nextChangedFiles: 5},
		GitHubBotHandle:   "narvi-bot", GitHubOutbound: platform.MustNewGitHubOutboundConfig("test-token"),
		KnowledgeRanker: ownRanker{}, ReviewModelDeep: wiredDeepModel,
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	fireDebounceTimer(ctx, t, r, f)
	assertDeploymentsWiring(ctx, t, pool, f.sessionID)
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
