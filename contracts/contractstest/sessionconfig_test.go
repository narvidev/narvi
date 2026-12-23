package contractstest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
)

func TestSessionConfigRoundTrip(t *testing.T) {
	// session-config.schema.json's root is a "$ref" to #/$defs/SessionConfig,
	// so compiling the document itself (no fragment) already validates the
	// full SESSION_CONFIG shape (§4.1: "sandbox env passed as one
	// SESSION_CONFIG JSON document").
	sch := compileSchema(t, "session-config/v1/session-config.schema.json", "")

	t.Run("WithCorrelationIdAndBranch", func(t *testing.T) {
		correlationID := "corr-123"
		branch := "main"
		roundTrip(t, sch, sessionconfig.SessionConfig{
			SessionId:         testSessionID,
			Gen:               1,
			SandboxId:         testSandboxID,
			SandboxToken:      "sandbox-token-plaintext",
			BootMode:          sessionconfig.SessionConfigBootModeFresh,
			ControlPlaneWsUrl: "wss://cp.narvi.dev/sessions/" + testSessionID + "/ws?type=sandbox",
			Repos: []sessionconfig.SessionConfigReposElem{
				{Name: "narvi", Url: "https://github.com/narvidev/narvi.git", Branch: &branch},
			},
			CorrelationId: &correlationID,
		})
	})

	t.Run("NullCorrelationIdAndBranch", func(t *testing.T) {
		// correlationId null means no upstream correlation id exists; repo
		// branch null means create the session branch from the repo's
		// default base branch (§4.1/§3.4).
		roundTrip(t, sch, sessionconfig.SessionConfig{
			SessionId:         testSessionID,
			Gen:               2,
			SandboxId:         testSandboxID,
			SandboxToken:      "sandbox-token-plaintext",
			BootMode:          sessionconfig.SessionConfigBootModeSnapshotRestore,
			ControlPlaneWsUrl: "wss://cp.narvi.dev/sessions/" + testSessionID + "/ws?type=sandbox",
			Repos: []sessionconfig.SessionConfigReposElem{
				{Name: "narvi", Url: "https://github.com/narvidev/narvi.git", Branch: nil},
			},
			CorrelationId: nil,
		})
	})

	t.Run("WithPullRequestRef", func(t *testing.T) {
		// Technical plan §21.1, §30.4: a pull request's review session names
		// its base repository and the pull request's head ref in it; ref is
		// optional, so every document above, which omits it, stays valid.
		ref := "refs/pull/7/head"
		roundTrip(t, sch, sessionconfig.SessionConfig{
			SessionId:         testSessionID,
			Gen:               3,
			SandboxId:         testSandboxID,
			SandboxToken:      "sandbox-token-plaintext",
			BootMode:          sessionconfig.SessionConfigBootModeFresh,
			ControlPlaneWsUrl: "wss://cp.narvi.dev/sessions/" + testSessionID + "/ws?type=sandbox",
			Repos: []sessionconfig.SessionConfigReposElem{
				{Name: "widgets", Url: "https://github.com/acme/widgets.git", Branch: nil, Ref: &ref},
			},
			CorrelationId: nil,
		})
	})

	t.Run("WithSkills", func(t *testing.T) {
		// Technical plan §46.2: the skills the session loads, each by name
		// and tree id; optional, so every document above stays valid.
		roundTrip(t, sch, sessionconfig.SessionConfig{
			SessionId:         testSessionID,
			Gen:               4,
			SandboxId:         testSandboxID,
			SandboxToken:      "sandbox-token-plaintext",
			BootMode:          sessionconfig.SessionConfigBootModeFresh,
			ControlPlaneWsUrl: "wss://cp.narvi.dev/sessions/" + testSessionID + "/ws?type=sandbox",
			Repos: []sessionconfig.SessionConfigReposElem{
				{Name: "widgets", Url: "https://github.com/acme/widgets.git", Branch: nil},
			},
			Skills: []sessionconfig.SessionConfigSkillsElem{
				{Name: "open-pull-request", TreeId: "4b825dc642cb6eb9a060e54bf8d69288fbee4904"},
				{Name: "release-notes", TreeId: "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"},
			},
		})
	})

	t.Run("SkillOutOfRangeRejected", func(t *testing.T) {
		for _, skill := range []string{
			`{"name":"open--pr","treeId":"4b825dc642cb6eb9a060e54bf8d69288fbee4904"}`,
			`{"name":"-lint","treeId":"4b825dc642cb6eb9a060e54bf8d69288fbee4904"}`,
			`{"name":"lint","treeId":"4b825dc"}`,
			`{"name":"lint"}`,
			`{"name":"lint","treeId":"4b825dc642cb6eb9a060e54bf8d69288fbee4904","path":"/tmp/x"}`,
		} {
			payload := []byte(`{"sessionId":"` + testSessionID + `","gen":1,"sandboxId":"` + testSandboxID +
				`","sandboxToken":"t","bootMode":"fresh","controlPlaneWsUrl":"wss://cp.narvi.dev/ws","correlationId":null,` +
				`"repos":[{"name":"widgets","url":"https://github.com/acme/widgets.git","branch":null}],"skills":[` + skill + `]}`)
			if err := validateJSON(t, sch, payload); err == nil {
				t.Errorf("skill %s: expected schema validation to fail, got nil error", skill)
			}
		}
	})

	// Technical plan §45.3: the runtime a session runs on, optional, with
	// a closed name and an optional default model; every document above,
	// which omits it, stays valid and reads as OpenCode.
	t.Run("AgentRuntime", func(t *testing.T) {
		// An opened provider's id names a maker's model, or an alias
		// starting with ~ (contracts 1.73.0).
		model, makers, alias := "anthropic/claude-sonnet-4-6", "together/maker/Next-Large", "openrouter/~maker/latest"
		for i, rt := range []sessionconfig.SessionConfigAgentRuntime{
			{Name: sessionconfig.SessionConfigAgentRuntimeNamePi, DefaultModel: &model},
			{Name: sessionconfig.SessionConfigAgentRuntimeNamePi, DefaultModel: &makers},
			{Name: sessionconfig.SessionConfigAgentRuntimeNamePi, DefaultModel: &alias},
			{Name: sessionconfig.SessionConfigAgentRuntimeNameOpencode},
		} {
			roundTrip(t, sch, sessionconfig.SessionConfig{
				SessionId:         testSessionID,
				Gen:               5 + i,
				SandboxId:         testSandboxID,
				SandboxToken:      "sandbox-token-plaintext",
				BootMode:          sessionconfig.SessionConfigBootModeFresh,
				ControlPlaneWsUrl: "wss://cp.narvi.dev/sessions/" + testSessionID + "/ws?type=sandbox",
				Repos: []sessionconfig.SessionConfigReposElem{
					{Name: "widgets", Url: "https://github.com/acme/widgets.git", Branch: nil},
				},
				AgentRuntime: &rt,
			})
		}
	})

	// The name is closed, so an agent that does not know one refuses the
	// document (and its boot) rather than run another runtime; the object
	// is closed too, and the default model is a provider/model pair.
	t.Run("AgentRuntimeOutOfRangeRejected", func(t *testing.T) {
		for _, rt := range []string{
			`{"name":"claude"}`,
			`{"name":"Pi"}`,
			`{"defaultModel":"anthropic/claude-sonnet-4-6"}`,
			`{"name":"pi","defaultModel":"claude-sonnet-4-6"}`,
			`{"name":"pi","defaultModel":"anthropic/"}`,
			`{"name":"pi","defaultModel":"anthropic//claude-sonnet-4-6"}`,
			`{"name":"pi","defaultModel":"anthropic/claude sonnet"}`,
			`{"name":"pi","version":"1.8.0"}`,
		} {
			payload := []byte(`{"sessionId":"` + testSessionID + `","gen":1,"sandboxId":"` + testSandboxID +
				`","sandboxToken":"t","bootMode":"fresh","controlPlaneWsUrl":"wss://cp.narvi.dev/ws","correlationId":null,` +
				`"repos":[{"name":"widgets","url":"https://github.com/acme/widgets.git","branch":null}],"agentRuntime":` + rt + `}`)
			if err := validateJSON(t, sch, payload); err == nil {
				t.Errorf("agentRuntime %s: expected schema validation to fail, got nil error", rt)
			}
			var cfg sessionconfig.SessionConfig
			if err := json.Unmarshal(payload, &cfg); err == nil && !strings.Contains(rt, "version") {
				t.Errorf("agentRuntime %s: expected the generated decode to fail, got %+v", rt, cfg.AgentRuntime)
			}
		}
	})

	// ref names a pull request's head ref and nothing else: a branch, the
	// merge ref or any other shape is refused by the schema.
	t.Run("RefOtherThanAPullRequestHeadRejected", func(t *testing.T) {
		for _, ref := range []string{"refs/heads/main", "refs/pull/7/merge", "refs/pull/0/head", "main"} {
			payload := []byte(`{"sessionId":"` + testSessionID + `","gen":1,"sandboxId":"` + testSandboxID +
				`","sandboxToken":"t","bootMode":"fresh","controlPlaneWsUrl":"wss://cp.narvi.dev/ws","correlationId":null,` +
				`"repos":[{"name":"widgets","url":"https://github.com/acme/widgets.git","branch":null,"ref":"` + ref + `"}]}`)
			if err := validateJSON(t, sch, payload); err == nil {
				t.Errorf("ref %q: expected schema validation to fail, got nil error", ref)
			}
		}
	})
}
