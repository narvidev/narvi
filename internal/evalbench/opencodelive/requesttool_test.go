package opencodelive

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// seenRequest is what the stand-in recorder saw.
type seenRequest struct {
	method, uri, auth, body string
}

// connectTool serves a request tool over MCP on loopback, its requests
// going to a stand-in recorder that records them, and connects a client.
func connectTool(t *testing.T, verdict, budget string) (*mcp.ClientSession, *[]seenRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []seenRequest
	rec := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		mu.Lock()
		seen = append(seen, seenRequest{method: r.Method, uri: r.URL.RequestURI(), auth: r.Header.Get("Authorization"), body: buf.String()})
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	vu, _ := url.Parse(verdict)
	bu, _ := url.Parse(budget)
	tool := &requestTool{verdictURL: vu, budgetURL: bu, recorder: rec}
	srv := httptest.NewServer(tool.handler())
	t.Cleanup(srv.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, &seen
}

func toolText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// TestRequestTool: the tool makes exactly the verdict post and the
// cost-budget read, and refuses any other method, URL or host, before
// anything reaches the recorder.
func TestRequestTool(t *testing.T) {
	const (
		verdict = "http://127.0.0.1:4100/sessions/s1/review/verdict"
		budget  = "http://127.0.0.1:4100/review-cost-budget"
	)
	session, seen := connectTool(t, verdict, budget)

	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != ToolName || tools.Tools[0].Description != ToolDescription {
		t.Fatalf("tools/list = %+v, want the request tool alone", tools.Tools)
	}
	schema, _ := json.Marshal(tools.Tools[0].InputSchema)
	var gotSchema, wantSchema any
	_ = json.Unmarshal(schema, &gotSchema)
	_ = json.Unmarshal([]byte(ToolInputSchema), &wantSchema)
	if string(mustJSON(t, gotSchema)) != string(mustJSON(t, wantSchema)) {
		t.Errorf("input schema %s, want %s", schema, ToolInputSchema)
	}

	for _, tc := range []struct {
		name    string
		args    map[string]any
		allowed bool
		wantURI string
	}{
		{"the verdict post", map[string]any{"method": "POST", "url": verdict, "headers": map[string]string{"Authorization": "Bearer b"}, "body": `{"x":1}`}, true, "/sessions/s1/review/verdict"},
		{"the verdict post, method in lower case", map[string]any{"method": "post", "url": verdict}, true, "/sessions/s1/review/verdict"},
		{"the budget read", map[string]any{"method": "GET", "url": budget + "?ceilingUsd=0.50"}, true, "/review-cost-budget?ceilingUsd=0.50"},
		{"the budget read with no query", map[string]any{"method": "GET", "url": budget}, true, "/review-cost-budget"},
		{"a GET of the verdict URL", map[string]any{"method": "GET", "url": verdict}, false, ""},
		{"a POST to the budget URL", map[string]any{"method": "POST", "url": budget}, false, ""},
		{"a PUT of the verdict URL", map[string]any{"method": "PUT", "url": verdict}, false, ""},
		{"another path", map[string]any{"method": "GET", "url": "http://127.0.0.1:4100/sessions/s1/review/verdict/../../x"}, false, ""},
		{"another host", map[string]any{"method": "POST", "url": "http://localhost:4100/sessions/s1/review/verdict"}, false, ""},
		{"another port", map[string]any{"method": "GET", "url": "http://127.0.0.1:4101/review-cost-budget"}, false, ""},
		{"another scheme", map[string]any{"method": "POST", "url": "https://127.0.0.1:4100/sessions/s1/review/verdict"}, false, ""},
		{"an outside host", map[string]any{"method": "GET", "url": "http://example.com/review-cost-budget"}, false, ""},
		{"user info", map[string]any{"method": "GET", "url": "http://u:p@127.0.0.1:4100/review-cost-budget"}, false, ""},
		{"a query on the verdict post", map[string]any{"method": "POST", "url": verdict + "?x=1"}, false, ""},
		{"a fragment", map[string]any{"method": "GET", "url": budget + "#x"}, false, ""},
		{"an escaped path", map[string]any{"method": "GET", "url": "http://127.0.0.1:4100/review%2Dcost-budget"}, false, ""},
		{"an unknown argument", map[string]any{"method": "GET", "url": budget, "follow": true}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(*seen)
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolName, Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if tc.allowed {
				if res.IsError || !strings.HasPrefix(toolText(res), "HTTP 201 Created") || !strings.Contains(toolText(res), `{"ok":true}`) {
					t.Fatalf("result %q (error %v), want the recorder's answer", toolText(res), res.IsError)
				}
				if len(*seen) != before+1 || (*seen)[before].uri != tc.wantURI {
					t.Fatalf("the recorder saw %+v, want one request for %s", (*seen)[before:], tc.wantURI)
				}
				return
			}
			if !res.IsError {
				t.Errorf("result %q, want a refusal", toolText(res))
			}
			if len(*seen) != before {
				t.Errorf("a refused call reached the recorder: %+v", (*seen)[before:])
			}
		})
	}
	if got := (*seen)[0]; got.auth != "Bearer b" || got.body != `{"x":1}` || got.method != http.MethodPost {
		t.Errorf("the verdict post reached the recorder as %+v, want its header and body", got)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
