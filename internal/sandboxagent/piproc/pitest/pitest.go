// Package pitest holds what the real-binary tests of pi share: the
// installed pi's layout and pin, and a loopback fake of the Anthropic
// Messages endpoint (and of the Gemini one) that pi is pointed at through
// a test-only models.json. No test reaches a real provider. It is imported
// by tests only.
package pitest

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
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

	"github.com/narvidev/narvi/piruntime"
)

// RealModel is the model the fake answers as; pi's catalogue lists it,
// priced.
const RealModel = "claude-haiku-4-5"

// RepoRoot is the repository's root, the directory holding go.mod.
func RepoRoot(t testing.TB) string {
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

// RealLayout is the installed pi's layout (CI's `npm ci --ignore-scripts`
// in piruntime/) on the node on PATH; the agent directory is each slot's.
// Outside CI, a checkout without pi installed skips.
func RealLayout(t testing.TB) piruntime.Layout {
	t.Helper()
	root := RepoRoot(t)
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

// RealPin is the pin a spawn checks. CI runs the pinned Node, and a
// different one fails there; elsewhere the Node half of the pin is the
// local node's, said so, and pi's version is still checked.
func RealPin(t testing.TB, layout piruntime.Layout) piruntime.Pinned {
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

// Anthropic is a loopback Messages endpoint: it records every request and
// answers each with the events Respond returns for it.
type Anthropic struct {
	srv     *httptest.Server
	mu      sync.Mutex
	reqs    []Request
	respond func(n int, req Request) []map[string]any
	// held is closed once a response first reaches a Hold.
	held     chan struct{}
	heldOnce sync.Once
}

// Request is one request the fake received.
type Request struct {
	Path   string
	APIKey string
	Body   map[string]any
	Raw    string
}

// NewAnthropic starts a fake answering with respond, or "done" when nil.
func NewAnthropic(t testing.TB, respond func(n int, req Request) []map[string]any) *Anthropic {
	t.Helper()
	f := &Anthropic{respond: respond, held: make(chan struct{})}
	if f.respond == nil {
		f.respond = func(int, Request) []map[string]any { return TextReply("done") }
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// URL is the fake's base URL.
func (f *Anthropic) URL() string { return f.srv.URL }

// ModelsJSON is the models.json that points pi's anthropic and google
// providers at the fake, with extra merged into the anthropic provider
// (a "models" list, for instance).
func (f *Anthropic) ModelsJSON(extra map[string]any) string {
	anthropic := map[string]any{"baseUrl": f.srv.URL}
	maps.Copy(anthropic, extra)
	doc, _ := json.Marshal(map[string]any{"providers": map[string]any{
		"anthropic": anthropic,
		"google":    map[string]any{"baseUrl": f.srv.URL + "/v1beta"},
	}})
	return string(doc)
}

func (f *Anthropic) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := Request{Path: r.URL.Path, APIKey: r.Header.Get("X-Api-Key"), Raw: string(raw)}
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
	if len(events) == 1 && events[0]["type"] == "http_error" {
		status, _ := events[0]["status"].(int)
		body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": events[0]["message"]}})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, ev := range events {
		if ev["type"] == holdEvent {
			// What came before reaches pi; the rest never does, until pi
			// gives the request up.
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			f.heldOnce.Do(func() { close(f.held) })
			<-r.Context().Done()
			return
		}
		if d, ok := ev[pauseEvent].(time.Duration); ok {
			// What came before reaches pi, then nothing for d.
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-time.After(d):
				continue
			case <-r.Context().Done():
				return
			}
		}
		data, _ := json.Marshal(ev)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], data)
	}
}

// holdEvent marks where Hold stops a response.
const holdEvent = "pitest_hold"

// Hold is a response's end that never comes: the events before it are
// streamed, and the response then waits until pi drops the request (an
// abort, or pi's exit). Held is closed once one is reached.
func Hold() []map[string]any { return []map[string]any{{"type": holdEvent}} }

// pauseEvent marks where Pause suspends a response, holding for how long.
const pauseEvent = "pitest_pause"

// Pause is a silence of d in the middle of a response: the events before
// it reach pi, and the ones after it follow once d has passed.
func Pause(d time.Duration) []map[string]any {
	return []map[string]any{{pauseEvent: d}}
}

// Held is closed once a response first reaches a Hold.
func (f *Anthropic) Held() <-chan struct{} { return f.held }

// MessageStartUsing opens a streamed message reporting u's input, which a
// Hold may follow: a message in flight.
func MessageStartUsing(u Usage) []map[string]any {
	return []map[string]any{{"type": "message_start", "message": map[string]any{
		"id": "msg_fake", "type": "message", "role": "assistant", "model": RealModel, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": u.Input, "output_tokens": u.Output, "cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheWrite},
	}}}
}

// Requests returns every request so far.
func (f *Anthropic) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

// Usage is what one fake response reports it used.
type Usage struct {
	Input, Output, CacheRead, CacheWrite int
}

// DefaultUsage is the usage MessageEvents reports.
var DefaultUsage = Usage{Input: 10, Output: 5}

// MessageEvents is one streamed message ending with stopReason, using
// DefaultUsage, made of blocks.
func MessageEvents(stopReason string, blocks ...[]map[string]any) []map[string]any {
	return MessageEventsUsing(DefaultUsage, stopReason, blocks...)
}

// MessageEventsUsing is one streamed message reporting u.
func MessageEventsUsing(u Usage, stopReason string, blocks ...[]map[string]any) []map[string]any {
	evs := []map[string]any{{"type": "message_start", "message": map[string]any{
		"id": "msg_fake", "type": "message", "role": "assistant", "model": RealModel, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": u.Input, "output_tokens": 1, "cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheWrite},
	}}}
	for _, b := range blocks {
		evs = append(evs, b...)
	}
	return append(evs,
		map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": u.Output}},
		map[string]any{"type": "message_stop"},
	)
}

// TextBlock is one text block at index.
func TextBlock(index int, text string) []map[string]any {
	return []map[string]any{
		{"type": "content_block_start", "index": index, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": index, "delta": map[string]any{"type": "text_delta", "text": text}},
		{"type": "content_block_stop", "index": index},
	}
}

// ToolBlock is one tool call at index.
func ToolBlock(index int, id, tool string, input map[string]any) []map[string]any {
	in, _ := json.Marshal(input)
	return []map[string]any{
		{"type": "content_block_start", "index": index, "content_block": map[string]any{"type": "tool_use", "id": id, "name": tool, "input": map[string]any{}}},
		{"type": "content_block_delta", "index": index, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(in)}},
		{"type": "content_block_stop", "index": index},
	}
}

// TextReply is a message answering text.
func TextReply(text string) []map[string]any {
	return MessageEvents("end_turn", TextBlock(0, text))
}

// ToolReply is a message calling tool with input.
func ToolReply(tool string, input map[string]any) []map[string]any {
	return MessageEvents("tool_use", ToolBlock(0, "toolu_fake", tool, input))
}

// HTTPError makes the fake answer with an HTTP error, status and message.
func HTTPError(status int, message string) []map[string]any {
	return []map[string]any{{"type": "http_error", "status": status, "message": message}}
}

// SystemText is a request's system prompt, flattened.
func (r Request) SystemText() string { return Flatten(r.Body["system"]) }

// MessagesText is a request's messages, flattened.
func (r Request) MessagesText() string { return Flatten(r.Body["messages"]) }

// LastUserText is the text of a request's last user message.
func (r Request) LastUserText() string {
	msgs, _ := r.Body["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		if m, _ := msgs[i].(map[string]any); m["role"] == "user" {
			return Flatten(m["content"])
		}
	}
	return ""
}

// ToolNames are the tools a request declares, sorted.
func (r Request) ToolNames() []string {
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

// Flatten is every string under v, one per line, maps in key order.
func Flatten(v any) string {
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
