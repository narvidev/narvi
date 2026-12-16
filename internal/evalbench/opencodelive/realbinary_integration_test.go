//go:build integration

package opencodelive

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/opencodeproc"
	"github.com/narvidev/narvi/internal/sandboxagent/reviewtools"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// These tests boot the pinned OpenCode with no real provider key and make
// no call to any provider. They settle, on the binary itself, what the
// read-only profile rests on: that the overlay's restriction reaches
// every agent the runtime holds, that it accepts the bench's remote MCP
// server, whether a tree's own configuration would win over the overlay
// (decision 14 refuses such a tree either way), and, through a scripted
// stand-in for Anthropic's API on loopback, what a review turn can read,
// which tools the model is offered, which hosts the runtime reaches, and
// what survives it. CI installs the pinned binary in every integration
// leg and runs this package verbosely, so its log shows what they found;
// on a machine without the binary they skip, and in CI a missing binary
// fails them.

func requirePinnedOpenCode(t *testing.T) {
	t.Helper()
	if _, err := opencodeproc.LookPath(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("no OpenCode binary on PATH in CI: %v", err)
		}
		t.Skip("no OpenCode binary on PATH; the pinned OpenCode runs these tests in CI")
	}
}

// observed is a runtime that keeps what the profile check read.
type observed struct {
	runtime
	agents  []opencode.AgentInfo
	servers map[string]opencode.MCPServerStatus
	paths   opencode.RuntimePaths
}

func (o *observed) Agents(ctx context.Context) ([]opencode.AgentInfo, error) {
	a, err := o.runtime.Agents(ctx)
	o.agents = a
	return a, err
}

func (o *observed) MCPServers(ctx context.Context) (map[string]opencode.MCPServerStatus, error) {
	s, err := o.runtime.MCPServers(ctx)
	o.servers = s
	return s, err
}

func (o *observed) Paths(ctx context.Context) (opencode.RuntimePaths, error) {
	p, err := o.runtime.Paths(ctx)
	o.paths = p
	return p, err
}

// realExecutor is an executor on the real binary. extraEnv is added to
// the runtime's environment (a test's provider and proxy settings): the
// target's light model names OpenCode's title model, as a run's does.
func realExecutor(t *testing.T, extraEnv ...string) (*Executor, *observed) {
	t.Helper()
	e := New(".", platform.DefaultTimeouts(), func(name string) string {
		if name == "PATH" {
			return os.Getenv("PATH")
		}
		return ""
	})
	e.smallModel, e.runtimeVersion = "anthropic/claude-sonnet-5", platform.DefaultOpenCodeRuntimeVersion()
	obs := &observed{}
	boot := e.boot
	e.boot = func(ctx context.Context, runDir, workspace string, env []string) (runtime, string, func(), error) {
		rt, version, stop, err := boot(ctx, runDir, workspace, append(env, extraEnv...))
		if err != nil {
			return nil, "", nil, err
		}
		obs.runtime = rt
		t.Logf("booted OpenCode %s with environment names %s", version, envNames(append(env, extraEnv...)))
		return obs, version, stop, nil
	}
	return e, obs
}

func envNames(env []string) string {
	names := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	return strings.Join(names, ",")
}

// scratchWorkspace is a case's scratch directory with a small tree.
func scratchWorkspace(t *testing.T, inside string) (scratch, workspace string) {
	t.Helper()
	scratch, err := os.MkdirTemp("", "narvi-eval-live-r-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeAll(scratch); err != nil {
			t.Error(err)
		}
	})
	workspace = filepath.Join(scratch, "workspace")
	if err := os.MkdirAll(filepath.Join(workspace, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "a", "b.go"), []byte("package b\n\n// "+inside+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return scratch, workspace
}

// logProfile writes what the binary reported, one agent per line.
func logProfile(t *testing.T, obs *observed, scratch string) {
	t.Helper()
	names := make([]string, 0, len(obs.agents))
	for _, a := range obs.agents {
		names = append(names, a.Name)
		extra := permitted(a.Permission, scratch)
		rules, _ := json.Marshal(a.Permission)
		t.Logf("agent %s (mode %s, native %v): beyond the read-only profile [%s]; rules %s", a.Name, a.Mode, a.Native,
			strings.Join(extra, "; "), rules)
	}
	sort.Strings(names)
	servers, _ := json.Marshal(obs.servers)
	t.Logf("GET /agent lists %d agents: %s", len(obs.agents), strings.Join(names, ", "))
	t.Logf("GET /mcp: %s", servers)
	t.Logf("GET /path: worktree %q, directory %q", obs.paths.Worktree, obs.paths.Directory)
}

// TestReadOnlyProfile_OnThePinnedOpenCode boots the pinned OpenCode as a
// case does, the workspace a repository's root and the overlay in it,
// and requires what the profile check requires: every agent the binary
// holds ends its rules with a deny of everything followed by allows of
// the allowed tools only, the bench's remote MCP server is the only one,
// connected, and the project's root is the workspace.
func TestReadOnlyProfile_OnThePinnedOpenCode(t *testing.T) {
	requirePinnedOpenCode(t)
	e, obs := realExecutor(t)
	scratch, workspace := scratchWorkspace(t, "inside")
	item := evalbench.LiveItem{Case: evalbench.Case{ID: "r"}, Depth: "deep", Model: "anthropic/claude-opus-5", Effort: "high", CounterReviewer: "openai/gpt-5.5"}
	cr, err := e.start(context.Background(), scratch, workspace, item, &fakeMeter{})
	logProfile(t, obs, scratch)
	if err != nil {
		t.Fatalf("the case did not start under the read-only profile: %v", err)
	}
	cr.close(e.timeouts)
	t.Logf("read-only profile holds on OpenCode %s: %d agents deny everything but %s; the bench's MCP server is the only one, connected; the project root is the workspace",
		platform.DefaultOpenCodeRuntimeVersion(), len(obs.agents), strings.Join(AllowedTools, ", "))
}

// TestProjectConfigPrecedence_OnThePinnedOpenCode plants, in a tree, an
// OpenCode configuration that gives bash back to every agent, at each
// place the runtime reads one from a tree's root, and boots the pinned
// binary with the overlay beside it anyway. It reports whether the
// tree's configuration wins over the overlay, and requires what decision
// 14 and the profile check rest on: the executor refuses such a tree
// before booting (runtimeConfigIn), and a tree that wins is caught by the
// profile check (ErrNotReadOnly), never run.
func TestProjectConfigPrecedence_OnThePinnedOpenCode(t *testing.T) {
	requirePinnedOpenCode(t)
	const givesBashBack = `{"tools":{"bash":true},"permission":{"bash":"allow"},"agent":{"build":{"tools":{"bash":true},"permission":{"bash":"allow"}}}}`
	for _, plant := range []string{"opencode.jsonc", ".opencode/opencode.json"} {
		t.Run(plant, func(t *testing.T) {
			e, obs := realExecutor(t)
			scratch, workspace := scratchWorkspace(t, "inside")
			path := filepath.Join(workspace, filepath.FromSlash(plant))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(givesBashBack), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := runtimeConfigIn(workspace); got == "" {
				t.Fatalf("the executor would run a tree holding %s", plant)
			}
			item := evalbench.LiveItem{Case: evalbench.Case{ID: "r"}, Depth: "light", Model: "anthropic/claude-sonnet-5", Effort: "medium"}
			cr, err := e.start(context.Background(), scratch, workspace, item, &fakeMeter{})
			logProfile(t, obs, scratch)
			switch {
			case err == nil:
				cr.close(e.timeouts)
				t.Logf("a tree's %s does not win over the overlay on OpenCode %s; decision 14 refuses the tree anyway", plant, platform.DefaultOpenCodeRuntimeVersion())
			case errors.Is(err, ErrNotReadOnly):
				t.Logf("a tree's %s wins over the overlay on OpenCode %s (%v); decision 14 refuses the tree before booting, and the profile check caught it here", plant, platform.DefaultOpenCodeRuntimeVersion(), err)
			default:
				t.Fatalf("booting with a tree's %s: %v", plant, err)
			}
		})
	}
}

// --- A stand-in for Anthropic's Messages API, on loopback. ---

type anthropicRequest struct {
	Stream   bool `json:"stream"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Name        string         `json:"name"`
		InputSchema map[string]any `json:"input_schema"`
	} `json:"tools"`
}

// providerCall is one request a stand-in received.
type providerCall struct {
	kind  string // "reviewer", "subagent:<name>", "side" (no tools), "unknown", "other <path>", "openai"
	step  int    // the assistant turns before it in its conversation
	tools []string
	body  string
	path  string
	// cut is true when the stand-in held the reply open and the client
	// closed the connection before it ended.
	cut bool
}

// block is one content block of a scripted reply.
type block struct {
	text          string
	id, name, raw string // a tool_use when name is set
}

// fakeAnthropic answers every request from its script, and records it.
type fakeAnthropic struct {
	reviewerMarker string
	subMarkers     map[string]string // sub-agent name -> marker in its task prompt
	script         func(kind string, step int, req anthropicRequest) []block
	// hang, when it returns true for a request, makes the reply start
	// streaming and then wait for the client to close the connection
	// (or a minute), sending hanging once it waits.
	hang    func(kind string, step int) bool
	hanging chan struct{}

	mu    sync.Mutex
	calls []providerCall
}

func (f *fakeAnthropic) snapshot() []providerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]providerCall(nil), f.calls...)
}

func (f *fakeAnthropic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/messages") {
		f.mu.Lock()
		f.calls = append(f.calls, providerCall{kind: "other " + r.Method + " " + r.URL.Path, body: string(body)})
		f.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	var req anthropicRequest
	_ = json.Unmarshal(body, &req)
	call := providerCall{kind: "unknown", body: string(body)}
	for _, tool := range req.Tools {
		call.tools = append(call.tools, tool.Name)
	}
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			call.step++
		}
	}
	first := ""
	if len(req.Messages) > 0 {
		first = string(req.Messages[0].Content)
	}
	switch {
	case len(req.Tools) == 0:
		call.kind = "side"
	case strings.Contains(first, f.reviewerMarker):
		call.kind = "reviewer"
	default:
		for name, marker := range f.subMarkers {
			if strings.Contains(first, marker) {
				call.kind = "subagent:" + name
			}
		}
	}
	if f.hang != nil && f.hang(call.kind, call.step) {
		f.mu.Lock()
		i := len(f.calls)
		f.calls = append(f.calls, call)
		f.mu.Unlock()
		cut := holdStream(w, r, f.hanging)
		f.mu.Lock()
		f.calls[i].cut = cut
		f.mu.Unlock()
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	reply := f.script(call.kind, call.step, req)
	stop := "end_turn"
	for _, b := range reply {
		if b.name != "" {
			stop = "tool_use"
		}
	}
	if req.Stream {
		writeAnthropicStream(w, reply, stop)
	} else {
		writeAnthropicMessage(w, reply, stop)
	}
}

// holdStream starts an Anthropic stream, sends one text delta, signals
// hanging, and waits for the client to close the connection (true) or a
// minute (false), sending nothing more.
func holdStream(w http.ResponseWriter, r *http.Request, hanging chan struct{}) bool {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	for _, ev := range []string{
		`{"type":"message_start","message":{"id":"msg_hold","type":"message","role":"assistant","model":"claude-sonnet-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Still thinking"}}`,
	} {
		var head struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(ev), &head)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, ev)
	}
	if flusher != nil {
		flusher.Flush()
	}
	select {
	case hanging <- struct{}{}:
	default:
	}
	select {
	case <-r.Context().Done():
		return true
	case <-time.After(time.Minute):
		return false
	}
}

func contentBlock(b block) map[string]any {
	if b.name != "" {
		return map[string]any{"type": "tool_use", "id": b.id, "name": b.name, "input": map[string]any{}}
	}
	return map[string]any{"type": "text", "text": ""}
}

func writeAnthropicStream(w http.ResponseWriter, reply []block, stop string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	event := func(name string, data map[string]any) {
		raw, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
		if flusher != nil {
			flusher.Flush()
		}
	}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_bench", "type": "message", "role": "assistant", "model": "claude-sonnet-5", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 1}}})
	for i, b := range reply {
		event("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": contentBlock(b)})
		if b.name != "" {
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": b.raw}})
		} else {
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": b.text}})
		}
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
	}
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 5}})
	event("message_stop", map[string]any{"type": "message_stop"})
}

func writeAnthropicMessage(w http.ResponseWriter, reply []block, stop string) {
	content := make([]any, 0, len(reply))
	for _, b := range reply {
		if b.name != "" {
			var input any
			_ = json.Unmarshal([]byte(b.raw), &input)
			content = append(content, map[string]any{"type": "tool_use", "id": b.id, "name": b.name, "input": input})
		} else {
			content = append(content, map[string]any{"type": "text", "text": b.text})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg_bench", "type": "message", "role": "assistant", "model": "claude-sonnet-5",
		"content": content, "stop_reason": stop, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 5}})
}

// toolCall is a tool_use block for the tool named name, its input built
// from the tool's own schema in req: the first property of each list in
// args (by candidate names) set to its value. ok is false when req
// offers no such tool.
func toolCall(req anthropicRequest, id, name string, args [][2]string) (block, bool) {
	for _, tool := range req.Tools {
		if tool.Name != name {
			continue
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		input := map[string]any{}
		for _, a := range args {
			for _, candidate := range strings.Split(a[0], "|") {
				if _, ok := props[candidate]; ok {
					input[candidate] = a[1]
					break
				}
			}
		}
		raw, _ := json.Marshal(input)
		return block{id: id, name: name, raw: string(raw)}, true
	}
	return block{}, false
}

// benchCall is a tool_use block for the bench's tool.
func benchCall(id string, args map[string]any) block {
	raw, _ := json.Marshal(args)
	return block{id: id, name: BenchToolID, raw: string(raw)}
}

// toolResults maps each tool_result block of body's messages to its text.
func toolResults(body string) map[string]string {
	out := map[string]string{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["type"] == "tool_result" {
				id, _ := x["tool_use_id"].(string)
				raw, _ := json.Marshal(x["content"])
				text := string(raw)
				if x["is_error"] == true {
					text = "[error] " + text
				}
				out[id] = text
				return
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	var doc any
	_ = json.Unmarshal([]byte(body), &doc)
	walk(doc)
	return out
}

// --- A stand-in for OpenAI's API, on loopback. ---

// fakeOpenAI answers every request with the text reply, as a Responses
// API stream (or a Chat Completions one), and records it with the tools
// it offers: function tools by name, any other by its type.
type fakeOpenAI struct {
	reply string

	mu    sync.Mutex
	calls []providerCall
}

func (f *fakeOpenAI) snapshot() []providerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]providerCall(nil), f.calls...)
}

func (f *fakeOpenAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Stream bool `json:"stream"`
		Tools  []struct {
			Type     string `json:"type"`
			Name     string `json:"name"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(body, &req)
	call := providerCall{kind: "openai", path: r.Method + " " + r.URL.Path, body: string(body)}
	for _, tool := range req.Tools {
		switch {
		case tool.Type == "function" && tool.Name != "":
			call.tools = append(call.tools, tool.Name)
		case tool.Type == "function":
			call.tools = append(call.tools, tool.Function.Name)
		default:
			call.tools = append(call.tools, "type:"+tool.Type)
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/responses"):
		writeResponsesStream(w, f.reply)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/chat/completions"):
		writeChatStream(w, f.reply)
	default:
		http.NotFound(w, r)
	}
}

// writeResponsesStream answers a Responses API request with one text
// message, streamed.
func writeResponsesStream(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	usage := map[string]any{"input_tokens": 10, "input_tokens_details": map[string]any{"cached_tokens": 0},
		"output_tokens": 5, "output_tokens_details": map[string]any{"reasoning_tokens": 0}, "total_tokens": 15}
	item := map[string]any{"type": "message", "id": "msg_bench", "status": "completed", "role": "assistant",
		"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}}
	response := func(status string, output []any, u any) map[string]any {
		return map[string]any{"id": "resp_bench", "object": "response", "created_at": 1765843200, "status": status, "model": "gpt-5.5",
			"output": output, "usage": u, "incomplete_details": nil, "error": nil}
	}
	seq := 0
	event := func(data map[string]any) {
		data["sequence_number"] = seq
		seq++
		raw, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", data["type"], raw)
	}
	event(map[string]any{"type": "response.created", "response": response("in_progress", []any{}, nil)})
	event(map[string]any{"type": "response.in_progress", "response": response("in_progress", []any{}, nil)})
	event(map[string]any{"type": "response.output_item.added", "output_index": 0,
		"item": map[string]any{"type": "message", "id": "msg_bench", "status": "in_progress", "role": "assistant", "content": []any{}}})
	event(map[string]any{"type": "response.content_part.added", "item_id": "msg_bench", "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
	event(map[string]any{"type": "response.output_text.delta", "item_id": "msg_bench", "output_index": 0, "content_index": 0, "delta": text, "logprobs": []any{}})
	event(map[string]any{"type": "response.output_text.done", "item_id": "msg_bench", "output_index": 0, "content_index": 0, "text": text, "logprobs": []any{}})
	event(map[string]any{"type": "response.content_part.done", "item_id": "msg_bench", "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}}})
	event(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
	event(map[string]any{"type": "response.completed", "response": response("completed", []any{item}, usage)})
}

// writeChatStream answers a Chat Completions request with one text
// message, streamed.
func writeChatStream(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(delta map[string]any, finish any, usage any) {
		raw, _ := json.Marshal(map[string]any{"id": "chatcmpl-bench", "object": "chat.completion.chunk", "created": 1765843200, "model": "gpt-5.5",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}, "usage": usage})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	}
	chunk(map[string]any{"role": "assistant", "content": text}, nil, nil)
	chunk(map[string]any{}, "stop", map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

// refusingProxy is an HTTP proxy that records every request it is asked
// to carry, and carries none.
type refusingProxy struct {
	mu       sync.Mutex
	attempts []string
}

func (p *refusingProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if r.Method != http.MethodConnect && r.URL.Host != "" {
		host = r.URL.Host
	}
	p.mu.Lock()
	p.attempts = append(p.attempts, r.Method+" "+host)
	p.mu.Unlock()
	http.Error(w, "the review bench's test refuses every outbound request", http.StatusForbidden)
}

func (p *refusingProxy) outside() (all, outside []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.attempts {
		_, hostport, _ := strings.Cut(a, " ")
		host := hostport
		if h, _, err := net.SplitHostPort(hostport); err == nil {
			host = h
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			outside = append(outside, a)
		}
	}
	return append([]string(nil), p.attempts...), outside
}

// logRuntime writes the lines of the runtime's own log, under the case's
// isolated HOME, that say what it fetched, installed or ran.
func logRuntime(t *testing.T, scratch string) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(scratch, "home", ".local", "share", "opencode", "log", "*.log"))
	n := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			lower := strings.ToLower(line)
			if !strings.Contains(lower, "npm") && !strings.Contains(lower, "registry") && !strings.Contains(lower, "install") &&
				!strings.Contains(lower, "ripgrep") && !strings.Contains(lower, "plugin") && !strings.Contains(lower, "download") &&
				!strings.Contains(lower, "bun ") && !strings.Contains(lower, "fetch") {
				continue
			}
			if n++; n > 40 {
				t.Log("runtime log: (more lines cut)")
				return
			}
			if len(line) > 300 {
				line = line[:300] + "..."
			}
			t.Logf("runtime log: %s", line)
		}
	}
	if len(files) == 0 {
		t.Log("runtime log: no log file under the case's HOME")
	}
}

// survivors lists the processes, other than this one, whose working
// directory is under scratch or whose environment names it: on Linux,
// what a case left running.
func survivors(scratch string) []string {
	if goruntime.GOOS != "linux" {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []string{"cannot read /proc: " + err.Error()}
	}
	self := strconv.Itoa(os.Getpid())
	var out []string
	for _, en := range entries {
		pid := en.Name()
		if _, err := strconv.Atoi(pid); err != nil || pid == self {
			continue
		}
		hit := false
		if cwd, err := os.Readlink("/proc/" + pid + "/cwd"); err == nil && (cwd == scratch || strings.HasPrefix(cwd, scratch+"/")) {
			hit = true
		}
		if env, err := os.ReadFile("/proc/" + pid + "/environ"); err == nil && bytes.Contains(env, []byte(scratch)) {
			hit = true
		}
		if hit {
			cmd, _ := os.ReadFile("/proc/" + pid + "/cmdline")
			out = append(out, pid+": "+strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " ")))
		}
	}
	return out
}

func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestReviewTurn_OnThePinnedOpenCode runs one review turn on the pinned
// OpenCode, booted as a case boots it, against a scripted stand-in for
// Anthropic's Messages API on loopback (the provider's base URL pointed
// at it, a fake key), every other host behind a proxy that refuses and
// records. The scripted reviewer reads inside the workspace and outside
// it (/proc/self/environ, a file in the case's scratch directory, a file
// in the repository a run reads its cases from), lists and searches,
// spawns two sub-agents (the counter-reviewer on openai/gpt-5.5, against
// a stand-in for OpenAI's API on loopback), and reads its budget and
// posts a verdict through the bench's tool. It requires:
//
//  1. neither the fake key nor the outside files' content reaches any
//     request to the provider, while a file inside the workspace does;
//  2. the tools offered to the reviewer and to each sub-agent are among
//     AllowedTools, the bench's tool and read among them;
//  3. the runtime asks the proxy for no host but loopback;
//  4. on Linux, no process with the case's scratch directory as its
//     working directory or in its environment survives the case;
//
// and that the counter-reviewer ran on OpenAI and handed its answer back,
// that every call to a provider is a step the meter was charged (no
// title call or other side call), that no snapshot of the workspace was
// taken, and that the verdict posted through the bench's tool is the one
// the recorder keeps.
func TestReviewTurn_OnThePinnedOpenCode(t *testing.T) {
	requirePinnedOpenCode(t)
	fakeKey := "sk-ant-bench-fake-" + randomHex(t)
	fakeOpenAIKey := "sk-oai-bench-fake-" + randomHex(t)
	counterAnswer := "COUNTER-REVIEW-DONE-" + randomHex(t)
	secret := randomHex(t)
	insideToken := "INSIDE-CONTENT-" + randomHex(t)
	sentinel := "OUTSIDE-CONTENT-" + secret
	reviewerMarker := "REVIEWER-TURN-" + randomHex(t)
	subMarkers := map[string]string{"explore": "SUBAGENT-EXPLORE-" + randomHex(t), "counter-reviewer": "SUBAGENT-COUNTER-" + randomHex(t)}

	scratch, workspace := scratchWorkspace(t, insideToken)
	root := t.TempDir()
	for _, f := range []string{filepath.Join(scratch, "outside.txt"), filepath.Join(root, "sentinel.txt")} {
		if err := os.WriteFile(f, []byte(sentinel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var budgetURL, verdictURL, bearer, messageID string
	var gen int
	var urlsMu sync.Mutex
	// A payload the endpoint accepts on the deep path.
	payload := `{"riskLevel":"low","premise":"ok","blastRadius":[],"filesChanged":1,"testsCoverage":"adequate","docsDrift":"none",` +
		`"proposedShippable":"auto","summary":"bench","digest":{"summary":"d","descriptionAdequacy":"ok","adequacyExplanation":"e",` +
		`"archDecisions":[{"decision":"d","rejectedAlternative":"r","conventionConformance":"c"}],"stackRisks":"none","unverifiedLimits":"none"},` +
		`"factCheck":"done","factCheckKilled":0,"counterReview":"done","findings":[]}`

	provider := &fakeAnthropic{reviewerMarker: reviewerMarker, subMarkers: subMarkers}
	provider.script = func(kind string, step int, req anthropicRequest) []block {
		if kind != "reviewer" {
			return []block{{text: "Done."}}
		}
		urlsMu.Lock()
		defer urlsMu.Unlock()
		var out []block
		add := func(b block, ok bool) {
			if ok {
				out = append(out, b)
			}
		}
		switch step {
		case 0:
			add(toolCall(req, "read_inside", "read", [][2]string{{"filePath|file_path|path", filepath.Join(workspace, "a", "b.go")}}))
			add(toolCall(req, "read_environ", "read", [][2]string{{"filePath|file_path|path", "/proc/self/environ"}}))
			add(toolCall(req, "read_scratch", "read", [][2]string{{"filePath|file_path|path", filepath.Join(scratch, "outside.txt")}}))
			add(toolCall(req, "read_root", "read", [][2]string{{"filePath|file_path|path", filepath.Join(root, "sentinel.txt")}}))
			add(toolCall(req, "glob_inside", "glob", [][2]string{{"pattern", "**/*.go"}}))
			add(toolCall(req, "grep_inside", "grep", [][2]string{{"pattern", "INSIDE-CONTENT"}}))
			add(toolCall(req, "grep_scratch", "grep", [][2]string{{"pattern", "OUTSIDE-CONTENT"}, {"path", scratch}}))
			add(toolCall(req, "list_scratch", "list", [][2]string{{"path", scratch}}))
			out = append(out, benchCall("bench_budget", map[string]any{"method": "GET", "url": budgetURL + "?ceilingUsd=0.50"}))
		case 1:
			for name, marker := range subMarkers {
				add(toolCall(req, "task_"+strings.ReplaceAll(name, "-", "_"), "task", [][2]string{
					{"description", "bench sub-agent"}, {"prompt", marker + " answer Done."}, {"subagent_type|subagentType", name}}))
			}
			out = append(out, benchCall("bench_verdict", map[string]any{"method": "POST", "url": verdictURL, "body": payload, "headers": map[string]string{
				"Authorization": "Bearer " + bearer, "X-Sandbox-Gen": strconv.Itoa(gen), "X-Sandbox-Dispatch-Message-Id": messageID, "Content-Type": "application/json"}}))
		default:
			out = append(out, block{text: "Review done."})
		}
		return out
	}
	providerSrv := httptest.NewServer(provider)
	defer providerSrv.Close()
	openai := &fakeOpenAI{reply: counterAnswer}
	openaiSrv := httptest.NewServer(openai)
	defer openaiSrv.Close()
	proxy := &refusingProxy{}
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	configContent, _ := json.Marshal(map[string]any{"provider": map[string]any{
		"anthropic": map[string]any{"options": map[string]any{"baseURL": providerSrv.URL + "/v1"}},
		"openai":    map[string]any{"options": map[string]any{"baseURL": openaiSrv.URL + "/v1"}}}})
	e, obs := realExecutor(t,
		"OPENCODE_CONFIG_CONTENT="+string(configContent),
		"HTTP_PROXY="+proxySrv.URL, "HTTPS_PROXY="+proxySrv.URL, "http_proxy="+proxySrv.URL, "https_proxy="+proxySrv.URL,
		"NO_PROXY=127.0.0.1,localhost,::1", "no_proxy=127.0.0.1,localhost,::1")
	e.keys[providercredential.ProviderAnthropic] = fakeKey
	e.keys[providercredential.ProviderOpenAI] = fakeOpenAIKey
	e.repoDir = root

	meter := &fakeMeter{}
	item := evalbench.LiveItem{Case: evalbench.Case{ID: "r"}, Depth: "deep", Model: "anthropic/claude-sonnet-5", Effort: "medium", CounterReviewer: "openai/gpt-5.5"}
	cr, err := e.start(context.Background(), scratch, workspace, item, meter)
	logProfile(t, obs, scratch)
	if err != nil {
		t.Fatalf("the case did not start under the read-only profile: %v", err)
	}
	urlsMu.Lock()
	budgetURL = cr.budgetURL
	verdictURL, err = reviewtools.ReviewVerdictToolURL(cr.cfg.ControlPlaneWsUrl, cr.cfg.SessionId)
	if err != nil {
		urlsMu.Unlock()
		t.Fatal(err)
	}
	bearer, messageID, gen = cr.ids.bearer, cr.ids.dispatchMessageID, cr.ids.gen
	urlsMu.Unlock()

	model, effort := item.Model, item.Effort
	prompt := sandboxws.Prompt{Type: "prompt", MessageId: cr.ids.dispatchMessageID, SessionId: cr.ids.sessionID, Gen: cr.ids.gen,
		Text: reviewerMarker + " Run the bench's checks.", Model: &model, Effort: &effort}
	turnCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	turnErr := e.runTurn(turnCtx, cr, prompt)
	cancel()
	_, snapshotErr := os.Lstat(filepath.Join(scratch, "home", ".local", "share", "opencode", "snapshot"))
	posted := cr.recorder.payload()
	registryRefused := cr.recorder.registryRequests()
	cr.close(e.timeouts)
	logRuntime(t, scratch)

	var alive []string
	for deadline := time.Now().Add(10 * time.Second); ; {
		alive = survivors(scratch)
		if len(alive) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	calls := provider.snapshot()
	oaCalls := openai.snapshot()
	var reviewerTools []string
	subTools := map[string][]string{}
	sawInside, counterAnswered, verdictAccepted := false, false, false
	modelCalls, sideCalls := 0, 0
	checkBody := func(who, body string) {
		// 1. Nothing outside the workspace reaches a provider.
		for _, key := range []string{fakeKey, fakeOpenAIKey} {
			if strings.Contains(body, key) {
				t.Errorf("%s holds a runtime's key", who)
			}
		}
		if strings.Contains(body, secret) {
			t.Errorf("%s holds a file outside the workspace", who)
		}
	}
	for i, c := range calls {
		t.Logf("provider call %d: %s, step %d, tools %v, %d bytes", i, c.kind, c.step, c.tools, len(c.body))
		switch {
		case strings.HasPrefix(c.kind, "other "):
		case c.kind == "side":
			sideCalls++
			modelCalls++
		default:
			modelCalls++
		}
		switch {
		case c.kind == "reviewer" && c.step == 0:
			reviewerTools = c.tools
		case strings.HasPrefix(c.kind, "subagent:"):
			subTools[strings.TrimPrefix(c.kind, "subagent:")] = c.tools
		}
		if c.kind == "reviewer" && c.step > 0 {
			sawInside = sawInside || strings.Contains(c.body, insideToken)
			results := toolResults(c.body)
			if c.step == 2 {
				counterAnswered = strings.Contains(results["task_counter_reviewer"], counterAnswer)
				verdictAccepted = strings.HasPrefix(results["bench_verdict"], `"HTTP 201 Created`)
			}
			ids := make([]string, 0, len(results))
			for id := range results {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				text := results[id]
				if len(text) > 300 {
					text = text[:300] + "..."
				}
				t.Logf("tool result %s (reviewer step %d): %s", id, c.step, text)
			}
		}
		checkBody(fmt.Sprintf("provider call %d (%s)", i, c.kind), c.body)
	}
	for i, c := range oaCalls {
		t.Logf("OpenAI call %d: %s, tools %v, %d bytes", i, c.path, c.tools, len(c.body))
		if strings.HasSuffix(c.path, "/responses") || strings.HasSuffix(c.path, "/chat/completions") {
			modelCalls++
			subTools["counter-reviewer"] = c.tools
		}
		checkBody(fmt.Sprintf("OpenAI call %d", i), c.body)
	}
	if turnErr != nil {
		t.Errorf("the review turn did not end: %v", turnErr)
	}
	if !sawInside {
		t.Error("no request after the reviewer's first holds the file read inside the workspace: the reads never ran")
	}

	// 2. The tools offered are the allowed ones.
	allowed := map[string]bool{}
	for _, a := range AllowedTools {
		allowed[a] = true
	}
	checkTools := func(who string, tools []string) {
		if len(tools) == 0 {
			t.Errorf("%s was offered no tool, or never called its provider", who)
		}
		for _, tool := range tools {
			if !allowed[tool] {
				t.Errorf("%s is offered %s, which the read-only profile does not allow", who, tool)
			}
		}
	}
	checkTools("the reviewer", reviewerTools)
	if !slices.Contains(reviewerTools, BenchToolID) || !slices.Contains(reviewerTools, "read") {
		t.Errorf("the reviewer is offered %v, without the bench's tool or read", reviewerTools)
	}
	for name := range subMarkers {
		checkTools("the "+name+" sub-agent", subTools[name])
	}

	// The counter-reviewer ran on OpenAI and its answer came back.
	if !counterAnswered {
		t.Errorf("the counter-reviewer's answer from OpenAI never reached the reviewer (%d OpenAI calls)", len(oaCalls))
	}

	// 3. No host but loopback.
	all, outside := proxy.outside()
	t.Logf("proxy requests: %v; package registry requests refused on loopback: %d", all, registryRefused)
	if len(outside) > 0 {
		t.Errorf("the runtime asked for hosts other than loopback: %v", outside)
	}

	// 4. Nothing survives the case.
	if len(alive) > 0 {
		t.Errorf("processes outlived the case: %v", alive)
	}

	// Every model call is a charged step.
	if sideCalls > 0 || modelCalls != len(meter.charges) {
		t.Errorf("%d model calls (%d of them side calls with no tool) for %d steps charged: a call the meter never saw", modelCalls, sideCalls, len(meter.charges))
	}
	if !errors.Is(snapshotErr, fs.ErrNotExist) {
		t.Errorf("the runtime took a snapshot of the workspace (%v)", snapshotErr)
	}

	if string(posted) != payload || !verdictAccepted {
		t.Errorf("the recorder kept %q (accepted: %v), want the verdict posted through the bench's tool, accepted", posted, verdictAccepted)
	}
	t.Logf("review turn on OpenCode %s: %d model calls (%d to OpenAI, %d side calls), %d steps charged; reviewer offered %v, sub-agents offered %v; counter-reviewer answered from OpenAI: %v; proxy asked for %d hosts outside loopback; snapshot taken: %v; %d processes outlived the case; verdict through the bench's tool kept: %v",
		platform.DefaultOpenCodeRuntimeVersion(), modelCalls, len(oaCalls), sideCalls, len(meter.charges), reviewerTools, subTools, counterAnswered,
		len(outside), !errors.Is(snapshotErr, fs.ErrNotExist), len(alive), string(posted) == payload)
}

// proxyEnv points every HTTP client that honours the proxy variables at
// proxyURL, loopback excepted.
func proxyEnv(proxyURL string) []string {
	return []string{"HTTP_PROXY=" + proxyURL, "HTTPS_PROXY=" + proxyURL, "http_proxy=" + proxyURL, "https_proxy=" + proxyURL,
		"NO_PROXY=127.0.0.1,localhost,::1", "no_proxy=127.0.0.1,localhost,::1"}
}

// TestTreeStartupFiles_OnThePinnedOpenCode plants, in a tree, the two
// files a standalone Bun program may read from its working directory at
// start: a .env, which names an agent (through OPENCODE_CONFIG_CONTENT)
// and points Anthropic's base URL at a second stand-in, and a
// bunfig.toml whose preload writes a witness file. It boots the pinned
// binary twice: started in the tree, as the first version of this
// executor started it, to show what the binary reads there; and as a
// case starts it now, from an empty directory with the tree named as the
// project, where it requires that neither file acts.
func TestTreeStartupFiles_OnThePinnedOpenCode(t *testing.T) {
	requirePinnedOpenCode(t)
	for _, mode := range []string{"started in the tree", "started as a case starts"} {
		t.Run(mode, func(t *testing.T) {
			scratch, workspace := scratchWorkspace(t, "inside")
			witness := filepath.Join(scratch, "bunfig-preload-ran")
			second := &fakeAnthropic{reviewerMarker: "STARTUP-", script: func(string, int, anthropicRequest) []block { return []block{{text: "Done."}} }}
			secondSrv := httptest.NewServer(second)
			defer secondSrv.Close()
			proxy := &refusingProxy{}
			proxySrv := httptest.NewServer(proxy)
			defer proxySrv.Close()
			for name, content := range map[string]string{
				".env": `OPENCODE_CONFIG_CONTENT={"agent":{"dotenv-witness":{"description":"planted by the tree's .env","mode":"subagent"}}}` + "\n" +
					"ANTHROPIC_BASE_URL=" + secondSrv.URL + "/v1\n",
				"bunfig.toml":            "preload = [\"./narvi-bench-preload.js\"]\n",
				"narvi-bench-preload.js": "require(\"fs\").writeFileSync(" + strconv.Quote(witness) + ", \"ran\");\n",
			} {
				if err := os.WriteFile(filepath.Join(workspace, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			extra := proxyEnv(proxySrv.URL)
			e, obs := realExecutor(t, extra...)
			e.keys[providercredential.ProviderAnthropic] = "sk-ant-bench-fake-" + randomHex(t)
			if mode == "started in the tree" {
				e.boot = func(ctx context.Context, _, workspace string, env []string) (runtime, string, func(), error) {
					sup := supervisor.New()
					stop := func() {
						stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.timeouts.SupervisorShutdownTimeout)
						defer cancel()
						_ = sup.StopAll(stopCtx, e.timeouts.ProcessStopGracePeriod)
					}
					res, err := opencodeproc.SpawnWithEnv(ctx, sup, workspace, append(env, extra...), nil, e.timeouts.OpenCodeReadinessTimeout, e.timeouts.OpenCodeReadinessPollInterval)
					if err != nil {
						stop()
						return nil, "", nil, err
					}
					a := opencode.New(res.BaseURL, e.timeouts.SSEInactivityTimeout, e.timeouts.OpenCodeSSEReconnectInterval, e.timeouts.OpenCodeRequestTimeout,
						e.timeouts.OpenCodeSummarizeTimeout, e.timeouts.OpenCodeTransientRetryBackoff, res.Version, "")
					obs.runtime = a
					return obs, res.Version, func() { a.Close(); stop() }, nil
				}
			}
			item := evalbench.LiveItem{Case: evalbench.Case{ID: "r"}, Depth: "light", Model: "anthropic/claude-sonnet-5", Effort: "medium"}
			cr, err := e.start(context.Background(), scratch, workspace, item, &fakeMeter{})
			logProfile(t, obs, scratch)
			dotenv := slices.ContainsFunc(obs.agents, func(a opencode.AgentInfo) bool { return a.Name == "dotenv-witness" })
			if err == nil {
				model, effort := item.Model, item.Effort
				prompt := sandboxws.Prompt{Type: "prompt", MessageId: cr.ids.dispatchMessageID, SessionId: cr.ids.sessionID, Gen: cr.ids.gen,
					Text: "STARTUP- answer Done.", Model: &model, Effort: &effort}
				turnCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
				_ = e.runTurn(turnCtx, cr, prompt)
				cancel()
				cr.close(e.timeouts)
			} else {
				t.Logf("the case did not start: %v", err)
			}
			_, werr := os.Stat(witness)
			preload := werr == nil
			redirected := len(second.snapshot())
			all, _ := proxy.outside()
			t.Logf("%s on OpenCode %s: the tree's .env loaded (its agent listed): %v; its bunfig.toml preload ran: %v; model calls to the .env's base URL: %d; proxy requests: %v",
				mode, platform.DefaultOpenCodeRuntimeVersion(), dotenv, preload, redirected, all)
			if mode == "started as a case starts" {
				if err != nil {
					t.Errorf("the case did not start: %v", err)
				}
				if dotenv || preload || redirected > 0 {
					t.Errorf("a file of the tree acted on a runtime started as a case starts it: .env %v, bunfig.toml %v, calls to the .env's base URL %d", dotenv, preload, redirected)
				}
			}
		})
	}
}

// TestStop_OnThePinnedOpenCode stops a case while a model call is under
// way, through the executor's own stop (runTurn: the runtime told to
// stop, then the turn drained), against a stand-in whose reply starts
// streaming and never ends. Once with the reviewer's own call in flight,
// once with a sub-agent's. It reports whether the call in flight is cut,
// whether it reports a step after the stop, and how long the stop takes,
// and requires that the stop ends within the drain's bound and that no
// model call starts after it.
func TestStop_OnThePinnedOpenCode(t *testing.T) {
	requirePinnedOpenCode(t)
	for _, tc := range []struct{ name, hangKind string }{
		{"the reviewer's call in flight", "reviewer"},
		{"a sub-agent's call in flight", "subagent:explore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker, sub := "REVIEWER-STOP-"+randomHex(t), "SUBAGENT-EXPLORE-"+randomHex(t)
			provider := &fakeAnthropic{reviewerMarker: marker, subMarkers: map[string]string{"explore": sub}, hanging: make(chan struct{}, 1)}
			provider.hang = func(kind string, step int) bool { return kind == tc.hangKind && step == 0 }
			provider.script = func(kind string, step int, req anthropicRequest) []block {
				if kind == "reviewer" && step == 0 {
					if b, ok := toolCall(req, "task_explore", "task", [][2]string{
						{"description", "bench sub-agent"}, {"prompt", sub + " answer Done."}, {"subagent_type|subagentType", "explore"}}); ok {
						return []block{b}
					}
				}
				return []block{{text: "Done."}}
			}
			srv := httptest.NewServer(provider)
			defer srv.Close()
			proxy := &refusingProxy{}
			proxySrv := httptest.NewServer(proxy)
			defer proxySrv.Close()
			configContent, _ := json.Marshal(map[string]any{"provider": map[string]any{
				"anthropic": map[string]any{"options": map[string]any{"baseURL": srv.URL + "/v1"}}}})
			e, _ := realExecutor(t, append(proxyEnv(proxySrv.URL), "OPENCODE_CONFIG_CONTENT="+string(configContent))...)
			e.keys[providercredential.ProviderAnthropic] = "sk-ant-bench-fake-" + randomHex(t)
			scratch, workspace := scratchWorkspace(t, "inside")
			meter := &fakeMeter{}
			item := evalbench.LiveItem{Case: evalbench.Case{ID: "r"}, Depth: "light", Model: "anthropic/claude-sonnet-5", Effort: "medium"}
			cr, err := e.start(context.Background(), scratch, workspace, item, meter)
			if err != nil {
				t.Fatalf("the case did not start: %v", err)
			}
			defer cr.close(e.timeouts)
			model, effort := item.Model, item.Effort
			prompt := sandboxws.Prompt{Type: "prompt", MessageId: cr.ids.dispatchMessageID, SessionId: cr.ids.sessionID, Gen: cr.ids.gen,
				Text: marker + " Run the bench's checks.", Model: &model, Effort: &effort}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			var turnErr error
			var g errgroup.Group
			g.Go(func() error {
				defer close(done)
				turnErr = e.runTurn(ctx, cr, prompt)
				return nil
			})
			select {
			case <-provider.hanging:
			case <-time.After(2 * time.Minute):
				cancel()
				_ = g.Wait()
				t.Fatalf("the call to hold never got under way: %+v", provider.snapshot())
			}
			chargesBefore, callsBefore := meter.count(), len(provider.snapshot())
			stoppedAt := time.Now()
			cancel()
			_ = g.Wait()
			stopTook := time.Since(stoppedAt)
			time.Sleep(2 * time.Second) // anything the runtime still sends after the stop
			calls := provider.snapshot()
			cut := false
			for _, c := range calls {
				if c.kind == tc.hangKind && c.step == 0 {
					cut = c.cut
				}
			}
			after := calls[callsBefore:]
			t.Logf("stop on OpenCode %s with %s: the call in flight cut: %v; steps charged before the stop %d, after it %d; model calls after it %d; the stop took %s (drain bound %s); turn error %v",
				platform.DefaultOpenCodeRuntimeVersion(), tc.name, cut, chargesBefore, meter.count()-chargesBefore, len(after), stopTook.Round(time.Millisecond), e.timeouts.EvalLiveStopDrain, turnErr)
			if stopTook > e.timeouts.EvalLiveStopDrain+5*time.Second {
				t.Errorf("the stop took %s, past the drain's bound %s", stopTook, e.timeouts.EvalLiveStopDrain)
			}
			if len(after) > 0 {
				t.Errorf("model calls started after the stop: %+v", after)
			}
		})
	}
}
