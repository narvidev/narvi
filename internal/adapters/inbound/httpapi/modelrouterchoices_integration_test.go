//go:build integration

// Integration tests for technical plan §50.2 at the HTTP edge: what a new
// version of the model router's parameters may name, GET
// /api/model-router/choices, against a real Postgres instance and this
// package's testRig.
package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// TestModelRouterChoices: every role reads the models a version may name,
// generated or added in Settings and active, and no other of the added
// ones; and a first version built from the answer alone, its instruction,
// its rater's provider, a model at each effort offered and a fallback, is
// saved.
func TestModelRouterChoices(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	seedServeTestModels(ctx, t, rig)

	var choices restdtos.ModelRouterChoices
	for _, role := range []sqlcgen.UserRole{sqlcgen.UserRoleViewer, sqlcgen.UserRoleMember, sqlcgen.UserRoleMaintainer, sqlcgen.UserRoleAdmin} {
		_, token := createUserWithRole(ctx, t, rig, role)
		choices = restdtos.ModelRouterChoices{}
		if status := rig.doJSON(t, http.MethodGet, "/api/model-router/choices", nil, &choices, token); status != http.StatusOK {
			t.Fatalf("%s: GET status = %d, want 200", role, status)
		}
	}
	if status := rig.doJSON(t, http.MethodGet, "/api/model-router/choices", nil, nil, ""); status != http.StatusUnauthorized {
		t.Errorf("without a cookie: status = %d, want 401", status)
	}

	var added []string
	byModel := map[string]restdtos.ModelRouterChoice{}
	for _, c := range choices.Models {
		byModel[c.Model] = c
		if c.AddedInSettings {
			added = append(added, c.Model)
		}
	}
	if want := []string{"anthropic/claude-live-1"}; !slices.Equal(added, want) {
		t.Errorf("added models offered = %v, want the active one alone, %v", added, want)
	}
	if live := byModel["anthropic/claude-live-1"]; !slices.Equal(live.Efforts, []string{"low", "medium"}) || live.DefaultEffort == nil || !slices.Contains(live.Efforts, *live.DefaultEffort) {
		t.Errorf("the active added model = %+v, want the efforts its probe kept and a default among them", live)
	}
	generated, ok := byModel["anthropic/claude-fable-5"]
	if !ok || generated.AddedInSettings || len(generated.Efforts) == 0 {
		t.Fatalf("a priced generated model = %+v (offered %v), want it at its efforts", generated, ok)
	}
	if !slices.Equal(choices.RaterProviders, []string{"anthropic"}) || choices.DefaultInstruction != modelrouter.DefaultInstruction {
		t.Errorf("rater providers %v and instruction %q, want the port's and the default one", choices.RaterProviders, choices.DefaultInstruction)
	}

	_, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	for _, effort := range generated.Efforts {
		body, err := json.Marshal(map[string]any{"parameters": map[string]any{
			"rater":         map[string]any{"model": choices.RaterProviders[0] + "/rater-small", "instruction": choices.DefaultInstruction, "maxInputChars": 8000},
			"calibration":   nil,
			"thresholds":    map[string]float64{"XS": 0.3, "S": 0.3, "M": 0.25, "L": 0.2},
			"noRatingLevel": "L",
			"levels":        map[string]any{"M": map[string]any{"model": generated.Model, "effort": effort, "effortMin": effort, "effortMax": effort, "fallback": "anthropic/claude-live-1"}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if got := routerDo(t, rig, http.MethodPost, "/api/model-router/parameters", body, adminToken); got.Code != http.StatusCreated {
			t.Errorf("a version built from the choices, at %s: status %d, %s", effort, got.Code, got.Body)
		}
	}
}
