package opencode

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
)

// TestAgentsMCPServersAndPaths decodes GET /agent, GET /mcp and GET
// /path as the running server answers them, and reports a server that
// answers none of them.
func TestAgentsMCPServersAndPaths(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /agent", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"name":"build","mode":"primary","native":true,"options":{},"permission":[` +
			`{"permission":"*","pattern":"*","action":"allow"},{"permission":"bash","pattern":"*","action":"deny"}]}]`))
	})
	mux.HandleFunc("GET /path", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"home":"/h","state":"/s","config":"/c","worktree":"/w","directory":"/w/d"}`))
	})
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"bench":{"status":"connected"},"other":{"status":"failed","error":"refused"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a := New(srv.URL, testSSEInactivityTimeout, testReconnectInterval, testRequestTimeout, testSummarizeTimeout, testTransientRetryBackoff, testRuntimeVersion, testSandboxID)
	defer a.Close()

	agents, err := a.Agents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []AgentInfo{{Name: "build", Mode: "primary", Native: true, Permission: []AgentPermission{
		{Permission: "*", Pattern: "*", Action: "allow"}, {Permission: "bash", Pattern: "*", Action: "deny"},
	}}}
	if !reflect.DeepEqual(agents, want) {
		t.Errorf("Agents() = %+v, want %+v", agents, want)
	}
	servers, err := a.MCPServers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantServers := map[string]MCPServerStatus{"bench": {Status: "connected"}, "other": {Status: "failed", Error: "refused"}}
	if !reflect.DeepEqual(servers, wantServers) {
		t.Errorf("MCPServers() = %+v, want %+v", servers, wantServers)
	}

	paths, err := a.Paths(context.Background())
	if err != nil || paths != (RuntimePaths{Directory: "/w/d", Worktree: "/w"}) {
		t.Errorf("Paths() = %+v, %v", paths, err)
	}

	gone := httptest.NewServer(http.NotFoundHandler())
	defer gone.Close()
	b := New(gone.URL, testSSEInactivityTimeout, testReconnectInterval, testRequestTimeout, testSummarizeTimeout, testTransientRetryBackoff, testRuntimeVersion, testSandboxID)
	defer b.Close()
	if _, err := b.Agents(context.Background()); err == nil {
		t.Error("Agents() on a server without the route succeeded")
	}
	if _, err := b.MCPServers(context.Background()); err == nil {
		t.Error("MCPServers() on a server without the route succeeded")
	}
	if _, err := b.Paths(context.Background()); err == nil {
		t.Error("Paths() on a server without the route succeeded")
	}
}

// TestOptions_DirectoryAndSessionTitle: an adapter given a project
// directory names it on every request, the event stream's included, and
// one given a session title creates its sessions with it; an adapter
// given neither sends neither.
func TestOptions_DirectoryAndSessionTitle(t *testing.T) {
	type seen struct{ path, directory, body string }
	var mu sync.Mutex
	var requests []seen
	mux := http.NewServeMux()
	record := func(r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, seen{r.URL.Path, r.Header.Get("x-opencode-directory"), string(raw)})
		mu.Unlock()
	}
	mux.HandleFunc("GET /event", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /agent", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("POST /session", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		_, _ = w.Write([]byte(`{"id":"ses_1"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, tc := range []struct {
		name      string
		opts      Options
		wantDir   string
		wantTitle bool
	}{
		{"with both", Options{Directory: "/tmp/case/workspace", SessionTitle: "review bench"}, "/tmp/case/workspace", true},
		{"with neither", Options{}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			requests = nil
			mu.Unlock()
			a := NewWithOptions(srv.URL, testSSEInactivityTimeout, testReconnectInterval, testRequestTimeout, testSummarizeTimeout, testTransientRetryBackoff, testRuntimeVersion, testSandboxID, tc.opts)
			ctx, cancel := context.WithTimeout(context.Background(), testWait)
			defer cancel()
			if _, err := a.Agents(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := a.resolveSession(ctx, sandboxws.Prompt{}); err != nil {
				t.Fatal(err)
			}
			for {
				mu.Lock()
				n := len(requests)
				mu.Unlock()
				if n >= 3 || ctx.Err() != nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			a.Close()
			mu.Lock()
			defer mu.Unlock()
			paths := map[string]bool{}
			for _, r := range requests {
				paths[r.path] = true
				if r.directory != tc.wantDir {
					t.Errorf("%s named directory %q, want %q", r.path, r.directory, tc.wantDir)
				}
				if r.path == "/session" && (tc.wantTitle && !strings.Contains(r.body, `"title":"review bench"`) || !tc.wantTitle && r.body != "") {
					t.Errorf("POST /session body %q, want a title: %v (and no body without one)", r.body, tc.wantTitle)
				}
			}
			for _, p := range []string{"/event", "/agent", "/session"} {
				if !paths[p] {
					t.Errorf("no request to %s", p)
				}
			}
		})
	}
}
