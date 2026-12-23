// This file (agentconfig.go) fetches a pi session's agent configuration
// documents at boot (technical plan §27.2, docs/DECISIONS.md "The
// configuration documents on pi: the delivery") and turns them into what
// pi is given: the MCP configuration of every process that takes one
// (piruntime.BuildMCP), the instructions appended to pi's own, and the
// warnings the session reads at its first turn. The control plane delivers
// a review session neither document (agentconfigdelivery.go).

package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/narvidev/narvi/internal/domain/agentconfig"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
	"github.com/narvidev/narvi/piruntime"
)

// fetchAgentConfig fetches the session's agent configuration documents,
// retrying a transport error or a 5xx as every boot-time delivery fetch
// does (classifyDeliveryFetchError); fetchOK is false once every attempt
// failed, and the session then boots with neither document.
func fetchAgentConfig(ctx context.Context, cfg boot.Config, timeouts platform.Timeouts) (delivery credentials.AgentConfigDelivery, fetchOK bool) {
	client, err := credentials.NewCPClient(cfg.SessionConfig.ControlPlaneWsUrl, timeouts.AgentConfigFetchTimeout)
	if err != nil {
		slog.Warn("sandbox-agent: build agent-config CP client failed, booting with no agent configuration", "error", err)
		return credentials.AgentConfigDelivery{}, false
	}
	retryErr := platform.Retry(ctx, timeouts.AgentConfigFetchMaxAttempts, timeouts.AgentConfigFetchRetryBaseDelay, timeouts.AgentConfigFetchRetryMaxDelay, func() error {
		fetchCtx, cancel := context.WithTimeout(ctx, timeouts.AgentConfigFetchTimeout)
		defer cancel()
		d, fetchErr := client.FetchAgentConfig(fetchCtx, cfg.SessionConfig.SessionId, cfg.SessionConfig.SandboxToken, cfg.SessionConfig.Gen)
		if fetchErr != nil {
			return classifyDeliveryFetchError(fetchErr)
		}
		delivery = d
		return nil
	})
	if retryErr != nil {
		slog.Warn("sandbox-agent: fetch agent config exhausted every retry attempt, booting with no agent configuration", "error", retryErr)
		return credentials.AgentConfigDelivery{}, false
	}
	slog.Info("sandbox-agent: fetched the agent configuration",
		"global_configured", len(delivery.Global) > 0, "environment_configured", len(delivery.Environment) > 0)
	return delivery, true
}

// piAgentConfig is what a pi session is given of its agent configuration.
type piAgentConfig struct {
	// MCP is every MCP server whose secrets the session has.
	MCP piruntime.MCP
	// Instructions are appended to pi's instructions, global's first.
	Instructions []string
	// Warnings are told the session at its first turn: a fetch that
	// failed, a document this agent cannot read, a server left out.
	Warnings []string
}

// agentConfigFetchFailed is the warning of a session whose documents could
// not be fetched.
const agentConfigFetchFailed = "The agent configuration could not be fetched when this sandbox booted: no configured MCP server and no configured instruction reach this session."

// buildPiAgentConfig reads delivery's documents (agentconfig.ParseStored,
// the rules the control plane stored them by: a document it refuses,
// written by a control plane of another version, is left out and warned
// of), merges
// them (agentconfig.Merge), and builds the MCP configuration against
// secrets, the session's sandbox secrets, with runtimeHome as a command
// server's HOME. fetchOK false gives nothing but the fetch's warning.
func buildPiAgentConfig(delivery credentials.AgentConfigDelivery, fetchOK bool, secrets map[string]string, runtimeHome string) (piAgentConfig, error) {
	if !fetchOK {
		return piAgentConfig{Warnings: []string{agentConfigFetchFailed}}, nil
	}
	var out piAgentConfig
	read := func(scope string, raw []byte) agentconfig.Document {
		if len(raw) == 0 {
			return agentconfig.Document{}
		}
		doc, err := agentconfig.ParseStored(raw)
		if err != nil {
			slog.Warn("sandbox-agent: an agent configuration document is refused, left out", "scope", scope, "error", err)
			out.Warnings = append(out.Warnings, fmt.Sprintf("The %s agent configuration document was left out of this sandbox: this agent cannot read it (%v).", scope, err))
			return agentconfig.Document{}
		}
		return doc
	}
	merged := agentconfig.Merge(read("global", delivery.Global), read("environment", delivery.Environment))
	mcp, unresolved, err := piruntime.BuildMCP(piruntime.MCPInput{Document: merged, Secrets: secrets, RuntimeHome: runtimeHome})
	if err != nil {
		return piAgentConfig{}, err
	}
	for _, u := range unresolved {
		slog.Warn("sandbox-agent: an MCP server is left out", "server", u.Server, "value", u.Value, "secret", u.Secret, "why", u.Why)
		out.Warnings = append(out.Warnings, u.Warning())
	}
	out.MCP = mcp
	out.Instructions = merged.Instructions
	slog.Info("sandbox-agent: the agent configuration is ready for pi",
		"mcp_servers", mcp.Servers, "mcp_servers_left_out", len(unresolved), "instructions", len(merged.Instructions))
	return out, nil
}
