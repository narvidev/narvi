package piruntime

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/agentconfig"
)

func TestEscapeValue(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{"", ""},
		{"${HOME}", "$${HOME}"},
		{"$PATH", "$$PATH"},
		{"!whoami", "$!whoami"},
		{"a!b", "a$!b"},
		{"$$", "$$$$"},
		{"$!", "$$$!"},
		{"Bearer ab$!c", "Bearer ab$$$!c"},
	}
	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			if got := EscapeValue(tc.in); got != tc.want {
				t.Errorf("EscapeValue(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if back := unescapeLikePi(EscapeValue(tc.in)); back != tc.in {
				t.Errorf("pi would read EscapeValue(%q) as %q", tc.in, back)
			}
		})
	}
}

// unescapeLikePi reads v as pi's resolve-config-value.js reads a template
// with no variable in it: $$ is $, $! is !. EscapeValue's output never
// starts with ! and has no other $, so that is every rule that applies.
func unescapeLikePi(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '$' && i+1 < len(v) && (v[i+1] == '$' || v[i+1] == '!') {
			b.WriteByte(v[i+1])
			i++
			continue
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

func TestMCPToolEntry(t *testing.T) {
	long := strings.Repeat("a", agentconfig.MaxServerNameLength)
	tests := []struct{ server, want string }{
		{"docs", "mcp__docs__*"},
		{"my-tools", "mcp__my_tools__*"},
		{"a_b-c", "mcp__a_b_c__*"},
		// pi cuts a tool's name to 55 characters before its hash suffix,
		// so the entry is that prefix of the server's.
		{long, "mcp__" + long[:50] + "*"},
		{strings.Repeat("b", 48), "mcp__" + strings.Repeat("b", 48) + "__*"},
	}
	for _, tc := range tests {
		t.Run(tc.server, func(t *testing.T) {
			if got := MCPToolEntry(tc.server); got != tc.want {
				t.Errorf("MCPToolEntry(%q) = %q, want %q", tc.server, got, tc.want)
			}
		})
	}
}

func TestTakesMCP(t *testing.T) {
	general, explore := SubAgentGeneral, SubAgentExplore
	tests := []struct {
		name string
		mode Mode
		sub  *SubAgentType
		want bool
	}{
		{"build", ModeBuild, nil, true},
		{"sentinel fix", ModeSentinelFix, nil, true},
		{"plan", ModePlan, nil, false},
		{"a general sub-agent in build", ModeBuild, &general, true},
		{"a general sub-agent in a sentinel fix", ModeSentinelFix, &general, true},
		{"a general sub-agent in plan", ModePlan, &general, false},
		{"an explore sub-agent in build", ModeBuild, &explore, false},
		{"an unknown mode", Mode("review"), nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := TakesMCP(tc.mode, tc.sub); got != tc.want {
				t.Errorf("TakesMCP = %v, want %v", got, tc.want)
			}
		})
	}
}

// decodeMCP reads BuildMCP's file back.
func decodeMCP(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("mcp.json is not JSON: %v\n%s", err, data)
	}
	return doc
}

func TestBuildMCP(t *testing.T) {
	doc := agentconfig.Document{
		MCPServers: map[string]agentconfig.MCPServer{
			"docs": {
				URL:           "https://mcp.example.test/v1",
				Headers:       map[string]string{"X-Team": "core $1"},
				SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "DOCS_TOKEN", Prefix: "Bearer "}},
			},
			"gh": {
				Command:   "gh-mcp",
				Args:      []string{"--stdio", "${NOT_EXPANDED}"},
				Env:       map[string]string{"GH_HOST": "!gh.test", "HOME": "/srv/gh"},
				SecretEnv: map[string]agentconfig.SecretRef{"GITHUB_TOKEN": {Secret: "GH_PAT"}},
			},
			"plain": {Command: "plain-mcp"},
		},
		Instructions: []string{"not part of the MCP configuration"},
	}
	secrets := map[string]string{"DOCS_TOKEN": "d$oc", "GH_PAT": "ghp_!x", "UNUSED": "u"}
	got, unresolved, err := BuildMCP(MCPInput{Document: doc, Secrets: secrets, RuntimeHome: "/home/runtime"})
	if err != nil {
		t.Fatal(err)
	}
	if len(unresolved) != 0 {
		t.Fatalf("unresolved = %v, want none", unresolved)
	}
	if want := []string{"docs", "gh", "plain"}; !reflect.DeepEqual(got.Servers, want) {
		t.Errorf("Servers = %v, want %v", got.Servers, want)
	}
	file := decodeMCP(t, got.File)
	want := map[string]any{
		"autoEnableCodemode": false,
		"mcpServers": map[string]any{
			"docs": map[string]any{
				"url":      "https://mcp.example.test/v1",
				"headers":  map[string]any{"X-Team": "core $$1", "Authorization": "Bearer d$$oc"},
				"exposure": "direct",
			},
			"gh": map[string]any{
				"command": "gh-mcp",
				"args":    []any{"--stdio", "${NOT_EXPANDED}"},
				"env": map[string]any{
					"HOME": "/srv/gh", "ANTHROPIC_API_KEY": "", "GEMINI_API_KEY": "", "OPENAI_API_KEY": "",
					"GH_HOST": "$!gh.test", "GITHUB_TOKEN": "ghp_$!x",
				},
				"exposure": "direct",
			},
			"plain": map[string]any{
				"command":  "plain-mcp",
				"env":      map[string]any{"HOME": "/home/runtime", "ANTHROPIC_API_KEY": "", "GEMINI_API_KEY": "", "OPENAI_API_KEY": ""},
				"exposure": "direct",
			},
		},
	}
	if !reflect.DeepEqual(file, want) {
		t.Errorf("mcp.json =\n%s\nwant\n%#v", got.File, want)
	}
	if strings.Contains(string(got.File), "UNUSED") || strings.Contains(string(got.File), "\"u\"") {
		t.Errorf("mcp.json holds a secret no server names:\n%s", got.File)
	}
	if !strings.HasSuffix(string(got.File), "\n") {
		t.Error("mcp.json does not end with a line break")
	}
}

// TestBuildMCP_EveryProviderKeyEmptied: each variable pi may hold a
// provider key in is set empty for a command server, so the server never
// inherits pi's key, and a url server's configuration names none.
func TestBuildMCP_EveryProviderKeyEmptied(t *testing.T) {
	doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"c": {Command: "c"}, "u": {URL: "https://h.test"}}}
	got, _, err := BuildMCP(MCPInput{Document: doc, RuntimeHome: "/home/runtime"})
	if err != nil {
		t.Fatal(err)
	}
	servers := decodeMCP(t, got.File)["mcpServers"].(map[string]any)
	env := servers["c"].(map[string]any)["env"].(map[string]any)
	for _, name := range KeyEnvNames() {
		if v, ok := env[name]; !ok || v != "" {
			t.Errorf("the command server's %s = %v (set %v), want empty", name, v, ok)
		}
	}
	if _, ok := servers["u"].(map[string]any)["env"]; ok {
		t.Error("a url server has an env")
	}
}

func TestBuildMCP_Unresolved(t *testing.T) {
	doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
		"a-missing-env":    {Command: "a", SecretEnv: map[string]agentconfig.SecretRef{"T": {Secret: "MISSING"}}},
		"b-missing-header": {URL: "https://h.test", SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "ALSO_MISSING", Prefix: "Bearer "}}},
		"c-nul-env":        {Command: "c", SecretEnv: map[string]agentconfig.SecretRef{"T": {Secret: "WITH_NUL"}}},
		"d-newline-header": {URL: "https://h.test", SecretHeaders: map[string]agentconfig.SecretRef{"X": {Secret: "MULTILINE"}}},
		"e-newline-env":    {Command: "e", SecretEnv: map[string]agentconfig.SecretRef{"PEM": {Secret: "MULTILINE"}}},
		"f-kept":           {Command: "f"},
	}}
	secrets := map[string]string{"WITH_NUL": "a\x00b", "MULTILINE": "line one\nline two"}
	got, unresolved, err := BuildMCP(MCPInput{Document: doc, Secrets: secrets, RuntimeHome: "/home/runtime"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"e-newline-env", "f-kept"}; !reflect.DeepEqual(got.Servers, want) {
		t.Errorf("Servers = %v, want %v: a multi-line secret is an environment variable's value", got.Servers, want)
	}
	want := []Unresolved{
		{Server: "a-missing-env", Value: "env T", Secret: "MISSING", Why: "this session does not have"},
		{Server: "b-missing-header", Value: "header Authorization", Secret: "ALSO_MISSING", Why: "this session does not have"},
		{Server: "c-nul-env", Value: "env T", Secret: "WITH_NUL", Why: "holds a NUL character, not allowed in an environment variable"},
		{Server: "d-newline-header", Value: "header X", Secret: "MULTILINE", Why: "holds a NUL character or a line break, not allowed in a header"},
	}
	if !reflect.DeepEqual(unresolved, want) {
		t.Errorf("unresolved =\n%#v\nwant\n%#v", unresolved, want)
	}
	for _, u := range unresolved {
		if w := u.Warning(); !strings.Contains(w, `"`+u.Server+`"`) || !strings.Contains(w, u.Value) || !strings.Contains(w, u.Secret) {
			t.Errorf("Warning() = %q, want the server, the value and the secret named", w)
		}
	}
	for _, s := range []string{"a\x00b", "line one"} {
		for _, u := range unresolved {
			if strings.Contains(u.Warning(), s) {
				t.Errorf("Warning() = %q holds a secret's value", u.Warning())
			}
		}
	}
}

func TestBuildMCP_NoServer(t *testing.T) {
	tests := []struct {
		name    string
		doc     agentconfig.Document
		secrets map[string]string
	}{
		{"an empty document", agentconfig.Document{}, nil},
		{"instructions alone", agentconfig.Document{Instructions: []string{"be brief"}}, nil},
		{"every server unresolved", agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
			"a": {Command: "a", SecretEnv: map[string]agentconfig.SecretRef{"T": {Secret: "MISSING"}}},
		}}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := BuildMCP(MCPInput{Document: tc.doc, Secrets: tc.secrets, RuntimeHome: "/home/runtime"})
			if err != nil {
				t.Fatal(err)
			}
			if got.File != nil || got.Servers != nil {
				t.Errorf("BuildMCP = %+v, want the zero MCP", got)
			}
		})
	}
}

func TestBuildMCP_RefusesARuntimeHomeNotCleanAndAbsolute(t *testing.T) {
	for _, home := range []string{"", "home/runtime", "/home/../runtime", "/home/runtime/"} {
		t.Run(home, func(t *testing.T) {
			if _, _, err := BuildMCP(MCPInput{RuntimeHome: home}); !errors.Is(err, ErrMCP) {
				t.Errorf("BuildMCP(home %q) = %v, want ErrMCP", home, err)
			}
		})
	}
}

// TestMCP_Redact: every sandbox secret value a kept server is given is
// hidden behind its name, the longest first so a value holding another is
// hidden whole; a secret no kept server is given, a left-out server's
// included, and a literal are not, as they are not in mcp.json.
func TestMCP_Redact(t *testing.T) {
	doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
		"cmd": {Command: "/bin/srv", SecretEnv: map[string]agentconfig.SecretRef{"TOKEN": {Secret: "LONG", Prefix: "x="}}},
		"web": {
			URL:           "https://mcp.example.com",
			Headers:       map[string]string{"X-Literal": "plain-literal"},
			SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "SHORT", Prefix: "Bearer "}},
		},
		"gone": {URL: "https://other.example.com", SecretHeaders: map[string]agentconfig.SecretRef{"X-Key": {Secret: "ABSENT_FOR_GONE"}}},
	}}
	secrets := map[string]string{"LONG": "tok-tok-long", "SHORT": "tok", "UNUSED": "never-given", "EMPTY": ""}
	// gone's secret is missing, so gone is left out.
	m, unresolved, err := BuildMCP(MCPInput{Document: doc, Secrets: secrets, RuntimeHome: "/home/runtime"})
	if err != nil || len(unresolved) != 1 {
		t.Fatalf("BuildMCP = %v, %v; want gone alone left out", unresolved, err)
	}
	tests := []struct{ in, want string }{
		{"cmd: failed: key tok-tok-long refused", "cmd: failed: key [secret LONG] refused"},
		{"web: failed: 401 for Bearer tok", "web: failed: 401 for Bearer [secret SHORT]"},
		{"never-given plain-literal", "never-given plain-literal"},
		{"", ""},
	}
	for _, tc := range tests {
		if got := m.Redact(tc.in); got != tc.want {
			t.Errorf("Redact(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := (MCP{}).Redact("tok-tok-long"); got != "tok-tok-long" {
		t.Errorf("the zero MCP's Redact changed %q to %q", "tok-tok-long", got)
	}
}
