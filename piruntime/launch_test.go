package piruntime

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
)

func testProfile() Profile {
	return Profile{
		Layout:           ImageLayout(),
		WorkDir:          "/workspace",
		SessionDir:       "/home/runtime/pi-sessions",
		SessionID:        "s-1.a_b",
		Mode:             ModeBuild,
		InstructionsPath: InstructionsPath,
		Tools:            []string{"read", "bash"},
	}
}

// TestArgs_Golden pins the closed profile's argv, flag for flag, for a tool
// list, no tools, two skills, and each mode.
func TestArgs_Golden(t *testing.T) {
	head := []string{
		CLIPath,
		"--mode", "rpc",
		"--offline",
		"--no-approve",
		"--no-extensions",
		"--extension", ExtensionPath,
		"--narvi-mode", "build",
		"--no-mcp",
		"--no-skills",
	}
	withMode := func(m Mode) []string {
		h := slices.Clone(head)
		h[slices.Index(h, "--narvi-mode")+1] = string(m)
		return h
	}
	// withMCP is h with Narvi's MCP loader, mcp.ts beside Narvi's
	// extension, loaded after it; --no-mcp stays, keeping pi's built-in
	// MCP extension and its /mcp command off.
	withMCP := func(h []string) []string {
		i := slices.Index(h, "--no-mcp")
		loader := strings.TrimSuffix(ExtensionPath, "index.ts") + "mcp.ts"
		return slices.Concat(h[:i+1], []string{"--extension", loader}, h[i+1:])
	}
	tail := []string{
		"--no-prompt-templates",
		"--no-themes",
		"--no-context-files",
		"--agent-dir", AgentDir,
		"--session-dir", "/home/runtime/pi-sessions",
		"--session-id", "s-1.a_b",
		"--append-system-prompt", InstructionsPath,
	}
	join := slices.Concat[[]string]
	tests := []struct {
		name string
		edit func(*Profile)
		want []string
	}{
		{"a tool list", func(*Profile) {}, join(head, tail, []string{"--tools", "read,bash,mcp__"})},
		{"no tools", func(p *Profile) { p.Tools, p.NoTools = nil, true }, join(head, tail, []string{"--no-tools"})},
		{"two skills", func(p *Profile) {
			p.Skills = []string{"/run/narvi/pi/skills/a/SKILL.md", "/run/narvi/pi/skills/b/SKILL.md"}
		}, join(head, []string{"--skill", "/run/narvi/pi/skills/a/SKILL.md", "--skill", "/run/narvi/pi/skills/b/SKILL.md"}, tail, []string{"--tools", "read,bash,mcp__"})},
		{"plan mode's list", func(p *Profile) {
			p.Mode = ModePlan
			p.Tools, _ = ToolsFor(ModePlan)
		}, join(withMode(ModePlan), tail, []string{"--tools", "read,bash,grep,find,ls,narvi_task,mcp__"})},
		{"build mode's list", func(p *Profile) {
			p.Tools, _ = ToolsFor(ModeBuild)
		}, join(head, tail, []string{"--tools", "read,bash,edit,write,grep,find,ls,narvi_task,mcp__"})},
		{"a sentinel fix's list", func(p *Profile) {
			p.Mode = ModeSentinelFix
			p.Tools, _ = ToolsFor(ModeSentinelFix)
		}, join(withMode(ModeSentinelFix), tail, []string{"--tools", "read,bash,edit,write,grep,find,ls,narvi_task,mcp__"})},
		{"an explore sub-agent's list in plan mode", func(p *Profile) {
			p.Mode = ModePlan
			p.Tools, _ = SubAgentTools(SubAgentExplore, ModePlan)
		}, join(withMode(ModePlan), tail, []string{"--tools", "read,grep,find,ls,mcp__"})},
		{"a general sub-agent's list in build mode", func(p *Profile) {
			p.Tools, _ = SubAgentTools(SubAgentGeneral, ModeBuild)
		}, join(head, tail, []string{"--tools", "read,bash,edit,write,grep,find,ls,mcp__"})},
		{"MCP servers: pi's MCP loaded by name, an entry per server", func(p *Profile) {
			p.Tools, _ = ToolsFor(ModeBuild)
			p.MCPServers = []string{"docs", "my-tools"}
		}, join(withMCP(head), tail, []string{"--tools", "read,bash,edit,write,grep,find,ls,narvi_task,mcp__docs__*,mcp__my_tools__*"})},
		{"MCP servers in a sentinel fix", func(p *Profile) {
			p.Mode = ModeSentinelFix
			p.Tools, _ = ToolsFor(ModeSentinelFix)
			p.MCPServers = []string{"docs"}
		}, join(withMCP(withMode(ModeSentinelFix)), tail, []string{"--tools", "read,bash,edit,write,grep,find,ls,narvi_task,mcp__docs__*"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testProfile()
			tt.edit(&p)
			got, err := Args(p)
			if err != nil {
				t.Fatalf("Args: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("Args =\n  %q\nwant\n  %q", got, tt.want)
			}
		})
	}
}

// forbiddenFlags are the flags decision 3 rules out, with their short
// forms: each would select a model, a key, a level, a theme, a template, a
// system prompt or another session, or trust the project.
var forbiddenFlags = []string{
	"--model", "--models", "--provider", "--api-key", "--thinking",
	"--approve", "-a", "--system-prompt", "--prompt-template", "--theme", "--use-theme",
	"--session", "--continue", "-c", "--resume", "-r", "--fork", "--no-session",
}

func TestArgs_NeverAForbiddenFlag(t *testing.T) {
	profiles := map[string]func(*Profile){
		"tools":    func(*Profile) {},
		"no tools": func(p *Profile) { p.Tools, p.NoTools = nil, true },
		"skills":   func(p *Profile) { p.Skills = []string{"/run/narvi/pi/skills/a/SKILL.md"} },
		"mcp":      func(p *Profile) { p.MCPServers = []string{"docs"} },
	}
	for name, edit := range profiles {
		t.Run(name, func(t *testing.T) {
			p := testProfile()
			edit(&p)
			got, err := Args(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, arg := range got {
				if slices.Contains(forbiddenFlags, arg) {
					t.Errorf("Args emits the forbidden flag %s", arg)
				}
			}
		})
	}
}

func TestArgs_Refuses(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Profile)
		want string
	}{
		{"a relative CLI path", func(p *Profile) { p.Layout.CLIPath = "cli.js" }, "CLI path"},
		{"a relative agent directory", func(p *Profile) { p.Layout.AgentDir = "agent" }, "agent directory"},
		{"an empty extension path", func(p *Profile) { p.Layout.ExtensionPath = "" }, "extension path"},
		{"a relative node path", func(p *Profile) { p.Layout.NodePath = "node" }, "node path"},
		{"a relative working directory", func(p *Profile) { p.WorkDir = "workspace" }, "working directory"},
		{"a session directory with ..", func(p *Profile) { p.SessionDir = "/home/x/../y" }, "session directory"},
		{"a relative instructions path", func(p *Profile) { p.InstructionsPath = "instructions.md" }, "instructions path"},
		{"an empty tool list", func(p *Profile) { p.Tools = nil }, "tool list is empty"},
		{"no tools with a list", func(p *Profile) { p.NoTools = true }, "no tools is asked for"},
		{"a +name entry", func(p *Profile) { p.Tools = []string{"+codemode"} }, "edits pi's default tools"},
		{"a -name entry", func(p *Profile) { p.Tools = []string{"read", "-write"} }, "edits pi's default tools"},
		{"an entry with a comma", func(p *Profile) { p.Tools = []string{"read,bash"} }, "list or a pattern"},
		{"an entry with a space", func(p *Profile) { p.Tools = []string{"read bash"} }, "list or a pattern"},
		{"an entry with a tab", func(p *Profile) { p.Tools = []string{"read\tbash"} }, "list or a pattern"},
		{"a pattern entry", func(p *Profile) { p.Tools = []string{"*"} }, "list or a pattern"},
		{"an empty entry", func(p *Profile) { p.Tools = []string{""} }, "entry is empty"},
		{"an empty session id", func(p *Profile) { p.SessionID = "" }, "session id"},
		{"a session id ending in a dot", func(p *Profile) { p.SessionID = "abc." }, "session id"},
		{"a session id with a slash", func(p *Profile) { p.SessionID = "a/b" }, "session id"},
		{"a skill directory", func(p *Profile) { p.Skills = []string{"/run/narvi/pi/skills/a"} }, "does not name a SKILL.md"},
		{"a relative skill", func(p *Profile) { p.Skills = []string{"skills/a/SKILL.md"} }, "skill path"},
		{"a skill under the working directory", func(p *Profile) { p.Skills = []string{"/workspace/.agents/skills/a/SKILL.md"} }, "under the working directory"},
		{"no mode", func(p *Profile) { p.Mode = "" }, "mode"},
		{"an unknown mode", func(p *Profile) { p.Mode = "review" }, "mode"},
		{"edit in plan mode", func(p *Profile) { p.Mode, p.Tools = ModePlan, []string{"read", "edit"} }, "not one mode plan allows"},
		{"write in plan mode", func(p *Profile) { p.Mode, p.Tools = ModePlan, []string{"write"} }, "not one mode plan allows"},
		{"a tool no mode lists", func(p *Profile) { p.Tools = []string{"read", "webfetch"} }, "not one mode build allows"},
		{"a skill given twice", func(p *Profile) {
			p.Skills = []string{"/run/narvi/pi/skills/a/SKILL.md", "/run/narvi/pi/skills/a/SKILL.md"}
		}, "given twice"},
		{"MCP servers in plan mode", func(p *Profile) {
			p.Mode = ModePlan
			p.Tools, _ = ToolsFor(ModePlan)
			p.MCPServers = []string{"docs"}
		}, "plan-mode process"},
		{"MCP servers with no tools", func(p *Profile) { p.Tools, p.NoTools, p.MCPServers = nil, true, []string{"docs"} }, "process with no tools"},
		{"an MCP server name no document holds", func(p *Profile) { p.MCPServers = []string{"Docs"} }, "not one a document may hold"},
		{"an MCP server name that is a pattern", func(p *Profile) { p.MCPServers = []string{"*"} }, "not one a document may hold"},
		{"an MCP server given twice as - and _", func(p *Profile) { p.MCPServers = []string{"a-b", "a_b"} }, "pi reads - and _ alike"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testProfile()
			tt.edit(&p)
			got, err := Args(p)
			if err == nil {
				t.Fatalf("Args = %q, want a refusal", got)
			}
			if !errors.Is(err, ErrInvalidProfile) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Args error = %v, want ErrInvalidProfile naming %q", err, tt.want)
			}
		})
	}
}

// TestArgs_SkillBesideTheWorkingDirectory: a sibling whose name only starts
// with the working directory's is not under it.
func TestArgs_SkillBesideTheWorkingDirectory(t *testing.T) {
	p := testProfile()
	p.Skills = []string{"/workspace-skills/a/SKILL.md"}
	if _, err := Args(p); err != nil {
		t.Errorf("Args refused a skill beside the working directory: %v", err)
	}
}

func testEnvironment() Environment {
	return Environment{
		Home:           SlotIn(ProcDir, 0).Home(),
		TmpDir:         SlotIn(ProcDir, 0).Tmp(),
		CommandEnvPath: CommandEnvPath,
		APIKeys: []APIKey{
			{Provider: ProviderOpenAI, Key: "sk-openai"},
			{Provider: ProviderAnthropic, Key: "sk-ant"},
			{Provider: ProviderGoogle, Key: "g-key"},
		},
	}
}

// TestEnv_ExactlyTheAllowlist: pi's environment is the allowlist and
// nothing else, whatever the sandbox agent's own environment holds.
func TestEnv_ExactlyTheAllowlist(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("https_proxy", "http://127.0.0.1:9")
	t.Setenv("NODE_EXTRA_CA_CERTS", "/tmp/ca.pem")
	t.Setenv("NODE_OPTIONS", "--require /tmp/x.js")
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "oauth")
	t.Setenv("NARVI_SESSION_CONFIG", "bearer")
	tests := []struct {
		name string
		keys []APIKey
		want []string
	}{
		{"three keys", testEnvironment().APIKeys, []string{
			"ANTHROPIC_API_KEY=sk-ant", "GEMINI_API_KEY=g-key", "OPENAI_API_KEY=sk-openai",
		}},
		{"one key", []APIKey{{Provider: ProviderAnthropic, Key: "sk-ant"}}, []string{"ANTHROPIC_API_KEY=sk-ant"}},
		{"an opened provider's key, under pi-ai's variable", []APIKey{{Provider: "huggingface", Key: "hf-key"}, {Provider: "minimax-cn", Key: "mm-key"}}, []string{
			"HF_TOKEN=hf-key", "MINIMAX_CN_API_KEY=mm-key",
		}},
		{"no key", nil, nil},
	}
	base := []string{
		"PATH=" + DefaultPath,
		"HOME=" + SlotIn(ProcDir, 0).Home(),
		"TMPDIR=" + SlotIn(ProcDir, 0).Tmp(),
		"LANG=C.UTF-8",
		"BASH_ENV=" + CommandEnvPath,
		"PI_OFFLINE=1",
		"PI_SKIP_VERSION_CHECK=1",
		"NODE_DISABLE_COMPILE_CACHE=1",
		"JITI_FS_CACHE=0",
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := testEnvironment()
			e.APIKeys = tt.keys
			got, err := Env(e)
			if err != nil {
				t.Fatal(err)
			}
			if want := slices.Concat(base, tt.want); !slices.Equal(got, want) {
				t.Errorf("Env =\n  %q\nwant\n  %q", got, want)
			}
		})
	}
}

func TestEnv_Refuses(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Environment)
		want string
	}{
		{"a relative home", func(e *Environment) { e.Home = "home" }, "home directory"},
		{"no temporary directory", func(e *Environment) { e.TmpDir = "" }, "temporary directory"},
		{"no command environment file", func(e *Environment) { e.CommandEnvPath = "" }, "command environment file"},
		{"an unknown provider", func(e *Environment) { e.APIKeys = []APIKey{{Provider: "openai-codex", Key: "k"}} }, "no key variable"},
		{"two keys for one provider", func(e *Environment) {
			e.APIKeys = []APIKey{{Provider: ProviderOpenAI, Key: "a"}, {Provider: ProviderOpenAI, Key: "b"}}
		}, "two keys"},
		{"an empty key", func(e *Environment) { e.APIKeys = []APIKey{{Provider: ProviderOpenAI}} }, "empty"},
		{"a key with a line break", func(e *Environment) { e.APIKeys = []APIKey{{Provider: ProviderOpenAI, Key: "a\nB=c"}} }, "line break"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := testEnvironment()
			tt.edit(&e)
			got, err := Env(e)
			if err == nil {
				t.Fatalf("Env = %q, want a refusal", got)
			}
			if !errors.Is(err, ErrInvalidProfile) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Env error = %v, want ErrInvalidProfile naming %q", err, tt.want)
			}
		})
	}
}

// TestKeyEnvNames: the one key table gives each provider pi takes a key
// for pi-ai's own variable, as pi's generated catalogue records it from
// pi-ai's findEnvKeys at the pinned version, so a variable pi-ai renames
// fails here; no two providers share one; it holds exactly the providers
// of the catalogue but openai-codex, whose credential is the ChatGPT
// link's auth file, never a variable; KeyEnvName reads it, and knows no
// provider the decision of 2026-12-18 leaves out; KeyEnvNames is every
// variable once, sorted: the names the commands pi runs have unset.
func TestKeyEnvNames(t *testing.T) {
	// readFirst is what pi-ai reads before a provider's key and Env never
	// sets: anthropic's bearer token and OAuth token.
	readFirst := map[string][]string{
		ProviderAnthropic: {"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN"},
	}
	owner := map[string]string{}
	for provider, name := range keyEnvNames {
		if other, taken := owner[name]; taken {
			t.Errorf("%s and %s share %s: pi's environment holds one key per variable", provider, other, name)
		}
		owner[name] = provider
	}
	catalogue := map[string]bool{}
	for _, p := range modelcatalog.PiCatalog().Providers {
		catalogue[p.ID] = true
		name, ok := KeyEnvName(p.ID)
		if p.ID == ProviderOpenAICodex {
			if ok {
				t.Errorf("KeyEnvName(%s) = %q, true; want none: its credential is the ChatGPT link's auth file", p.ID, name)
			}
			continue
		}
		keys := slices.DeleteFunc(slices.Clone(p.KeyEnvNames), func(n string) bool { return slices.Contains(readFirst[p.ID], n) })
		if len(keys) != 1 || !ok || name != keys[0] || name != keyEnvNames[p.ID] {
			t.Errorf("KeyEnvName(%s) = %q, %v; want pi-ai's variable, of %q", p.ID, name, ok, p.KeyEnvNames)
		}
	}
	for provider := range keyEnvNames {
		if !catalogue[provider] {
			t.Errorf("%s has a key variable and no model in pi's generated catalogue", provider)
		}
	}
	for _, provider := range []string{"", "Anthropic", "amazon-bedrock", "moonshotai-cn", "opencode", "ant-ling", "meta", "kimi-coding", "zai", "zai-coding-cn"} {
		if name, ok := KeyEnvName(provider); ok {
			t.Errorf("KeyEnvName(%q) = %q, true; want none", provider, name)
		}
	}
	names := slices.Sorted(maps.Values(keyEnvNames))
	if got := KeyEnvNames(); !slices.Equal(got, names) {
		t.Errorf("KeyEnvNames = %q, want %q", got, names)
	}
}

// TestRunPaths: everything the sandbox agent writes for pi is under RunDir,
// each slot under ProcDir, every slot's files under its own directory, and
// two slots share nothing.
func TestRunPaths(t *testing.T) {
	for _, p := range []string{InstructionsPath, CommandEnvPath, ProcDir, TemplateAuthPath} {
		if !cleanAbs(p) || !within(RunDir, p) || p == RunDir {
			t.Errorf("%s is not a clean path under %s", p, RunDir)
		}
	}
	a, b := SlotIn(ProcDir, 0), SlotIn(ProcDir, 1)
	if a.Dir != ProcDir+"/0" || b.Dir != ProcDir+"/1" {
		t.Errorf("slots 0 and 1 are %s and %s", a.Dir, b.Dir)
	}
	for _, s := range []Slot{a, b} {
		for _, p := range []string{s.AgentDir(), s.AuthDir(), s.AuthPath(), s.Home(), s.Tmp()} {
			if !cleanAbs(p) || !within(s.Dir, p) || p == s.Dir {
				t.Errorf("%s is not a clean path under its slot %s", p, s.Dir)
			}
			if other := map[string]Slot{a.Dir: b, b.Dir: a}[s.Dir]; within(other.Dir, p) {
				t.Errorf("%s lies under the other slot %s", p, other.Dir)
			}
		}
		if !within(s.AuthDir(), s.AuthPath()) {
			t.Errorf("AuthPath %s is not under AuthDir %s", s.AuthPath(), s.AuthDir())
		}
	}
}

// TestToolsFor: plan mode holds no edit or write tool; build mode and a
// sentinel fix hold pi's seven; every mode's primary holds narvi_task; an
// unknown mode holds nothing; every mode is valid and nothing else is.
func TestToolsFor(t *testing.T) {
	tests := []struct {
		mode Mode
		want []string
		ok   bool
	}{
		{ModePlan, []string{"read", "bash", "grep", "find", "ls", "narvi_task"}, true},
		{ModeBuild, []string{"read", "bash", "edit", "write", "grep", "find", "ls", "narvi_task"}, true},
		{ModeSentinelFix, []string{"read", "bash", "edit", "write", "grep", "find", "ls", "narvi_task"}, true},
		{"", nil, false},
		{"review", nil, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			got, ok := ToolsFor(tt.mode)
			if ok != tt.ok || !slices.Equal(got, tt.want) || tt.mode.Valid() != tt.ok {
				t.Fatalf("ToolsFor(%q) = %v, %v (Valid %v), want %v, %v", tt.mode, got, ok, tt.mode.Valid(), tt.want, tt.ok)
			}
			if slices.Contains(got, "mcp__") {
				t.Errorf("ToolsFor(%q) holds the mcp__ entry, which Args appends", tt.mode)
			}
			if tt.mode == ModePlan && (slices.Contains(got, "edit") || slices.Contains(got, "write")) {
				t.Errorf("plan mode's list %v holds an edit or write tool", got)
			}
			if ok {
				got[0] = "mutated"
				if again, _ := ToolsFor(tt.mode); again[0] == "mutated" {
					t.Errorf("ToolsFor(%q) returns its own slice", tt.mode)
				}
			}
		})
	}
}
