package piruntime

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/narvidev/narvi/internal/domain/agentconfig"
)

// MCPFileName is the file pi reads its MCP servers from in its agent
// directory (pi's extensions/mcp/config.js reads `<agent dir>/mcp.json`,
// and a project's .pi/mcp.json only once pi trusts the project, which
// Narvi's start never does).
const MCPFileName = "mcp.json"

// mcpToolPrefixMax is how much of an MCP tool's name pi keeps before a
// hash suffix when the name is too long: pi-mcp's createMcpToolName cuts
// `mcp__<server>__<tool>` at 64 characters minus a 9-character suffix.
const mcpToolPrefixMax = 55

// MCPToolEntry is the --tools entry that admits server's tools: pi names
// each `mcp__<server>__<tool>`, - read as _ (pi-mcp's mcpNamespace), and
// cuts a long one to its first 55 characters before a hash suffix, so the
// entry is that prefix, cut the same way, then `*`. It admits no other
// server's tool but one whose name shares those 55 characters, and only
// configured servers ever connect.
func MCPToolEntry(server string) string {
	prefix := "mcp__" + strings.ReplaceAll(server, "-", "_") + "__"
	if len(prefix) > mcpToolPrefixMax {
		prefix = prefix[:mcpToolPrefixMax]
	}
	return prefix + "*"
}

// TakesMCP reports whether a process of mode m, a sub-agent of type sub
// when sub is not nil, is given the session's MCP servers: a build or
// sentinel-fix process is, as OpenCode's build and sentinel-fix agents held
// them (the sentinel fix restricts edits), and so is a general sub-agent,
// which holds the build tools; a plan-mode process holds no tool that
// acts, and an explore sub-agent reads and searches only, so neither is.
func TakesMCP(m Mode, sub *SubAgentType) bool {
	if m != ModeBuild && m != ModeSentinelFix {
		return false
	}
	return sub == nil || *sub == SubAgentGeneral
}

// MCP is what pi is given of a session's MCP servers: the bytes of the
// mcp.json its agent directory holds, and the servers it names, sorted.
// The zero MCP configures none, and pi then loads no MCP support.
type MCP struct {
	// File is mcp.json's content; nil with no server.
	File []byte
	// Servers are the servers File names, sorted.
	Servers []string
	// placed are the sandbox secrets whose values File holds, the longest
	// value first: what Redact hides.
	placed []placedSecret
}

// placedSecret is a sandbox secret, by name, whose value a server's env
// or header holds.
type placedSecret struct{ name, value string }

// Redact is text with every sandbox secret value m's servers are given
// replaced by `[secret NAME]`. What pi says of a server (the first line of
// its error, which may quote what the server wrote) reaches the sandbox
// log and the session through it: a server's failure never shows a value.
func (m MCP) Redact(text string) string {
	for _, s := range m.placed {
		text = strings.ReplaceAll(text, s.value, "[secret "+s.name+"]")
	}
	return text
}

// Unresolved is a server BuildMCP leaves out: a secret one of its values
// names is not the session's, or its value cannot be sent as that value.
// It names the server, the variable or header, and the secret, never a
// value.
type Unresolved struct {
	// Server is the server left out.
	Server string
	// Value is where its secret was to go: `env GITHUB_TOKEN`,
	// `header Authorization`.
	Value string
	// Secret is the sandbox secret it names.
	Secret string
	// Why is why the value cannot be given.
	Why string
}

// Warning is u as the session's warning says it.
func (u Unresolved) Warning() string {
	return fmt.Sprintf("MCP server %q is not started in this sandbox: its %s names the sandbox secret %s, which %s.", u.Server, u.Value, u.Secret, u.Why)
}

// ErrMCP wraps every refusal of BuildMCP.
var ErrMCP = errors.New("piruntime: the MCP configuration is refused")

// MCPInput is what BuildMCP builds pi's MCP configuration from.
type MCPInput struct {
	// Document is the session's agent configuration (agentconfig.Merge of
	// its global and environment documents), as Parse read them.
	Document agentconfig.Document
	// Secrets are the session's sandbox secrets by name, as its commands
	// get them: what a SecretRef reads.
	Secrets map[string]string
	// RuntimeHome is the runtime's own home, HOME for a command server,
	// as for the commands pi runs: pi's own HOME is an empty read-only
	// directory.
	RuntimeHome string
}

// mcpFile is mcp.json's shape: the servers, and codemode never turned on.
type mcpFile struct {
	AutoEnableCodemode bool                 `json:"autoEnableCodemode"`
	MCPServers         map[string]mcpServer `json:"mcpServers"`
}

// mcpServer is one server as pi reads it: every tool declared to the
// model like a built-in tool (exposure direct), so the --tools entry
// alone decides what the model may call.
type mcpServer struct {
	Command  string            `json:"command,omitempty"`
	Args     []string          `json:"args,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	URL      string            `json:"url,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Exposure string            `json:"exposure"`
}

// BuildMCP builds pi's MCP configuration from in (docs/DECISIONS.md "The
// configuration documents on pi: the delivery"):
//
//   - every server exposed direct, and autoEnableCodemode false: pi's
//     default exposure (codemode) would reach a tool only through the
//     codemode tool, which no mode's allowlist names;
//   - an env or header value, literal in the document, escaped as pi
//     reads it literally (EscapeValue); a SecretRef's value read from
//     in.Secrets, then escaped too;
//   - a command server's environment: pi passes its own environment to
//     the command, with the server's env on top, so the server's env
//     starts with HOME set to the runtime's home and every provider key
//     variable pi holds set empty, as the commands pi runs have them
//     unset (KeyEnvNames), and the document's values come after, so a
//     server naming one of those variables gets its own value;
//   - a server whose secret in.Secrets lacks, or whose secret's value is
//     one an environment variable or a header cannot hold (a NUL; a line
//     break in a header), is left out and returned in unresolved, every
//     other server kept.
//
// The returned MCP is the zero MCP when no server is left. Only a runtime
// home that is not a clean absolute path is refused.
func BuildMCP(in MCPInput) (MCP, []Unresolved, error) {
	if !cleanAbs(in.RuntimeHome) {
		return MCP{}, nil, fmt.Errorf("%w: the runtime's home %q is not a clean absolute path", ErrMCP, in.RuntimeHome)
	}
	file := mcpFile{MCPServers: map[string]mcpServer{}}
	var unresolved []Unresolved
	placed := map[string]string{}
	for _, name := range in.Document.ServerNames() {
		server, secrets, missing := buildServer(name, in.Document.MCPServers[name], in.Secrets, in.RuntimeHome)
		if missing != nil {
			unresolved = append(unresolved, *missing)
			continue
		}
		file.MCPServers[name] = server
		for _, secret := range secrets {
			if value := in.Secrets[secret]; value != "" {
				placed[secret] = value
			}
		}
	}
	if len(file.MCPServers) == 0 {
		return MCP{}, unresolved, nil
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return MCP{}, nil, fmt.Errorf("%w: %w", ErrMCP, err)
	}
	servers := make([]string, 0, len(file.MCPServers))
	for name := range file.MCPServers {
		servers = append(servers, name)
	}
	slices.Sort(servers)
	out := MCP{File: append(data, '\n'), Servers: servers}
	for name, value := range placed {
		out.placed = append(out.placed, placedSecret{name: name, value: value})
	}
	slices.SortFunc(out.placed, func(a, b placedSecret) int {
		if d := len(b.value) - len(a.value); d != 0 {
			return d
		}
		return strings.Compare(a.name, b.name)
	})
	return out, unresolved, nil
}

// buildServer is one document server as pi reads it, with the sandbox
// secrets it is given by name, or why it is left out.
func buildServer(name string, s agentconfig.MCPServer, secrets map[string]string, home string) (mcpServer, []string, *Unresolved) {
	var given []string
	out := mcpServer{Command: s.Command, Args: slices.Clone(s.Args), URL: s.URL, Exposure: "direct"}
	if s.Kind() == agentconfig.KindCommand {
		out.Env = map[string]string{"HOME": EscapeValue(home)}
		for _, key := range KeyEnvNames() {
			out.Env[key] = ""
		}
		for key, value := range s.Env {
			out.Env[key] = EscapeValue(value)
		}
		for _, key := range sortedRefNames(s.SecretEnv) {
			ref := s.SecretEnv[key]
			value, ok := ref.Resolve(secrets)
			switch {
			case !ok:
				return mcpServer{}, nil, &Unresolved{Server: name, Value: "env " + key, Secret: ref.Secret, Why: "this session does not have"}
			case strings.ContainsRune(value, 0):
				return mcpServer{}, nil, &Unresolved{Server: name, Value: "env " + key, Secret: ref.Secret, Why: "holds a NUL character, not allowed in an environment variable"}
			}
			out.Env[key] = EscapeValue(value)
			given = append(given, ref.Secret)
		}
		return out, given, nil
	}
	if len(s.Headers)+len(s.SecretHeaders) > 0 {
		out.Headers = make(map[string]string, len(s.Headers)+len(s.SecretHeaders))
	}
	for key, value := range s.Headers {
		out.Headers[key] = EscapeValue(value)
	}
	for _, key := range sortedRefNames(s.SecretHeaders) {
		ref := s.SecretHeaders[key]
		value, ok := ref.Resolve(secrets)
		switch {
		case !ok:
			return mcpServer{}, nil, &Unresolved{Server: name, Value: "header " + key, Secret: ref.Secret, Why: "this session does not have"}
		case strings.ContainsAny(value, "\x00\r\n"):
			return mcpServer{}, nil, &Unresolved{Server: name, Value: "header " + key, Secret: ref.Secret, Why: "holds a NUL character or a line break, not allowed in a header"}
		}
		out.Headers[key] = EscapeValue(value)
		given = append(given, ref.Secret)
	}
	return out, given, nil
}

// EscapeValue is value as pi reads an env or header value of mcp.json
// literally: pi substitutes `$NAME` and `${NAME}` from its environment and
// runs a value starting with `!` as a shell command, and reads `$$` as
// `$` and `$!` as `!` (pi's core/resolve-config-value.js). Every `$` is
// doubled and every `!` written `$!`, so no character of value is ever
// read as anything but itself.
func EscapeValue(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "$", "$$"), "!", "$!")
}

func sortedRefNames(m map[string]agentconfig.SecretRef) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
