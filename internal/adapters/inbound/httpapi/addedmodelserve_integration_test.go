//go:build integration

// This file (addedmodelserve_integration_test.go) proves, through this
// package's router, where a model added in Settings meets the API
// (technical plan §45.3): every entry site where a model is named --
// a session's create (its modelId and buildModelId), a turn's create, a
// workflow definition's save -- reads it through the session store's
// resolver, refusing one that is not active at this binary's pin, naming
// why, and accepting one that is; and GET /api/models lists the active
// ones alone (settingsModels).
package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/piruntime"
)

const (
	// serveTestInactive is a model added in Settings with no probe yet:
	// probe_pending.
	serveTestInactive = "anthropic/claude-next-1"
	// serveTestActive is a model added in Settings whose probe passed at
	// this binary's pin, keeping low and medium.
	serveTestActive = "anthropic/claude-live-1"
	// serveTestInactiveWhy is the refusal of serveTestInactive on pi.
	serveTestInactiveWhy = "this session's runtime `pi` cannot run the model `" + serveTestInactive + "`: it was added in Settings and is not active: probe_pending"
)

// seedServeTestModels adds serveTestInactive, serveTestActive, a model
// whose probe passed at another pin (claude-old-1), a retired one whose
// probe passed here (claude-gone-1), one awaiting a second administrator
// whose probe passed here (claude-dear-1) and one edited since its probe
// passed here (claude-edit-1, at revision 2 with another input price).
func seedServeTestModels(ctx context.Context, t *testing.T, rig testRig) {
	t.Helper()
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	admin, _ := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	for _, m := range []struct {
		id, probePin string
		retired      bool
		input        float64
		edited       bool
	}{
		{id: "claude-next-1"},
		{id: "claude-live-1", probePin: pin.PiVersion},
		{id: "claude-old-1", probePin: "0.0.1-previous"},
		{id: "claude-gone-1", probePin: pin.PiVersion, retired: true},
		{id: "claude-dear-1", probePin: pin.PiVersion, input: 2500},
		{id: "claude-edit-1", probePin: pin.PiVersion, edited: true},
	} {
		input := m.input
		if input == 0 {
			input = 2.5
		}
		var modelID pgtype.UUID
		if err := rig.pool.QueryRow(ctx, `INSERT INTO added_models (runtime, provider, model_id, name, declared_efforts, default_effort, context_window,
			price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by, retired_at)
			VALUES ('pi', 'anthropic', $1, CASE WHEN $1 = 'claude-live-1' THEN 'Claude Live' END, ARRAY['low','medium','high'], 'medium', 200000,
			$2, 10, 0.25, 0, 'https://github.com/acme/widgets', $3, $3, CASE WHEN $4 THEN now() END) RETURNING id`,
			m.id, input, admin.ID, m.retired).Scan(&modelID); err != nil {
			t.Fatal(err)
		}
		if m.probePin == "" {
			continue
		}
		if _, err := rig.pool.Exec(ctx, `INSERT INTO added_model_probes (added_model_id, revision, runtime_name, runtime_version, queued_for_version,
			trigger, status, kept_efforts, started_at, finished_at)
			VALUES ($1, 1, 'pi', $2, $2, 'added', 'passed', ARRAY['medium','low'], now(), now())`, modelID, m.probePin); err != nil {
			t.Fatal(err)
		}
		if m.edited {
			if _, err := rig.pool.Exec(ctx, `UPDATE added_models SET revision = 2, price_input = 3 WHERE id = $1`, modelID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestEntrySites_InactiveAddedModelRefusedEarly: on a deployment whose
// default runtime is pi, each place a model enters reads a model added in
// Settings through the resolver: one not active at this pin is refused
// (422 for a session's modelId and buildModelId and a turn's modelId, 400
// for a workflow step), naming why, and nothing is written; an active one
// is accepted. A model that was never added is still one pi's catalogue
// does not list.
func TestEntrySites_InactiveAddedModelRefusedEarly(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t, withSessionOffer(choiceTestOffer(t, agentruntime.Pi, []agentruntime.Name{agentruntime.Pi}, nil)))
	seedServeTestModels(ctx, t, rig)
	user, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	// The repository the sessions below name is one the deployment serves:
	// a pull request's review session claims it.
	claim := createSessionForUser(ctx, t, rig, user.ID, nil)
	if _, err := rig.pool.Exec(ctx, `INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ('narvidev/narvi', 9273, $1)`, claim.ID); err != nil {
		t.Fatal(err)
	}

	createSession := func(t *testing.T, title string, edit func(*restdtos.CreateSessionRequest)) (int, string, int) {
		t.Helper()
		req := restdtos.CreateSessionRequest{
			SpawnSource: restdtos.CreateSessionRequestSpawnSourceWeb,
			Title:       &title,
			Repos:       []restdtos.CreateSessionRequestReposElem{{Name: "narvi", Url: "https://github.com/narvidev/narvi"}},
		}
		edit(&req)
		var got map[string]any
		status := rig.doJSON(t, http.MethodPost, "/api/sessions", mustJSON(t, req), &got, token)
		msg, _ := got["error"].(string)
		var stored int
		if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE title = $1`, title).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return status, msg, stored
	}
	t.Run("session create", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			edit       func(*restdtos.CreateSessionRequest)
			wantStatus int
			wantError  string
		}{
			{"modelId inactive", func(r *restdtos.CreateSessionRequest) {
				r.ModelId = restdtos.CreateSessionRequestModelId(ptr(serveTestInactive))
			}, http.StatusUnprocessableEntity, "modelId: " + serveTestInactiveWhy},
			{"buildModelId inactive", func(r *restdtos.CreateSessionRequest) {
				r.BuildModelId = restdtos.CreateSessionRequestBuildModelId(ptr(serveTestInactive))
			}, http.StatusUnprocessableEntity, "buildModelId: " + serveTestInactiveWhy},
			{"modelId active", func(r *restdtos.CreateSessionRequest) {
				r.ModelId = restdtos.CreateSessionRequestModelId(ptr(serveTestActive))
			}, http.StatusCreated, ""},
			{"buildModelId active", func(r *restdtos.CreateSessionRequest) {
				r.BuildModelId = restdtos.CreateSessionRequestBuildModelId(ptr(serveTestActive))
			}, http.StatusCreated, ""},
		} {
			title := "added model entry: " + tc.name + " " + uuid.NewString()
			status, msg, stored := createSession(t, title, tc.edit)
			wantStored := 0
			if tc.wantStatus == http.StatusCreated {
				wantStored = 1
			}
			if status != tc.wantStatus || msg != tc.wantError || stored != wantStored {
				t.Errorf("%s: status %d error %q stored %d; want %d %q %d", tc.name, status, msg, stored, tc.wantStatus, tc.wantError, wantStored)
			}
		}
	})

	t.Run("a turn's model", func(t *testing.T) {
		session := createSessionForUser(ctx, t, rig, user.ID, nil)
		if session.AgentRuntime != "pi" {
			t.Fatalf("the session runs on %q, want pi", session.AgentRuntime)
		}
		path := "/api/sessions/" + session.ID.String() + "/turns"
		for _, tc := range []struct {
			name, model string
			wantStatus  int
			wantError   string
			wantTurns   int
		}{
			{"inactive", serveTestInactive, http.StatusUnprocessableEntity, "modelId: " + serveTestInactiveWhy, 0},
			{"never added", "anthropic/claude-other-9", http.StatusUnprocessableEntity, "modelId: this session's runtime `pi` cannot run the model `anthropic/claude-other-9`: its catalogue does not list it", 0},
			{"active", serveTestActive, http.StatusCreated, "", 1},
		} {
			var got map[string]any
			status := rig.doJSON(t, http.MethodPost, path, []byte(`{"prompt":"go","modelId":"`+tc.model+`","effort":null,"planMode":false}`), &got, token)
			msg, _ := got["error"].(string)
			turns, err := rig.turns.ListForSession(ctx, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if status != tc.wantStatus || msg != tc.wantError || len(turns) != tc.wantTurns {
				t.Fatalf("%s: status %d error %q turns %d; want %d %q %d", tc.name, status, msg, len(turns), tc.wantStatus, tc.wantError, tc.wantTurns)
			}
		}
	})

	t.Run("a workflow step's model", func(t *testing.T) {
		for _, tc := range []struct {
			name, model string
			wantStatus  int
			wantWhy     string
		}{
			{"inactive", serveTestInactive, http.StatusBadRequest, "it was added in Settings and is not active: probe_pending"},
			{"active", serveTestActive, http.StatusCreated, ""},
		} {
			id := uuid.NewString()
			step := newTestStep(id, 1)
			step.ModelId = &tc.model
			name := "added-model-step-" + uuid.NewString()
			var got map[string]any
			status := rig.doJSON(t, http.MethodPost, "/api/workflow-definitions", mustJSON(t, restdtos.CreateWorkflowDefinitionRequest{
				Name: name, Lane: ptr(restdtos.CreateWorkflowDefinitionRequestLaneRequest), Steps: []restdtos.WorkflowStepDefinition{step},
			}), &got, token)
			msg, _ := got["error"].(string)
			if status != tc.wantStatus || (tc.wantWhy != "" && !strings.Contains(msg, "`pi`: "+tc.wantWhy)) {
				t.Fatalf("%s: status %d error %q; want %d naming %q", tc.name, status, msg, tc.wantStatus, tc.wantWhy)
			}
		}
	})
}

// TestModelCatalog_SettingsModelsListsActiveOnly: GET /api/models lists,
// beside OpenCode's snapshot, the models added in Settings that are active
// at this pin -- the efforts the probe kept, in pi's order, the default,
// the prices, the display name or the id -- and none that is not: no probe
// yet, a probe passed at another pin only, retired, awaiting a second
// administrator, edited since its probe passed. Every role reads it.
func TestModelCatalog_SettingsModelsListsActiveOnly(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	seedServeTestModels(ctx, t, rig)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleViewer)
	var got restdtos.ModelCatalog
	if status := rig.doJSON(t, http.MethodGet, "/api/models", nil, &got, token); status != http.StatusOK {
		t.Fatalf("status %d, want 200", status)
	}
	if len(got.Providers) == 0 {
		t.Fatal("no providers: OpenCode's snapshot is still served")
	}
	want := []restdtos.ModelCatalogSettingsModel{{
		Runtime: "pi", Provider: "anthropic", Id: "claude-live-1", Name: "Claude Live", ContextWindow: 200000,
		Variants: []string{"low", "medium"}, DefaultEffort: "medium",
		Cost: restdtos.AddedModelPrices{Input: 2.5, Output: 10, CacheRead: 0.25, CacheWrite: 0},
	}}
	if !slices.EqualFunc(got.SettingsModels, want, func(a, b restdtos.ModelCatalogSettingsModel) bool {
		return a.Runtime == b.Runtime && a.Provider == b.Provider && a.Id == b.Id && a.Name == b.Name && a.ContextWindow == b.ContextWindow &&
			slices.Equal(a.Variants, b.Variants) && a.DefaultEffort == b.DefaultEffort && a.Cost == b.Cost
	}) {
		t.Fatalf("settingsModels %+v, want %+v", got.SettingsModels, want)
	}
}
