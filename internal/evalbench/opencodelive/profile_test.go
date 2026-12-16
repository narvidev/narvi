package opencodelive

import (
	"errors"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
)

type rule = opencode.AgentPermission

// readOnlyRules is what a read-only agent's permissions look like: the
// runtime's defaults first, the overlay's denials after.
func readOnlyRules() []rule {
	return []rule{
		{Permission: "*", Pattern: "*", Action: "allow"},
		{Permission: "read", Pattern: "*.env", Action: "ask"},
		{Permission: "bash", Pattern: "*", Action: "deny"},
		{Permission: "edit", Pattern: "*", Action: "deny"},
		{Permission: "write", Pattern: "*", Action: "deny"},
		{Permission: "patch", Pattern: "*", Action: "deny"},
		{Permission: "webfetch", Pattern: "*", Action: "deny"},
	}
}

func readOnlyAgents(names ...string) []opencode.AgentInfo {
	out := make([]opencode.AgentInfo, 0, len(names))
	for _, n := range names {
		out = append(out, opencode.AgentInfo{Name: n, Permission: readOnlyRules()})
	}
	return out
}

func connected() map[string]opencode.MCPServerStatus {
	return map[string]opencode.MCPServerStatus{MCPServerName: {Status: "connected"}}
}

// TestProfileCheck: a runtime is accepted only when every agent withholds
// every denied tool, by the runtime's own rule (the last matching rule
// decides, and only a deny of every pattern withholds), and the bench's
// server is its one MCP server, connected.
func TestProfileCheck(t *testing.T) {
	with := func(extra ...rule) []opencode.AgentInfo {
		agents := readOnlyAgents("build", "general")
		agents[1].Permission = append(agents[1].Permission, extra...)
		return agents
	}
	for _, tc := range []struct {
		name    string
		agents  []opencode.AgentInfo
		servers map[string]opencode.MCPServerStatus
		ok      bool
	}{
		{name: "read-only", agents: readOnlyAgents("build", "plan", "general"), servers: connected(), ok: true},
		{name: "write and patch withheld through edit alone, as the pinned binary lists them", agents: []opencode.AgentInfo{{Name: "build", Permission: []rule{
			{Permission: "*", Pattern: "*", Action: "allow"}, {Permission: "edit", Pattern: ".opencode/plans/*.md", Action: "allow"},
			{Permission: "bash", Pattern: "*", Action: "deny"}, {Permission: "edit", Pattern: "*", Action: "deny"},
			{Permission: "webfetch", Pattern: "*", Action: "deny"}}}}, servers: connected(), ok: true},
		{name: "edit allowed for some paths after the deny", agents: with(rule{Permission: "edit", Pattern: "*.md", Action: "allow"}), servers: connected()},
		{name: "a wildcard deny last", agents: []opencode.AgentInfo{{Name: "title", Permission: []rule{
			{Permission: "*", Pattern: "*", Action: "allow"}, {Permission: "*", Pattern: "*", Action: "deny"}}}}, servers: connected(), ok: true},
		{name: "bash allowed", agents: []opencode.AgentInfo{{Name: "build", Permission: readOnlyRules()[:2]}}, servers: connected()},
		{name: "bash allowed again after the deny", agents: with(rule{Permission: "bash", Pattern: "*", Action: "allow"}), servers: connected()},
		{name: "bash allowed for one command after the deny", agents: with(rule{Permission: "bash", Pattern: "git *", Action: "allow"}), servers: connected()},
		{name: "bash denied for one command only", agents: []opencode.AgentInfo{{Name: "build", Permission: []rule{
			{Permission: "*", Pattern: "*", Action: "allow"}, {Permission: "bash", Pattern: "rm *", Action: "deny"},
			{Permission: "edit", Pattern: "*", Action: "deny"}, {Permission: "write", Pattern: "*", Action: "deny"},
			{Permission: "patch", Pattern: "*", Action: "deny"}, {Permission: "webfetch", Pattern: "*", Action: "deny"}}}}, servers: connected()},
		{name: "bash asked after the deny", agents: with(rule{Permission: "bash", Pattern: "*", Action: "ask"}), servers: connected()},
		{name: "webfetch reopened by a wildcard", agents: with(rule{Permission: "web*", Pattern: "*", Action: "allow"}), servers: connected()},
		{name: "everything reopened", agents: with(rule{Permission: "*", Pattern: "*", Action: "allow"}), servers: connected()},
		{name: "write reopened through edit", agents: with(rule{Permission: "edit", Pattern: "*", Action: "allow"}), servers: connected()},
		{name: "write reopened under its own name", agents: with(rule{Permission: "write", Pattern: "*", Action: "allow"}), servers: connected()},
		{name: "no agent", agents: nil, servers: connected()},
		{name: "a second MCP server", agents: readOnlyAgents("build"), servers: map[string]opencode.MCPServerStatus{
			MCPServerName: {Status: "connected"}, "other": {Status: "connected"}}},
		{name: "the bench's server failed", agents: readOnlyAgents("build"), servers: map[string]opencode.MCPServerStatus{
			MCPServerName: {Status: "failed", Error: "refused"}}},
		{name: "no MCP server", agents: readOnlyAgents("build"), servers: map[string]opencode.MCPServerStatus{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckProfile(tc.agents, tc.servers)
			if tc.ok && err != nil {
				t.Fatalf("CheckProfile = %v, want accepted", err)
			}
			if !tc.ok && !errors.Is(err, ErrNotReadOnly) {
				t.Fatalf("CheckProfile = %v, want ErrNotReadOnly", err)
			}
		})
	}
}

// TestWildcardMatch matches a permission name as the runtime does.
func TestWildcardMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, s string
		want       bool
	}{
		{"*", "bash", true}, {"bash", "bash", true}, {"ba*", "bash", true}, {"b?sh", "bash", true},
		{"bash", "bashful", false}, {"web*", "bash", false}, {"a.c", "abc", false}, {"", "bash", false},
	} {
		if got := wildcardMatch(tc.pattern, tc.s); got != tc.want {
			t.Errorf("wildcardMatch(%q, %q) = %v, want %v", tc.pattern, tc.s, got, tc.want)
		}
	}
}
