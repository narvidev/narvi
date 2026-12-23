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

// commandServerEnv is a command server's env in mcp.json: BASH_ENV and
// every provider key variable empty (KeyEnvNames, held to pi-ai's by
// TestKeyEnvNames), then own.
func commandServerEnv(own map[string]string) map[string]any {
	env := map[string]any{"BASH_ENV": ""}
	for _, name := range KeyEnvNames() {
		env[name] = ""
	}
	for name, value := range own {
		env[name] = value
	}
	return env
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
			"plain":  {Command: "plain-mcp"},
			"script": {Command: "script-mcp", Env: map[string]string{"BASH_ENV": "/srv/script-env.sh"}},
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
	if want := []string{"docs", "gh", "plain", "script"}; !reflect.DeepEqual(got.Servers, want) {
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
				"env": commandServerEnv(map[string]string{
					"HOME": "/srv/gh", "GH_HOST": "$!gh.test", "GITHUB_TOKEN": "ghp_$!x",
				}),
				"exposure": "direct",
			},
			"plain": map[string]any{
				"command":  "plain-mcp",
				"env":      commandServerEnv(map[string]string{"HOME": "/home/runtime"}),
				"exposure": "direct",
			},
			"script": map[string]any{
				"command":  "script-mcp",
				"env":      commandServerEnv(map[string]string{"HOME": "/home/runtime", "BASH_ENV": "/srv/script-env.sh"}),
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

// TestBuildMCP_ProviderKeyTheDocumentGives: a command server gets the
// provider key its document names, by a sandbox secret (one of the same
// name included) or as a literal, under every variable pi may hold a key
// in; every other such variable stays empty.
func TestBuildMCP_ProviderKeyTheDocumentGives(t *testing.T) {
	for _, name := range KeyEnvNames() {
		for _, tc := range []struct {
			form    string
			server  agentconfig.MCPServer
			secrets map[string]string
		}{
			{"a secret", agentconfig.MCPServer{Command: "c", SecretEnv: map[string]agentconfig.SecretRef{name: {Secret: "SERVER_KEY"}}}, map[string]string{"SERVER_KEY": "its-own"}},
			{"a secret of the same name", agentconfig.MCPServer{Command: "c", SecretEnv: map[string]agentconfig.SecretRef{name: {Secret: name}}}, map[string]string{name: "its-own"}},
			{"a literal", agentconfig.MCPServer{Command: "c", Env: map[string]string{name: "its-own"}}, nil},
		} {
			t.Run(name+" from "+tc.form, func(t *testing.T) {
				doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"c": tc.server}}
				got, unresolved, err := BuildMCP(MCPInput{Document: doc, Secrets: tc.secrets, RuntimeHome: "/home/runtime"})
				if err != nil || len(unresolved) != 0 {
					t.Fatalf("BuildMCP: unresolved %v, error %v", unresolved, err)
				}
				env := decodeMCP(t, got.File)["mcpServers"].(map[string]any)["c"].(map[string]any)["env"]
				if want := commandServerEnv(map[string]string{"HOME": "/home/runtime", name: "its-own"}); !reflect.DeepEqual(env, want) {
					t.Errorf("env = %v, want %v", env, want)
				}
			})
		}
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
		// Named before the names were reserved: no session is given them.
		"g-provider-key-header": {URL: "https://h.test", SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "MISTRAL_API_KEY"}}},
		"h-provider-key-env":    {Command: "h", SecretEnv: map[string]agentconfig.SecretRef{"T": {Secret: "HF_TOKEN"}}},
		"i-reserved-env":        {Command: "i", SecretEnv: map[string]agentconfig.SecretRef{"T": {Secret: "NARVI_TOKEN"}}},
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
		{Server: "g-provider-key-header", Value: "header Authorization", Secret: "MISTRAL_API_KEY", Why: "no session is given: the name is reserved for the key of provider mistral, so store the value under another name and name that one"},
		{Server: "h-provider-key-env", Value: "env T", Secret: "HF_TOKEN", Why: "no session is given: the name is reserved for the key of provider huggingface, so store the value under another name and name that one"},
		{Server: "i-reserved-env", Value: "env T", Secret: "NARVI_TOKEN", Why: "no session is given: the name is reserved, so store the value under another name and name that one"},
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
