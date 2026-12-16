package opencodelive

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
)

// ErrNotReadOnly is what CheckProfile's error wraps: the running runtime
// would let a review use a tool outside AllowedTools, raise a permission
// request nobody answers, reach outside its workspace's project, or offers
// an MCP server other than the bench's.
var ErrNotReadOnly = errors.New("opencodelive: the running runtime is not under the read-only profile")

// CheckProfile refuses a running runtime a review must not run on.
//
// Every agent it holds (agents, GET /agent) must end its rules with a
// deny of every permission for every pattern, followed only by denies,
// allows of AllowedTools, and allows of external_directory for a path
// under the case's scratch directory (the runtime's own tool-output and
// temporary directories, which it allows itself): the runtime decides a
// permission by the last rule that matches it, so every other tool, every
// path outside the project, and every request for a person's answer
// (an "ask", which nothing in a live run answers) falls to that deny.
//
// Its MCP servers (servers, GET /mcp) must be exactly the bench's,
// connected; and its project root (paths, GET /path) must be the case's
// workspace, so a path outside the workspace is outside the project.
func CheckProfile(agents []opencode.AgentInfo, servers map[string]opencode.MCPServerStatus, paths opencode.RuntimePaths, scratch, workspace string) error {
	if len(agents) == 0 {
		return fmt.Errorf("%w: it lists no agent", ErrNotReadOnly)
	}
	var problems []string
	for _, a := range agents {
		for _, p := range permitted(a.Permission, scratch) {
			problems = append(problems, fmt.Sprintf("agent %q %s", a.Name, p))
		}
	}
	var other []string
	for name := range servers {
		if name != MCPServerName {
			other = append(other, name)
		}
	}
	sort.Strings(other)
	if len(other) > 0 {
		problems = append(problems, fmt.Sprintf("MCP servers other than the bench's: %s", strings.Join(other, ", ")))
	}
	switch st, ok := servers[MCPServerName]; {
	case !ok:
		problems = append(problems, "the bench's MCP server is not configured")
	case st.Status != "connected":
		problems = append(problems, fmt.Sprintf("the bench's MCP server is %q (%s), not connected", st.Status, st.Error))
	}
	if !samePath(paths.Worktree, workspace) || !samePath(paths.Directory, workspace) {
		problems = append(problems, fmt.Sprintf("its project root is %q and its directory %q, not the workspace %q", paths.Worktree, paths.Directory, workspace))
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrNotReadOnly, strings.Join(problems, "; "))
	}
	return nil
}

// permitted lists what rules let an agent do beyond the read-only
// profile, as CheckProfile describes it; nil when nothing.
func permitted(rules []opencode.AgentPermission, scratch string) []string {
	last := -1
	for i, r := range rules {
		if r.Permission == "*" {
			last = i
		}
	}
	if last < 0 || rules[last].Pattern != "*" || rules[last].Action != "deny" {
		return []string{"does not end its rules with a deny of every permission"}
	}
	allowed := map[string]bool{}
	for _, t := range AllowedTools {
		allowed[t] = true
	}
	var out []string
	for _, r := range rules[last+1:] {
		switch {
		case r.Action == "deny":
		case r.Action == "allow" && allowed[r.Permission]:
		case r.Action == "allow" && r.Permission == "external_directory" && under(r.Pattern, scratch):
		default:
			out = append(out, fmt.Sprintf("%s %s for %q after its deny of everything", actionVerb(r.Action), r.Permission, r.Pattern))
		}
	}
	return out
}

func actionVerb(action string) string {
	switch action {
	case "allow":
		return "is allowed"
	case "ask":
		return "asks for"
	}
	return "has " + action
}

// under reports whether pattern names a path inside dir.
func under(pattern, dir string) bool {
	if dir == "" || !filepath.IsAbs(pattern) {
		return false
	}
	for _, d := range []string{dir, resolved(dir)} {
		if strings.HasPrefix(pattern, strings.TrimSuffix(d, "/")+"/") {
			return true
		}
	}
	return false
}

// samePath reports whether a and b name the same directory, once each is
// resolved through symbolic links.
func samePath(a, b string) bool {
	return a != "" && b != "" && resolved(a) == resolved(b)
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
