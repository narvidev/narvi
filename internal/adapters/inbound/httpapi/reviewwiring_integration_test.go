//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// TestRetriggerReview_ComposesWithTheDeploymentsWiring pins that a re-review
// asked for on the web is composed with what this route is wired with.
func TestRetriggerReview_ComposesWithTheDeploymentsWiring(t *testing.T) {
	rig := newTestRig(t, func(r *testRig) {
		// Five files changed and one in the diff: an input not read whole,
		// which routes the review deep.
		r.diffFetcher = &fakeReviewContextFetcher{diff: "diff --git a/x.go b/x.go\n+hello\n", pr: githubapi.PullRequest{HeadSHA: "resolved-head-sha", BaseRef: "main", Title: "feat: retry", ChangedFiles: 5}}
		r.knowledgeRanker, r.reviewModelDeep = ownRanker{}, wiredDeepModel
	})
	ctx := context.Background()
	owner, _ := rig.createAuthenticatedUser(ctx, t)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	const repo, pr = "acme/wired", int32(931)
	session := rig.createOwnedGitHubReviewSession(ctx, t, owner.ID, repo, pr)
	narviAuthored(ctx, t, rig.pool, repo, pr)

	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/review/retrigger", nil, nil, token); status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	assertDeploymentsWiring(ctx, t, rig.pool, session.ID)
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
