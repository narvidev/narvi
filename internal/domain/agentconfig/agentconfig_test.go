package agentconfig_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/agentconfig"
	"github.com/narvidev/narvi/internal/domain/providercredential"
)

func TestParse_Accepts(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want agentconfig.Document
	}{
		{"an empty document", `{}`, agentconfig.Document{}},
		{"surrounding whitespace", " \n{}\t", agentconfig.Document{}},
		{
			"a command server",
			`{"mcpServers":{"docs-search":{"command":"/usr/local/bin/docs-mcp","args":["--stdio","--root","/srv/docs"],"env":{"DOCS_INDEX":"main","_TRACE":"0"}}}}`,
			agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
				"docs-search": {Command: "/usr/local/bin/docs-mcp", Args: []string{"--stdio", "--root", "/srv/docs"}, Env: map[string]string{"DOCS_INDEX": "main", "_TRACE": "0"}},
			}},
		},
		{
			"a url server",
			`{"mcpServers":{"tracker":{"url":"https://mcp.example.test/v1","headers":{"X-Team":"core"}}}}`,
			agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
				"tracker": {URL: "https://mcp.example.test/v1", Headers: map[string]string{"X-Team": "core"}},
			}},
		},
		{"a loopback http url", `{"mcpServers":{"local":{"url":"http://127.0.0.1:8080/mcp"}}}`, agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"local": {URL: "http://127.0.0.1:8080/mcp"}}}},
		{
			"instructions with line breaks and tabs",
			`{"instructions":["Run make test before a commit.\r\n\tNever push to main.","Answer in English."]}`,
			agentconfig.Document{Instructions: []string{"Run make test before a commit.\r\n\tNever push to main.", "Answer in English."}},
		},
		{
			"values kept literal",
			`{"mcpServers":{"s":{"command":"srv","args":["{env:TOKEN}","${HOME}","!whoami"]}}}`,
			agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"s": {Command: "srv", Args: []string{"{env:TOKEN}", "${HOME}", "!whoami"}}}},
		},
		{"an empty mcpServers", `{"mcpServers":{}}`, agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{}}},
		{
			"a command server's secret env",
			`{"mcpServers":{"gh":{"command":"gh-mcp","env":{"GH_HOST":"github.test"},"secretEnv":{"GITHUB_TOKEN":{"secret":"GH_PAT"},"WRAPPED":{"secret":"RAW_KEY","prefix":"key="}}}}}`,
			agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
				"gh": {Command: "gh-mcp", Env: map[string]string{"GH_HOST": "github.test"}, SecretEnv: map[string]agentconfig.SecretRef{
					"GITHUB_TOKEN": {Secret: "GH_PAT"},
					"WRAPPED":      {Secret: "RAW_KEY", Prefix: "key="},
				}},
			}},
		},
		{
			"a url server's secret header",
			`{"mcpServers":{"docs":{"url":"https://mcp.example.test","headers":{"X-Team":"core"},"secretHeaders":{"Authorization":{"secret":"DOCS_TOKEN","prefix":"Bearer "}}}}}`,
			agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
				"docs": {URL: "https://mcp.example.test", Headers: map[string]string{"X-Team": "core"}, SecretHeaders: map[string]agentconfig.SecretRef{
					"Authorization": {Secret: "DOCS_TOKEN", Prefix: "Bearer "},
				}},
			}},
		},
		{"an empty argument", `{"mcpServers":{"s":{"command":"srv","args":[""]}}}`, agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"s": {Command: "srv", Args: []string{""}}}}},
		{
			"a ~ past a value's start",
			`{"mcpServers":{"s":{"command":"/opt/a~b","args":["a~","--home=~/x"]}}}`,
			agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"s": {Command: "/opt/a~b", Args: []string{"a~", "--home=~/x"}}}},
		},
		{
			"secret headers over https and loopback http",
			`{"mcpServers":{"a":{"url":"http://127.0.0.1:8080","secretHeaders":{"X":{"secret":"T"}}},"b":{"url":"http://[::1]/mcp","secretHeaders":{"X":{"secret":"T"}}},"c":{"url":"http://LocalHost:9/","secretHeaders":{"X":{"secret":"T"}}},"d":{"url":"https://mcp.example.test","secretHeaders":{"X":{"secret":"T"}}},"e":{"url":"http://mcp.example.test","headers":{"X":"not a secret"}}}}`,
			agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
				"a": {URL: "http://127.0.0.1:8080", SecretHeaders: map[string]agentconfig.SecretRef{"X": {Secret: "T"}}},
				"b": {URL: "http://[::1]/mcp", SecretHeaders: map[string]agentconfig.SecretRef{"X": {Secret: "T"}}},
				"c": {URL: "http://LocalHost:9/", SecretHeaders: map[string]agentconfig.SecretRef{"X": {Secret: "T"}}},
				"d": {URL: "https://mcp.example.test", SecretHeaders: map[string]agentconfig.SecretRef{"X": {Secret: "T"}}},
				"e": {URL: "http://mcp.example.test", Headers: map[string]string{"X": "not a secret"}},
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := agentconfig.Parse([]byte(tc.raw))
			if err != nil {
				t.Fatalf("Parse(%s) error = %v, want none", tc.raw, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Parse(%s) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParse_Refuses(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	many := func(n int, item string) string {
		items := make([]string, n)
		for i := range items {
			items[i] = item
		}
		return strings.Join(items, ",")
	}
	pairs := func(n int, value string) string {
		entries := make([]string, n)
		for i := range entries {
			entries[i] = `"V` + strings.Repeat("X", i) + `":` + value
		}
		return strings.Join(entries, ",")
	}
	servers := func(n int) string {
		entries := make([]string, n)
		for i := range entries {
			entries[i] = `"s` + strings.Repeat("x", i) + `":{"command":"srv"}`
		}
		return `{"mcpServers":{` + strings.Join(entries, ",") + `}}`
	}
	// The one refusal a stored document escapes (ParseStored).
	const reservedName = "a secret named in Narvi's namespace"
	tests := []struct {
		name      string
		raw       string
		wantWhere string
		wantWhy   string
	}{
		// The closed shape: any other key, at any level, is refused.
		{"an unknown top-level key", `{"mcpServers":{},"agent":{"build":{}}}`, "", `unknown key "agent"`},
		{"an OpenCode setting", `{"permission":{"edit":"allow"}}`, "", `unknown key "permission"`},
		{"a key differing only in case", `{"McpServers":{}}`, "", `unknown key "McpServers"`},
		{"an unknown server key", `{"mcpServers":{"s":{"command":"srv","cwd":"/tmp"}}}`, "mcpServers.s", `unknown key "cwd"`},
		{"a runtime-only server key", `{"mcpServers":{"s":{"url":"https://h.test","oauth":{}}}}`, "mcpServers.s", `unknown key "oauth"`},

		// What the document and its members are.
		{"not JSON", `{"mcpServers":`, "", "the document is a JSON object"},
		{"an array", `[]`, "", "the document is a JSON object"},
		{"null", `null`, "", "the document is a JSON object"},
		{"an empty body", ``, "", "the document is a JSON object"},
		{"mcpServers null", `{"mcpServers":null}`, "mcpServers", "is a JSON object"},
		{"mcpServers an array", `{"mcpServers":[]}`, "mcpServers", "is a JSON object"},
		{"a server null", `{"mcpServers":{"s":null}}`, "mcpServers.s", "is a JSON object"},
		{"instructions a string", `{"instructions":"be brief"}`, "instructions", "is a JSON array"},
		{"instructions null", `{"instructions":null}`, "instructions", "is a JSON array"},
		{"an instruction not a string", `{"instructions":[3]}`, "instructions[0]", "is a string"},
		{"an empty instruction", `{"instructions":["  \n"]}`, "instructions[0]", "is empty"},
		{"an instruction with a control character", `{"instructions":["a\u0007b"]}`, "instructions[0]", "control character"},

		// A server is a command or a url.
		{"both command and url", `{"mcpServers":{"s":{"command":"srv","url":"https://h.test"}}}`, "mcpServers.s", "not both"},
		{"neither command nor url", `{"mcpServers":{"s":{"args":["x"]}}}`, "mcpServers.s", "names its command or its url"},
		{"headers on a command server", `{"mcpServers":{"s":{"command":"srv","headers":{"A":"b"}}}}`, "mcpServers.s.headers", "a command server takes args, env and secretEnv only"},
		{"secret headers on a command server", `{"mcpServers":{"s":{"command":"srv","secretHeaders":{"A":{"secret":"B"}}}}}`, "mcpServers.s.secretHeaders", "a command server takes args, env and secretEnv only"},
		{"env on a url server", `{"mcpServers":{"s":{"url":"https://h.test","env":{"A":"b"}}}}`, "mcpServers.s.env", "a url server takes headers and secretHeaders only"},
		{"secret env on a url server", `{"mcpServers":{"s":{"url":"https://h.test","secretEnv":{"A":{"secret":"B"}}}}}`, "mcpServers.s.secretEnv", "a url server takes headers and secretHeaders only"},
		{"args on a url server", `{"mcpServers":{"s":{"url":"https://h.test","args":[]}}}`, "mcpServers.s.args", "a url server takes headers and secretHeaders only"},

		// Names.
		{"an uppercase name", `{"mcpServers":{"Docs":{"command":"srv"}}}`, "mcpServers.Docs", "lowercase letters and digits"},
		{"a name with a dot", `{"mcpServers":{"a.b":{"command":"srv"}}}`, "mcpServers.a.b", "lowercase letters and digits"},
		{"a doubled separator", `{"mcpServers":{"a__b":{"command":"srv"}}}`, "mcpServers.a__b", "lowercase letters and digits"},
		{"a trailing separator", `{"mcpServers":{"a-":{"command":"srv"}}}`, "mcpServers.a-", "lowercase letters and digits"},
		{"an empty name", `{"mcpServers":{"":{"command":"srv"}}}`, "mcpServers.", "lowercase letters and digits"},
		{"a name too long", `{"mcpServers":{"` + long(agentconfig.MaxServerNameLength+1) + `":{"command":"srv"}}}`, "mcpServers." + long(agentconfig.MaxServerNameLength+1), "at most 64"},
		{"two names differing in - and _", `{"mcpServers":{"a-b":{"command":"srv"},"a_b":{"command":"srv"}}}`, "mcpServers.a_b", `names the same server as "a-b"`},

		// A command server.
		{"an empty command", `{"mcpServers":{"s":{"command":""}}}`, "mcpServers.s.command", "is empty"},
		{"a command line", `{"mcpServers":{"s":{"command":"npx -y docs-mcp"}}}`, "mcpServers.s.command", "never a command line"},
		{"a command not a string", `{"mcpServers":{"s":{"command":["srv"]}}}`, "mcpServers.s.command", "is a string"},
		{"args not an array", `{"mcpServers":{"s":{"command":"srv","args":"--stdio"}}}`, "mcpServers.s.args", "is a JSON array"},
		{"an argument not a string", `{"mcpServers":{"s":{"command":"srv","args":[1]}}}`, "mcpServers.s.args[0]", "is a string"},
		{"an argument null", `{"mcpServers":{"s":{"command":"srv","args":[null]}}}`, "mcpServers.s.args[0]", "is a string"},
		{"an argument with a line break", `{"mcpServers":{"s":{"command":"srv","args":["a\nb"]}}}`, "mcpServers.s.args[0]", "line break"},
		{"a command starting with ~/", `{"mcpServers":{"s":{"command":"~/.local/bin/srv"}}}`, "mcpServers.s.command", "starts with ~"},
		{"a command that is ~", `{"mcpServers":{"s":{"command":"~"}}}`, "mcpServers.s.command", "starts with ~"},
		{"a command starting with ~user", `{"mcpServers":{"s":{"command":"~ops/bin/srv"}}}`, "mcpServers.s.command", "starts with ~"},
		{"an argument starting with ~/", `{"mcpServers":{"s":{"command":"srv","args":["--root","~/docs"]}}}`, "mcpServers.s.args[1]", "starts with ~"},
		{"an argument that is ~", `{"mcpServers":{"s":{"command":"srv","args":["~"]}}}`, "mcpServers.s.args[0]", "starts with ~"},
		{"too many arguments", `{"mcpServers":{"s":{"command":"srv","args":[` + many(agentconfig.MaxArgs+1, `"a"`) + `]}}}`, "mcpServers.s.args", "over the 64"},
		{"an env name with a dash", `{"mcpServers":{"s":{"command":"srv","env":{"A-B":"c"}}}}`, "mcpServers.s.env.A-B", "an env name"},
		{"an env name starting with a digit", `{"mcpServers":{"s":{"command":"srv","env":{"1A":"c"}}}}`, "mcpServers.s.env.1A", "an env name"},
		{"an env value not a string", `{"mcpServers":{"s":{"command":"srv","env":{"A":1}}}}`, "mcpServers.s.env.A", "is a string"},

		// A url server.
		{"a url without a scheme", `{"mcpServers":{"s":{"url":"mcp.example.test"}}}`, "mcpServers.s.url", "absolute http or https"},
		{"another scheme", `{"mcpServers":{"s":{"url":"ws://mcp.example.test"}}}`, "mcpServers.s.url", "absolute http or https"},
		{"no host", `{"mcpServers":{"s":{"url":"https:///v1"}}}`, "mcpServers.s.url", "absolute http or https"},
		{"credentials in the url", `{"mcpServers":{"s":{"url":"https://user:pass@mcp.example.test"}}}`, "mcpServers.s.url", "carries no credentials"},
		{"a header name with a space", `{"mcpServers":{"s":{"url":"https://h.test","headers":{"X Team":"a"}}}}`, "mcpServers.s.headers.X Team", "an HTTP token"},
		{"a header value with a line break", `{"mcpServers":{"s":{"url":"https://h.test","headers":{"X":"a\r\nInjected: b"}}}}`, "mcpServers.s.headers.X", "line break"},
		{"a secret header over http", `{"mcpServers":{"s":{"url":"http://mcp.example.test","secretHeaders":{"Authorization":{"secret":"T","prefix":"Bearer "}}}}}`, "mcpServers.s.secretHeaders", "in clear"},
		{"a secret header over http to a private address", `{"mcpServers":{"s":{"url":"http://10.0.0.7:8080","secretHeaders":{"X":{"secret":"T"}}}}}`, "mcpServers.s.secretHeaders", "in clear"},
		{"a secret header over http to a localhost subdomain", `{"mcpServers":{"s":{"url":"http://localhost.example.test","secretHeaders":{"X":{"secret":"T"}}}}}`, "mcpServers.s.secretHeaders", "in clear"},

		// A secret reference names a sandbox secret, and a value is
		// literal or a secret's, never both.
		{"secret env not an object", `{"mcpServers":{"s":{"command":"srv","secretEnv":["A"]}}}`, "mcpServers.s.secretEnv", "is a JSON object"},
		{"a secret reference as a string", `{"mcpServers":{"s":{"command":"srv","secretEnv":{"A":"B"}}}}`, "mcpServers.s.secretEnv.A", "is a JSON object"},
		{"a secret reference naming no secret", `{"mcpServers":{"s":{"command":"srv","secretEnv":{"A":{"prefix":"x"}}}}}`, "mcpServers.s.secretEnv.A", "names its secret"},
		{"a secret reference with another key", `{"mcpServers":{"s":{"command":"srv","secretEnv":{"A":{"secret":"B","value":"c"}}}}}`, "mcpServers.s.secretEnv.A", `unknown key "value"`},
		{"a secret named in lowercase", `{"mcpServers":{"s":{"command":"srv","secretEnv":{"A":{"secret":"gh_pat"}}}}}`, "mcpServers.s.secretEnv.A.secret", "not a sandbox secret's name"},
		{reservedName, `{"mcpServers":{"s":{"command":"srv","secretEnv":{"A":{"secret":"NARVI_TOKEN"}}}}}`, "mcpServers.s.secretEnv.A.secret", "not a sandbox secret's name"},
		{"a secret not a string", `{"mcpServers":{"s":{"command":"srv","secretEnv":{"A":{"secret":1}}}}}`, "mcpServers.s.secretEnv.A.secret", "is a string"},
		{"a prefix with a line break", `{"mcpServers":{"s":{"url":"https://h.test","secretHeaders":{"A":{"secret":"B","prefix":"x\r\nInjected: y"}}}}}`, "mcpServers.s.secretHeaders.A.prefix", "line break"},
		{"a secret env name with a dash", `{"mcpServers":{"s":{"command":"srv","secretEnv":{"A-B":{"secret":"C"}}}}}`, "mcpServers.s.secretEnv.A-B", "an env name"},
		{"a secret header name with a space", `{"mcpServers":{"s":{"url":"https://h.test","secretHeaders":{"X Y":{"secret":"C"}}}}}`, "mcpServers.s.secretHeaders.X Y", "an HTTP token"},
		{"a variable both literal and a secret's", `{"mcpServers":{"s":{"command":"srv","env":{"TOKEN":"x"},"secretEnv":{"TOKEN":{"secret":"T"}}}}}`, "mcpServers.s.secretEnv.TOKEN", "literal or a secret's, not both"},
		{"a header both literal and a secret's, in another case", `{"mcpServers":{"s":{"url":"https://h.test","headers":{"authorization":"x"},"secretHeaders":{"Authorization":{"secret":"T"}}}}}`, "mcpServers.s.secretHeaders.Authorization", "literal or a secret's, not both"},
		{"too many secret env entries", `{"mcpServers":{"s":{"command":"srv","secretEnv":{` + pairs(agentconfig.MaxPairs+1, `{"secret":"T"}`) + `}}}}`, "mcpServers.s.secretEnv", "over the 64"},

		// Bounds.
		{"too many servers", servers(agentconfig.MaxServers + 1), "mcpServers", "over the 32"},
		{"too many instructions", `{"instructions":[` + many(agentconfig.MaxInstructions+1, `"a"`) + `]}`, "instructions", "over the 32"},
		{"an instruction too long", `{"instructions":["` + long(agentconfig.MaxInstructionBytes+1) + `"]}`, "instructions[0]", "over the 65536"},
		{"a value too long", `{"mcpServers":{"s":{"command":"` + long(agentconfig.MaxValueBytes+1) + `"}}}`, "mcpServers.s.command", "over the 4096"},
		{"a document too large", `{"instructions":["` + long(agentconfig.MaxDocumentBytes) + `"]}`, "", "over the 262144"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := agentconfig.Parse([]byte(tc.raw))
			var refusal *agentconfig.Error
			if !errors.As(err, &refusal) {
				t.Fatalf("Parse error = %v, want an *agentconfig.Error", err)
			}
			if refusal.Where != tc.wantWhere || !strings.Contains(refusal.Why, tc.wantWhy) {
				t.Errorf("Parse refusal = {Where: %q, Why: %q}, want Where %q and Why containing %q", refusal.Where, refusal.Why, tc.wantWhere, tc.wantWhy)
			}
			_, stored := agentconfig.ParseStored([]byte(tc.raw))
			if tc.name == reservedName {
				if stored != nil {
					t.Errorf("ParseStored error = %v, want a name reserved since the write accepted", stored)
				}
			} else if stored == nil || stored.Error() != err.Error() {
				t.Errorf("ParseStored error = %v, want Parse's: %v", stored, err)
			}
		})
	}
}

// TestParseStored_KeyVariableReservedSince: a document stored while a
// provider's key variable was an ordinary secret name reads whole after the
// provider joins the credential table, for every variable of the table,
// though a write naming one is refused.
func TestParseStored_KeyVariableReservedSince(t *testing.T) {
	names := providercredential.AllEnvVarNames()
	if !slices.Contains(names, "MISTRAL_API_KEY") {
		t.Fatalf("the credential table's variables = %v, want MISTRAL_API_KEY among them", names)
	}
	for _, name := range names {
		raw := []byte(`{"mcpServers":{"other":{"command":"srv"},"s":{"url":"https://h.test","secretHeaders":{"Authorization":{"secret":"` + name + `","prefix":"Bearer "}}}},"instructions":["kept"]}`)
		if _, err := agentconfig.Parse(raw); err == nil {
			t.Errorf("Parse accepts a reference to %s, a name no sandbox secret can take", name)
		}
		doc, err := agentconfig.ParseStored(raw)
		if err != nil {
			t.Errorf("ParseStored(a reference to %s): %v", name, err)
			continue
		}
		if ref := doc.MCPServers["s"].SecretHeaders["Authorization"]; ref != (agentconfig.SecretRef{Secret: name, Prefix: "Bearer "}) || len(doc.MCPServers) != 2 || len(doc.Instructions) != 1 {
			t.Errorf("ParseStored(a reference to %s) = %+v, want the whole document", name, doc)
		}
	}
}

func TestError_Message(t *testing.T) {
	tests := []struct {
		name string
		err  agentconfig.Error
		want string
	}{
		{"the document itself", agentconfig.Error{Why: "the document is a JSON object"}, "the document is a JSON object"},
		{"a place in it", agentconfig.Error{Where: "mcpServers.s.url", Why: "is an absolute http or https URL"}, "mcpServers.s.url: is an absolute http or https URL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Errorf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDocument_EncodeRoundTrips(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", `{}`, `{}`},
		{"empty members left out", `{"mcpServers":{},"instructions":[]}`, `{}`},
		{"keys sorted, whitespace dropped", `{ "instructions": ["b"], "mcpServers": { "z": {"url": "https://h.test"}, "a": {"command": "srv", "env": {"B": "2", "A": "1"}} } }`, `{"mcpServers":{"a":{"command":"srv","env":{"A":"1","B":"2"}},"z":{"url":"https://h.test"}},"instructions":["b"]}`},
		{"secret references, an empty prefix left out", `{"mcpServers":{"a":{"command":"srv","secretEnv":{"T":{"secret":"S","prefix":""}}},"z":{"url":"https://h.test","secretHeaders":{"Authorization":{"prefix":"Bearer ","secret":"D"}}}}}`, `{"mcpServers":{"a":{"command":"srv","secretEnv":{"T":{"secret":"S"}}},"z":{"url":"https://h.test","secretHeaders":{"Authorization":{"secret":"D","prefix":"Bearer "}}}}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := agentconfig.Parse([]byte(tc.raw))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			got, err := doc.Encode()
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("Encode = %s, want %s", got, tc.want)
			}
			again, err := agentconfig.Parse(got)
			if err != nil {
				t.Fatalf("Parse(Encode) refused its own output: %v", err)
			}
			if !reflect.DeepEqual(normalize(again), normalize(doc)) {
				t.Errorf("Parse(Encode(doc)) = %#v, want %#v", again, doc)
			}
		})
	}
}

func TestDocument_ServerNamesAndKinds(t *testing.T) {
	doc, err := agentconfig.Parse([]byte(`{"mcpServers":{"zeta":{"url":"https://h.test"},"alpha":{"command":"srv"}}}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got, want := doc.ServerNames(), []string{"alpha", "zeta"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ServerNames() = %v, want %v", got, want)
	}
	tests := []struct {
		name string
		want agentconfig.Kind
	}{
		{"alpha", agentconfig.KindCommand},
		{"zeta", agentconfig.KindURL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := doc.MCPServers[tc.name].Kind(); got != tc.want {
				t.Errorf("Kind() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSecretRef_Resolve(t *testing.T) {
	secrets := map[string]string{"DOCS_TOKEN": "t0k3n", "EMPTY": ""}
	tests := []struct {
		name   string
		ref    agentconfig.SecretRef
		want   string
		wantOK bool
	}{
		{"the secret's value", agentconfig.SecretRef{Secret: "DOCS_TOKEN"}, "t0k3n", true},
		{"the prefix before it", agentconfig.SecretRef{Secret: "DOCS_TOKEN", Prefix: "Bearer "}, "Bearer t0k3n", true},
		{"an empty secret is one", agentconfig.SecretRef{Secret: "EMPTY", Prefix: "p"}, "p", true},
		{"a secret the session does not have", agentconfig.SecretRef{Secret: "MISSING", Prefix: "Bearer "}, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.ref.Resolve(secrets)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("Resolve = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestMerge(t *testing.T) {
	cmd := func(c string) agentconfig.MCPServer { return agentconfig.MCPServer{Command: c} }
	servers := func(kv ...any) map[string]agentconfig.MCPServer {
		m := map[string]agentconfig.MCPServer{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1].(agentconfig.MCPServer)
		}
		return m
	}
	tests := []struct {
		name                string
		global, environment agentconfig.Document
		want                agentconfig.Document
	}{
		{"neither", agentconfig.Document{}, agentconfig.Document{}, agentconfig.Document{}},
		{"global alone", agentconfig.Document{MCPServers: servers("a", cmd("ga")), Instructions: []string{"g"}}, agentconfig.Document{}, agentconfig.Document{MCPServers: servers("a", cmd("ga")), Instructions: []string{"g"}}},
		{"environment alone", agentconfig.Document{}, agentconfig.Document{MCPServers: servers("b", cmd("eb")), Instructions: []string{"e"}}, agentconfig.Document{MCPServers: servers("b", cmd("eb")), Instructions: []string{"e"}}},
		{
			"every server of both, global's instructions first",
			agentconfig.Document{MCPServers: servers("a", cmd("ga")), Instructions: []string{"g1", "g2"}},
			agentconfig.Document{MCPServers: servers("b", cmd("eb")), Instructions: []string{"e1"}},
			agentconfig.Document{MCPServers: servers("a", cmd("ga"), "b", cmd("eb")), Instructions: []string{"g1", "g2", "e1"}},
		},
		{
			"an environment server replaces global's of its name",
			agentconfig.Document{MCPServers: servers("a", cmd("ga"), "c", cmd("gc"))},
			agentconfig.Document{MCPServers: servers("a", cmd("ea"))},
			agentconfig.Document{MCPServers: servers("a", cmd("ea"), "c", cmd("gc"))},
		},
		{
			"- and _ read alike",
			agentconfig.Document{MCPServers: servers("my-docs", cmd("g"))},
			agentconfig.Document{MCPServers: servers("my_docs", cmd("e"))},
			agentconfig.Document{MCPServers: servers("my_docs", cmd("e"))},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentconfig.Merge(tc.global, tc.environment); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Merge = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestMerge_SharesNothing(t *testing.T) {
	global := agentconfig.Document{
		MCPServers: map[string]agentconfig.MCPServer{"a": {
			Command: "srv", Args: []string{"x"}, Env: map[string]string{"A": "1"},
			SecretEnv: map[string]agentconfig.SecretRef{"T": {Secret: "S"}},
		}},
		Instructions: []string{"g"},
	}
	merged := agentconfig.Merge(global, agentconfig.Document{})
	merged.MCPServers["a"].Args[0] = "changed"
	merged.MCPServers["a"].Env["A"] = "changed"
	merged.MCPServers["a"].SecretEnv["T"] = agentconfig.SecretRef{Secret: "CHANGED"}
	merged.Instructions[0] = "changed"
	if global.MCPServers["a"].Args[0] != "x" || global.MCPServers["a"].Env["A"] != "1" || global.MCPServers["a"].SecretEnv["T"].Secret != "S" || global.Instructions[0] != "g" {
		t.Errorf("a change to Merge's result reached its input: %#v", global)
	}
}

// normalize maps an empty collection to nil, as Encode leaves it out.
func normalize(d agentconfig.Document) agentconfig.Document {
	if len(d.MCPServers) == 0 {
		d.MCPServers = nil
	}
	if len(d.Instructions) == 0 {
		d.Instructions = nil
	}
	return d
}
