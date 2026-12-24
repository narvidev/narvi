//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// TestRetriggerReview_StoresTheAttemptsBundle asks for a re-review on the
// web, in a session whose workflow step wraps the request twice, names its
// own model and mandates an outcome, and pins that the bundle stored with
// the turn renders the very text the turn stores, on the step's model.
func TestRetriggerReview_StoresTheAttemptsBundle(t *testing.T) {
	const repo, pr, stepModel = "acme/stored", int32(932), "openai/gpt-5.6"
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	rig := newTestRig(t, func(r *testRig) {
		r.diffFetcher = &fakeReviewContextFetcher{diff: "diff --git a/x.go b/x.go\n+{{prompt}}\n", resolveBranchSHA: base,
			pr: githubapi.PullRequest{HeadSHA: head, BaseRef: "main", DefaultBranch: "main", Title: "feat: retry", ChangedFiles: 1}}
	})
	ctx := context.Background()
	owner, _ := rig.createAuthenticatedUser(ctx, t)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	session := rig.createOwnedGitHubReviewSession(ctx, t, owner.ID, repo, pr)
	if _, err := rig.pool.Exec(ctx, `WITH d AS (INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('review', 'stored-bundle', false, 1) RETURNING id),
		s AS (INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, model_id, requires_outcome) SELECT id, 1, 'agent', 'First: {{prompt}} Again: {{prompt}}', $2, true FROM d)
		INSERT INTO workflow_bindings (lane, repo_full_name, workflow_definition_id, definition_version) SELECT 'review', $1, id, 1 FROM d`, repo, stepModel); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE sessions SET intent_decision = '{"target":"review"}', repos = '[{"name":"stored","url":"https://github.com/acme/stored.git","branch":null}]' WHERE id = $1`, session.ID); err != nil {
		t.Fatal(err)
	}

	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/review/retrigger", nil, nil, token); status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	created, b := storedBundle(ctx, t, rig.pool, session.ID)
	if b.Head != head || string(b.Request.Trigger) != turn.RequestTriggerButton || b.Models.Primary.Model != stepModel || int(b.PullRequest.Number) != int(pr) || b.PullRequest.Repository != repo {
		t.Errorf("the bundle is of %s#%d at %s, asked by %s, on %s", b.PullRequest.Repository, b.PullRequest.Number, b.Head, b.Request.Trigger, b.Models.Primary.Model)
	}
	if !strings.HasPrefix(*created.Prompt, "First: ") || strings.Count(*created.Prompt, "+{{prompt}}") != 2 {
		t.Error("the turn's text is not its step's, or the diff was read as a template")
	}
}

// TestRetriggerReview_ALightReviewsBundle: a light review names no model, so
// its bundle names the deployment's default for pi, and no effort.
func TestRetriggerReview_ALightReviewsBundle(t *testing.T) {
	const repo, pr, piModel = "acme/stored-light", int32(934), "openai/gpt-5.6"
	rig := newTestRig(t, func(r *testRig) {
		offer, err := platform.Config{AgentRuntimeDefault: agentruntime.OpenCode, PiDefaultModel: piModel}.RuntimeOffer()
		if err != nil {
			t.Fatal(err)
		}
		r.sessions = r.sessions.WithRuntimeOffer(offer)
		r.diffFetcher = &fakeReviewContextFetcher{diff: "diff --git a/x.go b/x.go\n+hello\n", resolveBranchSHA: strings.Repeat("b", 40),
			pr: githubapi.PullRequest{HeadSHA: strings.Repeat("a", 40), BaseRef: "main", DefaultBranch: "main", Title: "feat: retry", ChangedFiles: 1}}
	})
	ctx := context.Background()
	owner, _ := rig.createAuthenticatedUser(ctx, t)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	session := rig.createOwnedGitHubReviewSession(ctx, t, owner.ID, repo, pr)
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/review/retrigger", nil, nil, token); status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	created, b := storedBundle(ctx, t, rig.pool, session.ID)
	if created.ModelID != nil || b.Models.Primary.Model != piModel || b.Models.Primary.Effort != nil {
		t.Errorf("the turn names the model %v and its bundle %+v, want none and %s", created.ModelID, b.Models.Primary, piModel)
	}
}

// storedBundle reads the one turn of sessionID and the bundle stored with
// it, and fails unless the turn records a whole review and that bundle
// renders the text the turn stores.
func storedBundle(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (sqlcgen.Turn, restdtos.ReviewEngineBundle) {
	t.Helper()
	turns, err := narvipg.NewTurnStore(pool).ListForSession(ctx, sessionID)
	if err != nil || len(turns) != 1 {
		t.Fatalf("%d turns (%v), want 1", len(turns), err)
	}
	if mode := turns[0].ReviewMode; mode == nil || *mode != string(turn.ReviewModeWhole) {
		t.Errorf("the turn records the mode %v, want whole", mode)
	}
	var row sqlcgen.ReviewAttemptBundle
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
		row, err = narvipg.NewReviewAttemptBundleStore(tx).Get(ctx, turns[0].ID)
		return err
	}); err != nil || row.Refused != nil {
		t.Fatalf("the attempt's row is %+v (%v), want a bundle", row, err)
	}
	if text, err := reviewattempt.StoredText(row); err != nil || turns[0].Prompt == nil || text != *turns[0].Prompt {
		t.Fatalf("the stored bundle does not render the turn's text (%v)", err)
	}
	var b restdtos.ReviewEngineBundle
	if err := json.Unmarshal(row.Bundle, &b); err != nil {
		t.Fatal(err)
	}
	return turns[0], b
}
