//go:build integration

// This file (runtimechoice_integration_test.go) proves the early
// refusals where a model enters an existing session or a workflow
// (technical plan §45.3, docs/DECISIONS.md), through this package's
// router: POST /api/sessions/{sessionID}/turns -- which MCP's
// narvi_send_prompt and narvi_request_plan_revision reach -- refuses with
// 422, writing nothing, a turn whose session's runtime cannot serve its
// plan mode or run its model; and a workflow definition's create and put
// refuse with 400, naming the step, a step model no offered runtime runs.
package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

const (
	// choiceTestUnlisted is a model of a provider pi runs that pi's
	// catalogue does not list.
	choiceTestUnlisted = "anthropic/claude-nonexistent-9"
	// choiceTestListed is a model pi's catalogue lists.
	choiceTestListed = "google/gemini-2.5-pro"
)

// choiceTestOffer is an offer whose default is def, of the runtimes
// offered, each with its shipped declaration but pi's, which edit edits
// when it is not nil; pi's default model is one its catalogue lists.
func choiceTestOffer(t *testing.T, def agentruntime.Name, offered []agentruntime.Name, edit func(*agentruntime.Capabilities)) agentruntime.Offer {
	t.Helper()
	m := map[agentruntime.Name]agentruntime.Offered{}
	for _, name := range offered {
		have, _ := agentruntime.Declared(name)
		o := agentruntime.Offered{Capabilities: have}
		if name == agentruntime.Pi {
			if edit != nil {
				edit(&o.Capabilities)
			}
			o.DefaultModel = "anthropic/claude-haiku-4-5"
		}
		m[name] = o
	}
	offer, err := agentruntime.NewOffer(def, m)
	if err != nil {
		t.Fatal(err)
	}
	return offer
}

// withSessionOffer is a newTestRig mutation whose session store, the one
// the router's routes read the offer from, holds offer.
func withSessionOffer(offer agentruntime.Offer) func(*testRig) {
	return func(r *testRig) { r.sessions = narvipg.NewSessionStore(r.pool).WithRuntimeOffer(offer) }
}

// TestCreateTurn_RefusesWhatTheSessionsRuntimeCannotServe: on a pi
// session -- the rig's default runtime, a pi that does not declare
// plan_mode -- a turn naming a model pi's catalogue does not list, and a
// plan-mode turn, are each refused with 422 naming the runtime and the
// model or the capability, and no turn is written; a turn naming a model
// pi lists is queued. The refusals come first: only the accepted turn
// spawns a session actor.
func TestCreateTurn_RefusesWhatTheSessionsRuntimeCannotServe(t *testing.T) {
	noPlanMode := func(c *agentruntime.Capabilities) {
		c.Allow = slices.DeleteFunc(c.Allow, func(have agentruntime.Capability) bool { return have == agentruntime.PlanMode })
	}
	rig := newTestRig(t, withSessionOffer(choiceTestOffer(t, agentruntime.Pi, []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}, noPlanMode)))
	ctx := context.Background()
	user, token := rig.createAuthenticatedUser(ctx, t)
	session := createSessionForUser(ctx, t, rig, user.ID, nil)
	if session.AgentRuntime != "pi" {
		t.Fatalf("the session runs on %q, want the rig's default, pi", session.AgentRuntime)
	}
	path := "/api/sessions/" + session.ID.String() + "/turns"
	turnCount := func() int {
		t.Helper()
		turns, err := rig.turns.ListForSession(ctx, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(turns)
	}

	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantError  []string
		wantTurns  int
	}{
		{"a model pi's catalogue does not list", `{"prompt":"go","modelId":"` + choiceTestUnlisted + `","effort":null,"planMode":false}`, http.StatusUnprocessableEntity,
			[]string{"modelId: this session's runtime `pi` cannot run the model `" + choiceTestUnlisted + "`: its catalogue does not list it"}, 0},
		{"plan mode pi does not declare", `{"prompt":"plan it","modelId":null,"effort":null,"planMode":true}`, http.StatusUnprocessableEntity,
			[]string{"`pi`", "`plan_mode`"}, 0},
		{"a model pi lists", `{"prompt":"go","modelId":"` + choiceTestListed + `","effort":null,"planMode":false}`, http.StatusCreated, nil, 1},
	} {
		var got map[string]any
		status := rig.doJSON(t, http.MethodPost, path, []byte(tc.body), &got, token)
		if status != tc.wantStatus {
			t.Fatalf("%s: status %d (%v), want %d", tc.name, status, got, tc.wantStatus)
		}
		msg, _ := got["error"].(string)
		for _, want := range tc.wantError {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: error %q does not say %q", tc.name, msg, want)
			}
		}
		if n := turnCount(); n != tc.wantTurns {
			t.Fatalf("%s: the session has %d turns, want %d", tc.name, n, tc.wantTurns)
		}
	}
}

// TestPutWorkflowDefinition_RefusesAModelNoOfferedRuntimeRuns: a workflow
// definition is bound to no runtime, so its save refuses a step model only
// when no runtime the deployment offers can run it. On a deployment
// offering pi alone, create and put refuse a step naming a model pi's
// catalogue does not list with 400, naming the step, the model and pi's
// reason, and write nothing; a model pi lists saves. Where OpenCode is
// offered, whose catalogue is open, the same model saves.
func TestPutWorkflowDefinition_RefusesAModelNoOfferedRuntimeRuns(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		offer   []agentruntime.Name
		model   string
		refused bool
	}{
		{"pi alone, a model it does not list", []agentruntime.Name{agentruntime.Pi}, choiceTestUnlisted, true},
		{"pi alone, a model it lists", []agentruntime.Name{agentruntime.Pi}, choiceTestListed, false},
		{"opencode offered too", []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}, choiceTestUnlisted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t, withSessionOffer(choiceTestOffer(t, agentruntime.Pi, tc.offer, nil)))
			_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
			// stepNaming is a new step naming tc.model, under an id of its
			// own (step ids are unique across definitions), and the refusal
			// that names it.
			stepNaming := func() (restdtos.WorkflowStepDefinition, string) {
				id := uuid.NewString()
				step := newTestStep(id, 1)
				step.ModelId = &tc.model
				return step, "invalid workflow definition: step \"" + id + "\" (order 1): no runtime this deployment offers can run the model `" + tc.model + "` (`pi`: its catalogue does not list it)"
			}

			// Create.
			step, wantError := stepNaming()
			createName := "runtime-check-" + uuid.NewString()
			var created map[string]any
			status := rig.doJSON(t, http.MethodPost, "/api/workflow-definitions", mustJSON(t, restdtos.CreateWorkflowDefinitionRequest{
				Name:  createName,
				Lane:  ptr(restdtos.CreateWorkflowDefinitionRequestLaneRequest),
				Steps: []restdtos.WorkflowStepDefinition{step},
			}), &created, token)
			var stored int
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM workflow_definitions WHERE name = $1`, createName).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if tc.refused {
				if status != http.StatusBadRequest || created["error"] != wantError || stored != 0 {
					t.Fatalf("create: status %d body %v, %d stored; want 400 %q and nothing stored", status, created, stored, wantError)
				}
			} else if status != http.StatusCreated || stored != 1 {
				t.Fatalf("create: status %d body %v, %d stored; want 201 and one stored", status, created, stored)
			}

			// Put, on a definition saved without a model.
			step, wantError = stepNaming()
			defID, _ := createCustomDefinition(ctx, t, rig, "request", "runtime-check-put-"+uuid.NewString())
			putName := "runtime-check-put-v2-" + uuid.NewString()
			var put map[string]any
			status = rig.doJSON(t, http.MethodPut, "/api/workflow-definitions/"+defID, mustJSON(t, restdtos.UpdateWorkflowDefinitionRequest{
				Name:  putName,
				Steps: []restdtos.WorkflowStepDefinition{step},
			}), &put, token)
			var renamed int
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM workflow_definitions WHERE name = $1`, putName).Scan(&renamed); err != nil {
				t.Fatal(err)
			}
			if tc.refused {
				if status != http.StatusBadRequest || put["error"] != wantError || renamed != 0 {
					t.Fatalf("put: status %d body %v, renamed %d; want 400 %q and nothing written", status, put, renamed, wantError)
				}
			} else if status != http.StatusOK || renamed != 1 {
				t.Fatalf("put: status %d body %v, renamed %d; want 200 and the definition written", status, put, renamed)
			}
		})
	}
}
