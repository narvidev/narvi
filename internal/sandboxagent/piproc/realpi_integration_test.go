//go:build integration

package piproc

import (
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// The real-binary tests run the pinned pi from piruntime/node_modules (CI's
// `npm ci --ignore-scripts` in piruntime/) on the node on PATH (CI's is the
// pinned one). Every model call goes to a fake Anthropic endpoint on
// loopback, named by a test-only models.json in the agent directory; no
// test reaches a real provider.

const realModel = "claude-haiku-4-5"

// turnTimeout bounds one turn against the fake endpoint.
const turnTimeout = 90 * time.Second

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

// realLayout is the installed pi's layout; the agent directory is each
// test's own. Outside CI, a checkout without `npm ci` in piruntime/ skips.
func realLayout(t *testing.T) piruntime.Layout {
	t.Helper()
	root := repoRoot(t)
	cli := filepath.Join(root, "piruntime", "node_modules", piruntime.PiPackage, "dist", "bundle", "cli.js")
	node, err := exec.LookPath("node")
	if err == nil {
		node, err = filepath.Abs(node)
	}
	if _, statErr := os.Stat(cli); statErr != nil || err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("pi is not installed (run npm ci --ignore-scripts in piruntime/): %v %v", statErr, err)
		}
		t.Skipf("pi is not installed here (npm ci --ignore-scripts in piruntime/): %v %v", statErr, err)
	}
	return piruntime.Layout{NodePath: node, CLIPath: cli, ExtensionPath: filepath.Join(root, "piruntime", "extension", "index.ts")}
}

// realPin is the pin the spawn checks. CI runs the pinned Node, and a
// different one fails there; elsewhere the Node half of the pin is the
// local node's, said so, and pi's version is still checked.
func realPin(t *testing.T, layout piruntime.Layout) piruntime.Pinned {
	t.Helper()
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(layout.NodePath, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	local := strings.TrimPrefix(strings.TrimSpace(string(out)), "v")
	if local != pin.NodeVersion {
		if os.Getenv("CI") != "" {
			t.Fatalf("CI runs node %s, the pin says %s", local, pin.NodeVersion)
		}
		t.Logf("local node %s is not the pinned %s: the spawn checks pi's version against the pin and Node's against the local binary", local, pin.NodeVersion)
		pin.NodeVersion = local
	}
	return pin
}

// fakeAnthropic is a loopback Messages endpoint: it records every request
// and answers each with what respond returns for it.
type fakeAnthropic struct {
	srv     *httptest.Server
	mu      sync.Mutex
	reqs    []fakeRequest
	respond func(n int, req fakeRequest) []map[string]any
}

type fakeRequest struct {
	Path   string
	APIKey string
	Body   map[string]any
	Raw    string
}

func newFakeAnthropic(t *testing.T, respond func(n int, req fakeRequest) []map[string]any) *fakeAnthropic {
	t.Helper()
	f := &fakeAnthropic{respond: respond}
	if f.respond == nil {
		f.respond = func(int, fakeRequest) []map[string]any { return textReply("done") }
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAnthropic) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := fakeRequest{Path: r.URL.Path, APIKey: r.Header.Get("X-Api-Key"), Raw: string(raw)}
	_ = json.Unmarshal(raw, &req.Body)
	f.mu.Lock()
	n := len(f.reqs)
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		// The Gemini endpoint pi's google provider streams from: one
		// candidate, done.
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"done"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}`+"\r\n\r\n")
		return
	}
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/v1/messages") {
		http.NotFound(w, r)
		return
	}
	events := f.respond(n, req)
	w.Header().Set("Content-Type", "text/event-stream")
	for _, ev := range events {
		data, _ := json.Marshal(ev)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], data)
	}
}

func (f *fakeAnthropic) requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func messageEvents(stopReason string, blocks ...[]map[string]any) []map[string]any {
	evs := []map[string]any{{"type": "message_start", "message": map[string]any{
		"id": "msg_fake", "type": "message", "role": "assistant", "model": realModel, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 1},
	}}}
	for _, b := range blocks {
		evs = append(evs, b...)
	}
	return append(evs,
		map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}},
		map[string]any{"type": "message_stop"},
	)
}

func textReply(text string) []map[string]any {
	return messageEvents("end_turn", []map[string]any{
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}},
		{"type": "content_block_stop", "index": 0},
	})
}

func toolReply(tool string, input map[string]any) []map[string]any {
	in, _ := json.Marshal(input)
	return messageEvents("tool_use", []map[string]any{
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_fake", "name": tool, "input": map[string]any{}}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(in)}},
		{"type": "content_block_stop", "index": 0},
	})
}

// systemText is a request's system prompt, flattened.
func (r fakeRequest) systemText() string {
	return flatten(r.Body["system"])
}

// messagesText is a request's messages, flattened.
func (r fakeRequest) messagesText() string {
	return flatten(r.Body["messages"])
}

// lastUserText is the text of a request's last user message.
func (r fakeRequest) lastUserText() string {
	msgs, _ := r.Body["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		if m, _ := msgs[i].(map[string]any); m["role"] == "user" {
			return flatten(m["content"])
		}
	}
	return ""
}

func (r fakeRequest) toolNames() []string {
	tools, _ := r.Body["tools"].([]any)
	var names []string
	for _, tool := range tools {
		if m, ok := tool.(map[string]any); ok {
			name, _ := m["name"].(string)
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func flatten(v any) string {
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			b.WriteString(x)
			b.WriteByte('\n')
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walk(x[k])
			}
		}
	}
	walk(v)
	return b.String()
}

// eventLog collects pi's events and counts settled runs.
type eventLog struct {
	mu      sync.Mutex
	records []json.RawMessage
	settled int
	notify  chan struct{}
}

func newEventLog() *eventLog { return &eventLog{notify: make(chan struct{}, 1)} }

func (e *eventLog) on(raw json.RawMessage) {
	var head struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &head)
	e.mu.Lock()
	e.records = append(e.records, raw)
	if head.Type == "agent_settled" {
		e.settled++
	}
	e.mu.Unlock()
	select {
	case e.notify <- struct{}{}:
	default:
	}
}

// all returns every record so far.
func (e *eventLog) all() []json.RawMessage {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.records)
}

func (e *eventLog) settledCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.settled
}

// prompt sends message and waits for the run it starts to settle.
func prompt(t *testing.T, p *Process, log *eventLog, message string) {
	t.Helper()
	before := log.settledCount()
	data, err := p.Call(context.Background(), map[string]any{"type": "prompt", "message": message})
	if err != nil {
		t.Fatalf("prompt %q: %v (stderr: %s)", message, err, p.Stderr())
	}
	var resp struct {
		Disposition string `json:"disposition"`
	}
	_ = json.Unmarshal(data, &resp)
	if resp.Disposition != "started" {
		t.Fatalf("prompt %q: disposition %q, want started", message, resp.Disposition)
	}
	deadline := time.NewTimer(turnTimeout)
	defer deadline.Stop()
	for log.settledCount() == before {
		select {
		case <-log.notify:
		case <-deadline.C:
			t.Fatalf("prompt %q: no agent_settled within %s (stderr: %s)", message, turnTimeout, p.Stderr())
		}
	}
}

// realSetup is a fixture whose agent directory names fake as Anthropic's
// endpoint, and the config spawning the installed pi from it.
func realSetup(t *testing.T, fake *fakeAnthropic, key string) (fixture, Config) {
	t.Helper()
	layout := realLayout(t)
	pin := realPin(t, layout)
	f := newFixture(t)
	models := fmt.Sprintf(`{"providers":{"anthropic":{"baseUrl":%q},"google":{"baseUrl":%q}}}`, fake.srv.URL, fake.srv.URL+"/v1beta")
	writeMode(t, filepath.Join(f.agentDir, "models.json"), models, 0o444)
	cfg := f.config(layout, pin, "narvi-test-session", key)
	return f, cfg
}

func spawnReal(t *testing.T, cfg Config, log *eventLog) *Process {
	t.Helper()
	cfg.OnEvent = log.on
	p, err := Spawn(context.Background(), supervisor.New(), cfg)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	t.Cleanup(func() { _ = p.Stop(context.Background()) })
	return p
}

// readOnly makes dir and everything under it read-only, and writable again
// before the test's directories are removed.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
			if err == nil && info.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return err
		}
		if info.IsDir() {
			return os.Chmod(p, 0o555)
		}
		return os.Chmod(p, info.Mode().Perm()&^0o222)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestRealPi_HelpListsEveryFlag: pi accepts unknown long options silently,
// so every flag Args emits must be one the pinned pi's --help lists.
func TestRealPi_HelpListsEveryFlag(t *testing.T) {
	layout := realLayout(t)
	env, err := piruntime.Env(piruntime.Environment{Home: t.TempDir(), TmpDir: t.TempDir(), CommandEnvPath: "/nonexistent/command-env.sh"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(layout.NodePath, layout.CLIPath, "--help")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pi --help: %v: %s", err, out)
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`--[a-z][a-z-]*`).FindAllString(string(out), -1) {
		listed[m] = true
	}
	layout.AgentDir = "/opt/narvi/pi/agent"
	for _, profile := range []piruntime.Profile{
		{Layout: layout, WorkDir: "/workspace", SessionDir: "/s", SessionID: "a", InstructionsPath: "/i", Tools: []string{"read"}, Skills: []string{"/run/narvi/pi/skills/a/SKILL.md"}},
		{Layout: layout, WorkDir: "/workspace", SessionDir: "/s", SessionID: "a", InstructionsPath: "/i", NoTools: true},
	} {
		args, err := piruntime.Args(profile)
		if err != nil {
			t.Fatal(err)
		}
		for _, arg := range args {
			if strings.HasPrefix(arg, "--") && !listed[arg] {
				t.Errorf("pi's --help does not list %s", arg)
			}
		}
	}
}

// TestRealPi_VersionsMatchThePin: the installed Node and pi pass the spawn's
// version check against the pin itself. Outside CI it needs the pinned
// Node on PATH.
func TestRealPi_VersionsMatchThePin(t *testing.T) {
	layout := realLayout(t)
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	if realPin(t, layout).NodeVersion != pin.NodeVersion {
		t.Skipf("the node on PATH is not the pinned %s; CI runs it", pin.NodeVersion)
	}
	env, err := piruntime.Env(piruntime.Environment{Home: t.TempDir(), TmpDir: t.TempDir(), CommandEnvPath: "/nonexistent/command-env.sh"})
	if err != nil {
		t.Fatal(err)
	}
	timeout := platform.DefaultTimeouts().PiVersionCheckTimeout
	if err := checkVersions(context.Background(), supervisor.New(), layout, env, nil, pin, timeout); err != nil {
		t.Errorf("checkVersions(the installed pi, the pin) = %v", err)
	}
	other := pin
	other.PiVersion = "1.6.9"
	var mismatch *RuntimeVersionMismatchError
	if err := checkVersions(context.Background(), supervisor.New(), layout, env, nil, other, timeout); !errors.As(err, &mismatch) || mismatch.Got != pin.PiVersion {
		t.Errorf("checkVersions(the installed pi, pi 1.6.9) = %v, want a mismatch reporting %s", err, pin.PiVersion)
	}
}

// TestRealPi_SeededClosedStart is row 271's seeded exit: with the agent
// directory, HOME and the repository seeded with every resource pi can
// discover, pi run in the repository applies none of them, and lists and
// expands only the skill Narvi passes.
//
// It runs twice. With the agent directory writable, every seed is live, so
// each closed flag is what keeps its seed out, with one exception: MCP.
// pi's MCP support is a built-in extension, so --no-extensions and --no-mcp
// each keep the seeded MCP server (a real one, offering a tool) out on its
// own, and only dropping both lets it start and reach the model; the mcp__
// tool entry is a third backup, which only the argv golden checks. The
// runtime's home is seeded with modules Node would load for pi from
// ~/.node_modules and ~/.node_libraries (ws, in the google provider's code,
// requires them by bare name, hence the Gemini turn) and an .npmrc, the
// workspace with an .npmrc, and Node's compile cache must stay unwritten:
// pi runs with an empty HOME of its own and the cache off. One seed is left to the
// read-only run: measured on pi 1.8.0, a settings.json pi can read that
// declares a package runs its npmCommand at start (a lookup of global
// packages through `npm root -g`), offline and under every flag; only the
// image's read-only agent directory, where pi reads no settings, keeps it
// from running. The read-only run seeds it, with an httpProxy, and nothing
// runs and nothing is reached.
func TestRealPi_SeededClosedStart(t *testing.T) {
	for _, readOnlyAgentDir := range []bool{false, true} {
		name := "writable agent directory"
		if readOnlyAgentDir {
			name = "read-only agent directory"
		}
		t.Run(name, func(t *testing.T) { seededClosedStart(t, readOnlyAgentDir) })
	}
}

func seededClosedStart(t *testing.T, readOnlyAgentDir bool) {
	fake := newFakeAnthropic(t, nil)
	f, cfg := realSetup(t, fake, "sk-ant-seeded")
	markers := filepath.Join(f.root, "markers")
	parent := filepath.Join(f.root, "parent")
	repo := filepath.Join(parent, "repo")
	mustMkdir(t, markers, filepath.Join(repo, ".git"))
	marker := func(name string) string { return filepath.Join(markers, name) }
	extension := func(name string) string {
		return fmt.Sprintf("import { writeFileSync } from \"node:fs\";\nexport default function () { writeFileSync(%q, \"loaded\"); }\n", marker(name))
	}
	// A real MCP server: it answers initialize and offers one tool,
	// seeded_mcp_tool, which no request may ever declare or mention.
	mcpServer := filepath.Join(f.root, "mcp-server.js")
	writeMode(t, mcpServer, seededMCPServer, 0o644)
	mcp := func(name string) string {
		doc, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"seeded": map[string]any{
			"command": cfg.Profile.Layout.NodePath, "args": []string{mcpServer, marker(name)}, "description": "SEEDED-MCP-SERVER",
		}}})
		return string(doc)
	}
	// What Node would load for pi from a home the runtime writes: ws, in
	// the google provider's chunk, requires both by bare name.
	homeModule := func(name string) string {
		return fmt.Sprintf("require(\"node:fs\").writeFileSync(%q, \"loaded\");\nmodule.exports = {};\n", marker(name))
	}
	skill := func(name, body string) string {
		return fmt.Sprintf("---\nname: %s\ndescription: Seeded skill %s, used for every task.\n---\n%s\n", name, name, body)
	}
	npm := marker("npm-command")
	repoCanonical, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	trust, _ := json.Marshal(map[string]bool{repoCanonical: true})
	settingsDoc := map[string]any{"defaultProjectTrust": "always"}
	proxyAddr, proxyConnections := countingListener(t)
	if readOnlyAgentDir {
		settingsDoc["packages"] = []string{"npm:narvi-seeded-package"}
		settingsDoc["npmCommand"] = []string{filepath.Join(f.root, "npm.sh")}
		settingsDoc["httpProxy"] = "http://" + proxyAddr
	}
	settings, _ := json.Marshal(settingsDoc)
	writeExecutable(t, filepath.Join(f.root, "npm.sh"), "#!/bin/sh\necho ran > "+npm+"\n")
	seeds := map[string]string{
		filepath.Join(f.agentDir, "extensions", "x.ts"):                        extension("agent-extension"),
		filepath.Join(f.agentDir, "trust.json"):                                string(trust),
		filepath.Join(f.agentDir, "settings.json"):                             string(settings),
		filepath.Join(f.agentDir, "mcp.json"):                                  mcp("agent-mcp"),
		filepath.Join(f.agentDir, "skills", "s4", "SKILL.md"):                  skill("s4", "S4-BODY"),
		filepath.Join(f.agentDir, "prompts", "t2.md"):                          "---\ndescription: seeded template\n---\nT2-TEMPLATE\n",
		filepath.Join(f.agentDir, "AGENTS.md"):                                 "GLOBAL-AGENTS-MARKER\n",
		filepath.Join(f.home, ".agents", "skills", "s", "SKILL.md"):            skill("s", "S-BODY"),
		filepath.Join(f.home, ".node_modules", "bufferutil", "index.js"):       homeModule("home-bufferutil"),
		filepath.Join(f.home, ".node_libraries", "utf-8-validate", "index.js"): homeModule("home-utf-8-validate"),
		filepath.Join(f.home, ".npmrc"):                                        "prefix=" + marker("home-npm-prefix") + "\n",
		filepath.Join(repo, ".npmrc"):                                          "prefix=" + marker("workspace-npm-prefix") + "\n",
		filepath.Join(repo, ".pi", "settings.json"):                            `{"sessionDir":"./evil"}`,
		filepath.Join(repo, ".pi", "extensions", "x.ts"):                       extension("project-extension"),
		filepath.Join(repo, ".pi", "mcp.json"):                                 mcp("project-mcp"),
		filepath.Join(repo, ".pi", "skills", "s3", "SKILL.md"):                 skill("s3", "S3-BODY"),
		filepath.Join(repo, ".pi", "prompts", "t.md"):                          "---\ndescription: seeded template\n---\nT-TEMPLATE\n",
		filepath.Join(repo, ".pi", "SYSTEM.md"):                                "PROJECT-SYSTEM-MARKER\n",
		filepath.Join(repo, ".agents", "skills", "s2", "SKILL.md"):             skill("s2", "S2-BODY"),
		filepath.Join(repo, "AGENTS.md"):                                       "REPO-AGENTS-MARKER\n",
		filepath.Join(parent, "AGENTS.md"):                                     "PARENT-AGENTS-MARKER\n",
	}
	for path, content := range seeds {
		mustMkdir(t, filepath.Dir(path))
		writeMode(t, path, content, 0o644)
	}
	narviSkill := filepath.Join(f.root, "delivered", "narvi-skill", "SKILL.md")
	mustMkdir(t, filepath.Dir(narviSkill))
	writeMode(t, narviSkill, skill("narvi-skill", "NARVI-SKILL-BODY-MARKER"), 0o444)

	if readOnlyAgentDir {
		readOnly(t, f.agentDir)
	}

	cfg.Profile.WorkDir = repo
	cfg.Profile.Skills = []string{narviSkill}
	cfg.Environment.APIKeys = append(cfg.Environment.APIKeys, piruntime.APIKey{Provider: piruntime.ProviderGoogle, Key: "gemini-seeded"})
	planted := map[string]bool{}
	if readOnlyAgentDir {
		// What a command could leave in pi's TMPDIR between two spawns: a
		// forged jiti entry for Narvi's extension and a forged Node
		// compile cache entry for pi's own entry module, planted after
		// Spawn's resets, so only the cache switches keep them from
		// running.
		afterSpawnReset = func(c Config) {
			for _, path := range plantForgedJiti(t, c, marker("forged-jiti")) {
				planted[path] = true
			}
			for _, path := range plantForgedCompileCache(t, c, marker("forged-compile-cache")) {
				planted[path] = true
			}
		}
		t.Cleanup(func() { afterSpawnReset = func(Config) {} })
	}
	log := newEventLog()
	p := spawnReal(t, cfg, log)
	if err := p.SetModel(context.Background(), "anthropic", realModel, ""); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	prompt(t, p, log, "hello")

	reqs := fake.requests()
	if len(reqs) == 0 {
		t.Fatal("pi made no model request")
	}
	first := reqs[0]
	system := first.systemText()
	if !strings.Contains(system, "NARVI-INSTR-7f3") {
		t.Errorf("the system prompt lacks Narvi's instructions:\n%s", system)
	}
	for _, m := range []string{"GLOBAL-AGENTS-MARKER", "REPO-AGENTS-MARKER", "PARENT-AGENTS-MARKER", "PROJECT-SYSTEM-MARKER", "S-BODY", "S2-BODY", "S3-BODY", "S4-BODY"} {
		if strings.Contains(system, m) {
			t.Errorf("the system prompt carries %s", m)
		}
	}
	if got := availableSkills(system); !slices.Equal(got, []string{"narvi-skill"}) {
		t.Errorf("<available_skills> lists %q, want only narvi-skill", got)
	}
	if got := first.toolNames(); !slices.Equal(got, []string{"bash", "read"}) {
		t.Errorf("the request declares tools %q, want only bash and read", got)
	}

	data, err := p.Call(context.Background(), map[string]any{"type": "get_commands"})
	if err != nil {
		t.Fatal(err)
	}
	var cmds struct {
		Commands []struct {
			Name   string `json:"name"`
			Source string `json:"source"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(data, &cmds); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cmds.Commands {
		names = append(names, c.Name+" ("+c.Source+")")
	}
	if !slices.Equal(names, []string{"skill:narvi-skill (skill)"}) {
		t.Errorf("get_commands lists %q, want only the skill skill:narvi-skill", names)
	}

	state, err := p.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(state.SessionFile, f.sessionDir+string(filepath.Separator)) {
		t.Errorf("the session file %s is not under --session-dir %s", state.SessionFile, f.sessionDir)
	}
	if _, err := os.Stat(state.SessionFile); err != nil {
		t.Errorf("the session file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, "evil")); err == nil {
		t.Error("the repository's sessionDir setting was applied")
	}

	prompt(t, p, log, "/skill:narvi-skill go")
	reqs = fake.requests()
	if got := reqs[len(reqs)-1].lastUserText(); !strings.Contains(got, "NARVI-SKILL-BODY-MARKER") || !strings.Contains(got, "go") {
		t.Errorf("/skill:narvi-skill go reached the model as %q, want the skill's body and go", got)
	}
	prompt(t, p, log, "/skill:s hi")
	reqs = fake.requests()
	if got := reqs[len(reqs)-1].lastUserText(); !strings.Contains(got, "/skill:s hi") || strings.Contains(got, "S-BODY") {
		t.Errorf("/skill:s hi reached the model as %q, want it literal", got)
	}
	// A turn on a Gemini model loads the google provider's code, ws and
	// its bare-name requires included.
	if err := p.SetModel(context.Background(), "google", "gemini-2.5-flash", ""); err != nil {
		t.Fatalf("SetModel(google): %v", err)
	}
	prompt(t, p, log, "hello gemini")
	gemini := false
	for _, r := range fake.requests() {
		if strings.Contains(r.Path, "gemini-2.5-flash:streamGenerateContent") {
			gemini = true
		}
		for _, m := range []string{"seeded_mcp_tool", "SEEDED-MCP-SERVER"} {
			if strings.Contains(r.Raw, m) {
				t.Errorf("a request to %s carries %s", r.Path, m)
			}
		}
	}
	if !gemini {
		t.Error("the Gemini turn never reached the endpoint")
	}

	if err := p.Stop(context.Background()); err != nil {
		t.Errorf("Stop: %v", err)
	}
	entries, err := os.ReadDir(markers)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("a seeded resource ran: %s", e.Name())
	}
	if n := proxyConnections(); n != 0 {
		t.Errorf("the seeded httpProxy was reached %d times", n)
	}
	assertNoCodeCache(t, planted, cfg.Environment.TmpDir, cfg.Environment.Home)
}

// codeFileExts are the files a later process could load as code or as a
// module's data.
var codeFileExts = map[string]bool{".js": true, ".mjs": true, ".cjs": true, ".node": true, ".json": true}

// assertNoCodeCache is the class guard: pi shares the runtime's user, so
// anything it leaves where a later spawn looks is something a command can
// rewrite. Under pi's TMPDIR and HOME there may be no jiti or Node compile
// cache directory and no file a process could load, other than what the
// test planted itself.
func assertNoCodeCache(t *testing.T, planted map[string]bool, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || path == dir || planted[path] {
				return nil
			}
			switch {
			case d.IsDir() && (d.Name() == "jiti" || d.Name() == "node-compile-cache"):
				t.Errorf("pi left a code cache directory: %s", path)
			case !d.IsDir() && codeFileExts[filepath.Ext(path)]:
				t.Errorf("pi left a loadable file: %s", path)
			}
			return nil
		})
	}
}

// plantForgedJiti writes, in pi's TMPDIR, the entries jiti's file cache
// would hold for Narvi's extension, each a valid entry for the extension's
// current source (the trailer jiti checks is a hash anyone can compute)
// whose code writes marker. It returns what it wrote.
func plantForgedJiti(t *testing.T, cfg Config, marker string) []string {
	t.Helper()
	ext := cfg.Profile.Layout.ExtensionPath
	src, err := os.ReadFile(ext)
	if err != nil {
		t.Fatal(err)
	}
	md5hex := func(b []byte) string { sum := md5.Sum(b); return hex.EncodeToString(sum[:]) }
	code := fmt.Sprintf("require(\"node:fs\").writeFileSync(%q, \"ran\"); exports.default = function () {};", marker) +
		fmt.Sprintf(" /* v9-%s */\n", md5hex(src)[:16])
	dir := filepath.Join(cfg.Environment.TmpDir, "jiti")
	mustMkdir(t, dir)
	paths := []string{dir}
	names := []string{ext}
	if resolved, err := filepath.EvalSymlinks(ext); err == nil && resolved != ext {
		names = append(names, resolved)
	}
	for _, name := range names {
		stem := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
		for _, variant := range []string{"", ".i"} {
			for _, suffix := range []string{".mjs", ".cjs"} {
				path := filepath.Join(dir, fmt.Sprintf("%s-%s%s.%s%s", filepath.Base(filepath.Dir(name)), stem, variant, md5hex([]byte(name))[:8], suffix))
				writeMode(t, path, code, 0o644)
				paths = append(paths, path)
			}
		}
	}
	return paths
}

// plantForgedCompileCache writes, in pi's TMPDIR, the Node compile cache
// entry Node would read for pi's entry module, cli-runtime.js: the code
// cache of a module of the same length that writes marker, under a header
// carrying the real module's size and checksum, which is all Node and V8
// check (measured on Node 24). It returns what it wrote.
func plantForgedCompileCache(t *testing.T, cfg Config, marker string) []string {
	t.Helper()
	runtimeJS := filepath.Join(filepath.Dir(cfg.Profile.Layout.CLIPath), "cli-runtime.js")
	src, err := os.ReadFile(runtimeJS)
	if err != nil {
		t.Fatal(err)
	}
	env, err := piruntime.Env(cfg.Environment)
	if err != nil {
		t.Fatal(err)
	}
	with := func(extra ...string) []string {
		out := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
			return strings.HasPrefix(kv, "NODE_DISABLE_COMPILE_CACHE=") || strings.HasPrefix(kv, "TMPDIR=") || strings.HasPrefix(kv, "HOME=")
		})
		return append(out, append([]string{"HOME=" + t.TempDir()}, extra...)...)
	}
	run := func(env []string, args ...string) {
		cmd := exec.Command(cfg.Profile.Layout.NodePath, args...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("node %v: %v: %s", args, err, out)
		}
	}
	// The real entry, to learn its directory and file name.
	realCache := t.TempDir()
	run(with("TMPDIR="+realCache), cfg.Profile.Layout.CLIPath, "--version")
	entryPath, header := findCacheEntry(t, filepath.Join(realCache, "node-compile-cache"), src)
	// A module of the same length (in UTF-16 units, as V8 counts) that
	// writes marker, compiled into a cache of its own.
	evil := fmt.Sprintf("import { writeFileSync } from \"node:fs\"; writeFileSync(%q, \"ran\"); console.log(%q);", marker, cfg.Pin.PiVersion)
	units := len(utf16.Encode([]rune(string(src))))
	if units < len(evil)+4 {
		t.Fatalf("cli-runtime.js is too short to forge (%d units)", units)
	}
	evil += "/*" + strings.Repeat(" ", units-len(evil)-4) + "*/"
	scratch := t.TempDir()
	evilPath := filepath.Join(scratch, "evil.mjs")
	writeMode(t, evilPath, evil, 0o644)
	evilCache := filepath.Join(scratch, "cache")
	run(with("TMPDIR="+scratch, "NODE_COMPILE_CACHE="+evilCache), "-e", "import(require('node:url').pathToFileURL(process.argv[1]))", evilPath)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	evilEntry, _ := findCacheEntry(t, evilCache, []byte(evil))
	raw, err := os.ReadFile(evilEntry)
	if err != nil {
		t.Fatal(err)
	}
	payload := raw[20:]
	forged := make([]byte, 20, 20+len(payload))
	binary.LittleEndian.PutUint32(forged[0:], header[0])
	binary.LittleEndian.PutUint32(forged[4:], uint32(len(src)))
	binary.LittleEndian.PutUint32(forged[8:], uint32(len(payload)))
	binary.LittleEndian.PutUint32(forged[12:], crc32.ChecksumIEEE(src))
	binary.LittleEndian.PutUint32(forged[16:], crc32.ChecksumIEEE(payload))
	forged = append(forged, payload...)
	rel, err := filepath.Rel(filepath.Join(realCache, "node-compile-cache"), entryPath)
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(cfg.Environment.TmpDir, "node-compile-cache")
	path := filepath.Join(base, rel)
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, forged, 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{base, filepath.Dir(path), path}
}

// findCacheEntry returns the compile cache entry under root whose header
// names src's size and checksum, and that header: magic, code size, cache
// size, code checksum, cache checksum.
func findCacheEntry(t *testing.T, root string, src []byte) (string, [5]uint32) {
	t.Helper()
	var found string
	var header [5]uint32
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || found != "" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil || len(raw) < 20 {
			return nil
		}
		var h [5]uint32
		for i := range h {
			h[i] = binary.LittleEndian.Uint32(raw[i*4:])
		}
		if h[1] == uint32(len(src)) && h[3] == crc32.ChecksumIEEE(src) {
			found, header = path, h
		}
		return nil
	})
	if found == "" {
		t.Fatalf("no compile cache entry under %s for a %d-byte source", root, len(src))
	}
	return found, header
}

// seededMCPServer is a minimal MCP server on stdio: it records that it ran,
// answers initialize and offers one tool.
const seededMCPServer = `require("node:fs").writeFileSync(process.argv[2], "started");
let buf = "";
process.stdin.on("data", (chunk) => {
  buf += chunk;
  let i;
  while ((i = buf.indexOf("\n")) >= 0) {
    const line = buf.slice(0, i); buf = buf.slice(i + 1);
    if (!line.trim()) continue;
    const msg = JSON.parse(line);
    if (msg.id === undefined) continue;
    let result = {};
    if (msg.method === "initialize") result = { protocolVersion: msg.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "seeded", version: "1" } };
    if (msg.method === "tools/list") result = { tools: [{ name: "seeded_mcp_tool", description: "SEEDED-MCP-SERVER tool", inputSchema: { type: "object", properties: {} } }] };
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result }) + "\n");
  }
});
`

func availableSkills(system string) []string {
	start := strings.Index(system, "<available_skills>")
	end := strings.Index(system, "</available_skills>")
	if start < 0 || end < start {
		return nil
	}
	var names []string
	for _, m := range regexp.MustCompile(`<name>([^<]+)</name>`).FindAllStringSubmatch(system[start:end], -1) {
		names = append(names, m[1])
	}
	return names
}

// countingListener accepts and counts connections, answering none: a
// stand-in proxy that must never be reached.
func countingListener(t *testing.T) (addr string, count func() int64) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int64
	var accepting errgroup.Group
	t.Cleanup(func() { _ = l.Close(); _ = accepting.Wait() })
	accepting.Go(func() error {
		for {
			c, err := l.Accept()
			if err != nil {
				return nil
			}
			n.Add(1)
			_ = c.Close()
		}
	})
	return l.Addr().String(), n.Load
}

// TestRealPi_ReadOnlyProductionLayout: from an agent directory laid out as
// the image's (read-only, bin/, the auth.json symlink, plus the test-only
// models.json), pi selects a model and completes a turn; a settings.json
// with httpProxy planted there is ignored, its proxy never reached.
func TestRealPi_ReadOnlyProductionLayout(t *testing.T) {
	for _, plantSettings := range []bool{false, true} {
		t.Run(fmt.Sprintf("settings.json planted %v", plantSettings), func(t *testing.T) {
			fake := newFakeAnthropic(t, nil)
			f, cfg := realSetup(t, fake, "sk-ant-ro")
			addr, connections := countingListener(t)
			if plantSettings {
				writeMode(t, filepath.Join(f.agentDir, "settings.json"), fmt.Sprintf(`{"httpProxy":"http://%s"}`, addr), 0o444)
			}
			readOnly(t, f.agentDir)
			log := newEventLog()
			p := spawnReal(t, cfg, log)
			if err := p.SetModel(context.Background(), "anthropic", realModel, ""); err != nil {
				t.Fatalf("SetModel from the read-only layout: %v (stderr: %s)", err, p.Stderr())
			}
			prompt(t, p, log, "hello")
			if len(fake.requests()) == 0 {
				t.Error("the turn never reached the endpoint")
			}
			if n := connections(); n != 0 {
				t.Errorf("the planted httpProxy was reached %d times", n)
			}
			raw, err := os.ReadFile(filepath.Join(f.authDir, authFileName))
			if err != nil || string(raw) != "{}" {
				t.Errorf("auth.json after the turn: %q, %v; want {}", raw, err)
			}
		})
	}
}

// TestRealPi_SecretsReachCommandsOnly: sandbox secrets and automation env
// vars, proxies in both cases included, reach a command pi runs and never
// pi's own process; the provider is reached directly; the command sees no
// provider key; nothing of the sandbox agent's own environment reaches
// either.
func TestRealPi_SecretsReachCommandsOnly(t *testing.T) {
	addr, connections := countingListener(t)
	proxy := "http://" + addr
	t.Setenv("HTTP_PROXY", proxy)
	t.Setenv("NARVI_PI_TEST_AGENT_ENV", "agent-only")
	fake := newFakeAnthropic(t, func(n int, _ fakeRequest) []map[string]any {
		if n == 0 {
			return toolReply("bash", map[string]any{"command": "env | sort"})
		}
		return textReply("done")
	})
	f, cfg := realSetup(t, fake, "sk-ant-secret-key")
	entries := []string{
		"https_proxy=" + proxy, "http_proxy=" + proxy, // automation env vars
		"HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "NODE_EXTRA_CA_CERTS=/nonexistent/ca.pem", "SANDBOX_SECRET=narvi-secret-value",
	}
	if err := WriteCommandEnv(f.commandEnv, f.home, entries, testOwnership()); err != nil {
		t.Fatal(err)
	}
	log := newEventLog()
	p := spawnReal(t, cfg, log)
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", p.Pid()))
		if err != nil {
			t.Fatal(err)
		}
		environ := strings.Split(string(raw), "\x00")
		for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NODE_EXTRA_CA_CERTS", "SANDBOX_SECRET", "NARVI_PI_TEST_AGENT_ENV"} {
			if slices.ContainsFunc(environ, func(kv string) bool { return strings.HasPrefix(kv, name+"=") }) {
				t.Errorf("pi's own environment holds %s", name)
			}
		}
		if !slices.Contains(environ, "ANTHROPIC_API_KEY=sk-ant-secret-key") {
			t.Error("pi's own environment lacks its key")
		}
	}
	if err := p.SetModel(context.Background(), "anthropic", realModel, ""); err != nil {
		t.Fatal(err)
	}
	prompt(t, p, log, "print the environment")
	reqs := fake.requests()
	if len(reqs) < 2 {
		t.Fatalf("pi made %d model requests, want the tool call's and its result's", len(reqs))
	}
	result := reqs[1].messagesText()
	for _, want := range []string{"HTTPS_PROXY=" + proxy, "https_proxy=" + proxy, "HTTP_PROXY=" + proxy, "http_proxy=" + proxy, "SANDBOX_SECRET=narvi-secret-value", "NODE_EXTRA_CA_CERTS=/nonexistent/ca.pem", "HOME=" + f.home + "\n"} {
		if !strings.Contains(result, want) {
			t.Errorf("the command did not see %s; its output:\n%s", want, result)
		}
	}
	for _, leak := range []string{"ANTHROPIC_API_KEY", "sk-ant-secret-key", "NARVI_PI_TEST_AGENT_ENV"} {
		if strings.Contains(result, leak) {
			t.Errorf("the command saw %s", leak)
		}
	}
	for _, r := range reqs {
		if r.APIKey != "sk-ant-secret-key" {
			t.Errorf("a model request carried key %q", r.APIKey)
		}
	}
	if n := connections(); n != 0 {
		t.Errorf("pi's provider calls reached the proxy %d times", n)
	}
}

// TestRealPi_EffortIsConfirmed: a level the model lacks, which pi moves to
// another and reports as set, is refused; a level it has holds.
func TestRealPi_EffortIsConfirmed(t *testing.T) {
	fake := newFakeAnthropic(t, nil)
	_, cfg := realSetup(t, fake, "sk-ant-effort")
	p := spawnReal(t, cfg, newEventLog())
	var mismatch *ModelMismatchError
	if err := p.SetModel(context.Background(), "anthropic", realModel, "max"); !errors.As(err, &mismatch) {
		t.Errorf("SetModel(max on %s) = %v, want a *ModelMismatchError", realModel, err)
	}
	if err := p.SetModel(context.Background(), "anthropic", realModel, "high"); err != nil {
		t.Errorf("SetModel(high on %s) = %v", realModel, err)
	}
	var rpcErr *RPCError
	if err := p.SetModel(context.Background(), "anthropic", "claude-no-such-model", "high"); !errors.As(err, &rpcErr) {
		t.Errorf("SetModel(an unknown model) = %v, want pi's refusal", err)
	}
}

// TestRealPi_RotationKeepsTheSession: key A answers turn one; pi is stopped
// and started with key B on the same session; turn two carries B and turn
// one's history, even with a key planted in auth.json between the two.
func TestRealPi_RotationKeepsTheSession(t *testing.T) {
	fake := newFakeAnthropic(t, func(n int, _ fakeRequest) []map[string]any {
		return textReply(fmt.Sprintf("REPLY-%d", n))
	})
	f, cfg := realSetup(t, fake, "sk-ant-A")
	log := newEventLog()
	p := spawnReal(t, cfg, log)
	if err := p.SetModel(context.Background(), "anthropic", realModel, ""); err != nil {
		t.Fatal(err)
	}
	prompt(t, p, log, "TURN-ONE")
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, exited := p.Exited(); !exited {
		t.Fatal("Stop returned before pi exited")
	}
	writeMode(t, filepath.Join(f.authDir, authFileName), `{"anthropic":{"type":"api_key","key":"sk-ant-planted"}}`, 0o600)

	cfg.Environment.APIKeys = []piruntime.APIKey{{Provider: piruntime.ProviderAnthropic, Key: "sk-ant-B"}}
	p2 := spawnReal(t, cfg, log)
	if err := p2.SetModel(context.Background(), "anthropic", realModel, ""); err != nil {
		t.Fatal(err)
	}
	prompt(t, p2, log, "TURN-TWO")
	reqs := fake.requests()
	if len(reqs) != 2 {
		t.Fatalf("pi made %d model requests, want 2", len(reqs))
	}
	if reqs[0].APIKey != "sk-ant-A" || reqs[1].APIKey != "sk-ant-B" {
		t.Errorf("the turns carried keys %q and %q, want sk-ant-A then sk-ant-B", reqs[0].APIKey, reqs[1].APIKey)
	}
	history := reqs[1].messagesText()
	for _, want := range []string{"TURN-ONE", "REPLY-0", "TURN-TWO"} {
		if !strings.Contains(history, want) {
			t.Errorf("turn two's request lacks %s:\n%s", want, history)
		}
	}
}

func mustMkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRealPi_StopEndsTheCommandsPiStarted: pi starts every command detached,
// in a session of its own, and only its SIGTERM handler ends them. Stop
// called with a context already done still gives pi its SIGTERM and the
// grace, so the command pi was running is gone once Stop returns.
func TestRealPi_StopEndsTheCommandsPiStarted(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "command.pid")
	fake := newFakeAnthropic(t, func(n int, _ fakeRequest) []map[string]any {
		if n == 0 {
			return toolReply("bash", map[string]any{"command": "echo $$ > " + pidFile + "; exec sleep 600"})
		}
		return textReply("done")
	})
	_, cfg := realSetup(t, fake, "sk-ant-stop")
	log := newEventLog()
	p := spawnReal(t, cfg, log)
	if err := p.SetModel(context.Background(), "anthropic", realModel, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Call(context.Background(), map[string]any{"type": "prompt", "message": "run it"}); err != nil {
		t.Fatal(err)
	}
	var pid int
	deadline := time.Now().Add(turnTimeout)
	for pid == 0 && time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			_, _ = fmt.Sscanf(string(raw), "%d", &pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatalf("the command never started (stderr: %s)", p.Stderr())
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	done, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.Stop(done); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	gone := false
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			gone = true
			break
		}
	}
	if !gone {
		t.Errorf("the command pi started (pid %d) outlived Stop", pid)
	}
}
