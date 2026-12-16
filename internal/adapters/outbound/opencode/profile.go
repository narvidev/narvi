package opencode

import (
	"context"
	"net/http"
)

// This file reads what a running `opencode serve` applies, rather than
// what a configuration file asked for: every agent's effective permission
// rules (GET /agent, the endpoint this package's real-binary tests
// already decode, reviewsubagents_realbinary_test.go), every MCP server it
// configured, with its status (GET /mcp), and the project root it resolved
// (GET /path). The review bench's live run reads all three after the
// runtime boots and before any prompt, and
// refuses a case whose runtime is not read-only (internal/evalbench/
// opencodelive's profile check): the profile is proven on the binary, per
// case, not assumed from the file the bench wrote.

// AgentPermission is one rule of an agent's effective permissions, as
// GET /agent lists them, in the runtime's order: the permission it names
// (a tool's permission name, or a wildcard), the pattern it covers and
// its action ("allow", "ask" or "deny").
type AgentPermission struct {
	Permission string `json:"permission"`
	Pattern    string `json:"pattern"`
	Action     string `json:"action"`
}

// AgentInfo is one agent a running server holds, native or configured.
type AgentInfo struct {
	Name       string            `json:"name"`
	Mode       string            `json:"mode"`
	Native     bool              `json:"native"`
	Permission []AgentPermission `json:"permission"`
}

// MCPServerStatus is one configured MCP server's state, as GET /mcp
// reports it: "connected" once the runtime has listed its tools.
type MCPServerStatus struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// Agents returns every agent the running server holds, with its effective
// permission rules (GET /agent).
func (a *Adapter) Agents(ctx context.Context) ([]AgentInfo, error) {
	var agents []AgentInfo
	if err := a.doJSON(ctx, http.MethodGet, "/agent", nil, &agents); err != nil {
		return nil, err
	}
	return agents, nil
}

// MCPServers returns every MCP server the running server configured, by
// name, with its status (GET /mcp).
func (a *Adapter) MCPServers(ctx context.Context) (map[string]MCPServerStatus, error) {
	servers := map[string]MCPServerStatus{}
	if err := a.doJSON(ctx, http.MethodGet, "/mcp", nil, &servers); err != nil {
		return nil, err
	}
	return servers, nil
}

// RuntimePaths are the paths a running server resolved at boot: its
// working directory, and its project's root (worktree), the directory a
// path must be under to be inside the project. A path outside the root
// needs the external_directory permission.
type RuntimePaths struct {
	Directory string `json:"directory"`
	Worktree  string `json:"worktree"`
}

// Paths returns the running server's working directory and project root
// (GET /path).
func (a *Adapter) Paths(ctx context.Context) (RuntimePaths, error) {
	var p RuntimePaths
	if err := a.doJSON(ctx, http.MethodGet, "/path", nil, &p); err != nil {
		return RuntimePaths{}, err
	}
	return p, nil
}
