package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/pi"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// runtimeAdapter is what the sandbox agent drives a session's agent runtime
// through: the port, plus what a snapshot's provenance, every ready, the
// review-cost budget server and the shutdown need. The OpenCode adapter
// and the pi adapter each implement it.
type runtimeAdapter interface {
	ports.AgentRuntime
	RuntimeName() string
	RuntimeVersion() string
	CurrentTurnSpentUSD() (float64, bool)
	Close()
}

// sessionRuntime is the runtime SESSION_CONFIG names (technical plan
// §45.3): OpenCode when agentRuntime is absent, as from every
// control plane before the key. The name is a closed enum, so a document
// naming a runtime this agent does not know never decodes, and the boot
// fails rather than running another runtime in its place.
func sessionRuntime(sc *sessionconfig.SessionConfig) agentruntime.Name {
	if sc == nil || sc.AgentRuntime == nil {
		return agentruntime.OpenCode
	}
	return agentruntime.Name(sc.AgentRuntime.Name)
}

// piDefaultModel is a pi session's default model, which its boot requires,
// and which pi's generated catalogue must list (docs/DECISIONS.md).
func piDefaultModel(sc *sessionconfig.SessionConfig) (string, error) {
	if sc == nil || sc.AgentRuntime == nil || sc.AgentRuntime.DefaultModel == nil || *sc.AgentRuntime.DefaultModel == "" {
		return "", errors.New("SESSION_CONFIG.agentRuntime.defaultModel is required for a pi session")
	}
	model := *sc.AgentRuntime.DefaultModel
	provider, id, ok := strings.Cut(model, "/")
	if !ok {
		return "", fmt.Errorf("pi's default model %q is not provider/model", model)
	}
	if _, listed := modelcatalog.PiDefaultLevel(provider, id); !listed {
		return "", fmt.Errorf("pi's default model %q is not in pi's generated catalogue", model)
	}
	return model, nil
}

// piInstructionsHeader is Narvi's own text in pi's instructions, before
// the generated manifest.
const piInstructionsHeader = `# Narvi

You work in a Narvi sandbox, on the repositories this session cloned
into the workspace, listed below.

A command you start in the background keeps running only while this
agent process lives. A turn in another mode (plan mode after a build
turn, or the reverse) runs in a new agent process, and everything the
previous process left running is stopped then.

`

// piConfiguredInstructionsHeader heads the instructions of the session's
// agent configuration (§27.2), after Narvi's own.
const piConfiguredInstructionsHeader = `# Instructions from this deployment's agent configuration

`

// piInstructions is the text pi appends to its system prompt: Narvi's
// header, then the generated manifest (§6.4), which pi, started with
// --no-context-files, never reads from the workspace's AGENTS.md, then the
// session's configured instructions, in order, each a paragraph of its
// own.
func piInstructions(manifest string, configured []string) []byte {
	if manifest == "" {
		manifest = "The repositories are still being prepared.\n"
	}
	text := piInstructionsHeader + manifest
	if len(configured) > 0 {
		text += "\n" + piConfiguredInstructionsHeader + strings.Join(trimmedEach(configured), "\n\n") + "\n"
	}
	return []byte(text)
}

// trimmedEach is texts, each without its trailing line breaks and spaces,
// so a paragraph break is one blank line whatever an instruction ends with.
func trimmedEach(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = strings.TrimRight(t, " \t\r\n")
	}
	return out
}

// piOwnership is who owns what the sandbox agent writes for pi: this
// process (root in the image) and the runtime's ids.
func piOwnership(cfg boot.Config) piproc.Ownership {
	return piproc.Ownership{RootUID: os.Geteuid(), RuntimeUID: int(cfg.RuntimeUID), RuntimeGID: int(cfg.RuntimeGID)}
}

// piAPIKeys keeps the API-key credentials pi can be given, one per
// provider it has a key variable for. An OAuth credential never reaches
// pi (docs/DECISIONS.md), and is only logged.
func piAPIKeys(resolved map[string]credentials.AuthValue) []piruntime.APIKey {
	providers := make([]string, 0, len(resolved))
	for provider := range resolved {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	var keys []piruntime.APIKey
	for _, provider := range providers {
		value := resolved[provider]
		switch {
		case value.Type == "api" && value.Key != nil && *value.Key != "" && isPiKeyProvider(provider):
			keys = append(keys, piruntime.APIKey{Provider: provider, Key: *value.Key})
		case value.Type == "oauth":
			slog.Info("sandbox-agent: an OAuth credential is not given to pi; only API keys are", "provider", provider)
		}
	}
	return keys
}

// isPiKeyProvider reports whether pi takes a key for provider.
func isPiKeyProvider(provider string) bool {
	switch provider {
	case piruntime.ProviderAnthropic, piruntime.ProviderOpenAI, piruntime.ProviderGoogle:
		return true
	}
	return false
}

// fetchPiAPIKeys fetches the session's provider credentials, as before
// every pi turn: a rotation between turns restarts pi on the same session.
func fetchPiAPIKeys(ctx context.Context, cfg boot.Config, timeout time.Duration) ([]piruntime.APIKey, error) {
	client, err := credentials.NewCPClient(cfg.SessionConfig.ControlPlaneWsUrl, timeout)
	if err != nil {
		return nil, fmt.Errorf("build the provider-credentials client: %w", err)
	}
	fetchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resolved, err := client.FetchProviderCredentials(fetchCtx, cfg.SessionConfig.SessionId, cfg.SessionConfig.SandboxToken, cfg.SessionConfig.Gen)
	if err != nil {
		return nil, err
	}
	return piAPIKeys(resolved), nil
}

// piRuntimeConfig is a pi session's adapter config, in the image's layout.
func piRuntimeConfig(sup *supervisor.Supervisor, cfg boot.Config, timeouts platform.Timeouts, cred *syscall.Credential, pin piruntime.Pinned, defaultModel string) pi.Config {
	home := boot.RuntimeHomePath(cfg.WorkspaceDir)
	return pi.Config{
		Supervisor:           sup,
		Layout:               piruntime.ImageLayout(),
		Pin:                  pin,
		Slots:                piproc.NewSlots(piruntime.ProcDir),
		ToolsDir:             piruntime.ToolsDir,
		WorkDir:              cfg.WorkspaceDir,
		SessionDir:           filepath.Join(home, "pi-sessions"),
		InstructionsPath:     piruntime.InstructionsPath,
		CommandEnvPath:       piruntime.CommandEnvPath,
		Ownership:            piOwnership(cfg),
		Credential:           cred,
		Timeouts:             piproc.TimeoutsFrom(timeouts),
		DefaultModel:         defaultModel,
		CapabilityRestricted: cfg.SessionConfig.CapabilityRestricted,
		SandboxID:            cfg.SessionConfig.SandboxId,
		APIKeys: func(ctx context.Context) ([]piruntime.APIKey, error) {
			return fetchPiAPIKeys(ctx, cfg, timeouts.ProviderCredentialFetchTimeout)
		},
		SubAgents: cfg.PiSubAgents,
	}
}

// startPiRuntime prepares a pi session at boot (technical plan §45.3,
// docs/DECISIONS.md) and returns its adapter: the default model checked against pi's
// catalogue; the command environment file written with the same entries
// OpenCode's commands got (automation env vars, sandbox secrets, cloud
// identity, kubeconfig); the instructions written, Narvi's header and the
// agent configuration's instructions until the manifest is rendered; the
// agent configuration's MCP servers and warnings given to the adapter; and
// the preflight run. pi itself starts at the first prompt.
func startPiRuntime(ctx context.Context, sup *supervisor.Supervisor, cfg boot.Config, timeouts platform.Timeouts, cred *syscall.Credential, commandEnv []string, agentCfg piAgentConfig) (*pi.Adapter, error) {
	defaultModel, err := piDefaultModel(cfg.SessionConfig)
	if err != nil {
		return nil, err
	}
	pin, err := piruntime.Pin()
	if err != nil {
		return nil, fmt.Errorf("read pi's pin: %w", err)
	}
	own := piOwnership(cfg)
	if err := piproc.WriteCommandEnv(piruntime.CommandEnvPath, boot.RuntimeHomePath(cfg.WorkspaceDir), commandEnv, own); err != nil {
		return nil, fmt.Errorf("write pi's command environment: %w", err)
	}
	if err := piproc.WriteInstructions(piruntime.InstructionsPath, piInstructions("", agentCfg.Instructions), own); err != nil {
		return nil, fmt.Errorf("write pi's instructions: %w", err)
	}
	rc := piRuntimeConfig(sup, cfg, timeouts, cred, pin, defaultModel)
	rc.MCP, rc.MCPWarnings = agentCfg.MCP, agentCfg.Warnings
	if err := piproc.Preflight(ctx, sup, piproc.Config{
		Profile:     piruntime.Profile{Layout: rc.Layout, InstructionsPath: rc.InstructionsPath},
		Environment: piruntime.Environment{CommandEnvPath: rc.CommandEnvPath},
		Pin:         pin,
		Ownership:   own,
		Credential:  cred,
		Timeouts:    rc.Timeouts,
	}); err != nil {
		return nil, fmt.Errorf("pi's preflight: %w", err)
	}
	slog.Info("sandbox-agent: pi is ready to start at the first prompt", "pi_version", pin.PiVersion, "default_model", defaultModel)
	return pi.New(rc), nil
}

// writePiManifest rewrites pi's instructions with the generated manifest,
// once the boot sequence has rendered it, configured still following it; a
// process already running keeps what it read, and the next one reads this.
func writePiManifest(cfg boot.Config, manifest string, configured []string) error {
	return piproc.WriteInstructions(piruntime.InstructionsPath, piInstructions(manifest, configured), piOwnership(cfg))
}
