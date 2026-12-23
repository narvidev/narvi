//go:build integration

package sessionactor

// This file proves, on real Postgres, the dispatch gate's model arm
// (modelgate.go, technical plan §45.3): a turn whose effective model its
// session's runtime cannot run is refused before anything runs, named, and
// the next pending turn is still dispatched in the same round, while
// OpenCode's turns are dispatched exactly as before.

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/turn"
)

const (
	// modelGateUnlisted is a model of a provider pi runs that pi's
	// catalogue does not list.
	modelGateUnlisted = "anthropic/claude-nonexistent-9"
	// modelGateOpenAI is a model pi's catalogue lists, of the provider a
	// person's provider link is an OAuth credential for.
	modelGateOpenAI = "openai/gpt-5.4"
	// modelGateGoogle is a google model pi's catalogue lists.
	modelGateGoogle = "google/gemini-2.5-pro"
)

// modelGateOffer is the runtime offer of a deployment whose default is
// OpenCode and whose pi default model is piModel, pi's declaration edited
// by edit when it is not nil -- the only way to reach an arm no shipped
// declaration reaches (a review on pi, a provider pi does not run).
func modelGateOffer(t *testing.T, piModel string, edit func(*agentruntime.Capabilities)) agentruntime.Offer {
	t.Helper()
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	if edit != nil {
		edit(&pi)
	}
	offer, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode},
		agentruntime.Pi:       {Capabilities: pi, DefaultModel: piModel},
	})
	if err != nil {
		t.Fatal(err)
	}
	return offer
}

// piRunsReviews declares, for a test, what a review needs on pi: the
// review engine's passes give it on pi (Phase 24), never this table.
func piRunsReviews(c *agentruntime.Capabilities) {
	c.Allow = append(c.Allow, agentruntime.VerdictTool, agentruntime.ReviewSubAgents)
	slices.Sort(c.Allow)
}

// piRunsNoGoogle declares a pi that does not run google.
func piRunsNoGoogle(c *agentruntime.Capabilities) {
	delete(c.Providers, providercredential.ProviderGoogle)
}

// modelGateSession creates a session on runtime of kind "web" (created by
// creator, none when creator is not valid), "review" (a pull request's
// review session) or "child" (started from another session, creator its
// created_by), its sandbox ready at gen 1 and its agent stating runtime.
func modelGateSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, runtime agentruntime.Name, kind string, creator pgtype.UUID) pgtype.UUID {
	t.Helper()
	params := sqlcgen.CreateSessionParams{CreatedBy: creator}
	switch kind {
	case "review":
		params.SpawnSource = sqlcgen.SessionSpawnSourceGithub
	case "child":
		params.SpawnSource = sqlcgen.SessionSpawnSourceGithub
		params.ParentSessionID = createTestSessionWithSpawnSource(ctx, t, pool, sqlcgen.SessionSpawnSourceGithub)
		params.SpawnDepth = 1
	}
	sessionID := createRuntimeSession(ctx, t, pool, runtime, params)
	if kind == "review" {
		claimPullRequest(ctx, t, pool, "acme/widgets", 211, sessionID)
	}
	seedReadySandbox(ctx, t, pool, sessionID)
	stateGenRuntime(ctx, t, pool, sessionID, string(runtime))
	return sessionID
}

// modelGateTurn creates a pending turn of sessionID naming model (none
// when model is ""), a review attempt when attempt is set, recording the
// head a review session's turns record.
func modelGateTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, model string, attempt bool) sqlcgen.Turn {
	t.Helper()
	return modelGateTurnAt(ctx, t, pool, sessionID, model, nil, attempt)
}

// modelGateTurnAt is modelGateTurn naming effort (none when nil).
func modelGateTurnAt(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, model string, effort *string, attempt bool) sqlcgen.Turn {
	t.Helper()
	params := sqlcgen.CreateTurnParams{
		SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("do the work"),
		ReviewHeadSha: strPtr("c0ffee"), IsReviewAttempt: attempt, Effort: effort,
	}
	if model != "" {
		params.ModelID = &model
	}
	created, err := narvipg.NewTurnStore(pool).Create(ctx, params)
	if err != nil {
		t.Fatalf("create pending turn: %v", err)
	}
	return created
}

// gateEffortLevels is model's levels in pi's generated catalogue, read
// from it rather than written here, so a pi bump moves them.
func gateEffortLevels(t *testing.T, model string) []string {
	t.Helper()
	provider, id, _ := strings.Cut(model, "/")
	m, ok := modelcatalog.PiModelOf(provider, id)
	if !ok {
		t.Fatalf("pi's catalogue does not list %s", model)
	}
	return m.Variants
}

// gateUnservedEffort is a level pi serves for some model but not model.
func gateUnservedEffort(t *testing.T, model string) string {
	t.Helper()
	served := gateEffortLevels(t, model)
	for _, p := range modelcatalog.PiCatalog().Providers {
		for _, m := range p.Models {
			for _, level := range m.Variants {
				if !slices.Contains(served, level) {
					return level
				}
			}
		}
	}
	t.Fatalf("every level of pi's catalogue is one %s serves", model)
	return ""
}

// gateEffortReason is the dispatch refusal of effort on model.
func gateEffortReason(t *testing.T, model, effort string) string {
	t.Helper()
	shown := "`" + effort + "`"
	if effort == "" {
		shown = `""`
	}
	return "this session's runtime `pi` cannot run the model `" + model + "`: it does not serve the effort " + shown +
		" (it serves " + strings.Join(gateEffortLevels(t, model), ", ") + ")"
}

// TestDispatchGate_ModelTheRuntimeCannotRun is the runtime choice's exit
// criterion for a model (technical plan §45.3). For each way a pi session's runtime cannot run a turn's model
// -- unlisted in its catalogue, of a provider it does not run, or resolving
// an OAuth credential it does not accept, the last also for a turn naming
// no model, which is checked on pi's default model -- turn A fails
// never_started before anything runs, its synthetic end and the session's
// warning naming the model and the runtime; the pending turn B behind it
// is dispatched in the same round (its dispatched_at is A's completed_at,
// the round's one clock reading); a review attempt's check closes not
// assessed with runtime_model; and a workflow step's run escalates for a
// person instead of following an edge.
func TestDispatchGate_ModelTheRuntimeCannotRun(t *testing.T) {
	const (
		unlistedReason = "this session's runtime `pi` cannot run the model `" + modelGateUnlisted + "`: its catalogue does not list it"
		googleReason   = "this session's runtime `pi` cannot run the model `" + modelGateGoogle + "`: it does not run provider `google`"
		oauthReason    = "this session's runtime `pi` cannot run the model `" + modelGateOpenAI + "`: the credential this session resolves for `openai` is `oauth`, and `pi` accepts only `api_key` for it"
	)
	// The effort arm: an effort the turn's model does not serve, the empty
	// one included, refused at the gate as a model is (technical plan
	// §45.3, docs/DECISIONS.md).
	unserved := gateUnservedEffort(t, runtimeTestPiModel)
	unservedReason := gateEffortReason(t, runtimeTestPiModel, unserved)
	emptyReason := gateEffortReason(t, runtimeTestPiModel, "")
	// A linked ChatGPT account's models (openai-codex, docs/DECISIONS.md):
	// a linked user's openai/<id> stays refused, naming openai-codex/<id>;
	// openai-codex/<id> on an openai API key is refused, its credential
	// read for openai (on the link it runs:
	// TestDispatchGate_ChatGPTAccountModelRuns).
	linkedID := gateLinkedModel(t)
	linkedOpenAI, linkedCodex := "openai/"+linkedID, "openai-codex/"+linkedID
	linkedReason := "this session's runtime `pi` cannot run the model `" + linkedOpenAI + "`: the credential this session resolves for `openai` is `oauth`, " +
		"and `pi` accepts only `api_key` for it; on that credential `pi` runs this model as `" + linkedCodex + "`"
	codexKeyReason := "this session's runtime `pi` cannot run the model `" + linkedCodex + "`: `openai-codex` runs on the credential this session resolves for `openai`, " +
		"which is `api_key`, and `pi` accepts only `oauth` for `openai-codex`"
	for _, tc := range []struct {
		name string
		// kind is "web" or "review"; workflow attaches A to a workflow
		// step's run.
		kind     string
		workflow bool
		piModel  string
		edit     func(*agentruntime.Capabilities)
		// linked: the session's creator holds a provider link, an openai
		// OAuth credential the session resolves.
		linked bool
		// openAIKey: the deployment holds an openai API key, which a
		// session with no creator resolves.
		openAIKey bool
		modelA    string // "" names none
		// effortA is turn A's effort, none when nil.
		effortA *string
		modelB  string // "" for no turn B
		want    string
	}{
		{name: "unlisted", kind: "web", piModel: runtimeTestPiModel, modelA: modelGateUnlisted, modelB: runtimeTestPiModel, want: unlistedReason},
		{name: "undeclared_provider", kind: "web", piModel: runtimeTestPiModel, edit: piRunsNoGoogle, modelA: modelGateGoogle, modelB: runtimeTestPiModel, want: googleReason},
		{name: "oauth_winner", kind: "web", piModel: runtimeTestPiModel, linked: true, modelA: modelGateOpenAI, modelB: runtimeTestPiModel, want: oauthReason},
		{name: "pi_default_model", kind: "web", piModel: modelGateOpenAI, linked: true, modelB: runtimeTestPiModel, want: oauthReason},
		{name: "oauth_winner_linked_model_named", kind: "web", piModel: runtimeTestPiModel, linked: true, modelA: linkedOpenAI, modelB: runtimeTestPiModel, want: linkedReason},
		{name: "openai_codex_on_an_api_key", kind: "web", piModel: runtimeTestPiModel, openAIKey: true, modelA: linkedCodex, modelB: runtimeTestPiModel, want: codexKeyReason},
		{name: "openai_codex_pi_default_model_on_an_api_key", kind: "web", piModel: linkedCodex, openAIKey: true, modelB: runtimeTestPiModel, want: codexKeyReason},
		{name: "review_attempt", kind: "review", piModel: runtimeTestPiModel, edit: piRunsReviews, modelA: modelGateUnlisted, modelB: runtimeTestPiModel, want: unlistedReason},
		{name: "workflow_step", kind: "web", workflow: true, piModel: runtimeTestPiModel, modelA: modelGateUnlisted, want: unlistedReason},
		{name: "unserved_effort", kind: "web", piModel: runtimeTestPiModel, modelA: runtimeTestPiModel, effortA: &unserved, modelB: runtimeTestPiModel, want: unservedReason},
		{name: "unserved_effort_on_pi_default_model", kind: "web", piModel: runtimeTestPiModel, effortA: &unserved, modelB: runtimeTestPiModel, want: unservedReason},
		{name: "empty_effort", kind: "web", piModel: runtimeTestPiModel, modelA: runtimeTestPiModel, effortA: strPtr(""), modelB: runtimeTestPiModel, want: emptyReason},
		{name: "review_attempt_effort", kind: "review", piModel: runtimeTestPiModel, edit: piRunsReviews, modelA: runtimeTestPiModel, effortA: &unserved, modelB: runtimeTestPiModel, want: unservedReason},
		{name: "workflow_step_effort", kind: "web", workflow: true, piModel: runtimeTestPiModel, modelA: runtimeTestPiModel, effortA: &unserved, want: unservedReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			var creator pgtype.UUID
			if tc.linked {
				creator = createLinkedMember(ctx, t, pool, "model-gate-"+tc.name)
			}
			if tc.openAIKey {
				createGlobalCredential(ctx, t, pool, sqlcgen.ProviderCredentialProviderOpenai)
			}
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, tc.kind, creator)
			turnA := modelGateTurnAt(ctx, t, pool, sessionID, tc.modelA, tc.effortA, tc.kind == "review")
			var turnB sqlcgen.Turn
			if tc.modelB != "" {
				turnB = modelGateTurn(ctx, t, pool, sessionID, tc.modelB, false)
			}
			workflows := narvipg.NewWorkflowStore(pool)
			var run sqlcgen.WorkflowRun
			if tc.workflow {
				var defID, stepID pgtype.UUID
				if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('request', 'test-model-gate', false, 1) RETURNING id`).Scan(&defID); err != nil {
					t.Fatalf("insert definition: %v", err)
				}
				if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, model_id) VALUES ($1, 1, 'agent', '{{prompt}}', $2) RETURNING id`, defID, tc.modelA).Scan(&stepID); err != nil {
					t.Fatalf("insert step definition: %v", err)
				}
				if _, err := pool.Exec(ctx, `INSERT INTO workflow_edges (workflow_definition_id, from_step_id, to_step_id, on_status) VALUES ($1, $2, $2, 'blocked')`, defID, stepID); err != nil {
					t.Fatalf("insert blocked self edge: %v", err)
				}
				var err error
				if run, err = workflows.CreateRun(ctx, sessionID, "request", defID, 1); err != nil {
					t.Fatalf("create run: %v", err)
				}
				stepRun, err := workflows.CreateStepRun(ctx, run.ID, stepID)
				if err != nil {
					t.Fatalf("create step run: %v", err)
				}
				if err := workflows.AttachTurn(ctx, stepRun.ID, turnA.ID); err != nil {
					t.Fatalf("attach turn: %v", err)
				}
			}

			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, tc.piModel, tc.edit))
			settle(ctx, t, rig.actor)

			turns := narvipg.NewTurnStore(pool)
			gotA, err := turns.Get(ctx, turnA.ID)
			if err != nil {
				t.Fatal(err)
			}
			if gotA.Status != sqlcgen.TurnStatusFailed || gotA.DispatchedAt.Valid || gotA.RuntimeName != nil {
				t.Fatalf("turn A %s, dispatched %v, runtime %v; want failed before it started", gotA.Status, gotA.DispatchedAt.Valid, gotA.RuntimeName)
			}
			var reason string
			if err := pool.QueryRow(ctx, `SELECT payload->>'reason' FROM events WHERE session_id = $1 AND type = 'execution_complete' AND (payload->>'synthetic')::boolean AND payload->>'turn_id' = $2`, sessionID, turnA.ID.String()).Scan(&reason); err != nil {
				t.Fatalf("read turn A's terminal event: %v", err)
			}
			if reason != tc.want {
				t.Fatalf("terminal reason %q, want %q", reason, tc.want)
			}
			var warning string
			if err := pool.QueryRow(ctx, `SELECT payload->>'message' FROM events WHERE session_id = $1 AND type = 'warning'`, sessionID).Scan(&warning); err != nil {
				t.Fatalf("read the refusal's warning: %v", err)
			}
			if !strings.Contains(warning, tc.want) || !strings.Contains(warning, "never run on another model") {
				t.Fatalf("warning %q, want it to name %q and that no other model runs in its place", warning, tc.want)
			}

			if tc.modelB != "" {
				gotB, err := turns.Get(ctx, turnB.ID)
				if err != nil {
					t.Fatal(err)
				}
				if gotB.Status != sqlcgen.TurnStatusProcessing || !gotB.DispatchedAt.Valid {
					t.Fatalf("turn B %s, dispatched %v; want dispatched behind the refusal", gotB.Status, gotB.DispatchedAt.Valid)
				}
				if !gotB.DispatchedAt.Time.Equal(gotA.CompletedAt.Time) {
					t.Fatalf("turn B dispatched at %v, turn A refused at %v: want both in the same round", gotB.DispatchedAt.Time, gotA.CompletedAt.Time)
				}
				waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
				if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 {
					t.Fatalf("prompts sent %d, want B's alone", len(prompts))
				}
			} else if rig.provider.callCount() != 0 || len(sentPayloads(rig.commander)) != 0 {
				t.Fatalf("%d spawns, %d commands; want nothing run for a refused turn", rig.provider.callCount(), len(sentPayloads(rig.commander)))
			}

			if tc.kind == "review" {
				var payload []byte
				if err := pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2`, sessionID, string(ports.NotificationKindGitHubReviewCheck)).Scan(&payload); err != nil {
					t.Fatalf("read the review check emission: %v", err)
				}
				var check ports.ReviewCheckPayload
				if err := json.Unmarshal(payload, &check); err != nil {
					t.Fatal(err)
				}
				if check.Phase != string(reviewcheck.PhaseTerminalNotAssessed) || check.NotAssessedReason != string(reviewcheck.NotAssessedRuntimeModel) || check.AttemptID != turnA.ID.String() {
					t.Fatalf("review check phase %q reason %q attempt %q, want %q %q %q", check.Phase, check.NotAssessedReason, check.AttemptID,
						reviewcheck.PhaseTerminalNotAssessed, reviewcheck.NotAssessedRuntimeModel, turnA.ID.String())
				}
			} else if n := countOutboxRowsForSession(ctx, t, pool, sessionID); n != 0 {
				t.Fatalf("outbox rows %d, want none: no review attempt", n)
			}

			if tc.workflow {
				gotRun, err := workflows.GetRun(ctx, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if gotRun.Status != sqlcgen.WorkflowRunStatusNeedsReview {
					t.Fatalf("run status %s, want needs_review: a refused step escalates for a person", gotRun.Status)
				}
				if n := countRows(ctx, t, pool, `SELECT count(*) FROM turns WHERE session_id = $1`, sessionID); n != 1 {
					t.Fatalf("turns %d, want the refused one alone: the refusal followed the blocked edge", n)
				}
				session, err := narvipg.NewSessionStore(pool).Get(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if session.FailureReason == nil || *session.FailureReason != sqlcgen.SessionFailureReasonNeverStarted {
					t.Fatalf("session failure reason %v, want never_started", session.FailureReason)
				}
			}
		})
	}
}

// gateLinkedModel is the id of a model pi's catalogue lists under both
// openai and openai-codex, read from the catalogue.
func gateLinkedModel(t *testing.T) string {
	t.Helper()
	listed := map[string]int{}
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID != "openai" && p.ID != string(agentruntime.ProviderOpenAICodex) {
			continue
		}
		for _, m := range p.Models {
			listed[m.ID]++
		}
	}
	ids := slices.Sorted(maps.Keys(listed))
	for _, id := range ids {
		if listed[id] == 2 {
			return id
		}
	}
	t.Fatal("pi's catalogue lists no model under both openai and openai-codex")
	return ""
}

// TestDispatchGate_ChatGPTAccountModelRuns: on pi, a turn on a linked
// ChatGPT account's model (openai-codex), named by the turn or by pi's
// default model, is dispatched when the session resolves the link for
// openai, the credential openai-codex runs on and the sandbox agent writes
// into pi's auth file (docs/DECISIONS.md).
func TestDispatchGate_ChatGPTAccountModelRuns(t *testing.T) {
	codex := "openai-codex/" + gateLinkedModel(t)
	for _, tc := range []struct {
		name    string
		piModel string
		model   string
	}{
		{name: "named_by_the_turn", piModel: runtimeTestPiModel, model: codex},
		{name: "pi_default_model", piModel: codex},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			creator := createLinkedMember(ctx, t, pool, "chatgpt-account-"+tc.name)
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", creator)
			turn := modelGateTurn(ctx, t, pool, sessionID, tc.model, false)

			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, tc.piModel, nil))
			settle(ctx, t, rig.actor)

			got, err := narvipg.NewTurnStore(pool).Get(ctx, turn.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != sqlcgen.TurnStatusProcessing || !got.DispatchedAt.Valid {
				t.Fatalf("turn %s, dispatched %v; want dispatched", got.Status, got.DispatchedAt.Valid)
			}
			waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
			if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 {
				t.Fatalf("prompts sent %d, want the turn's", len(prompts))
			}
		})
	}
}

// TestDispatchGate_ChatGPTAccountModelPersonalLinkOnly: in a session that
// never resolves its creator's link, a child's or a pull request's review
// session, a ChatGPT account's model (openai-codex) is refused
// personal_link_only when only the creator's link carries openai, the
// credential it runs on, exactly as its openai twin is; its reason offers
// no deployment credential, which could not run it. The owner's own
// session runs it (TestDispatchGate_ChatGPTAccountModelRuns).
func TestDispatchGate_ChatGPTAccountModelPersonalLinkOnly(t *testing.T) {
	id := gateLinkedModel(t)
	codex, twin := "openai-codex/"+id, "openai/"+id
	for _, tc := range []struct {
		name    string
		kind    string
		model   string
		edit    func(*agentruntime.Capabilities)
		offered string
	}{
		{name: "child, the account's model", kind: "child", model: codex},
		{name: "child, its openai twin", kind: "child", model: twin, offered: "deployment credential for openai"},
		{name: "review attempt, the account's model", kind: "review", model: codex, edit: piRunsReviews},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			creator := createLinkedMember(ctx, t, pool, "chatgpt-withheld")
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, tc.kind, creator)
			created := modelGateTurn(ctx, t, pool, sessionID, tc.model, tc.kind == "review")
			refusal, refused, _ := gateOnce(ctx, t, pool, sessionID, created.ID, modelGateOffer(t, runtimeTestPiModel, tc.edit))
			if !refused || refusal.notAssessed != reviewcheck.NotAssessedPersonalLinkOnly {
				t.Fatalf("refused %v with %q (%s), want %q", refused, refusal.notAssessed, refusal.reason, reviewcheck.NotAssessedPersonalLinkOnly)
			}
			if !strings.HasPrefix(refusal.reason, string(providercredential.RefusalPersonalLinkOnly)+": the model "+tc.model+" ") ||
				!strings.Contains(refusal.reason, "openai link") {
				t.Errorf("reason = %q, want it to name %q, the model and the openai link", refusal.reason, providercredential.RefusalPersonalLinkOnly)
			}
			switch {
			case tc.offered == "" && strings.Contains(refusal.reason, "deployment credential"):
				t.Errorf("reason = %q offers a deployment credential, which cannot run %s", refusal.reason, tc.model)
			case tc.offered != "" && !strings.Contains(refusal.reason, tc.offered):
				t.Errorf("reason = %q, want it to offer %q", refusal.reason, tc.offered)
			}
		})
	}
}

// TestDispatchGate_OpenCodeUnchanged: on OpenCode, which runs providers
// outside Narvi's table on keys from sandbox secrets, has an open
// catalogue and accepts a person's provider link, every turn the model arm could
// newly refuse is dispatched as before.
func TestDispatchGate_OpenCodeUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		linked bool
		model  string
		effort *string
	}{
		{name: "a provider outside the credential table", model: "otherlab/large-1"},
		{name: "an effort pi's catalogue lists for no model", model: runtimeTestPiModel, effort: strPtr("none")},
		{name: "the empty effort", model: runtimeTestPiModel, effort: strPtr("")},
		{name: "an oauth winner for its oauth provider", linked: true, model: modelGateOpenAI},
		{name: "a model its catalogue does not list", model: modelGateUnlisted},
		{name: "a model naming no provider", model: "big-pickle"},
		{name: "no model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			var creator pgtype.UUID
			if tc.linked {
				creator = createLinkedMember(ctx, t, pool, "opencode-unchanged")
			}
			sessionID := modelGateSession(ctx, t, pool, agentruntime.OpenCode, "web", creator)
			created := modelGateTurnAt(ctx, t, pool, sessionID, tc.model, tc.effort, false)
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			settle(ctx, t, rig.actor)

			got, err := narvipg.NewTurnStore(pool).Get(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %s, want processing: OpenCode runs it as before", got.Status)
			}
			waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
			if n := rig.commander.callCount(); n != 1 {
				t.Fatalf("prompts sent %d, want 1", n)
			}
		})
	}
}

// TestDispatchGate_ServedEffortRunsAsBefore: on pi, a turn at an effort
// its model serves, at OpenCode's `none` where the model serves `off`, and
// at no effort, passes the gate and is dispatched as before: the effort
// arm refuses only an effort the model does not serve.
func TestDispatchGate_ServedEffortRunsAsBefore(t *testing.T) {
	levels := gateEffortLevels(t, runtimeTestPiModel)
	if !slices.Contains(levels, "off") {
		t.Fatalf("%s serves no `off`: pick a model that does", runtimeTestPiModel)
	}
	for _, tc := range []struct {
		name   string
		effort *string
	}{
		{name: "a served level", effort: &levels[len(levels)-1]},
		{name: "none where off is served", effort: strPtr("none")},
		{name: "no effort"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
			created := modelGateTurnAt(ctx, t, pool, sessionID, runtimeTestPiModel, tc.effort, false)
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			settle(ctx, t, rig.actor)

			got, err := narvipg.NewTurnStore(pool).Get(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %s, want processing: the gate passes an effort its model serves", got.Status)
			}
			waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
			if n := rig.commander.callCount(); n != 1 {
				t.Fatalf("prompts sent %d, want 1", n)
			}
		})
	}
}

// gateOnce runs the dispatch gate's checks over turnID once, in a
// transaction of sessionID's actor on offer, and returns the refusal and
// what the round read.
func gateOnce(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID, turnID pgtype.UUID, offer agentruntime.Offer) (dispatchRefusal, bool, dispatchGateReads) {
	t.Helper()
	a := newRuntimeRigWithOffer(ctx, t, pool, sessionID, offer).actor
	var (
		refusal dispatchRefusal
		refused bool
		reads   dispatchGateReads
	)
	err := a.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {
		sessionRow, err := a.stores.session.WithTx(tx).Get(ctx, a.sessionID)
		if err != nil {
			return err
		}
		target, err := a.stores.turn.WithTx(tx).Get(ctx, turnID)
		if err != nil {
			return err
		}
		refusal, refused, err = a.dispatchGateRefusal(ctx, tx, sessionRow, target, &reads)
		return err
	})
	if err != nil {
		t.Fatalf("gate: %v", err)
	}
	return refusal, refused, reads
}

// TestDispatchGate_OrderCapabilityModelPersonalLink: the gate's arms run
// capability, then model, then personal link: a turn two arms refuse is
// refused by the first, with that arm's reason.
func TestDispatchGate_OrderCapabilityModelPersonalLink(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*agentruntime.Capabilities)
		model string
		want  reviewcheck.NotAssessedReason
	}{
		// pi declares no review capability, and does not list the model.
		{name: "capability before model", model: "openai/gpt-nonexistent", want: reviewcheck.NotAssessedRuntimeCapability},
		// The model is unlisted, and only the requester's withheld link
		// carries its provider.
		{name: "model before personal link", edit: piRunsReviews, model: "openai/gpt-nonexistent", want: reviewcheck.NotAssessedRuntimeModel},
		// Listed, and only the withheld link carries it: the model arm
		// passes (no credential resolves), the personal-link arm refuses.
		{name: "personal link last", edit: piRunsReviews, model: modelGateOpenAI, want: reviewcheck.NotAssessedPersonalLinkOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			creator := createLinkedMember(ctx, t, pool, "order")
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "review", creator)
			created := modelGateTurn(ctx, t, pool, sessionID, tc.model, true)
			refusal, refused, _ := gateOnce(ctx, t, pool, sessionID, created.ID, modelGateOffer(t, runtimeTestPiModel, tc.edit))
			if !refused || refusal.notAssessed != tc.want {
				t.Fatalf("refused %v with %q (%s), want %q", refused, refusal.notAssessed, refusal.reason, tc.want)
			}
		})
	}
}

// TestDispatchGate_ReadsCredentialsOnlyWhenKindsMatter: the round reads the
// session's provider credentials only when the runtime restricts the kinds
// of the effective model's provider, and only once the arms that need no
// credential have passed. The session has no creator, so the personal-link
// arm reads nothing of its own.
func TestDispatchGate_ReadsCredentialsOnlyWhenKindsMatter(t *testing.T) {
	for _, tc := range []struct {
		name     string
		runtime  agentruntime.Name
		model    string
		wantRead bool
	}{
		{name: "opencode, its oauth provider", runtime: agentruntime.OpenCode, model: modelGateOpenAI},
		{name: "opencode, a provider outside the table", runtime: agentruntime.OpenCode, model: "otherlab/large-1"},
		{name: "opencode, no model", runtime: agentruntime.OpenCode},
		{name: "opencode, a provider it takes by key only", runtime: agentruntime.OpenCode, model: "anthropic/claude-opus-4-5", wantRead: true},
		{name: "pi, a listed model", runtime: agentruntime.Pi, model: modelGateOpenAI, wantRead: true},
		{name: "pi, no model, checked on the default", runtime: agentruntime.Pi, wantRead: true},
		{name: "pi, an unlisted model, refused before any read", runtime: agentruntime.Pi, model: modelGateUnlisted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID := modelGateSession(ctx, t, pool, tc.runtime, "web", pgtype.UUID{})
			created := modelGateTurn(ctx, t, pool, sessionID, tc.model, false)
			_, _, reads := gateOnce(ctx, t, pool, sessionID, created.ID, modelGateOffer(t, runtimeTestPiModel, nil))
			if reads.credentials.listed != tc.wantRead {
				t.Fatalf("provider credentials read = %v, want %v", reads.credentials.listed, tc.wantRead)
			}
		})
	}
}

// gateReadsCounted marks, true or false, whether the statements sent under
// a context are counted by a gateReadCounter.
type gateReadsCounted struct{}

// gateReadCounter is a pgx.QueryTracer that counts, by sqlc query name,
// the statements a pool sends under a context gateReadsCounted marks true.
type gateReadCounter struct {
	mu    sync.Mutex
	sends map[string]int
}

func (c *gateReadCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if counted, _ := ctx.Value(gateReadsCounted{}).(bool); counted {
		name, _, _ := strings.Cut(strings.TrimPrefix(data.SQL, "-- name: "), " ")
		c.mu.Lock()
		c.sends[name]++
		c.mu.Unlock()
	}
	return ctx
}

func (*gateReadCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *gateReadCounter) count(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sends[name]
}

// TestDispatchGate_ReadsCredentialsOncePerRound: one round reads its
// session's credential scope and resolution once, however many of its arms
// and turns need them. Each of the three pending turns needs the
// resolution twice: pi takes openai by key alone, so the model arm reads
// the kind it resolves to, and only the creator's link, which a review
// session withholds, carries openai, so the personal-link arm reads it too,
// and refuses. The round gates all three. A tracer on the actor's pool
// counts what the gate sends; the refusals' own writes are not counted.
func TestDispatchGate_ReadsCredentialsOncePerRound(t *testing.T) {
	ctx := context.Background()
	pool, connStr := IntegrationTestPoolAndConnStr(t)
	creator := createLinkedMember(ctx, t, pool, "once-per-round")
	sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "review", creator)
	for range 3 {
		modelGateTurn(ctx, t, pool, sessionID, modelGateOpenAI, false)
	}

	cfg, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		t.Fatalf("parse connection string: %v", err)
	}
	counter := &gateReadCounter{sends: map[string]int{}}
	cfg.ConnConfig.Tracer = counter
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open traced pool: %v", err)
	}
	t.Cleanup(traced.Close)
	a := newRuntimeRigWithOffer(ctx, t, traced, sessionID, modelGateOffer(t, runtimeTestPiModel, piRunsReviews)).actor

	var refusals []reviewcheck.NotAssessedReason
	refuse := func(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, turns []sqlcgen.Turn, target sqlcgen.Turn, refusal dispatchRefusal, gen int, now time.Time) error {
		refusals = append(refusals, refusal.notAssessed)
		return a.refuseAtDispatch(context.WithValue(ctx, gateReadsCounted{}, false), tx, sessionRow, turns, target, refusal, gen, now)
	}
	err = a.transact(context.WithValue(ctx, gateReadsCounted{}, true), func(ctx context.Context, tx pgx.Tx) error {
		sessionRow, err := a.stores.session.WithTx(tx).Get(ctx, a.sessionID)
		if err != nil {
			return err
		}
		turns, err := a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID)
		if err != nil {
			return err
		}
		pendingID, hasPending := turn.NextToDispatch(toQueueEntries(turns))
		_, _, _, err = a.refuseAtDispatchPending(ctx, tx, sessionRow, turns, pendingID, hasPending, 1, time.Now(), refuse)
		return err
	})
	if err != nil {
		t.Fatalf("round: %v", err)
	}
	if want := slices.Repeat([]reviewcheck.NotAssessedReason{reviewcheck.NotAssessedPersonalLinkOnly}, 3); !slices.Equal(refusals, want) {
		t.Fatalf("refusals %v, want %v: each turn reaches both arms that read the resolution", refusals, want)
	}
	for _, read := range []string{"GetGitHubPRSessionBySessionID", "ListProviderCredentialsForResolution"} {
		if n := counter.count(read); n != 1 {
			t.Errorf("the round sent %s %d times, want once", read, n)
		}
	}
}
