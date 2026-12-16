package opencodelive

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
)

// ErrNotReadOnly is what CheckProfile's error wraps: the running runtime
// would let a review run a shell, write a file or fetch a URL, or offers
// an MCP server other than the bench's.
var ErrNotReadOnly = errors.New("opencodelive: the running runtime is not under the read-only profile")

// CheckProfile refuses a running runtime a review must not run on: every
// agent it holds (agents, GET /agent) must withhold every DeniedTools
// entry, and its MCP servers (servers, GET /mcp) must be exactly the
// bench's, connected.
//
// A tool is withheld from an agent the way the runtime decides to offer
// it or not: the last of the agent's rules whose permission matches the
// tool's (by wildcard) decides, and the tool is withheld only when that
// rule denies every pattern ("*"). A deny for some patterns only, or an
// allow or ask after the deny, leaves the tool offered. Write and patch
// share OpenCode's "edit" permission, and "edit" is one of DeniedTools,
// so the rules for "edit" and for each tool's own name are all required
// to withhold it, whichever name the runtime reads.
func CheckProfile(agents []opencode.AgentInfo, servers map[string]opencode.MCPServerStatus) error {
	if len(agents) == 0 {
		return fmt.Errorf("%w: it lists no agent", ErrNotReadOnly)
	}
	var problems []string
	for _, a := range agents {
		for _, tool := range DeniedTools {
			if !withheld(a.Permission, tool) {
				problems = append(problems, fmt.Sprintf("agent %q is offered %s", a.Name, tool))
			}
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
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrNotReadOnly, strings.Join(problems, "; "))
	}
	return nil
}

// withheld reports whether rules withhold the permission named name: the
// last rule whose permission matches it denies every pattern.
func withheld(rules []opencode.AgentPermission, name string) bool {
	for i := len(rules) - 1; i >= 0; i-- {
		if wildcardMatch(rules[i].Permission, name) {
			return rules[i].Pattern == "*" && rules[i].Action == "deny"
		}
	}
	return false
}

// wildcardMatch matches s against pattern, where "*" matches any run of
// characters and "?" any one, the whole of s.
func wildcardMatch(pattern, s string) bool {
	var b strings.Builder
	b.WriteString("^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(s)
}
