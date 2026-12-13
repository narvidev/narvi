//go:build integration

// This file (runtimechoice_core_integration_test.go) proves a session's
// runtime as CreateSessionCore resolves and checks it before any write
// (technical plan §45.3, docs/DECISIONS.md), and that
// CreateSessionOnTx -- what a review session, a sentinel fix, an
// automation and a child are created through -- refuses nothing of the
// kind: their turns meet the dispatch gate. In package httpapi, as
// createcore_integration_test.go, to reach both entry points directly;
// the role check and the REST and MCP wiring are controlplane's
// production-router tests'.
package httpapi

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	// runtimeTestPiModel is a model pi's catalogue lists: the pi default
	// model of every offer here.
	runtimeTestPiModel = "anthropic/claude-haiku-4-5"
	// runtimeTestUnlisted is a model of a provider pi runs that pi's
	// catalogue does not list.
	runtimeTestUnlisted = "anthropic/claude-nonexistent-9"
)

// runtimeTestOffer is a runtime offer whose default is def, offering
// OpenCode always and pi, with runtimeTestPiModel, when withPi is true;
// pi's declaration is edited by edit when it is not nil -- the only way to
// reach a capability refusal, since no shipped runtime lacks one a
// creation request can need.
func runtimeTestOffer(t *testing.T, def agentruntime.Name, withPi bool, edit func(*agentruntime.Capabilities)) agentruntime.Offer {
	t.Helper()
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	offered := map[agentruntime.Name]agentruntime.Offered{agentruntime.OpenCode: {Capabilities: openCode}}
	if withPi {
		pi, _ := agentruntime.Declared(agentruntime.Pi)
		if edit != nil {
			edit(&pi)
		}
		offered[agentruntime.Pi] = agentruntime.Offered{Capabilities: pi, DefaultModel: runtimeTestPiModel}
	}
	offer, err := agentruntime.NewOffer(def, offered)
	if err != nil {
		t.Fatal(err)
	}
	return offer
}

// piWithoutPlanMode declares a pi that does not declare plan_mode.
func piWithoutPlanMode(c *agentruntime.Capabilities) {
	c.Allow = slices.DeleteFunc(c.Allow, func(have agentruntime.Capability) bool { return have == agentruntime.PlanMode })
}

// runtimeTestRequest is a create request with no prompt (so nothing is
// dispatched) titled title, on a repository whose github source exempts it
// from the entitlement gate, naming runtime when it is not "".
func runtimeTestRequest(title string, runtime agentruntime.Name) restdtos.CreateSessionRequest {
	req := restdtos.CreateSessionRequest{
		SpawnSource: restdtos.CreateSessionRequestSpawnSourceGithub,
		Title:       &title,
		Repos:       []restdtos.CreateSessionRequestReposElem{{Name: "narvi", Url: "https://github.com/narvidev/narvi"}},
	}
	if runtime != "" {
		name := string(runtime)
		req.Runtime = &name
	}
	return req
}

// strp is a pointer to s.
func strp(s string) *string { return &s }

// TestCreateSessionCore_RuntimeUpFront: CreateSessionCore resolves the
// runtime a request names, or the deployment's default, and refuses with
// 422 -- writing nothing -- a runtime this release does not know, pi while
// the deployment does not offer it, plan mode the runtime does not declare
// (exit E2: the capability and the runtime named), and a modelId or a
// buildModelId it cannot run (the model and the runtime named), the
// default runtime's included. A plan-less session's buildModelId is
// checked too: a plan-mode turn sent later gives it a plan, whose approval
// queues the build turn on that model. An accepted request records the
// runtime it resolved.
func TestCreateSessionCore_RuntimeUpFront(t *testing.T) {
	ctx := context.Background()
	pool := newCoreTestPool(t)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)

	withPi := runtimeTestOffer(t, agentruntime.OpenCode, true, nil)
	withoutPi := runtimeTestOffer(t, agentruntime.OpenCode, false, nil)
	piDefault := runtimeTestOffer(t, agentruntime.Pi, true, nil)
	piNoPlanMode := runtimeTestOffer(t, agentruntime.OpenCode, true, piWithoutPlanMode)

	for _, tc := range []struct {
		name        string
		offer       agentruntime.Offer
		runtime     agentruntime.Name
		edit        func(*restdtos.CreateSessionRequest)
		wantRuntime string
		wantRefusal []string
	}{
		{name: "none named: the default", offer: withPi, wantRuntime: "opencode"},
		{name: "pi named, offered", offer: withPi, runtime: agentruntime.Pi, wantRuntime: "pi"},
		{name: "the default named", offer: piDefault, runtime: agentruntime.Pi, wantRuntime: "pi"},
		{name: "opencode named on a pi default", offer: piDefault, runtime: agentruntime.OpenCode, wantRuntime: "opencode"},
		{name: "pi named, a model its catalogue lists", offer: withPi, runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId = strp("google/gemini-2.5-pro")
		}, wantRuntime: "pi"},
		{name: "unknown runtime", offer: withPi, runtime: "claude", wantRefusal: []string{"unknown runtime `claude`"}},
		{name: "pi not offered", offer: withoutPi, runtime: agentruntime.Pi, wantRefusal: []string{"this deployment does not offer `pi`: NARVI_PI_DEFAULT_MODEL is unset"}},
		{name: "plan mode pi does not declare", offer: piNoPlanMode, runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.PlanMode = true
		}, wantRefusal: []string{"`pi`", "`plan_mode`"}},
		{name: "a model pi's catalogue does not list", offer: withPi, runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId = strp(runtimeTestUnlisted)
		}, wantRefusal: []string{"modelId: this session's runtime `pi` cannot run the model `" + runtimeTestUnlisted + "`: its catalogue does not list it"}},
		{name: "build_model a plan-mode session would run", offer: withPi, runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.PlanMode = true
			r.BuildModelId = strp(runtimeTestUnlisted)
		}, wantRefusal: []string{"buildModelId: this session's runtime `pi` cannot run the model `" + runtimeTestUnlisted + "`"}},
		{name: "build_model of a plan-less session, read once a later plan is approved", offer: withPi, runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.BuildModelId = strp(runtimeTestUnlisted)
		}, wantRefusal: []string{"buildModelId: this session's runtime `pi` cannot run the model `" + runtimeTestUnlisted + "`"}},
		{name: "build_model of a plan-less session, one pi lists", offer: withPi, runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.BuildModelId = strp(runtimeTestPiModel)
		}, wantRuntime: "pi"},
		{name: "the default runtime's models are checked too", offer: piDefault, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId = strp(runtimeTestUnlisted)
		}, wantRefusal: []string{"`pi` cannot run the model `" + runtimeTestUnlisted + "`"}},
		{name: "a model of a provider no table names, on opencode", offer: withPi, runtime: agentruntime.OpenCode, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId = strp("opencode/big-pickle")
		}, wantRuntime: "opencode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title := "runtime up front: " + tc.name
			req := runtimeTestRequest(title, tc.runtime)
			if tc.edit != nil {
				tc.edit(&req)
			}
			sessions := narvipg.NewSessionStore(pool).WithRuntimeOffer(tc.offer)
			created, cerr := CreateSessionCore(ctx, pool, sessions, turns, environments, auditLog, nil, req, pgtype.UUID{}, false, platform.RolloutModeOpen, repoSettings, prSessions)
			var stored int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE title = $1`, title).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if tc.wantRefusal != nil {
				if cerr == nil {
					t.Fatalf("created session %v on %q, want a 422", created.ID, created.AgentRuntime)
				}
				if cerr.Status != http.StatusUnprocessableEntity {
					t.Fatalf("status %d (%q), want 422", cerr.Status, cerr.Message)
				}
				for _, want := range tc.wantRefusal {
					if !strings.Contains(cerr.Message, want) {
						t.Errorf("refusal %q does not say %q", cerr.Message, want)
					}
				}
				if stored != 0 {
					t.Fatalf("a refused create stored %d sessions, want none", stored)
				}
				return
			}
			if cerr != nil {
				t.Fatalf("CreateSessionCore: status %d message %q", cerr.Status, cerr.Message)
			}
			var runtime string
			if err := pool.QueryRow(ctx, `SELECT agent_runtime FROM sessions WHERE id = $1`, created.ID).Scan(&runtime); err != nil {
				t.Fatal(err)
			}
			if stored != 1 || runtime != tc.wantRuntime {
				t.Fatalf("stored %d sessions, the created one on %q; want 1 on %q", stored, runtime, tc.wantRuntime)
			}
		})
	}
}

// TestCreateSessionOnTx_NeverRefusesWhatTheDispatchGateDecides: a review
// session (the GitHub coalescer), a sentinel fix, an automation and a child
// are created through CreateSessionOnTx alone, and each names a model the
// runtime may not run -- the coalescer the review's triage model, on a
// deployment whose default may be pi. CreateSessionOnTx creates the
// session anyway, on the default, with its turn: the dispatch gate refuses
// that turn (sessionactor's modelgate tests), closing the review's check
// and leaving a failed turn the session shows, where a refusal at creation
// would be a log line at most (technical plan §45.3, decision 3).
func TestCreateSessionOnTx_NeverRefusesWhatTheDispatchGateDecides(t *testing.T) {
	ctx := context.Background()
	pool := newCoreTestPool(t)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	sessions := narvipg.NewSessionStore(pool).WithRuntimeOffer(runtimeTestOffer(t, agentruntime.Pi, true, piWithoutPlanMode))

	title := "never refused at creation"
	req := runtimeTestRequest(title, "")
	prompt := "review the pull request"
	req.Prompt = &prompt
	req.ModelId = strp(runtimeTestUnlisted)
	req.PlanMode = true
	entitlement, everr := ResolveRepoEntitlement(ctx, prSessions, auditLog, pgtype.UUID{}, req)
	if everr != nil {
		t.Fatalf("ResolveRepoEntitlement: %d %q", everr.Status, everr.Message)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	created, hasPrompt, cerr := CreateSessionOnTx(ctx, tx, sessions, turns, environments, auditLog, req, pgtype.UUID{}, false, platform.RolloutModeOpen, repoSettings, entitlement)
	if cerr != nil {
		t.Fatalf("CreateSessionOnTx refused a model its runtime cannot run: %d %q -- the dispatch gate decides that", cerr.Status, cerr.Message)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !hasPrompt || created.AgentRuntime != "pi" {
		t.Fatalf("created on %q with a turn %v, want pi with a turn", created.AgentRuntime, hasPrompt)
	}
	var model *string
	if err := pool.QueryRow(ctx, `SELECT model_id FROM turns WHERE session_id = $1`, created.ID).Scan(&model); err != nil {
		t.Fatal(err)
	}
	if model == nil || *model != runtimeTestUnlisted {
		t.Fatalf("the session's turn names model %v, want %q, left for the dispatch gate", model, runtimeTestUnlisted)
	}
}
