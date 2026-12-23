package piruntime

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/narvidev/narvi/internal/domain/agentconfig"
)

// The files the sandbox agent writes for pi, under a directory owned by
// root (docs/DECISIONS.md).
const (
	// RunDir holds what the sandbox agent writes for pi. It is root-owned
	// and 0755: the runtime's user can read through it, not write in it.
	RunDir = "/run/narvi/pi"
	// InstructionsPath is Narvi's instructions, passed with
	// --append-system-prompt: root-owned, readable by the runtime's group
	// only (0440). Shared by every pi process and rewritten by rename, so
	// a running process keeps what it read.
	InstructionsPath = RunDir + "/instructions.md"
	// CommandEnvPath is the file every bash pi starts reads through
	// BASH_ENV: the sandbox secrets and automation env vars, exported for
	// the commands pi runs and never for pi itself. Root-owned, 0440,
	// shared and rewritten by rename as the instructions are.
	CommandEnvPath = RunDir + "/command-env.sh"
	// ProcDir holds one slot directory per pi process (Slot): several pi
	// processes run at once (a primary and its sub-agents), and each
	// spawn resets its own agent directory, auth file, HOME and TMPDIR,
	// never another process's.
	ProcDir = RunDir + "/proc"
	// TemplateAuthPath is the file the baked template agent directory's
	// auth.json symlink names (AgentDir, which the image job checks). No
	// process reads through it: each slot's agent directory links to its
	// own Slot.AuthPath.
	TemplateAuthPath = RunDir + "/auth/auth.json"
)

// Slot is one pi process's run directory, ProcDir/<n>, laid out by the
// sandbox agent before every spawn in it:
//
//	<dir>/        root, 0755
//	  agent/      root, 0555: bin/rg and bin/fd, symlinks to ToolsDir's,
//	              auth.json, a symlink to AuthPath; when the spawn
//	              declares models added in Settings, models.json (root,
//	              0444, ModelsFile's bytes); and when the process is
//	              given MCP servers, mcp.json (root, the runtime's group,
//	              0440, MCP.File's bytes: it may hold a sandbox secret's
//	              value, so no other user reads it)
//	  auth/       the runtime's user, 0700, holding auth.json only: {},
//	              or the ChatGPT link's access token (AuthFile)
//	  home/       root, 0555, empty: pi's own HOME
//	  tmp/        the runtime's user, 0700: pi's own TMPDIR
//	  spool/      the runtime's user, 0700: each provider request, on a
//	              turn that stores them and only for its time (Spool)
//
// pi locks auth.json by creating auth.json.lock beside the resolved file,
// which is why auth/ is the runtime user's. API keys reach pi by
// environment and are never written there; the ChatGPT link's access
// token is, with an empty refresh token, readable by the commands pi runs
// as OpenCode's auth store was (docs/DECISIONS.md). HOME is empty and
// read-only, so nothing the runtime's user writes under its own home (a
// module Node would load from ~/.node_modules, an .npmrc) reaches pi; the
// commands pi runs get the runtime's home back from the command
// environment file, and the system's temporary directory too. A slot is
// reused only once the process that held it has exited.
type Slot struct {
	// Dir is the slot's directory.
	Dir string
}

// SlotIn is slot n of procDir (ProcDir in the image).
func SlotIn(procDir string, n int) Slot {
	return Slot{Dir: filepath.Join(procDir, strconv.Itoa(n))}
}

// AgentDir is the slot's agent directory, the one pi is given.
func (s Slot) AgentDir() string { return filepath.Join(s.Dir, "agent") }

// AuthDir holds the auth.json the agent directory's symlink names.
func (s Slot) AuthDir() string { return filepath.Join(s.Dir, "auth") }

// AuthPath is the file the agent directory's auth.json symlink names.
func (s Slot) AuthPath() string { return filepath.Join(s.AuthDir(), "auth.json") }

// Home is pi's own HOME.
func (s Slot) Home() string { return filepath.Join(s.Dir, "home") }

// Tmp is pi's own TMPDIR.
func (s Slot) Tmp() string { return filepath.Join(s.Dir, "tmp") }

// Spool is where Narvi's extension writes each provider request it traces
// (technical plan §52.4), beside pi's TMPDIR, which is how the extension
// finds it (extension/trace.ts, spoolDir). It exists only during a turn that
// stores its requests: the extension writes nothing while it does not.
func (s Slot) Spool() string { return filepath.Join(s.Dir, "spool") }

// Mode is what one pi process may do, fixed for its lifetime: its tool
// allowlist (ToolsFor) and Narvi's extension's behaviour, which reads it
// from --narvi-mode. A turn whose mode differs from its process's starts a
// new process on the same session, so a turn's mode is never a message
// the model could forge or a session file could replay.
type Mode string

// The modes.
const (
	// ModePlan is a plan-mode turn: no edit or write tool. bash stays, as
	// OpenCode's plan agent allows it, so this is a guard on edits, not a
	// sandbox (technical plan §45.3).
	ModePlan Mode = "plan"
	// ModeBuild is an ordinary turn.
	ModeBuild Mode = "build"
	// ModeSentinelFix is a sentinel auto-fix (§17.2): the build tools,
	// with the extension's path check on edit and write (Step 210 (c)).
	ModeSentinelFix Mode = "sentinel_fix"
)

// Modes is every mode, in declaration order.
var Modes = []Mode{ModePlan, ModeBuild, ModeSentinelFix}

// Valid reports whether m is one of Modes.
func (m Mode) Valid() bool { return slices.Contains(Modes, m) }

// The tool lists, pi's own tool names (technical plan §45.3): plan holds
// no edit or write tool. Each ends with narvi_task (SubAgentTool), which a
// primary process holds in every mode and a sub-agent never
// (SubAgentTools).
var (
	planTools  = []string{"read", "bash", "grep", "find", "ls", SubAgentTool}
	buildTools = []string{"read", "bash", "edit", "write", "grep", "find", "ls", SubAgentTool}
)

// ToolsFor returns mode's tool allowlist, a primary process's, a fresh
// slice, without the mcp__ entry Args appends; ok is false for an unknown
// mode. A sub-agent's is SubAgentTools'.
func ToolsFor(m Mode) (tools []string, ok bool) {
	switch m {
	case ModePlan:
		return slices.Clone(planTools), true
	case ModeBuild, ModeSentinelFix:
		return slices.Clone(buildTools), true
	}
	return nil, false
}

// Layout is where a pi installation's files are. ImageLayout is the
// sandbox image's; a test points one at an installation of its own.
type Layout struct {
	// NodePath is the Node binary pi runs on.
	NodePath string
	// CLIPath is pi's entry point, NodePath's first argument.
	CLIPath string
	// AgentDir is pi's agent directory: a Slot's, set at spawn.
	AgentDir string
	// ExtensionPath is Narvi's extension, passed by path.
	ExtensionPath string
}

// MCPExtensionPath is Narvi's loader of pi's MCP support, mcp.ts beside
// ExtensionPath: pi's own MCP extension, given an API that registers no
// command (extension/mcp.ts). A process given MCP servers loads it.
func (l Layout) MCPExtensionPath() string {
	return filepath.Join(filepath.Dir(l.ExtensionPath), mcpExtensionFile)
}

// mcpExtensionFile is the MCP loader's file name in the extension's
// directory.
const mcpExtensionFile = "mcp.ts"

// ImageLayout is the sandbox image's layout, the paths the pi stage of
// deploy/sandbox-image/Dockerfile installs.
func ImageLayout() Layout {
	return Layout{NodePath: NodePath, CLIPath: CLIPath, AgentDir: AgentDir, ExtensionPath: ExtensionPath}
}

// Profile is one pi process's closed profile: everything its argv names.
type Profile struct {
	// Layout is the installation the process runs from.
	Layout Layout
	// WorkDir is the process's working directory. A skill may not lie
	// under it.
	WorkDir string
	// SessionDir is where pi stores and looks up sessions.
	SessionDir string
	// SessionID names the session; the same id resumes it.
	SessionID string
	// Mode is what the process may do, emitted as --narvi-mode: every
	// entry of Tools must be one ToolsFor(Mode) lists.
	Mode Mode
	// InstructionsPath is the file pi appends to its system prompt.
	InstructionsPath string
	// Tools is the allowlist of tool names. Args appends the mcp__ entry.
	Tools []string
	// NoTools starts pi with no tool at all, MCP included. Tools must then
	// be empty.
	NoTools bool
	// MCPServers are the MCP servers the process may call, by name, each
	// one the mcp.json of its agent directory configures (MCP.Servers).
	// pi's built-in MCP extension is always off (--no-mcp); some servers
	// load Narvi's MCP loader (Layout.MCPExtensionPath), which runs the
	// same code with no /mcp command, and Tools gains MCPToolEntry for
	// each, so the model reaches those servers' tools and no other. A
	// plan-mode process is given none.
	MCPServers []string
	// Skills are the absolute paths of the SKILL.md files pi is given,
	// each outside WorkDir. Nothing passes one yet (technical plan §46.2).
	Skills []string
}

// mcpToolEntry is appended to the tool list of a process given no MCP
// server. It names no tool; an entry starting with mcp__ is what makes pi
// filter MCP tools by the list rather than keep them all. A process given
// servers has MCPToolEntry's entries, which start with mcp__ too.
const mcpToolEntry = "mcp__"

// skillFileName is the only file name --skill is given: a directory
// without one at its root makes pi load the files around it.
const skillFileName = "SKILL.md"

// sessionIDPattern is pi's own rule for a session id.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

// ErrInvalidProfile is wrapped by every refusal of Args and Env.
var ErrInvalidProfile = errors.New("piruntime: invalid pi profile")

// Args returns pi's argv, the CLI path first, for p; the binary is
// p.Layout.NodePath. It is the only producer of pi argv: a primary, a
// sub-agent and an engine pass all start through it. It never emits a flag
// that selects a model, a provider, a key, a thinking level, a theme, a
// prompt template, a system prompt in place of pi's, or a session other
// than p's, and never trusts the project.
func Args(p Profile) ([]string, error) {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}
	for _, f := range []struct{ name, path string }{
		{"node path", p.Layout.NodePath},
		{"CLI path", p.Layout.CLIPath},
		{"agent directory", p.Layout.AgentDir},
		{"extension path", p.Layout.ExtensionPath},
		{"working directory", p.WorkDir},
		{"session directory", p.SessionDir},
		{"instructions path", p.InstructionsPath},
	} {
		if !cleanAbs(f.path) {
			add("the %s %q is not a clean absolute path", f.name, f.path)
		}
	}
	if !sessionIDPattern.MatchString(p.SessionID) {
		add("the session id %q is not one pi accepts", p.SessionID)
	}
	allowed, modeOK := ToolsFor(p.Mode)
	if !modeOK {
		add("the mode %q is not one of %v", p.Mode, Modes)
	}
	switch {
	case p.NoTools && len(p.Tools) > 0:
		add("no tools is asked for with a tool list %v", p.Tools)
	case !p.NoTools && len(p.Tools) == 0:
		add("the tool list is empty; ask for no tools explicitly")
	}
	for _, tool := range p.Tools {
		switch {
		case tool == "":
			add("a tool entry is empty")
		case strings.HasPrefix(tool, "+"), strings.HasPrefix(tool, "-"):
			add("the tool entry %q edits pi's default tools instead of naming one", tool)
		case strings.ContainsAny(tool, ",*") || strings.ContainsFunc(tool, unicode.IsSpace):
			add("the tool entry %q is a list or a pattern, not a tool name", tool)
		case modeOK && !slices.Contains(allowed, tool):
			add("the tool %q is not one mode %s allows (%v)", tool, p.Mode, allowed)
		}
	}
	switch {
	case len(p.MCPServers) > 0 && p.Mode == ModePlan:
		add("MCP servers %v are given to a plan-mode process, which holds no tool that acts", p.MCPServers)
	case len(p.MCPServers) > 0 && p.NoTools:
		add("MCP servers %v are given to a process with no tools", p.MCPServers)
	}
	folded := map[string]string{}
	for _, server := range p.MCPServers {
		key := strings.ReplaceAll(server, "-", "_")
		switch other, seen := folded[key]; {
		case !agentconfig.ValidServerName(server):
			add("the MCP server name %q is not one a document may hold", server)
		case seen:
			add("the MCP server %q is given as %q too (pi reads - and _ alike)", server, other)
		}
		folded[key] = server
	}
	for i, skill := range p.Skills {
		switch {
		case !cleanAbs(skill):
			add("the skill path %q is not a clean absolute path", skill)
		case filepath.Base(skill) != skillFileName:
			add("the skill path %q does not name a %s file", skill, skillFileName)
		case cleanAbs(p.WorkDir) && within(p.WorkDir, skill):
			add("the skill path %q lies under the working directory %s", skill, p.WorkDir)
		case slices.Contains(p.Skills[:i], skill):
			add("the skill path %q is given twice", skill)
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: %w", ErrInvalidProfile, errors.Join(problems...))
	}

	args := []string{
		p.Layout.CLIPath,
		"--mode", "rpc",
		"--offline",
		"--no-approve",
		"--no-extensions",
		"--extension", p.Layout.ExtensionPath,
		"--narvi-mode", string(p.Mode),
		// --no-extensions turns pi's built-in extensions off with every
		// other (mcp, codemode and tool-search, pi's resource-loader.js),
		// and --no-mcp keeps the built-in MCP extension off whatever else
		// would name it: its /mcp command would take any prompt starting
		// with "/mcp". A process given servers loads Narvi's MCP loader
		// instead, after Narvi's extension so its tool_call checks run
		// first; codemode and tool-search stay off.
		"--no-mcp",
	}
	if len(p.MCPServers) > 0 {
		args = append(args, "--extension", p.Layout.MCPExtensionPath())
	}
	args = append(args, "--no-skills")
	for _, skill := range p.Skills {
		args = append(args, "--skill", skill)
	}
	args = append(args,
		"--no-prompt-templates",
		"--no-themes",
		"--no-context-files",
		"--agent-dir", p.Layout.AgentDir,
		"--session-dir", p.SessionDir,
		"--session-id", p.SessionID,
		"--append-system-prompt", p.InstructionsPath,
	)
	if p.NoTools {
		return append(args, "--no-tools"), nil
	}
	tools := slices.Clone(p.Tools)
	if len(p.MCPServers) == 0 {
		tools = append(tools, mcpToolEntry)
	}
	for _, server := range p.MCPServers {
		tools = append(tools, MCPToolEntry(server))
	}
	return append(args, "--tools", strings.Join(tools, ",")), nil
}

// The providers whose API keys pi is given, by the names
// internal/domain/providercredential gives them.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
	ProviderGoogle    = "google"
)

// keyEnvNames is the one table of the providers pi takes an API key for,
// by pi-ai's provider ids, and the one environment variable pi-ai reads
// each one's key from (its findEnvKeys at the pinned version, which pi's
// generated catalogue records for every provider and TestKeyEnvNames
// holds this table to): Env sets a delivered key under it, the commands
// pi runs have every one of them unset (KeyEnvNames), and the sandbox
// agent gives pi a key only for a provider it holds (KeyEnvName). pi-ai
// reads ANTHROPIC_AUTH_TOKEN and ANTHROPIC_OAUTH_TOKEN before
// ANTHROPIC_API_KEY; Env never sets them.
//
// Beside the three, it holds the providers OpenCode ran on a key from a
// sandbox secret that decision 4 of 2026-12-18 opens (docs/DECISIONS.md):
// one deployment key in one variable, at an endpoint fixed in pi's data,
// each in pi's generated catalogue. pi declares them, and Narvi's
// credential table holds them, only from the change that adds them there;
// until then no key for one reaches pi, and a turn on one is refused
// before it starts (agentruntime.CheckModel). No two providers share a
// variable, so pi's environment holds each delivered key once.
var keyEnvNames = map[string]string{
	ProviderAnthropic:   "ANTHROPIC_API_KEY",
	ProviderOpenAI:      "OPENAI_API_KEY",
	ProviderGoogle:      "GEMINI_API_KEY",
	"baseten":           "BASETEN_API_KEY",
	"cerebras":          "CEREBRAS_API_KEY",
	"deepseek":          "DEEPSEEK_API_KEY",
	"fireworks":         "FIREWORKS_API_KEY",
	"groq":              "GROQ_API_KEY",
	"huggingface":       "HF_TOKEN",
	"minimax":           "MINIMAX_API_KEY",
	"minimax-cn":        "MINIMAX_CN_API_KEY",
	"mistral":           "MISTRAL_API_KEY",
	"moonshotai":        "MOONSHOT_API_KEY",
	"openrouter":        "OPENROUTER_API_KEY",
	"together":          "TOGETHER_API_KEY",
	"vercel-ai-gateway": "AI_GATEWAY_API_KEY",
	"xai":               "XAI_API_KEY",
	"xiaomi":            "XIAOMI_API_KEY",
}

// KeyEnvName returns the environment variable pi-ai reads provider's API
// key from; ok is false for a provider pi takes no key for.
func KeyEnvName(provider string) (name string, ok bool) {
	name, ok = keyEnvNames[provider]
	return name, ok
}

// KeyEnvNames returns every environment variable Env can put a provider key
// in, sorted: the names the commands pi runs have unset.
func KeyEnvNames() []string {
	names := make([]string, 0, len(keyEnvNames))
	for _, name := range keyEnvNames {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// DefaultPath is pi's PATH, the image's standard one. pi puts its agent
// directory's bin/ first for the commands it runs.
const DefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// APIKey is one delivered API-key credential.
type APIKey struct {
	// Provider is a provider keyEnvNames holds, by pi-ai's id.
	Provider string
	// Key is the key itself.
	Key string
}

// Environment is what pi's process environment is built from.
type Environment struct {
	// Home is pi's own HOME, its Slot's: never the runtime's home, which
	// the runtime's user writes.
	Home string
	// TmpDir is pi's own TMPDIR, its Slot's.
	TmpDir string
	// CommandEnvPath is the file BASH_ENV names.
	CommandEnvPath string
	// APIKeys are the delivered API-key credentials, at most one per
	// provider.
	APIKeys []APIKey
}

// Env returns pi's process environment, built from nothing: PATH, HOME,
// TMPDIR, LANG, BASH_ENV, pi's two offline switches, the two switches that
// turn its code caches off, and one key variable per delivered API key.
// Nothing else ever reaches pi's own process: no sandbox secret,
// automation env var, proxy variable or other NODE_* variable, whatever
// the sandbox agent's own environment holds.
//
// pi shares the runtime's user, so any code cache pi writes is one that
// user can rewrite, and every on-disk cache whose entries pi later loads
// as code is off (recorded in docs/DECISIONS.md): NODE_DISABLE_COMPILE_CACHE,
// for the V8 code cache pi's entry point turns on, where a forged entry
// runs in place of pi, its version check included; and JITI_FS_CACHE=0,
// for the cache of transpiled modules jiti keeps when it loads Narvi's
// extension, whose entries carry nothing a writer cannot recompute. HOME
// and TMPDIR are pi's own, emptied before every spawn, so no other cache a
// library may keep there outlives one process.
func Env(e Environment) ([]string, error) {
	var problems []error
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf(format, args...))
	}
	if !cleanAbs(e.Home) {
		add("the home directory %q is not a clean absolute path", e.Home)
	}
	if !cleanAbs(e.TmpDir) {
		add("the temporary directory %q is not a clean absolute path", e.TmpDir)
	}
	if !cleanAbs(e.CommandEnvPath) {
		add("the command environment file %q is not a clean absolute path", e.CommandEnvPath)
	}
	seen := map[string]bool{}
	var keys []string
	for _, k := range e.APIKeys {
		name, ok := keyEnvNames[k.Provider]
		switch {
		case !ok:
			add("no key variable for provider %q", k.Provider)
		case seen[k.Provider]:
			add("provider %q is given two keys", k.Provider)
		case k.Key == "" || strings.ContainsAny(k.Key, "\x00\n\r"):
			add("provider %q's key is empty or holds a NUL or a line break", k.Provider)
		default:
			keys = append(keys, name+"="+k.Key)
		}
		seen[k.Provider] = true
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: %w", ErrInvalidProfile, errors.Join(problems...))
	}
	slices.Sort(keys)
	env := []string{
		"PATH=" + DefaultPath,
		"HOME=" + e.Home,
		"TMPDIR=" + e.TmpDir,
		"LANG=C.UTF-8",
		"BASH_ENV=" + e.CommandEnvPath,
		"PI_OFFLINE=1",
		"PI_SKIP_VERSION_CHECK=1",
		"NODE_DISABLE_COMPILE_CACHE=1",
		"JITI_FS_CACHE=0",
	}
	return append(env, keys...), nil
}

// cleanAbs reports whether p is absolute and already clean, so that no
// "..", "." or doubled separator can make it name another place than it
// reads.
func cleanAbs(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p
}

// within reports whether p is dir or lies under it. Both are clean and
// absolute.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
