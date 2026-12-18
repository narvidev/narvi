//go:build integration

// This file (effortturn_integration_test.go) proves the effort arm where
// an effort enters an existing session or a workflow (technical plan
// §45.3 and §29.8, docs/DECISIONS.md), through this package's router:
// POST /api/sessions/{sessionID}/turns -- which MCP's narvi_send_prompt
// and narvi_request_plan_revision reach -- refuses with 422, writing
// nothing, a turn whose effort the model it will run on does not serve on
// a closed catalogue, a workflow step's effort where one replaces the
// caller's; a turn it serves is queued, stored under the runtime's name;
// and a workflow definition's save refuses with 400 a step effort no
// offered runtime serves on the step's model.
package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// choiceTestPiDefault is the pi default model of choiceTestOffer.
const choiceTestPiDefault = "anthropic/claude-haiku-4-5"

// turnEffortLevels is model's levels in pi's generated catalogue, never
// literals, so a pi bump moves them with it.
func turnEffortLevels(t *testing.T, model string) []string {
	t.Helper()
	provider, id, _ := strings.Cut(model, "/")
	m, ok := modelcatalog.PiModelOf(provider, id)
	if !ok {
		t.Fatalf("pi's catalogue does not list %s", model)
	}
	return m.Variants
}

// turnUnservedEffort is a level pi serves for some model but not model.
func turnUnservedEffort(t *testing.T, model string) string {
	t.Helper()
	served := turnEffortLevels(t, model)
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

// turnEffortRefusal is the refusal naming effort on model after field.
func turnEffortRefusal(t *testing.T, field, model, effort string) string {
	t.Helper()
	shown := "`" + effort + "`"
	if effort == "" {
		shown = `""`
	}
	return field + ": this session's runtime `pi` cannot run the model `" + model + "`: it does not serve the effort " + shown +
		" (it serves " + strings.Join(turnEffortLevels(t, model), ", ") + ")"
}

// TestCreateTurn_RefusesAnEffortTheModelDoesNotServe: on a pi session, a
// turn naming an effort its model does not serve -- the model it names, or
// pi's default model when it names none -- and a turn naming the empty
// effort are each refused with 422 naming the effort, the model and the
// levels it serves, a plan-mode turn as an ordinary one, and no turn is
// written; a turn naming OpenCode's `none` on a model serving `off` is
// queued, stored as `off`. Only the accepted turn spawns a session actor.
func TestCreateTurn_RefusesAnEffortTheModelDoesNotServe(t *testing.T) {
	rig := newTestRig(t, withSessionOffer(choiceTestOffer(t, agentruntime.Pi, []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}, nil)))
	ctx := context.Background()
	user, token := rig.createAuthenticatedUser(ctx, t)
	session := createSessionForUser(ctx, t, rig, user.ID, nil)
	if session.AgentRuntime != "pi" {
		t.Fatalf("the session runs on %q, want the rig's default, pi", session.AgentRuntime)
	}
	if !slices.Contains(turnEffortLevels(t, choiceTestListed), "off") {
		t.Fatalf("%s serves no `off`: pick a model that does", choiceTestListed)
	}
	listedUnserved := turnUnservedEffort(t, choiceTestListed)
	defaultUnserved := turnUnservedEffort(t, choiceTestPiDefault)
	path := "/api/sessions/" + session.ID.String() + "/turns"

	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantError  string
		wantEffort []string
	}{
		{"an effort its model does not serve", `{"prompt":"go","modelId":"` + choiceTestListed + `","effort":"` + listedUnserved + `","planMode":false}`, http.StatusUnprocessableEntity,
			turnEffortRefusal(t, "effort", choiceTestListed, listedUnserved), nil},
		{"an effort pi's default model does not serve", `{"prompt":"go","modelId":null,"effort":"` + defaultUnserved + `","planMode":false}`, http.StatusUnprocessableEntity,
			turnEffortRefusal(t, "effort", choiceTestPiDefault, defaultUnserved), nil},
		{"the empty effort, in plan mode", `{"prompt":"plan it","modelId":null,"effort":"","planMode":true}`, http.StatusUnprocessableEntity,
			turnEffortRefusal(t, "effort", choiceTestPiDefault, ""), nil},
		{"none where off is served", `{"prompt":"go","modelId":"` + choiceTestListed + `","effort":"none","planMode":false}`, http.StatusCreated, "", []string{"off"}},
	} {
		var got map[string]any
		status := rig.doJSON(t, http.MethodPost, path, []byte(tc.body), &got, token)
		if status != tc.wantStatus {
			t.Fatalf("%s: status %d (%v), want %d", tc.name, status, got, tc.wantStatus)
		}
		if msg, _ := got["error"].(string); msg != tc.wantError {
			t.Fatalf("%s: error %q, want %q", tc.name, msg, tc.wantError)
		}
		turns, err := rig.turns.ListForSession(ctx, session.ID)
		if err != nil {
			t.Fatal(err)
		}
		var efforts []string
		for _, turn := range turns {
			efforts = append(efforts, effortOr(turn.Effort, "<nil>"))
		}
		if !slices.Equal(efforts, tc.wantEffort) {
			t.Fatalf("%s: the session's turns have efforts %v, want %v", tc.name, efforts, tc.wantEffort)
		}
	}
}

// TestCreateTurn_ServedEffortsAsBefore: a pi turn naming an effort its
// model serves is queued and stored as named, and an OpenCode session's
// turn naming OpenCode's `none` is queued and stored as named, OpenCode's
// catalogue being open. A rig each, so each accepted turn's actor has a
// pool of its own.
func TestCreateTurn_ServedEffortsAsBefore(t *testing.T) {
	levels := turnEffortLevels(t, choiceTestListed)
	for _, tc := range []struct {
		runtime agentruntime.Name
		effort  string
	}{
		{agentruntime.Pi, levels[len(levels)-1]},
		{agentruntime.OpenCode, "none"},
	} {
		t.Run(string(tc.runtime), func(t *testing.T) {
			ctx := context.Background()
			rig := newTestRig(t, withSessionOffer(choiceTestOffer(t, agentruntime.Pi, []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}, nil)))
			user, token := rig.createAuthenticatedUser(ctx, t)
			session, err := rig.sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: user.ID, AgentRuntime: string(tc.runtime)})
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", []byte(`{"prompt":"go","modelId":"`+choiceTestListed+`","effort":"`+tc.effort+`","planMode":false}`), &got, token)
			if status != http.StatusCreated {
				t.Fatalf("status %d (%v), want 201", status, got)
			}
			turns, err := rig.turns.ListForSession(ctx, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(turns) != 1 || effortOr(turns[0].Effort, "<nil>") != tc.effort {
				t.Fatalf("%d turns, want one at %q", len(turns), tc.effort)
			}
		})
	}
}

// TestCreateTurn_ChecksTheEffortTheTurnRunsAt: where a workflow step's
// own effort replaces the caller's, the step's is the one checked, and
// its refusal names it as the step's.
func TestCreateTurn_ChecksTheEffortTheTurnRunsAt(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t, withSessionOffer(choiceTestOffer(t, agentruntime.Pi, []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}, nil)))
	user, token := rig.createAuthenticatedUser(ctx, t)
	defID, stepID := createCustomDefinition(ctx, t, rig, "request", "runtime-step-effort-"+uuid.NewString())
	bindDefinitionGlobally(ctx, t, rig, "request", defID)
	unserved := turnUnservedEffort(t, choiceTestListed)
	if _, err := rig.pool.Exec(ctx, `UPDATE workflow_step_definitions SET model_id = $2, effort = $3 WHERE id = $1`, stepID, choiceTestListed, unserved); err != nil {
		t.Fatal(err)
	}
	session := createSessionForUser(ctx, t, rig, user.ID, nil)
	served := turnEffortLevels(t, choiceTestListed)[0]
	var got map[string]any
	status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", []byte(`{"prompt":"go","modelId":"`+choiceTestListed+`","effort":"`+served+`","planMode":false}`), &got, token)
	want := turnEffortRefusal(t, "the workflow step's effort", choiceTestListed, unserved)
	if status != http.StatusUnprocessableEntity || got["error"] != want {
		t.Fatalf("status %d error %v, want 422 %q", status, got["error"], want)
	}
	var turns, runs int
	if err := rig.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM turns WHERE session_id = $1), (SELECT count(*) FROM workflow_runs WHERE session_id = $1)`, session.ID).Scan(&turns, &runs); err != nil {
		t.Fatal(err)
	}
	if turns != 0 || runs != 0 {
		t.Fatalf("the refused turn wrote %d turns and %d workflow runs, want none", turns, runs)
	}
}

// TestPutWorkflowDefinition_RefusesAnEffortNoOfferedRuntimeServes: on a
// deployment offering pi alone, a step naming a model and an effort it
// does not serve, and a step naming no model and an effort pi's default
// model does not serve, are refused with 400 naming the step, the effort,
// the model and pi's reason, and nothing is written; a step naming
// OpenCode's `none` on a model serving `off` saves, its effort stored as
// named, since a definition is bound to no runtime. Where OpenCode is
// offered too, whose catalogue is open, the unserved step saves.
func TestPutWorkflowDefinition_RefusesAnEffortNoOfferedRuntimeServes(t *testing.T) {
	ctx := context.Background()
	unserved := turnUnservedEffort(t, choiceTestListed)
	defaultUnserved := turnUnservedEffort(t, choiceTestPiDefault)
	levels := strings.Join(turnEffortLevels(t, choiceTestListed), ", ")
	defaultLevels := strings.Join(turnEffortLevels(t, choiceTestPiDefault), ", ")
	for _, tc := range []struct {
		name   string
		offer  []agentruntime.Name
		model  *string
		effort string
		// wantError ends the refusal after the step's name; "" saves.
		wantError string
	}{
		{"pi alone, an effort its model does not serve", []agentruntime.Name{agentruntime.Pi}, ptr(choiceTestListed), unserved,
			"no runtime this deployment offers can run the model `" + choiceTestListed + "` at the effort `" + unserved + "` (`pi`: it does not serve the effort `" + unserved + "` (it serves " + levels + "))"},
		{"pi alone, no model and an effort its default model does not serve", []agentruntime.Name{agentruntime.Pi}, nil, defaultUnserved,
			"no runtime this deployment offers can run the effort `" + defaultUnserved + "` on its default model (`pi`: its default model `" + choiceTestPiDefault + "`: it does not serve the effort `" + defaultUnserved + "` (it serves " + defaultLevels + "))"},
		{"pi alone, none where off is served", []agentruntime.Name{agentruntime.Pi}, ptr(choiceTestListed), "none", ""},
		{"opencode offered too", []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}, ptr(choiceTestListed), unserved, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t, withSessionOffer(choiceTestOffer(t, agentruntime.Pi, tc.offer, nil)))
			_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
			id := uuid.NewString()
			step := newTestStep(id, 1)
			step.ModelId = tc.model
			effort := tc.effort
			step.Effort = &effort
			name := "effort-check-" + uuid.NewString()
			var created map[string]any
			status := rig.doJSON(t, http.MethodPost, "/api/workflow-definitions", mustJSON(t, restdtos.CreateWorkflowDefinitionRequest{
				Name:  name,
				Lane:  ptr(restdtos.CreateWorkflowDefinitionRequestLaneRequest),
				Steps: []restdtos.WorkflowStepDefinition{step},
			}), &created, token)
			var stored []string
			rows, err := rig.pool.Query(ctx, `SELECT s.effort FROM workflow_step_definitions s JOIN workflow_definitions d ON d.id = s.workflow_definition_id WHERE d.name = $1`, name)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var e *string
				if err := rows.Scan(&e); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				stored = append(stored, effortOr(e, "<nil>"))
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if tc.wantError != "" {
				want := "invalid workflow definition: step \"" + id + "\" (order 1): " + tc.wantError
				if status != http.StatusBadRequest || created["error"] != want || len(stored) != 0 {
					t.Fatalf("create: status %d body %v, stored %v; want 400 %q and nothing stored", status, created, stored, want)
				}
				return
			}
			if status != http.StatusCreated || !slices.Equal(stored, []string{tc.effort}) {
				t.Fatalf("create: status %d body %v, stored %v; want 201 and the step at %q as named", status, created, stored, tc.effort)
			}
		})
	}
}

// effortOr is *s, or or when s is nil.
func effortOr(s *string, or string) string {
	if s == nil {
		return or
	}
	return *s
}
