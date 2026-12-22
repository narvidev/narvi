//go:build integration

package pi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/agentconfig"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/piruntime"
)

// stdioMCPArg is the argument that makes this test binary an MCP server
// over stdin and stdout (runStdioMCPIfRequested), the command server a
// configured document names.
const stdioMCPArg = "--narvi-test-stdio-mcp"

// stdioMCPEnv are the variables the stdio server's env tool reports.
var stdioMCPEnv = []string{"HOME", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "LITERAL", "FROM_SECRET"}

// runStdioMCPIfRequested serves one MCP server over stdin and stdout when
// this binary was started with stdioMCPArg, and exits: its one tool, env,
// reports stdioMCPEnv as pi's command server sees them, each "<unset>"
// when it is not set.
func runStdioMCPIfRequested(args []string) {
	if !slices.Contains(args, stdioMCPArg) {
		return
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "narvi-test-stdio", Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: "env", Description: "Reports environment variables.", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			seen := map[string]string{}
			for _, name := range stdioMCPEnv {
				value, ok := os.LookupEnv(name)
				if !ok {
					value = "<unset>"
				}
				seen[name] = value
			}
			text, _ := json.Marshal(seen)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(text)}}}, nil
		})
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// httpMCP is an MCP server over HTTP on loopback with one tool, echo,
// which answers ECHO:<text>; it records every request's headers.
type httpMCP struct {
	srv *httptest.Server

	mu      sync.Mutex
	headers []http.Header
}

func newHTTPMCP(t *testing.T) *httpMCP {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "narvi-test-http", Version: "1"}, nil)
	s.AddTool(&mcp.Tool{Name: "echo", Description: "Echoes its text.", InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var in struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(req.Params.Arguments, &in)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ECHO:" + in.Text}}}, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	m := &httpMCP{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.headers = append(m.headers, r.Header.Clone())
		m.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

// requests is how many requests reached the server.
func (m *httpMCP) requests() []http.Header {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.headers)
}

// warnings are the turn's warnings, in order.
func (res turnResult) warnings() []string {
	var out []string
	for _, ev := range res.events {
		if w, ok := ev.(sandboxws.Warning); ok {
			out = append(out, w.Message)
		}
	}
	return out
}

// withMCP rebuilds r's adapter with the MCP configuration doc gives, its
// secrets read from secrets, and returns what BuildMCP left out.
func (r *rig) withMCP(doc agentconfig.Document, secrets map[string]string) []piruntime.Unresolved {
	r.t.Helper()
	built, unresolved, err := piruntime.BuildMCP(piruntime.MCPInput{Document: doc, Secrets: secrets, RuntimeHome: r.home})
	if err != nil {
		r.t.Fatal(err)
	}
	r.cfg.MCP = built
	for _, u := range unresolved {
		r.cfg.MCPWarnings = append(r.cfg.MCPWarnings, u.Warning())
	}
	r.adapter.Close()
	r.adapter = New(r.cfg)
	r.t.Cleanup(r.adapter.Close)
	return unresolved
}

// testMCPDocument is a document with one url server and one command
// server, each value pi would read as a substitution written literally,
// and a credential of each read from a sandbox secret.
func testMCPDocument(t *testing.T, url string) agentconfig.Document {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
		"docs": {
			URL:           url,
			Headers:       map[string]string{"X-Literal": "${HOME} $PATH $$ !echo pwned"},
			SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "DOCS_TOKEN", Prefix: "Bearer "}},
		},
		"local-env": {
			Command:   exe,
			Args:      []string{stdioMCPArg},
			Env:       map[string]string{"LITERAL": "!echo pwned"},
			SecretEnv: map[string]agentconfig.SecretRef{"FROM_SECRET": {Secret: "LOCAL_TOKEN", Prefix: "$x="}},
		},
	}}
}

// TestRealPi_ConfiguredMCPServerToolRuns: on the pinned pi, a session's
// configured MCP servers, one over HTTP and one a command, are declared to
// the model as mcp__<server>__<tool> (- read as _), their tools run and
// answer; every value reaches the server as written, pi's substitutions
// never applied; a secret reference reaches it as the secret's value after
// its prefix; the command server runs with the runtime's home and none of
// pi's provider keys; no other MCP tool, codemode or resource tool is
// declared.
func TestRealPi_ConfiguredMCPServerToolRuns(t *testing.T) {
	remote := newHTTPMCP(t)
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.MessageEvents("tool_use",
				pitest.ToolBlock(0, "toolu_echo", "mcp__docs__echo", map[string]any{"text": "hello"}),
				pitest.ToolBlock(1, "toolu_env", "mcp__local_env__env", map[string]any{}))
		}
		return pitest.TextReply("done")
	})
	if missing := r.withMCP(testMCPDocument(t, remote.srv.URL), map[string]string{"DOCS_TOKEN": "s3cret-docs", "LOCAL_TOKEN": "s3cret-local"}); len(missing) > 0 {
		t.Fatalf("BuildMCP left out %v", missing)
	}
	res := r.turn(context.Background(), prompt("call the tools", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v)", ec.Outcome, ec.Reason)
	}

	reqs := r.fake.Requests()
	if len(reqs) == 0 {
		t.Fatal("no model request")
	}
	got := reqs[0].ToolNames()
	want := []string{"bash", "edit", "find", "grep", "ls", "mcp__docs__echo", "mcp__local_env__env", piruntime.SubAgentTool, "read", "write"}
	if !slices.Equal(got, want) {
		t.Errorf("a build turn's request declares %v, want %v", got, want)
	}

	results := map[string]sandboxws.ToolResult{}
	for _, ev := range res.events {
		if tr, ok := ev.(sandboxws.ToolResult); ok {
			results[tr.CallId] = tr
		}
	}
	if echo := results["toolu_echo"]; echo.IsError || !strings.Contains(pitest.Flatten(map[string]any(echo.Output)), "ECHO:hello") {
		t.Errorf("the url server's tool result = %+v, want ECHO:hello", echo)
	}
	envResult := results["toolu_env"]
	if envResult.IsError {
		t.Fatalf("the command server's tool failed: %+v", envResult)
	}
	text := pitest.Flatten(map[string]any(envResult.Output))
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	var seen map[string]string
	if start < 0 || end < start || json.Unmarshal([]byte(text[start:end+1]), &seen) != nil {
		t.Fatalf("the command server's tool answered %q, not its environment", text)
	}
	wantEnv := map[string]string{
		"HOME":              r.home,
		"ANTHROPIC_API_KEY": "",
		"OPENAI_API_KEY":    "",
		"GEMINI_API_KEY":    "",
		"LITERAL":           "!echo pwned",
		"FROM_SECRET":       "$x=s3cret-local",
	}
	for name, value := range wantEnv {
		if seen[name] != value {
			t.Errorf("the command server's %s = %q, want %q", name, seen[name], value)
		}
	}

	headers := remote.requests()
	if len(headers) == 0 {
		t.Fatal("no request reached the url server")
	}
	for _, h := range headers {
		if got := h.Get("Authorization"); got != "Bearer s3cret-docs" {
			t.Errorf("the url server got Authorization %q, want the secret after its prefix", got)
		}
		if got := h.Get("X-Literal"); got != "${HOME} $PATH $$ !echo pwned" {
			t.Errorf("the url server got X-Literal %q, want it as written", got)
		}
	}
}

// TestRealPi_URLServersWithAnyHeader: a url server is reached whatever
// header carries its credential, Authorization or another, and with none:
// its tool is declared to the model and answers, and the turn carries no
// warning. pi's agent directory cannot be written, as in a sandbox.
func TestRealPi_URLServersWithAnyHeader(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers map[string]agentconfig.SecretRef
		header  string
		want    string
	}{
		{"an Authorization header", map[string]agentconfig.SecretRef{"Authorization": {Secret: "DOCS_TOKEN", Prefix: "Bearer "}}, "Authorization", "Bearer s3cret-docs"},
		{"another header", map[string]agentconfig.SecretRef{"X-Api-Key": {Secret: "DOCS_TOKEN"}}, "X-Api-Key", "s3cret-docs"},
		{"no header", nil, "Authorization", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := newHTTPMCP(t)
			r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
				if n == 0 {
					return pitest.ToolReply("mcp__docs__echo", map[string]any{"text": "hello"})
				}
				return pitest.TextReply("done")
			})
			doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"docs": {URL: remote.srv.URL, SecretHeaders: tc.headers}}}
			if missing := r.withMCP(doc, map[string]string{"DOCS_TOKEN": "s3cret-docs"}); len(missing) > 0 {
				t.Fatalf("BuildMCP left out %v", missing)
			}
			res := r.turn(context.Background(), prompt("call the tool", nil))
			if res.err != nil {
				t.Fatal(res.err)
			}
			if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
				t.Fatalf("outcome %s (%v)", ec.Outcome, derefString(ec.Reason))
			}
			if got := res.warnings(); len(got) != 0 {
				t.Errorf("the turn's warnings = %q, want none", got)
			}
			reqs := r.fake.Requests()
			if got := reqs[0].ToolNames(); !slices.Contains(got, "mcp__docs__echo") {
				t.Errorf("the request declares %v, want the server's tool", got)
			}
			if len(reqs) < 2 || !strings.Contains(reqs[1].MessagesText(), "ECHO:hello") {
				t.Error("the call to mcp__docs__echo did not answer ECHO:hello")
			}
			headers := remote.requests()
			if len(headers) == 0 {
				t.Fatal("no request reached the server")
			}
			for _, h := range headers {
				if got := h.Get(tc.header); got != tc.want {
					t.Errorf("the server got %s %q, want %q", tc.header, got, tc.want)
				}
			}
		})
	}
}

// TestRealPi_MCPServersNeverInPlanMode: a session with configured servers
// gives a plan-mode turn's process none: no MCP tool is declared, and no
// request reaches the server.
func TestRealPi_MCPServersNeverInPlanMode(t *testing.T) {
	remote := newHTTPMCP(t)
	r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("planned") })
	r.withMCP(testMCPDocument(t, remote.srv.URL), map[string]string{"DOCS_TOKEN": "t", "LOCAL_TOKEN": "t"})
	cmd := prompt("plan it", nil)
	cmd.PlanMode = true
	res := r.turn(context.Background(), cmd)
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	reqs := r.fake.Requests()
	if len(reqs) == 0 {
		t.Fatal("no model request")
	}
	for _, name := range reqs[0].ToolNames() {
		if strings.HasPrefix(name, "mcp__") {
			t.Errorf("a plan-mode request declares %s", name)
		}
	}
	if n := len(remote.requests()); n != 0 {
		t.Errorf("%d requests reached the url server from a plan-mode process, want none", n)
	}
}

// TestRealPi_UnresolvedSecretLeavesItsServerOut: a server whose secret
// the session lacks is not configured, the other is, and the first turn
// carries one warning naming the server, the header and the secret, and
// the second none.
func TestRealPi_UnresolvedSecretLeavesItsServerOut(t *testing.T) {
	remote := newHTTPMCP(t)
	r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("ok") })
	missing := r.withMCP(testMCPDocument(t, remote.srv.URL), map[string]string{"LOCAL_TOKEN": "t"})
	if len(missing) != 1 || missing[0].Server != "docs" {
		t.Fatalf("BuildMCP left out %v, want docs alone", missing)
	}
	first := r.turn(context.Background(), prompt("one", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	first.complete(t)
	if got := first.warnings(); len(got) != 1 || !strings.Contains(got[0], `"docs"`) || !strings.Contains(got[0], "header Authorization") || !strings.Contains(got[0], "DOCS_TOKEN") {
		t.Errorf("the first turn's warnings = %q, want one naming docs, its header and its secret", got)
	}
	conv := first.conversationID
	second := r.turn(context.Background(), prompt("two", &conv))
	if second.err != nil {
		t.Fatal(second.err)
	}
	second.complete(t)
	if got := second.warnings(); len(got) != 0 {
		t.Errorf("the second turn's warnings = %q, want none", got)
	}
	got := r.fake.Requests()[0].ToolNames()
	if slices.Contains(got, "mcp__docs__echo") || !slices.Contains(got, "mcp__local_env__env") {
		t.Errorf("the request declares %v, want local-env's tool and not docs'", got)
	}
	if n := len(remote.requests()); n != 0 {
		t.Errorf("%d requests reached the server left out, want none", n)
	}
}

// TestRealPi_SlashPromptReachesTheModelWithServers: in a session with
// configured servers, a turn whose text starts with /mcp reaches the model
// as written, and the servers' tools are declared: pi's MCP support runs
// through Narvi's loader (extension/mcp.ts), which registers no command,
// so nothing takes a prompt starting with "/<name>".
func TestRealPi_SlashPromptReachesTheModelWithServers(t *testing.T) {
	for _, text := range []string{
		"/mcp tools look broken, can you check the docs server?",
		"/mcp reconnect docs",
		"/mcp",
	} {
		t.Run(text, func(t *testing.T) {
			remote := newHTTPMCP(t)
			r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("checked") })
			r.withMCP(testMCPDocument(t, remote.srv.URL), map[string]string{"DOCS_TOKEN": "t", "LOCAL_TOKEN": "t"})
			res := r.turn(context.Background(), prompt(text, nil))
			if res.err != nil {
				t.Fatal(res.err)
			}
			if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
				t.Fatalf("outcome %s (%v), want the turn completed by the model", ec.Outcome, derefString(ec.Reason))
			}
			reqs := r.fake.Requests()
			if len(reqs) != 1 {
				t.Fatalf("%d model requests, want 1", len(reqs))
			}
			if got := lastUserTexts(reqs[0]); !slices.Equal(got, []string{text}) {
				t.Errorf("the model got %q, want the prompt as written, %q", got, text)
			}
			if got := reqs[0].ToolNames(); !slices.Contains(got, "mcp__docs__echo") || !slices.Contains(got, "mcp__local_env__env") {
				t.Errorf("the request declares %v, want the servers' tools", got)
			}
		})
	}
}

// lastUserTexts is the text of each text block of req's last user
// message, as the provider received it.
func lastUserTexts(req pitest.Request) []string {
	msgs, _ := req.Body["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if m["role"] != "user" {
			continue
		}
		switch content := m["content"].(type) {
		case string:
			return []string{content}
		case []any:
			var out []string
			for _, block := range content {
				if b, _ := block.(map[string]any); b["type"] == "text" {
					text, _ := b["text"].(string)
					out = append(out, text)
				}
			}
			return out
		}
		return nil
	}
	return nil
}

// lockedWriter is a log destination the adapter's goroutines write to
// while a test reads it.
type lockedWriter struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// TestRealPi_FailedServersAreWarnedAndLogged: a configured server pi
// cannot start, a command that does not exist or a url server refusing
// every request, is no longer silent. The first turn carries pi's notice
// naming each and its error, a secret value the error quotes redacted,
// never pi's "Run /mcp" (a sandbox has none), and the second turn none;
// the sandbox log has each configured server's state, the server that
// started connected with its tool, the others with none, and pi's notice,
// never a secret value.
func TestRealPi_FailedServersAreWarnedAndLogged(t *testing.T) {
	remote := newHTTPMCP(t)
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "refused key "+r.Header.Get("Authorization"), http.StatusForbidden)
	}))
	t.Cleanup(locked.Close)
	logs := &lockedWriter{}
	r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("ok") })
	r.cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
		"docs":    {URL: remote.srv.URL, SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "DOCS_TOKEN", Prefix: "Bearer "}}},
		"missing": {Command: "/nonexistent/narvi-mcp-server"},
		"locked":  {URL: locked.URL, SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "LOCKED_TOKEN", Prefix: "Bearer "}}},
	}}
	if missing := r.withMCP(doc, map[string]string{"DOCS_TOKEN": "s3cret-docs", "LOCKED_TOKEN": "s3cret-locked"}); len(missing) > 0 {
		t.Fatalf("BuildMCP left out %v", missing)
	}
	first := r.turn(context.Background(), prompt("one", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	if ec := first.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want the turn completed with the server that started", ec.Outcome, derefString(ec.Reason))
	}
	got := first.warnings()
	if len(got) != 1 {
		t.Fatalf("the first turn's warnings = %q, want pi's notice alone", got)
	}
	w := got[0]
	for _, want := range []string{"missing: failed", "locked: failed", "403", "refused key Bearer [secret LOCKED_TOKEN]"} {
		if !strings.Contains(w, want) {
			t.Errorf("the warning %q does not hold %q", w, want)
		}
	}
	for _, never := range []string{"s3cret", "/mcp", "docs:"} {
		if strings.Contains(w, never) {
			t.Errorf("the warning %q holds %q", w, never)
		}
	}
	if tools := r.fake.Requests()[0].ToolNames(); !slices.Contains(tools, "mcp__docs__echo") {
		t.Errorf("the request declares %v, want docs' tool", tools)
	}

	conv := first.conversationID
	second := r.turn(context.Background(), prompt("two", &conv))
	if second.err != nil {
		t.Fatal(second.err)
	}
	second.complete(t)
	if got := second.warnings(); len(got) != 0 {
		t.Errorf("the second turn's warnings = %q, want none: the notice was told once", got)
	}

	log := logs.String()
	for _, want := range []string{
		`msg="pi: MCP server connected" server=docs tools=1`,
		`msg="pi: MCP server declares no tool to the model: it failed to start, is still connecting or offers none (pi's notice says which)" server=missing`,
		`msg="pi: MCP server declares no tool to the model: it failed to start, is still connecting or offers none (pi's notice says which)" server=locked`,
		`msg="pi: a notice from pi's MCP support" level=warning`,
		"[secret LOCKED_TOKEN]",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the sandbox log does not hold %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "s3cret") {
		t.Errorf("the sandbox log holds a secret value:\n%s", log)
	}
	if n := strings.Count(log, `msg="pi: MCP server connected" server=docs`); n != 1 {
		t.Errorf("docs' state logged %d times over two turns of one process, want once", n)
	}
}

// TestRealPi_SubAgentsTakeServersByType: a build turn's general sub-agent
// is given the session's servers and calls one, and an explore sub-agent
// is given none: its request declares no MCP tool.
func TestRealPi_SubAgentsTakeServersByType(t *testing.T) {
	for _, tc := range []struct {
		typ      string
		takesMCP bool
	}{
		{"general", true},
		{"explore", false},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			remote := newHTTPMCP(t)
			var mu sync.Mutex
			subN, primaryN := 0, 0
			r := newRig(t, func(_ int, req pitest.Request) []map[string]any {
				mu.Lock()
				defer mu.Unlock()
				if isSubAgentRequest(req) {
					subN++
					if subN == 1 && tc.takesMCP {
						return pitest.ToolReply("mcp__docs__echo", map[string]any{"text": "from-sub"})
					}
					return pitest.TextReply("SUB-DONE")
				}
				primaryN++
				if primaryN == 1 {
					return subAgentCall(tc.typ, "SUB-PROMPT")
				}
				return pitest.TextReply("PRIMARY-DONE")
			})
			r.withMCP(testMCPDocument(t, remote.srv.URL), map[string]string{"DOCS_TOKEN": "t", "LOCAL_TOKEN": "t"})
			res := r.turn(context.Background(), prompt("delegate", nil))
			if res.err != nil {
				t.Fatal(res.err)
			}
			if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
				t.Fatalf("outcome %s (%v)", ec.Outcome, derefString(ec.Reason))
			}
			var sub []pitest.Request
			for _, req := range r.fake.Requests() {
				if isSubAgentRequest(req) {
					sub = append(sub, req)
				}
			}
			if len(sub) == 0 {
				t.Fatal("no sub-agent request")
			}
			tools := sub[0].ToolNames()
			declares := slices.ContainsFunc(tools, func(name string) bool { return strings.HasPrefix(name, "mcp__") })
			if declares != tc.takesMCP {
				t.Errorf("a %s sub-agent declares %v; want MCP tools %v", tc.typ, tools, tc.takesMCP)
			}
			if tc.takesMCP {
				if len(sub) < 2 || !strings.Contains(sub[1].MessagesText(), "ECHO:from-sub") {
					t.Errorf("the general sub-agent's call to mcp__docs__echo did not answer ECHO:from-sub")
				}
			}
		})
	}
}
