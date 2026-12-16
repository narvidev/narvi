package opencodelive

import (
	"errors"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
)

type rule = opencode.AgentPermission

const (
	testScratch   = "/tmp/narvi-eval-live-1"
	testWorkspace = testScratch + "/workspace"
)

// readOnlyRules is what a read-only agent's permissions look like on the
// pinned binary: the runtime's defaults and the agent's own rules first,
// then the overlay's deny of everything and its allows, then the
// runtime's allow of its own tool-output directory.
func readOnlyRules() []rule { return readOnlyRulesIn(testScratch) }

// readOnlyRulesIn is readOnlyRules for a case whose scratch directory is
// scratch.
func readOnlyRulesIn(scratch string) []rule {
	rules := []rule{
		{Permission: "*", Pattern: "*", Action: "allow"},
		{Permission: "doom_loop", Pattern: "*", Action: "ask"},
		{Permission: "external_directory", Pattern: "*", Action: "ask"},
		{Permission: "read", Pattern: "*.env", Action: "ask"},
		{Permission: "bash", Pattern: "*", Action: "allow"},
		{Permission: "*", Pattern: "*", Action: "deny"},
	}
	for _, t := range AllowedTools {
		rules = append(rules, rule{Permission: t, Pattern: "*", Action: "allow"})
	}
	return append(rules,
		rule{Permission: "bash", Pattern: "*", Action: "deny"},
		rule{Permission: "external_directory", Pattern: scratch + "/home/.local/share/opencode/tool-output/*", Action: "allow"})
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

func rootedAtWorkspace() opencode.RuntimePaths {
	return opencode.RuntimePaths{Directory: testWorkspace, Worktree: testWorkspace}
}

// TestProfileCheck: a runtime is accepted only when every agent ends its
// rules with a deny of everything followed by nothing but denies, allows
// of the allowed tools and of the runtime's own directories under the
// case's scratch directory; the bench's server is its one MCP server,
// connected; and its project root is the workspace.
func TestProfileCheck(t *testing.T) {
	with := func(extra ...rule) []opencode.AgentInfo {
		agents := readOnlyAgents("build", "general")
		agents[1].Permission = append(agents[1].Permission, extra...)
		return agents
	}
	replaceLastStar := func(r rule) []opencode.AgentInfo {
		agents := readOnlyAgents("build")
		for i := len(agents[0].Permission) - 1; i >= 0; i-- {
			if agents[0].Permission[i].Permission == "*" {
				agents[0].Permission[i] = r
				break
			}
		}
		return agents
	}
	for _, tc := range []struct {
		name    string
		agents  []opencode.AgentInfo
		servers map[string]opencode.MCPServerStatus
		paths   opencode.RuntimePaths
		ok      bool
	}{
		{name: "read-only", agents: readOnlyAgents("build", "plan", "general"), ok: true},
		{name: "a later deny", agents: with(rule{Permission: "read", Pattern: "*.pem", Action: "deny"}), ok: true},
		{name: "no deny of everything", agents: []opencode.AgentInfo{{Name: "build", Permission: []rule{
			{Permission: "*", Pattern: "*", Action: "allow"}, {Permission: "bash", Pattern: "*", Action: "deny"}}}}},
		{name: "the last rule for everything allows", agents: replaceLastStar(rule{Permission: "*", Pattern: "*", Action: "allow"})},
		{name: "the last rule for everything denies some patterns only", agents: replaceLastStar(rule{Permission: "*", Pattern: "*.go", Action: "deny"})},
		{name: "no rule for everything", agents: []opencode.AgentInfo{{Name: "build", Permission: []rule{{Permission: "read", Pattern: "*", Action: "allow"}}}}},
		{name: "bash allowed after the deny", agents: with(rule{Permission: "bash", Pattern: "*", Action: "allow"})},
		{name: "bash allowed for one command after the deny", agents: with(rule{Permission: "bash", Pattern: "git *", Action: "allow"})},
		{name: "websearch allowed after the deny", agents: with(rule{Permission: "websearch", Pattern: "*", Action: "allow"})},
		{name: "a wildcard allowed after the deny", agents: with(rule{Permission: "re*", Pattern: "*", Action: "allow"})},
		{name: "everything allowed again", agents: with(rule{Permission: "*", Pattern: "*", Action: "allow"})},
		{name: "a read asked after the deny", agents: with(rule{Permission: "read", Pattern: "*.env", Action: "ask"})},
		{name: "any outside path allowed", agents: with(rule{Permission: "external_directory", Pattern: "*", Action: "allow"})},
		{name: "a path outside the scratch directory allowed", agents: with(rule{Permission: "external_directory", Pattern: "/proc/*", Action: "allow"})},
		{name: "a path beside the scratch directory allowed", agents: with(rule{Permission: "external_directory", Pattern: testScratch + "-other/*", Action: "allow"})},
		{name: "no agent", agents: nil},
		{name: "a second MCP server", agents: readOnlyAgents("build"), servers: map[string]opencode.MCPServerStatus{
			MCPServerName: {Status: "connected"}, "other": {Status: "connected"}}},
		{name: "the bench's server failed", agents: readOnlyAgents("build"), servers: map[string]opencode.MCPServerStatus{
			MCPServerName: {Status: "failed", Error: "refused"}}},
		{name: "no MCP server", agents: readOnlyAgents("build"), servers: map[string]opencode.MCPServerStatus{}},
		{name: "the project root is /", agents: readOnlyAgents("build"), paths: opencode.RuntimePaths{Directory: testWorkspace, Worktree: "/"}},
		{name: "the project root is above the workspace", agents: readOnlyAgents("build"), paths: opencode.RuntimePaths{Directory: testWorkspace, Worktree: testScratch}},
		{name: "the directory is not the workspace", agents: readOnlyAgents("build"), paths: opencode.RuntimePaths{Directory: testScratch, Worktree: testWorkspace}},
		{name: "no paths", agents: readOnlyAgents("build"), paths: opencode.RuntimePaths{Directory: "", Worktree: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servers, paths := tc.servers, tc.paths
			if servers == nil {
				servers = connected()
			}
			if paths == (opencode.RuntimePaths{}) && tc.name != "no paths" {
				paths = rootedAtWorkspace()
			}
			err := CheckProfile(tc.agents, servers, paths, testScratch, testWorkspace)
			if tc.ok && err != nil {
				t.Fatalf("CheckProfile = %v, want accepted", err)
			}
			if !tc.ok && !errors.Is(err, ErrNotReadOnly) {
				t.Fatalf("CheckProfile = %v, want ErrNotReadOnly", err)
			}
		})
	}
}

// TestCleanPath keeps PATH's absolute entries outside the case's scratch
// directory, in order.
func TestCleanPath(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/usr/bin:/bin", "/usr/bin:/bin"},
		{".:bin::/usr/bin", "/usr/bin"},
		{"/usr/bin:" + testScratch + "/workspace/bin:" + testScratch + ":" + testScratch + "-other/bin", "/usr/bin:" + testScratch + "-other/bin"},
		{"", ""},
	} {
		if got := cleanPath(tc.path, testScratch); got != tc.want {
			t.Errorf("cleanPath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
	if got := cleanPath(".:/usr/bin:bin:/bin", ""); got != "/usr/bin:/bin" {
		t.Errorf("cleanPath with no scratch directory = %q, want the absolute entries", got)
	}
}
