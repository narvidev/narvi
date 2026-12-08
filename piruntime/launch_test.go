package piruntime

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func testProfile() Profile {
	return Profile{
		Layout:           ImageLayout(),
		WorkDir:          "/workspace",
		SessionDir:       "/home/runtime/pi-sessions",
		SessionID:        "s-1.a_b",
		InstructionsPath: InstructionsPath,
		Tools:            []string{"read", "bash"},
	}
}

// TestArgs_Golden pins the closed profile's argv, flag for flag, for a tool
// list, no tools, and two skills.
func TestArgs_Golden(t *testing.T) {
	head := []string{
		CLIPath,
		"--mode", "rpc",
		"--offline",
		"--no-approve",
		"--no-extensions",
		"--extension", ExtensionPath,
		"--no-mcp",
		"--no-skills",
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
		{"a skill given twice", func(p *Profile) {
			p.Skills = []string{"/run/narvi/pi/skills/a/SKILL.md", "/run/narvi/pi/skills/a/SKILL.md"}
		}, "given twice"},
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
		Home:           HomePath,
		TmpDir:         TmpPath,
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
		{"no key", nil, nil},
	}
	base := []string{
		"PATH=" + DefaultPath,
		"HOME=" + HomePath,
		"TMPDIR=" + TmpPath,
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

func TestKeyEnvNames(t *testing.T) {
	want := []string{"ANTHROPIC_API_KEY", "GEMINI_API_KEY", "OPENAI_API_KEY"}
	if got := KeyEnvNames(); !slices.Equal(got, want) {
		t.Errorf("KeyEnvNames = %q, want %q", got, want)
	}
}

// TestRunPaths: everything the sandbox agent writes for pi is under RunDir,
// and the auth file under the one directory the runtime's user owns.
func TestRunPaths(t *testing.T) {
	for _, p := range []string{InstructionsPath, CommandEnvPath, AuthDir, HomePath, TmpPath} {
		if !cleanAbs(p) || !within(RunDir, p) || p == RunDir {
			t.Errorf("%s is not a clean path under %s", p, RunDir)
		}
	}
	if !within(AuthDir, AuthPath) || AuthPath == AuthDir {
		t.Errorf("AuthPath %s is not under AuthDir %s", AuthPath, AuthDir)
	}
}
