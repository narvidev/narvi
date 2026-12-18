//go:build integration

// This file (effortentry_integration_test.go) proves the effort arm where
// an effort enters a session at its creation (technical plan §45.3 and
// §29.8, docs/DECISIONS.md): on a closed catalogue, CreateSessionCore
// refuses with 422, writing nothing, an effort or a build effort the
// model it would run on does not serve, naming the field, the effort, the
// model and the levels it serves; an effort it serves, or no effort, is
// created as before; and the session stores the runtime's name for an
// OpenCode name it translates, while the request's idempotency hash stays
// the request's own. In package httpapi, as
// runtimechoice_core_integration_test.go, to reach CreateSessionCore and
// the create route's handler directly.
package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
)

// effortLevelsOf is model's levels in pi's generated catalogue, failing
// when it does not list model: the tests read levels from the catalogue,
// never as literals, so a pi bump moves them with it.
func effortLevelsOf(t *testing.T, model string) []string {
	t.Helper()
	provider, id, _ := strings.Cut(model, "/")
	m, ok := modelcatalog.PiModelOf(provider, id)
	if !ok {
		t.Fatalf("pi's catalogue does not list %s", model)
	}
	return m.Variants
}

// unservedEffortOf is a level pi serves for some model of its catalogue
// but not for model.
func unservedEffortOf(t *testing.T, model string) string {
	t.Helper()
	served := effortLevelsOf(t, model)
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

// effortRefusalText is the refusal naming effort on model, the levels it
// serves read from the catalogue, after its field.
func effortRefusalText(t *testing.T, field, model, effort string) string {
	t.Helper()
	shown := "`" + effort + "`"
	if effort == "" {
		shown = `""`
	}
	return field + ": this session's runtime `pi` cannot run the model `" + model + "`: it does not serve the effort " + shown +
		" (it serves " + strings.Join(effortLevelsOf(t, model), ", ") + ")"
}

// TestCreateSessionCore_EffortUpFront: on pi, an effort or a build effort
// its model does not serve -- the model the request names, or pi's
// default model when it names none -- is refused 422 before any write,
// naming the field, the effort, the model and the levels it serves; the
// empty string is refused like any name; an effort the model serves, an
// OpenCode name with an equivalent, and no effort are created; and an
// OpenCode session's effort is never checked, its catalogue being open.
func TestCreateSessionCore_EffortUpFront(t *testing.T) {
	ctx := context.Background()
	pool := newCoreTestPool(t)
	turns := narvipg.NewTurnStore(pool)
	environments := narvipg.NewEnvironmentStore(pool)
	auditLog := narvipg.NewAuditLogStore(pool)
	repoSettings := narvipg.NewRepoSettingsStore(pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	offer := runtimeTestOffer(t, agentruntime.OpenCode, true, nil)

	unserved := unservedEffortOf(t, runtimeTestPiModel)
	served := effortLevelsOf(t, runtimeTestPiModel)[0]

	for _, tc := range []struct {
		name        string
		runtime     agentruntime.Name
		edit        func(*restdtos.CreateSessionRequest)
		wantRefusal string
	}{
		{name: "an effort pi's model does not serve", runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId, r.Effort = strp(runtimeTestPiModel), strp(unserved)
		}, wantRefusal: effortRefusalText(t, "effort", runtimeTestPiModel, unserved)},
		{name: "an effort pi's default model does not serve", runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.Effort = strp(unserved)
		}, wantRefusal: effortRefusalText(t, "effort", runtimeTestPiModel, unserved)},
		{name: "the empty effort", runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.Effort = strp("")
		}, wantRefusal: effortRefusalText(t, "effort", runtimeTestPiModel, "")},
		{name: "a build effort a plan-mode session's build model does not serve", runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.PlanMode = true
			r.BuildModelId, r.BuildEffort = strp(runtimeTestPiModel), strp(unserved)
		}, wantRefusal: effortRefusalText(t, "buildEffort", runtimeTestPiModel, unserved)},
		{name: "a build effort of a plan-less session naming no build model", runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.BuildEffort = strp(unserved)
		}, wantRefusal: effortRefusalText(t, "buildEffort", runtimeTestPiModel, unserved)},
		{name: "a model refusal before its effort's", runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId, r.Effort = strp(runtimeTestUnlisted), strp(unserved)
		}, wantRefusal: "modelId: this session's runtime `pi` cannot run the model `" + runtimeTestUnlisted + "`: its catalogue does not list it"},
		{name: "a served effort", runtime: agentruntime.Pi, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId, r.Effort = strp(runtimeTestPiModel), strp(served)
			r.PlanMode = true
			r.BuildEffort = strp(served)
		}},
		{name: "no effort", runtime: agentruntime.Pi},
		{name: "any effort on opencode", runtime: agentruntime.OpenCode, edit: func(r *restdtos.CreateSessionRequest) {
			r.ModelId, r.Effort, r.BuildEffort = strp(runtimeTestPiModel), strp(unserved), strp("")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title := "effort up front: " + tc.name
			req := runtimeTestRequest(title, tc.runtime)
			if tc.edit != nil {
				tc.edit(&req)
			}
			sessions := narvipg.NewSessionStore(pool).WithRuntimeOffer(offer)
			created, cerr := CreateSessionCore(ctx, pool, sessions, turns, environments, auditLog, nil, req, pgtype.UUID{}, false, platform.RolloutModeOpen, repoSettings, prSessions)
			var stored int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE title = $1`, title).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if tc.wantRefusal != "" {
				if cerr == nil {
					t.Fatalf("created session %v, want a 422", created.ID)
				}
				if cerr.Status != http.StatusUnprocessableEntity || cerr.Message != tc.wantRefusal {
					t.Fatalf("refusal %d %q, want 422 %q", cerr.Status, cerr.Message, tc.wantRefusal)
				}
				if stored != 0 {
					t.Fatalf("a refused create stored %d sessions, want none", stored)
				}
				return
			}
			if cerr != nil {
				t.Fatalf("CreateSessionCore: status %d message %q", cerr.Status, cerr.Message)
			}
			if stored != 1 || created.AgentRuntime != string(tc.runtime) {
				t.Fatalf("stored %d sessions on %q, want 1 on %q", stored, created.AgentRuntime, tc.runtime)
			}
			if got, want := derefString(created.BuildEffort), derefString(req.BuildEffort); got != want {
				t.Fatalf("stored build effort %q, want %q as named", got, want)
			}
		})
	}
}

// TestCreateSession_StoresTheRuntimesEffortName: a pi session created with
// OpenCode's `none` for its first turn's effort and its build effort, on a
// model that serves `off`, stores `off` for both; the same request with
// the same idempotency key is a replay of that session, not a changed
// request, since the key's hash is the request as received. An OpenCode
// session stores `none` as named.
func TestCreateSession_StoresTheRuntimesEffortName(t *testing.T) {
	ctx := context.Background()
	rig := newCreateSourceRig(t)
	if !slices.Contains(effortLevelsOf(t, runtimeTestPiModel), "off") {
		t.Fatalf("%s serves no `off`: pick a model that does", runtimeTestPiModel)
	}
	_, principalUser, _ := rig.newUser(ctx, t, sqlcgen.UserRoleAdmin)
	as := principal{user: &principalUser}

	for _, tc := range []struct {
		runtime agentruntime.Name
		key     string
		want    string
	}{
		{agentruntime.Pi, "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d", "off"},
		{agentruntime.OpenCode, "8b9c0d1e-2f3a-4b4c-9d5e-6f7a8b9c0d1e", "none"},
	} {
		t.Run(string(tc.runtime), func(t *testing.T) {
			sessions := rig.sessions.WithRuntimeOffer(runtimeTestOffer(t, tc.runtime, true, nil))
			handler := CreateSession(rig.pool, sessions, rig.turns, rig.environments, rig.auditLog, rig.registry, nil, false, platform.RolloutModeOpen, rig.repoSettings, rig.prSessions, EveryRepoReadable{})
			body := fmt.Sprintf(`{"spawnSource":"web","title":null,"prompt":"go","repos":[{"name":"widgets","url":"https://github.com/%s","branch":null}],"modelId":%q,"effort":"none","planMode":false,"buildModelId":null,"buildEffort":"none","idempotencyKey":%q}`,
				createSourceRepo, runtimeTestPiModel, tc.key)

			first := rig.postTo(t, handler, as, body)
			if first.Code != http.StatusCreated {
				t.Fatalf("create: %d %s, want 201", first.Code, first.Body.String())
			}
			session := sessionFrom(t, first)
			var turnEffort, buildEffort *string
			if err := rig.pool.QueryRow(ctx, `SELECT t.effort, s.build_effort FROM turns t JOIN sessions s ON s.id = t.session_id WHERE s.id = $1`, session.Id).Scan(&turnEffort, &buildEffort); err != nil {
				t.Fatal(err)
			}
			if derefString(turnEffort) != tc.want || derefString(buildEffort) != tc.want {
				t.Fatalf("stored turn effort %v and build effort %v, want %q for both", derefString(turnEffort), derefString(buildEffort), tc.want)
			}

			replay := rig.postTo(t, handler, as, body)
			if replay.Code != http.StatusOK || sessionFrom(t, replay).Id != session.Id {
				t.Fatalf("the same request again: %d %s, want 200 with session %s", replay.Code, replay.Body.String(), session.Id)
			}
		})
	}
}
