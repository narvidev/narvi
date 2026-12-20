//go:build integration

package pi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/piruntime"
)

// codexRequest is one request the fake subscription API received.
type codexRequest struct {
	method, path, authorization, accountID string
}

// codexFake is a loopback fake of the API a ChatGPT account's models are
// served from: it records every request's credentials, refuses the
// WebSocket pi tries first, so pi falls back to server-sent events as it
// does when a WebSocket cannot open, and answers each streamed request
// with one text message.
type codexFake struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []codexRequest
}

func newCodexFake(t *testing.T) *codexFake {
	t.Helper()
	f := &codexFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *codexFake) serve(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	n := len(f.reqs)
	f.reqs = append(f.reqs, codexRequest{method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization"), accountID: r.Header.Get("Chatgpt-Account-Id")})
	f.mu.Unlock()
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/codex/responses") {
		http.NotFound(w, r)
		return
	}
	writeCodexStream(w, fmt.Sprintf("CODEX-REPLY-%d", n))
}

// streamed is every streamed model request, in order.
func (f *codexFake) streamed() []codexRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []codexRequest
	for _, r := range f.reqs {
		if r.method == http.MethodPost {
			out = append(out, r)
		}
	}
	return out
}

// all is every request the fake received.
func (f *codexFake) all() []codexRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]codexRequest(nil), f.reqs...)
}

// writeCodexStream answers a streamed request with one text message, as
// Responses events.
func writeCodexStream(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	usage := map[string]any{"input_tokens": 10, "input_tokens_details": map[string]any{"cached_tokens": 0},
		"output_tokens": 5, "output_tokens_details": map[string]any{"reasoning_tokens": 0}, "total_tokens": 15}
	item := map[string]any{"type": "message", "id": "msg_codex", "status": "completed", "role": "assistant",
		"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}}
	response := func(status string, output []any, u any) map[string]any {
		return map[string]any{"id": "resp_codex", "object": "response", "created_at": 1765843200, "status": status,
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
	event(map[string]any{"type": "response.output_item.added", "output_index": 0,
		"item": map[string]any{"type": "message", "id": "msg_codex", "status": "in_progress", "role": "assistant", "content": []any{}}})
	event(map[string]any{"type": "response.content_part.added", "item_id": "msg_codex", "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
	event(map[string]any{"type": "response.output_text.delta", "item_id": "msg_codex", "output_index": 0, "content_index": 0, "delta": text})
	event(map[string]any{"type": "response.output_text.done", "item_id": "msg_codex", "output_index": 0, "content_index": 0, "text": text})
	event(map[string]any{"type": "response.content_part.done", "item_id": "msg_codex", "output_index": 0, "content_index": 0,
		"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}}})
	event(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
	event(map[string]any{"type": "response.completed", "response": response("completed", []any{item}, usage)})
}

// chatGPTAccessToken is an access token shaped as the ChatGPT link's: a
// JWT whose payload carries the account id where pi reads it. Its
// signature is nothing pi checks.
func chatGPTAccessToken(accountID, marker string) string {
	enc := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.StdEncoding.EncodeToString(raw)
	}
	return enc(map[string]any{"alg": "none"}) + "." +
		enc(map[string]any{"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": accountID}, "marker": marker}) + ".signature"
}

// codexModel is an openai-codex model pi's catalogue lists, read from it.
func codexModel(t *testing.T) string {
	t.Helper()
	for _, p := range modelcatalog.PiCatalog().Providers {
		if p.ID == piruntime.ProviderOpenAICodex && len(p.Models) > 0 {
			return piruntime.ProviderOpenAICodex + "/" + p.Models[0].ID
		}
	}
	t.Fatal("pi's catalogue lists no openai-codex model")
	return ""
}

// TestRealPi_ChatGPTAccountTurn: on the pinned pi, a turn on a linked
// ChatGPT account's model reaches the subscription API (a loopback fake)
// with the link's access token as its bearer and the account id pi reads
// from it, read from the auth file alone, which holds no refresh token. A
// refreshed token restarts pi on the same session: the next turn carries
// it, in a new process that resumed the conversation.
func TestRealPi_ChatGPTAccountTurn(t *testing.T) {
	r := newRig(t, nil)
	codex := newCodexFake(t)
	var models map[string]map[string]any
	if err := json.Unmarshal([]byte(r.fake.ModelsJSON(nil)), &models); err != nil {
		t.Fatal(err)
	}
	models["providers"][piruntime.ProviderOpenAICodex] = map[string]any{"baseUrl": codex.srv.URL}
	doc, err := json.Marshal(models)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(piproc.SetTestAgentFiles(map[string]string{"models.json": string(doc)}))

	const account = "acct-narvi-test"
	expires := time.Now().Add(time.Hour).UnixMilli()
	tokenA, tokenB := chatGPTAccessToken(account, "A"), chatGPTAccessToken(account, "B")
	r.setChatGPT(&piruntime.ChatGPTToken{Access: tokenA, Expires: expires})
	model := codexModel(t)

	turn := func(name string, conversation *string) string {
		t.Helper()
		cmd := prompt(name, conversation)
		cmd.Model = &model
		res := r.turn(context.Background(), cmd)
		if res.err != nil {
			t.Fatalf("%s: %v", name, res.err)
		}
		if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: outcome %s (%v); the fake saw %+v", name, ec.Outcome, ec.Reason, codex.all())
		}
		return res.conversationID
	}
	conv := turn("TURN-ONE", nil)
	r.setChatGPT(&piruntime.ChatGPTToken{Access: tokenB, Expires: expires})
	turn("TURN-TWO", &conv)

	streamed := codex.streamed()
	if len(streamed) != 2 {
		t.Fatalf("pi streamed %d model requests, want 2: %+v", len(streamed), codex.all())
	}
	for i, want := range []string{tokenA, tokenB} {
		if streamed[i].authorization != "Bearer "+want || streamed[i].accountID != account {
			t.Errorf("request %d carried %q and account %q, want the bearer of token %d and %q", i, streamed[i].authorization, streamed[i].accountID, i, account)
		}
	}
	for _, req := range codex.all() {
		if req.authorization != "Bearer "+tokenA && req.authorization != "Bearer "+tokenB {
			t.Errorf("a request carried %q", req.authorization)
		}
	}
	if got := len(r.fake.Requests()); got != 0 {
		t.Errorf("the Anthropic fake got %d requests, want none: both turns ran on openai-codex", got)
	}
	if st := r.adapter.Stats(); st.Spawns != 2 || st.Resolutions[Resumed] != 1 {
		t.Errorf("%d processes, resolutions %v; want 2, the second resuming the conversation on the refreshed token", st.Spawns, st.Resolutions)
	}
}
