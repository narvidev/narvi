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

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/pi"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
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

// piCredentials keeps the credentials pi can be given: one API key per
// provider it has a key variable for, and the ChatGPT link (openai's OAuth
// credential, technical plan §29.4) as its access token and expiry, which
// reach pi through its auth file as openai-codex's (docs/DECISIONS.md).
// The delivery carries no refresh token (§29.6), so none can reach pi. Any
// other OAuth credential, or one without its token or a positive expiry,
// which piruntime.AuthFile would refuse and so fail every pi turn of the
// sandbox, its key-only ones included, is only logged. So is an API key
// holding a NUL or a line break (providercredential.ValidateKey), stored
// before the control plane refused one: piruntime.Env would refuse pi's
// whole environment for it, and a turn on another provider's model fails
// with it.
func piCredentials(resolved map[string]credentials.AuthValue) piruntime.Credentials {
	providers := make([]string, 0, len(resolved))
	for provider := range resolved {
		providers = append(providers, provider)
	}
	sort.Strings(providers)
	var creds piruntime.Credentials
	for _, provider := range providers {
		value := resolved[provider]
		switch {
		case value.Type == "api" && value.Key != nil && providercredential.ValidateKey(*value.Key) != nil:
			slog.Warn("sandbox-agent: a provider's key holds a NUL or a line break and is not given to pi: save it again", "provider", provider)
		case value.Type == "api" && value.Key != nil && *value.Key != "" && isPiKeyProvider(provider):
			creds.APIKeys = append(creds.APIKeys, piruntime.APIKey{Provider: provider, Key: *value.Key})
		case value.Type == "oauth" && provider == piruntime.ProviderOpenAI && value.Access != nil && *value.Access != "" && value.Expires != nil && *value.Expires > 0:
			creds.ChatGPT = &piruntime.ChatGPTToken{Access: *value.Access, Expires: *value.Expires}
		case value.Type == "oauth":
			slog.Info("sandbox-agent: an OAuth credential pi cannot use is not given to it", "provider", provider)
		}
	}
	return creds
}

// isPiKeyProvider reports whether pi takes a key for provider: whether
// piruntime's one key table gives it a variable (piruntime.KeyEnvName),
// the table whose every variable the commands pi runs have unset.
func isPiKeyProvider(provider string) bool {
	_, ok := piruntime.KeyEnvName(provider)
	return ok
}

// fetchPiCredentials fetches the session's provider credentials, retried as
// every delivery is, before every pi turn: a rotated key or a refreshed
// ChatGPT token between turns restarts pi on the same session.
func fetchPiCredentials(ctx context.Context, cfg boot.Config, timeouts platform.Timeouts) (piruntime.Credentials, error) {
	resolved, err := fetchResolvedProviderCredentials(ctx, cfg, timeouts)
	if err != nil {
		return piruntime.Credentials{}, err
	}
	return piCredentials(resolved), nil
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
		Credentials: func(ctx context.Context) (piruntime.Credentials, error) {
			return fetchPiCredentials(ctx, cfg, timeouts)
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
