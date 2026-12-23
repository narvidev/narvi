//go:build integration

package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/agentconfig"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/piruntime"
)

// stdioMCPArg is the argument that makes this test binary an MCP server
// over stdin and stdout (runStdioMCPIfRequested), the command server a
// configured document names.
const stdioMCPArg = "--narvi-test-stdio-mcp"

// refusingMCPArg is the argument that makes this test binary a command
// server that refuses pi's every request with an error quoting a value
// (runStdioMCPIfRequested): the variable FROM_SECRET, without the space
// around it, or, when a file follows the argument, that file's line naming
// SESSION_SECRET.
const refusingMCPArg = "--narvi-test-refusing-mcp"

// stdioMCPEnv are the variables the stdio server's env tool reports.
var stdioMCPEnv = []string{"HOME", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "MISTRAL_API_KEY", "GROQ_API_KEY", "LITERAL", "FROM_SECRET", "SHARED_NAME", "SESSION_ONLY"}

// runStdioMCPIfRequested serves one MCP server over stdin and stdout when
// this binary was started with stdioMCPArg, and exits: its one tool, env,
// reports stdioMCPEnv as pi's command server sees them, each "<unset>"
// when it is not set. Started with refusingMCPArg, it refuses instead.
func runStdioMCPIfRequested(args []string) {
	if i := slices.Index(args, refusingMCPArg); i >= 0 {
		refuseOverStdio(args[i+1:])
	}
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

// refuseOverStdio is the server refusingMCPArg starts.
func refuseOverStdio(files []string) {
	quoted := strings.TrimSpace(os.Getenv("FROM_SECRET"))
	if len(files) > 0 {
		data, err := os.ReadFile(files[0])
		if err != nil {
			os.Exit(1)
		}
		for line := range strings.Lines(string(data)) {
			if strings.Contains(line, "SESSION_SECRET") {
				quoted = strings.TrimSpace(line)
			}
		}
	}
	in := json.NewDecoder(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if in.Decode(&req) != nil {
			os.Exit(0)
		}
		if req.ID != nil {
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "refused: " + quoted}})
		}
	}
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
// pi's provider keys, but with the one its own document gives it; no other
// MCP tool, codemode or resource tool is declared.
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
	doc := testMCPDocument(t, remote.srv.URL)
	doc.MCPServers["local-env"].SecretEnv["GROQ_API_KEY"] = agentconfig.SecretRef{Secret: "LOCAL_GROQ_KEY"}
	if missing := r.withMCP(doc, map[string]string{"DOCS_TOKEN": "s3cret-docs", "LOCAL_TOKEN": "s3cret-local", "LOCAL_GROQ_KEY": "s3cret-groq"}); len(missing) > 0 {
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
	seen := reportedEnv(t, results["toolu_env"])
	wantEnv := map[string]string{
		"HOME":              r.home,
		"ANTHROPIC_API_KEY": "",
		"OPENAI_API_KEY":    "",
		"GEMINI_API_KEY":    "",
		"MISTRAL_API_KEY":   "",
		"GROQ_API_KEY":      "s3cret-groq",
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

// reportedEnv is what the stdio server's env tool answered in result.
func reportedEnv(t *testing.T, result sandboxws.ToolResult) map[string]string {
	t.Helper()
	if result.IsError {
		t.Fatalf("the command server's tool failed: %+v", result)
	}
	text := pitest.Flatten(map[string]any(result.Output))
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	var seen map[string]string
	if start < 0 || end < start || json.Unmarshal([]byte(text[start:end+1]), &seen) != nil {
		t.Fatalf("the command server's tool answered %q, not its environment", text)
	}
	return seen
}

// TestRealPi_BashServerKeepsItsOwnValues: a command server that is a bash
// script gets the values its document gives it, as any other command does:
// one named as a sandbox secret of the session is, a provider key, and
// HOME. The command environment file, which every bash pi runs a command
// with reads, is not read by the server's, so it neither replaces nor
// unsets one, and a secret the document does not name is not in the
// server's environment.
func TestRealPi_BashServerKeepsItsOwnValues(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "server")
	if err := os.WriteFile(script, []byte("#!/bin/bash\nexec '"+exe+"' "+stdioMCPArg+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.MessageEvents("tool_use",
				pitest.ToolBlock(0, "toolu_env", "mcp__script__env", map[string]any{}),
				pitest.ToolBlock(1, "toolu_bash", "bash", map[string]any{"command": `echo "bash sees $SHARED_NAME $SESSION_ONLY"`}))
		}
		return pitest.TextReply("done")
	})
	if err := piproc.WriteCommandEnv(r.cfg.CommandEnvPath, r.home, []string{"SHARED_NAME=the-sessions", "SESSION_ONLY=the-sessions"}, r.cfg.Ownership); err != nil {
		t.Fatal(err)
	}
	doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"script": {
		Command: script,
		Env:     map[string]string{"HOME": dir},
		SecretEnv: map[string]agentconfig.SecretRef{
			"SHARED_NAME":  {Secret: "RESTRICTED"},
			"GROQ_API_KEY": {Secret: "SERVER_GROQ_KEY"},
		},
	}}}
	if missing := r.withMCP(doc, map[string]string{"SHARED_NAME": "the-sessions", "SESSION_ONLY": "the-sessions", "RESTRICTED": "its-own", "SERVER_GROQ_KEY": "its-own-key"}); len(missing) > 0 {
		t.Fatalf("BuildMCP left out %v", missing)
	}
	res := r.turn(context.Background(), prompt("call the tools", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v)", ec.Outcome, derefString(ec.Reason))
	}
	results := map[string]sandboxws.ToolResult{}
	for _, ev := range res.events {
		if tr, ok := ev.(sandboxws.ToolResult); ok {
			results[tr.CallId] = tr
		}
	}
	if got := pitest.Flatten(map[string]any(results["toolu_bash"].Output)); !strings.Contains(got, "bash sees the-sessions the-sessions") {
		t.Errorf("a command pi ran printed %q, want the session's own values", got)
	}
	seen := reportedEnv(t, results["toolu_env"])
	for name, value := range map[string]string{
		"SHARED_NAME":       "its-own",
		"GROQ_API_KEY":      "its-own-key",
		"HOME":              dir,
		"ANTHROPIC_API_KEY": "",
		"SESSION_ONLY":      "<unset>",
	} {
		if seen[name] != value {
			t.Errorf("the script's %s = %q, want %q", name, seen[name], value)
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
// cannot start is no longer silent. The first turn carries one warning
// naming each with its state and its cause, never pi's "Run /mcp" (a
// sandbox has none), and the second turn none; the sandbox log has each
// configured server's state, the server that started connected with its
// tool, the others with none, and each failure's cause. The forms pi
// writes a missing command, a file that may not be run, a command that
// ends, an unreachable url, a refusal and a request to sign in are the
// ones notice.go reads.
func TestRealPi_FailedServersAreWarnedAndLogged(t *testing.T) {
	remote := newHTTPMCP(t)
	answering := func(status int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "no", status)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	ends, err := exec.LookPath("false")
	if err != nil {
		t.Fatal(err)
	}
	notRun := filepath.Join(t.TempDir(), "server")
	if err := os.WriteFile(notRun, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	logs := &lockedWriter{}
	r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("ok") })
	r.cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	bearer := map[string]agentconfig.SecretRef{"Authorization": {Secret: "TOKEN", Prefix: "Bearer "}}
	doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{
		"docs":    {URL: remote.srv.URL, SecretHeaders: bearer},
		"down":    {URL: down.URL, SecretHeaders: bearer},
		"ends":    {Command: ends},
		"failing": {URL: answering(http.StatusNotImplemented), SecretHeaders: bearer},
		"locked":  {URL: answering(http.StatusForbidden), SecretHeaders: bearer},
		"missing": {Command: "/nonexistent/narvi-mcp-server"},
		"not-run": {Command: notRun},
		"open":    {URL: answering(http.StatusUnauthorized)},
		"wrong":   {URL: answering(http.StatusUnauthorized), SecretHeaders: bearer},
	}}
	want := []mcpReport{
		{"down", mcpFailed, causeUnreachable},
		{"ends", mcpFailed, causeClosed},
		{"failing", mcpFailed, causeServerError},
		{"locked", mcpFailed, causeForbidden},
		{"missing", mcpFailed, causeNoCommand},
		{"not-run", mcpFailed, causeNotExecutable},
		{"open", mcpNeedsSignIn, ""},
		{"wrong", mcpFailed, causeUnauthorized},
	}
	if missing := r.withMCP(doc, map[string]string{"TOKEN": "s3cret"}); len(missing) > 0 {
		t.Fatalf("BuildMCP left out %v", missing)
	}

	first := r.turn(context.Background(), prompt("one", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	if ec := first.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want the turn completed with the server that started", ec.Outcome, derefString(ec.Reason))
	}
	told := make([]string, 0, len(want))
	for _, w := range want {
		told = append(told, w.String())
	}
	if got, want := first.warnings(), []string{"pi: " + strings.Join(told, "; ") + "."}; !slices.Equal(got, want) {
		t.Errorf("the first turn's warnings =\n%q\nwant\n%q", got, want)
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
	if n := strings.Count(log, `msg="pi: MCP server connected" server=docs tools=1`); n != 1 {
		t.Errorf("docs' state logged %d times over two turns of one process, want once:\n%s", n, log)
	}
	for _, w := range want {
		for _, line := range []string{
			`msg="pi: MCP server declares no tool to the model: it failed to start, is still connecting or offers none (a notice says which)" server=` + w.server + "\n",
			fmt.Sprintf(`msg="pi: an MCP server needs attention" server=%s state=%q cause=%q subAgent=false`, w.server, string(w.state), string(w.cause)),
		} {
			if n := strings.Count(log, line); n != 1 {
				t.Errorf("the sandbox log holds %q %d times, want once:\n%s", line, n, log)
			}
		}
	}
}

// TestRealPi_LoneFailedServerIsWarned: a session's one server fails as
// soon as pi starts, before the turn that started pi is on its process:
// that turn still carries the warning, once.
func TestRealPi_LoneFailedServerIsWarned(t *testing.T) {
	r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("ok") })
	r.withMCP(agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"missing": {Command: "/nonexistent/narvi-mcp-server"}}}, nil)
	res := r.turn(context.Background(), prompt("one", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	want := "pi: " + mcpReport{"missing", mcpFailed, causeNoCommand}.String() + "."
	if got := res.warnings(); !slices.Equal(got, []string{want}) {
		t.Errorf("the turn's warnings = %q, want %q", got, want)
	}
}

// TestRealPi_ToolsLeftOutAreToldOnce: a server with a tool whose
// parameter's name model providers refuse is connected, its other tool is
// declared, and the turn carries one warning naming the server: pi's second
// notice, that no tool reaches the one left out, adds none, neither to the
// turn or the next nor to the sandbox log.
func TestRealPi_ToolsLeftOutAreToldOnce(t *testing.T) {
	s := mcp.NewServer(&mcp.Implementation{Name: "narvi-test-left", Version: "1"}, nil)
	for name, schema := range map[string]string{
		"fine": `{"type":"object","properties":{"text":{"type":"string"}}}`,
		"left": `{"type":"object","properties":{"$text":{"type":"string"}}}`,
	} {
		s.AddTool(&mcp.Tool{Name: name, Description: "A tool.", InputSchema: json.RawMessage(schema)},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	t.Cleanup(srv.Close)
	logs := &lockedWriter{}
	r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("ok") })
	r.cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	r.withMCP(agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"docs": {URL: srv.URL}}}, nil)
	first := r.turn(context.Background(), prompt("one", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	first.complete(t)
	want := "pi: " + mcpReport{"docs", mcpToolsLeft, ""}.String() + "."
	if got := first.warnings(); !slices.Equal(got, []string{want}) {
		t.Errorf("the first turn's warnings = %q, want %q", got, want)
	}
	if tools := r.fake.Requests()[0].ToolNames(); !slices.Contains(tools, "mcp__docs__fine") || slices.Contains(tools, "mcp__docs__left") {
		t.Errorf("the request declares %v, want fine and not left", tools)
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
	log := logs.String()
	if n := strings.Count(log, `msg="pi: an MCP server needs attention" server=docs`); n != 1 {
		t.Errorf("the sandbox log names docs' state %d times, want once:\n%s", n, log)
	}
	if want := `msg="pi: MCP server connected" server=docs tools=1 notOffered=1`; !strings.Contains(log, want) {
		t.Errorf("the sandbox log has no %q:\n%s", want, log)
	}
	if strings.Contains(log, noticeUnrecognized) || strings.Contains(log, `msg="pi: "`) {
		t.Errorf("the sandbox log holds pi's second notice:\n%s", log)
	}
}

// TestRealPi_ToolLeftOutLaterIsTold: a tool pi leaves out that a server adds
// after the process started is told once, with its server's name, alone or
// beside a server whose own was told at the start, and is not counted among
// the server's declared tools. pi's notice names no server then, and is not
// sent at all when it was before. A tool a server takes back is neither
// declared nor left out, and nothing is told of it.
func TestRealPi_ToolLeftOutLaterIsTold(t *testing.T) {
	add := func(s *mcp.Server, name, parameter string) {
		s.AddTool(&mcp.Tool{Name: name, Description: "A tool.", InputSchema: json.RawMessage(`{"type":"object","properties":{"` + parameter + `":{"type":"string"}}}`)},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
	told := func(server string) string { return "pi: " + mcpReport{server, mcpToolsLeft, ""}.String() + "." }
	for _, tc := range []struct {
		name    string
		atStart bool
	}{
		{"alone", false},
		{"beside a server told at the start", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servers := map[string]*mcp.Server{}
			doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{}}
			for _, name := range []string{"docs", "web"} {
				s := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, nil)
				add(s, "fine", "text")
				srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil))
				t.Cleanup(func() {
					srv.CloseClientConnections()
					srv.Close()
				})
				servers[name] = s
				doc.MCPServers[name] = agentconfig.MCPServer{URL: srv.URL}
			}
			add(servers["docs"], "gone", "text")
			var atStart []string
			docsLeft := 0
			if tc.atStart {
				add(servers["docs"], "left", "$text")
				atStart, docsLeft = []string{told("docs")}, 1
			}
			logs := &lockedWriter{}
			r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("ok") })
			r.cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
			r.withMCP(doc, nil)
			var conv *string
			turn := func() []string {
				t.Helper()
				res := r.turn(context.Background(), prompt("go on", conv))
				if res.err != nil {
					t.Fatal(res.err)
				}
				res.complete(t)
				conv = &res.conversationID
				return res.warnings()
			}
			if got := turn(); !slices.Equal(got, atStart) {
				t.Fatalf("the first turn's warnings = %q, want %q", got, atStart)
			}
			// pi learns of a server's change from its notification, at no
			// moment a turn waits for: turns are run until one shows it.
			turnsUntil := func(shown func(warnings []string) bool) (warnings []string) {
				t.Helper()
				for deadline := time.Now().Add(20 * time.Second); !shown(warnings) && time.Now().Before(deadline); {
					warnings = append(warnings, turn()...)
				}
				return warnings
			}
			servers["docs"].RemoveTools("gone")
			without := fmt.Sprintf(`msg="pi: MCP server connected" server=docs tools=1 notOffered=%d`, docsLeft)
			if got := turnsUntil(func([]string) bool { return strings.Contains(logs.String(), without) }); len(got) != 0 {
				t.Errorf("the warnings once docs took a tool back = %q, want none", got)
			}
			if log := logs.String(); !strings.Contains(log, without) {
				t.Fatalf("the sandbox log has no %q:\n%s", without, log)
			}
			add(servers["web"], "late", "$text")
			got := turnsUntil(func(warnings []string) bool { return len(warnings) > 0 })
			if want := []string{told("web")}; !slices.Equal(got, want) {
				t.Fatalf("the warnings once web added a tool = %q, want %q", got, want)
			}
			if got := turn(); len(got) != 0 {
				t.Errorf("the next turn's warnings = %q, want none", got)
			}
			log := logs.String()
			if want := `msg="pi: MCP server connected" server=web tools=1 notOffered=1`; !strings.Contains(log, want) {
				t.Errorf("the sandbox log has no %q:\n%s", want, log)
			}
			if strings.Contains(log, noticeUnrecognized) {
				t.Errorf("the sandbox log holds pi's notice that names no server:\n%s", log)
			}
		})
	}
}

// TestRealPi_SubAgentFailedServerIsLogged: a general sub-agent's process
// starts its primary's servers again. The one that fails there is logged as
// a sub-agent's, and the turn is told of it once, by its own process.
func TestRealPi_SubAgentFailedServerIsLogged(t *testing.T) {
	logs := &lockedWriter{}
	var mu sync.Mutex
	primaryN := 0
	r := newRig(t, func(_ int, req pitest.Request) []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if isSubAgentRequest(req) {
			return pitest.TextReply("SUB-DONE")
		}
		primaryN++
		if primaryN == 1 {
			return subAgentCall("general", "SUB-PROMPT")
		}
		return pitest.TextReply("PRIMARY-DONE")
	})
	r.cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
	r.withMCP(agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"missing": {Command: "/nonexistent/narvi-mcp-server"}}}, nil)
	res := r.turn(context.Background(), prompt("delegate", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v)", ec.Outcome, derefString(ec.Reason))
	}
	report := mcpReport{"missing", mcpFailed, causeNoCommand}
	if got, want := res.warnings(), []string{"pi: " + report.String() + "."}; !slices.Equal(got, want) {
		t.Errorf("the turn's warnings = %q, want %q", got, want)
	}
	log := logs.String()
	for _, sub := range []bool{false, true} {
		line := fmt.Sprintf(`msg="pi: an MCP server needs attention" server=missing state=%q cause=%q subAgent=%v`, string(report.state), string(report.cause), sub)
		if n := strings.Count(log, line); n != 1 {
			t.Errorf("the sandbox log holds %q %d times, want once:\n%s", line, n, log)
		}
	}
}

// TestRealPi_FailureIsToldInFixedText: whatever a server's error says, the
// turn's warning is Narvi's own text, and neither it nor the sandbox log
// holds any of the error: a body longer than pi keeps of it, a value
// quoted without the line break it is stored with, a value quoted in JSON,
// and one the document does not name.
func TestRealPi_FailureIsToldInFixedText(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "s3cret"
	refusing := func(quote func(header string) string) func(*testing.T, *rig) agentconfig.MCPServer {
		return func(t *testing.T, _ *rig) agentconfig.MCPServer {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				http.Error(w, quote(req.Header.Get("Authorization")), http.StatusForbidden)
			}))
			t.Cleanup(srv.Close)
			return agentconfig.MCPServer{URL: srv.URL, SecretHeaders: map[string]agentconfig.SecretRef{"Authorization": {Secret: "TOKEN", Prefix: "Bearer "}}}
		}
	}
	for _, tc := range []struct {
		name   string
		secret string
		server func(*testing.T, *rig) agentconfig.MCPServer
		cause  mcpCause
	}{
		{"the value as it is", marker + "-plain", refusing(func(h string) string { return "refused key " + h }), causeForbidden},
		{"a long value", marker + strings.Repeat("-long", 200), refusing(func(h string) string { return "refused key " + h }), causeForbidden},
		{"a value quoted in JSON", marker + `"&\-quoted`, refusing(func(h string) string {
			data, _ := json.Marshal(map[string]string{"refused": h})
			return string(data)
		}), causeForbidden},
		{"a value stored with a final line break", marker + "-line\n", func(*testing.T, *rig) agentconfig.MCPServer {
			return agentconfig.MCPServer{Command: exe, Args: []string{refusingMCPArg}, SecretEnv: map[string]agentconfig.SecretRef{"FROM_SECRET": {Secret: "TOKEN"}}}
		}, causeOther},
		{"a value the document does not name", "unused", func(t *testing.T, r *rig) agentconfig.MCPServer {
			if err := piproc.WriteCommandEnv(r.cfg.CommandEnvPath, r.home, []string{"SESSION_SECRET=" + marker + "-session"}, r.cfg.Ownership); err != nil {
				t.Fatal(err)
			}
			return agentconfig.MCPServer{Command: exe, Args: []string{refusingMCPArg, r.cfg.CommandEnvPath}}
		}, causeOther},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &lockedWriter{}
			r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("ok") })
			r.cfg.Logger = slog.New(slog.NewTextHandler(logs, nil))
			doc := agentconfig.Document{MCPServers: map[string]agentconfig.MCPServer{"docs": tc.server(t, r)}}
			if missing := r.withMCP(doc, map[string]string{"TOKEN": tc.secret}); len(missing) > 0 {
				t.Fatalf("BuildMCP left out %v", missing)
			}
			res := r.turn(context.Background(), prompt("one", nil))
			if res.err != nil {
				t.Fatal(res.err)
			}
			res.complete(t)
			want := "pi: " + mcpReport{"docs", mcpFailed, tc.cause}.String() + "."
			if got := res.warnings(); !slices.Equal(got, []string{want}) {
				t.Errorf("the turn's warnings = %q, want %q", got, want)
			}
			log := logs.String()
			if !strings.Contains(log, `msg="pi: an MCP server needs attention" server=docs`) {
				t.Errorf("the sandbox log does not hold the failure:\n%s", log)
			}
			if strings.Contains(log, marker) || strings.Contains(log, "refused key") || strings.Contains(log, "refused: ") {
				t.Errorf("the sandbox log holds the server's own text:\n%s", log)
			}
		})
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
