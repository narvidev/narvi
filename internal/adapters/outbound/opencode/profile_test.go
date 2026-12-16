package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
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
