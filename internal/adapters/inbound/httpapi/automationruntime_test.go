package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/authz"
	domainautomation "github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/internal/platform"
)

// automationTestOffer is an offer whose default is def, of the runtimes
// offered, each with its shipped declaration but pi's, which edit edits
// when it is not nil; pi's default model is piModel.
func automationTestOffer(t *testing.T, def agentruntime.Name, offered []agentruntime.Name, piModel string, edit func(*agentruntime.Capabilities)) agentruntime.Offer {
	t.Helper()
	m := map[agentruntime.Name]agentruntime.Offered{}
	for _, name := range offered {
		have, _ := agentruntime.Declared(name)
		o := agentruntime.Offered{Capabilities: have}
		if name == agentruntime.Pi {
			if edit != nil {
				edit(&o.Capabilities)
			}
			o.DefaultModel = piModel
		}
		m[name] = o
	}
	offer, err := agentruntime.NewOffer(def, m)
	if err != nil {
		t.Fatal(err)
	}
	return offer
}

// automationTestFacts reads a model as the resolver would with no model
// added in Settings but inactive, the one model added in Settings and not
// active (probe_failed).
func automationTestFacts(inactive string) modelFactsFunc {
	return func(_ context.Context, runtime agentruntime.Name, model string) (agentruntime.ModelFacts, error) {
		f := agentruntime.ModelFacts{Model: model, Listed: modelcatalog.Lists(runtime, model)}
		if runtime == agentruntime.Pi && model == inactive {
			f.Added = &agentruntime.AddedFacts{Inactive: "probe_failed"}
		}
		return f, nil
	}
}

// TestCheckAutomationRuntime: an automation's runtime is the request's,
// else the deployment's default, resolved through the offer; an unknown
// runtime, one not offered, one lacking the baseline every turn needs, or
// one that cannot run the automation's model -- its own when it names one,
// else the runtime's default model, the model every run's turn runs on --
// is refused with a message naming the runtime or the model, a model
// added in Settings that is not active included.
func TestCheckAutomationRuntime(t *testing.T) {
	t.Parallel()
	const listed, unlisted, inactive = "anthropic/claude-haiku-4-5", "anthropic/claude-nonexistent-9", "anthropic/claude-next-1"
	both := []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}
	noCompaction := func(c *agentruntime.Capabilities) {
		c.Allow = slices.DeleteFunc(c.Allow, func(have agentruntime.Capability) bool { return have == agentruntime.Compaction })
	}
	for _, tc := range []struct {
		name      string
		offer     agentruntime.Offer
		requested agentruntime.Name
		model     string
		want      agentruntime.Name
		wantError []string
	}{
		{name: "none names the default", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), want: agentruntime.OpenCode},
		{name: "none names a pi default", offer: automationTestOffer(t, agentruntime.Pi, both, listed, nil), want: agentruntime.Pi},
		{name: "the default named", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), requested: agentruntime.OpenCode, want: agentruntime.OpenCode},
		{name: "pi named and offered", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), requested: agentruntime.Pi, want: agentruntime.Pi},
		{name: "unknown", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), requested: "nope", wantError: []string{"runtime: unknown runtime `nope`"}},
		{name: "pi not offered", offer: automationTestOffer(t, agentruntime.OpenCode, []agentruntime.Name{agentruntime.OpenCode}, listed, nil), requested: agentruntime.Pi,
			wantError: []string{"runtime: this deployment does not offer `pi`: NARVI_PI_DEFAULT_MODEL is unset"}},
		{name: "pi lacking the baseline", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, noCompaction), requested: agentruntime.Pi,
			wantError: []string{"runtime: ", "`pi`", "`compaction`"}},
		{name: "pi unable to run its default model", offer: automationTestOffer(t, agentruntime.OpenCode, both, unlisted, nil), requested: agentruntime.Pi,
			wantError: []string{"runtime: `pi` cannot run its default model `" + unlisted + "`", "its catalogue does not list it"}},
		{name: "pi with a model it lists", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), requested: agentruntime.Pi, model: listed, want: agentruntime.Pi},
		{name: "pi with a model it lists, its default unlisted", offer: automationTestOffer(t, agentruntime.OpenCode, both, unlisted, nil), requested: agentruntime.Pi, model: listed, want: agentruntime.Pi},
		{name: "pi with a model it does not list", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), requested: agentruntime.Pi, model: unlisted,
			wantError: []string{"modelId: the automation's runtime `pi` cannot run the model `" + unlisted + "`", "its catalogue does not list it"}},
		{name: "pi with a model added in Settings and not active", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), requested: agentruntime.Pi, model: inactive,
			wantError: []string{"modelId: the automation's runtime `pi` cannot run the model `" + inactive + "`", "added in Settings and is not active: probe_failed"}},
		{name: "a pi default model added in Settings and not active", offer: automationTestOffer(t, agentruntime.OpenCode, both, inactive, nil), requested: agentruntime.Pi,
			wantError: []string{"runtime: `pi` cannot run its default model `" + inactive + "`", "not active: probe_failed"}},
		{name: "opencode with a model pi does not list", offer: automationTestOffer(t, agentruntime.OpenCode, both, listed, nil), model: unlisted, want: agentruntime.OpenCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, msg, err := checkAutomationRuntime(context.Background(), tc.offer, automationTestFacts(inactive), tc.requested, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.wantError) == 0 {
				if msg != "" || got != tc.want {
					t.Fatalf("checkAutomationRuntime(%q) = %q, %q; want %q and no refusal", tc.requested, got, msg, tc.want)
				}
				return
			}
			if got != "" {
				t.Fatalf("checkAutomationRuntime(%q) resolved %q, want a refusal", tc.requested, got)
			}
			for _, want := range tc.wantError {
				if !strings.Contains(msg, want) {
					t.Errorf("refusal %q does not say %q", msg, want)
				}
			}
		})
	}
}

// TestGetAgentRuntimes_EveryRole: every signed-in role reads the
// deployment's default; an administrator is told every runtime the
// deployment offers, sorted, and anyone else the default alone -- the only
// runtime they may name.
func TestGetAgentRuntimes_EveryRole(t *testing.T) {
	t.Parallel()
	both := []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi}
	for _, tc := range []struct {
		name         string
		offer        agentruntime.Offer
		role         authz.Role
		wantDefault  string
		wantRuntimes []string
	}{
		{"admin, pi offered", automationTestOffer(t, agentruntime.OpenCode, both, "anthropic/claude-haiku-4-5", nil), authz.RoleAdmin, "opencode", []string{"opencode", "pi"}},
		{"maintainer, pi offered", automationTestOffer(t, agentruntime.OpenCode, both, "anthropic/claude-haiku-4-5", nil), authz.RoleMaintainer, "opencode", []string{"opencode"}},
		{"member, pi offered", automationTestOffer(t, agentruntime.OpenCode, both, "anthropic/claude-haiku-4-5", nil), authz.RoleMember, "opencode", []string{"opencode"}},
		{"viewer, pi offered", automationTestOffer(t, agentruntime.OpenCode, both, "anthropic/claude-haiku-4-5", nil), authz.RoleViewer, "opencode", []string{"opencode"}},
		{"admin, pi the default", automationTestOffer(t, agentruntime.Pi, both, "anthropic/claude-haiku-4-5", nil), authz.RoleAdmin, "pi", []string{"opencode", "pi"}},
		{"maintainer, pi the default", automationTestOffer(t, agentruntime.Pi, both, "anthropic/claude-haiku-4-5", nil), authz.RoleMaintainer, "pi", []string{"pi"}},
		{"admin, opencode alone", automationTestOffer(t, agentruntime.OpenCode, []agentruntime.Name{agentruntime.OpenCode}, "", nil), authz.RoleAdmin, "opencode", []string{"opencode"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/api/agent-runtimes", nil)
			req = req.WithContext(platform.WithUser(req.Context(), platform.AuthenticatedUser{ID: "00000000-0000-0000-0000-000000000001", Role: string(tc.role)}))
			rec := httptest.NewRecorder()
			GetAgentRuntimes(tc.offer)(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d body %s, want 200", rec.Code, rec.Body.String())
			}
			var got restdtos.AgentRuntimesResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode %s: %v", rec.Body.String(), err)
			}
			if got.DefaultRuntime != tc.wantDefault || !slices.Equal(got.Runtimes, tc.wantRuntimes) {
				t.Fatalf("got %+v, want default %q and runtimes %v", got, tc.wantDefault, tc.wantRuntimes)
			}
		})
	}
}

// TestAutomationToDTO_Runtime: an automation's stored runtime reaches the
// wire as it is.
func TestAutomationToDTO_Runtime(t *testing.T) {
	t.Parallel()
	for _, runtime := range []string{"pi", "opencode"} {
		got := automationToDTO(sqlcgen.Automation{Repos: []byte("[]"), AgentRuntime: runtime}, nil, nil)
		if got.Runtime != runtime {
			t.Fatalf("runtime %q, want %q", got.Runtime, runtime)
		}
	}
}

// TestAutomationToDTO_ModelAndHold: an automation's model reaches the
// wire as stored, null for the runtime's default, and its open model hold
// as heldModelId and heldReason, both null when nothing is held; the body
// decodes through the contract.
func TestAutomationToDTO_ModelAndHold(t *testing.T) {
	t.Parallel()
	model := "anthropic/claude-next-1"
	for _, tc := range []struct {
		name       string
		model      *string
		hold       *sqlcgen.AutomationModelHold
		wantModel  string
		wantHeld   string
		wantReason string
	}{
		{name: "the runtime's default, not held"},
		{name: "a model, not held", model: &model, wantModel: model},
		{name: "a model, held", model: &model, hold: &sqlcgen.AutomationModelHold{ModelID: model, Reason: "runtime_changed"}, wantModel: model, wantHeld: model, wantReason: "runtime_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := json.Marshal(automationToDTO(sqlcgen.Automation{Repos: []byte(`[{"name":"w","url":"https://github.com/acme/w"}]`), Status: sqlcgen.AutomationStatusActive, TriggerType: sqlcgen.AutomationTriggerTypeManual, AgentRuntime: "pi", ModelID: tc.model}, nil, tc.hold))
			if err != nil {
				t.Fatal(err)
			}
			var got restdtos.Automation
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("the contract refuses %s: %v", body, err)
			}
			if derefString(got.ModelId) != tc.wantModel || derefString(got.HeldModelId) != tc.wantHeld || derefString(got.HeldReason) != tc.wantReason {
				t.Fatalf("modelId %v heldModelId %v heldReason %v in %s; want %q %q %q", got.ModelId, got.HeldModelId, got.HeldReason, body, tc.wantModel, tc.wantHeld, tc.wantReason)
			}
			for _, key := range []string{`"modelId":`, `"heldModelId":`, `"heldReason":`} {
				if !strings.Contains(string(body), key) {
					t.Fatalf("%s lacks %s: the contract requires it, null or not", body, key)
				}
			}
		})
	}
}

// TestAutomationRunDTO_FailureReason: a run's recorded failure reason
// reaches the wire as failureReason, each of the launch check's refusals a
// value the contract's enum accepts (the generated decoder refuses any
// other); a run with none carries no failureReason at all.
func TestAutomationRunDTO_FailureReason(t *testing.T) {
	t.Parallel()
	run := func(reason *string) sqlcgen.AutomationRun {
		return sqlcgen.AutomationRun{
			ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, InvocationID: pgtype.UUID{Bytes: [16]byte{2}, Valid: true}, AutomationID: pgtype.UUID{Bytes: [16]byte{3}, Valid: true},
			Target: []byte(`[{"name":"widgets","url":"https://github.com/acme/widgets"}]`), Status: sqlcgen.AutomationRunStatusFailed,
			StartedAt: pgtype.Timestamptz{Valid: true}, FailureReason: reason,
		}
	}
	for _, refusal := range domainautomation.LaunchRefusals {
		t.Run(string(refusal), func(t *testing.T) {
			t.Parallel()
			reason := string(refusal)
			body, err := json.Marshal(automationRunToDTO(run(&reason)))
			if err != nil {
				t.Fatal(err)
			}
			var decoded restdtos.AutomationRun
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("the contract refuses %s: %v", body, err)
			}
			if decoded.FailureReason == nil || decoded.FailureReason.Value != reason {
				t.Fatalf("failureReason %+v in %s, want %q", decoded.FailureReason, body, reason)
			}
		})
	}
	t.Run("none recorded", func(t *testing.T) {
		t.Parallel()
		body, err := json.Marshal(automationRunToDTO(run(nil)))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "failureReason") {
			t.Fatalf("a run with no reason serves %s, want no failureReason", body)
		}
	})
}
