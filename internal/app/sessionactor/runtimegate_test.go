package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// testRuntimeOffer is the runtime offer platform.Config.RuntimeOffer
// builds for a deployment whose default runtime is def and whose pi
// default model is piModel ("" for none, so pi is not offered).
func testRuntimeOffer(t *testing.T, def agentruntime.Name, piModel string) agentruntime.Offer {
	t.Helper()
	offer, err := platform.Config{AgentRuntimeDefault: def, PiDefaultModel: piModel}.RuntimeOffer()
	if err != nil {
		t.Fatalf("RuntimeOffer: %v", err)
	}
	return offer
}

// TestAssembleSessionConfig_AgentRuntime: SESSION_CONFIG names the
// session's runtime and pi's default model for a pi session only; an
// OpenCode session's document carries no agentRuntime key at all, as from
// every control plane before it, and every document decodes through the
// contract's own generated type.
func TestAssembleSessionConfig_AgentRuntime(t *testing.T) {
	t.Parallel()
	const model = "anthropic/claude-haiku-4-5"
	for _, tc := range []struct {
		name      string
		runtime   string
		wantPi    bool
		wantModel string
	}{
		{name: "an opencode session", runtime: "opencode"},
		{name: "a pi session", runtime: "pi", wantPi: true, wantModel: model},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &Actor{publicBaseURL: "https://narvi.example.com", runtimeOffer: testRuntimeOffer(t, agentruntime.OpenCode, model)}
			sessionRow := sessionRowWithRepos(t, `[{"name":"widgets","url":"https://github.com/acme/widgets","branch":null}]`)
			sessionRow.AgentRuntime = tc.runtime
			cfg, _, err := a.assembleSessionConfig(context.Background(), nil, sessionRow, 1, "plaintext-token", uuid.NewString(), sessionconfig.SessionConfigBootModeFresh)
			if err != nil {
				t.Fatalf("assembleSessionConfig() error = %v", err)
			}
			raw, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var decoded sessionconfig.SessionConfig
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("the document does not decode through the contract's type: %v\n%s", err, raw)
			}
			if !tc.wantPi {
				if cfg.AgentRuntime != nil || strings.Contains(string(raw), "agentRuntime") {
					t.Fatalf("an OpenCode session's SESSION_CONFIG names a runtime: %s", raw)
				}
				return
			}
			got := decoded.AgentRuntime
			if got == nil || got.Name != sessionconfig.SessionConfigAgentRuntimeNamePi || got.DefaultModel == nil || *got.DefaultModel != tc.wantModel {
				t.Fatalf("agentRuntime = %+v, want pi with default model %q", got, tc.wantModel)
			}
		})
	}
}

// TestRefuseIfRuntimeUnconfigured: a pi session's spawn is refused, naming
// NARVI_PI_DEFAULT_MODEL, while the deployment sets none; an OpenCode
// session never needs it, and a pi session spawns once it is set.
func TestRefuseIfRuntimeUnconfigured(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		runtime     string
		model       string
		wantRefused bool
	}{
		{name: "pi without a default model", runtime: "pi", wantRefused: true},
		{name: "pi with a default model", runtime: "pi", model: "anthropic/claude-haiku-4-5"},
		{name: "opencode without a default model", runtime: "opencode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &Actor{runtimeOffer: testRuntimeOffer(t, agentruntime.OpenCode, tc.model), logger: platform.Logger(context.Background())}
			err := a.refuseIfRuntimeUnconfigured(sqlcgen.Session{AgentRuntime: tc.runtime})
			if !tc.wantRefused {
				if err != nil {
					t.Fatalf("refuseIfRuntimeUnconfigured() = %v, want nil", err)
				}
				return
			}
			var refusal *spawnRefusal
			if !errors.As(err, &refusal) {
				t.Fatalf("refuseIfRuntimeUnconfigured() = %v, want a *spawnRefusal", err)
			}
			for _, text := range []string{refusal.reason, refusal.warning} {
				if !strings.Contains(text, "NARVI_PI_DEFAULT_MODEL") || !strings.Contains(text, "pi") {
					t.Errorf("refusal text %q, want it to name pi and NARVI_PI_DEFAULT_MODEL", text)
				}
			}
		})
	}
}

// TestTurnRuntime_FromTheControlPlanesPin: a turn records its session's
// runtime and the version this binary pins for it -- the configured
// OpenCode version (Load's default when unset), pi's from its embedded pin
// -- and a name this release does not know is recorded as it stands.
func TestTurnRuntime_FromTheControlPlanesPin(t *testing.T) {
	t.Parallel()
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		runtime     string
		configured  string
		wantName    string
		wantVersion *string
	}{
		{name: "opencode, configured", runtime: "opencode", configured: "1.17.99", wantName: "opencode", wantVersion: strPtr("1.17.99")},
		{name: "opencode, unset", runtime: "opencode", wantName: "opencode", wantVersion: strPtr(platform.DefaultOpenCodeRuntimeVersion())},
		{name: "pi", runtime: "pi", configured: "1.17.99", wantName: "pi", wantVersion: strPtr(pin.PiVersion)},
		{name: "a runtime this release does not know", runtime: "nonesuch", wantName: "nonesuch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &Actor{openCodeRuntimeVersion: tc.configured}
			name, version, err := a.turnRuntime(sqlcgen.Session{AgentRuntime: tc.runtime})
			if err != nil {
				t.Fatal(err)
			}
			if name == nil || *name != tc.wantName {
				t.Errorf("name = %v, want %q", name, tc.wantName)
			}
			switch {
			case tc.wantVersion == nil && version != nil:
				t.Errorf("version = %q, want none", *version)
			case tc.wantVersion != nil && (version == nil || *version != *tc.wantVersion):
				t.Errorf("version = %v, want %q", version, *tc.wantVersion)
			}
		})
	}
}

// TestStatedRuntime: a gen's stated runtime counts only for the gen that
// stated it, and a gen whose ready stated none reads as having stated
// none, never as its session's runtime.
func TestStatedRuntime(t *testing.T) {
	t.Parallel()
	gen := func(g int32) *int32 { return &g }
	for _, tc := range []struct {
		name string
		row  sqlcgen.Sandbox
		want agentruntime.Name
	}{
		{name: "the live gen stated pi", row: sqlcgen.Sandbox{Gen: 2, ReadyRuntimeName: strPtr("pi"), ReadyRuntimeNameGen: gen(2)}, want: agentruntime.Pi},
		{name: "the live gen stated none", row: sqlcgen.Sandbox{Gen: 2, ReadyRuntimeNameGen: gen(2)}, want: ""},
		{name: "an earlier gen stated pi", row: sqlcgen.Sandbox{Gen: 2, ReadyRuntimeName: strPtr("pi"), ReadyRuntimeNameGen: gen(1)}, want: ""},
		{name: "nothing recorded", row: sqlcgen.Sandbox{Gen: 1}, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := statedRuntime(tc.row); got != tc.want {
				t.Errorf("statedRuntime() = %q, want %q", got, tc.want)
			}
		})
	}
}
