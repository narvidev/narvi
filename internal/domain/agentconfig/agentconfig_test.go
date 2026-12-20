package agentconfig_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/agentconfig"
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
		{"an empty argument", `{"mcpServers":{"s":{"command":"srv","args":[""]}}}`, agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"s": {Command: "srv", Args: []string{""}}}}},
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
	servers := func(n int) string {
		entries := make([]string, n)
		for i := range entries {
			entries[i] = `"s` + strings.Repeat("x", i) + `":{"command":"srv"}`
		}
		return `{"mcpServers":{` + strings.Join(entries, ",") + `}}`
	}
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
		{"headers on a command server", `{"mcpServers":{"s":{"command":"srv","headers":{"A":"b"}}}}`, "mcpServers.s.headers", "a command server takes args and env only"},
		{"env on a url server", `{"mcpServers":{"s":{"url":"https://h.test","env":{"A":"b"}}}}`, "mcpServers.s.env", "a url server takes headers only"},
		{"args on a url server", `{"mcpServers":{"s":{"url":"https://h.test","args":[]}}}`, "mcpServers.s.args", "a url server takes headers only"},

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
		})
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
