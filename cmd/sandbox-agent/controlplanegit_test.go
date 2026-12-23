package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
)

func TestControlPlaneGitURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ws      string
		want    string
		wantErr bool
	}{
		{ws: "wss://cp.example.test/sessions/s1/ws?type=sandbox", want: "https://cp.example.test/sessions/s1/git/widgets"},
		{ws: "wss://cp.example.test:8443/sessions/s1/ws", want: "https://cp.example.test:8443/sessions/s1/git/widgets"},
		{ws: "ws://127.0.0.1:8080/sessions/s1/ws", want: "http://127.0.0.1:8080/sessions/s1/git/widgets"},
		{ws: "ws://cp.example.test/sessions/s1/ws", wantErr: true},
		{ws: "https://cp.example.test/sessions/s1/ws", wantErr: true},
	} {
		got, err := controlPlaneGitURL(tc.ws, "s1", "widgets")
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("controlPlaneGitURL(%q) = %q, %v; want %q, error %v", tc.ws, got, err, tc.want, tc.wantErr)
		}
	}
}

// TestControlPlanePushHardening_LoopbackHTTPOnly pins the one exception
// to "git speaks https only" (technical plan §30.4): a push to a loopback
// http control plane's own push endpoint, a local development control
// plane reached over ws://, allows http for that invocation; every other
// endpoint is https only, and a non-loopback http one is refused.
func TestControlPlanePushHardening_LoopbackHTTPOnly(t *testing.T) {
	t.Parallel()
	lastAllow := func(env []string) string {
		got := ""
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "GIT_ALLOW_PROTOCOL="); ok {
				got = v
			}
		}
		return got
	}
	for _, tc := range []struct {
		url       string
		wantArgs  string
		wantAllow string
		wantErr   bool
	}{
		{url: "https://cp.example.test/sessions/s1/git/widgets", wantAllow: "https"},
		{url: "http://127.0.0.1:8080/sessions/s1/git/widgets", wantArgs: "-c protocol.http.allow=always", wantAllow: "https:http"},
		{url: "http://localhost:8080/sessions/s1/git/widgets", wantArgs: "-c protocol.http.allow=always", wantAllow: "https:http"},
		{url: "http://[::1]:8080/sessions/s1/git/widgets", wantArgs: "-c protocol.http.allow=always", wantAllow: "https:http"},
		{url: "http://cp.example.test/sessions/s1/git/widgets", wantErr: true},
		{url: "http://127.0.0.1.cp.example.test/sessions/s1/git/widgets", wantErr: true},
		{url: "ftp://127.0.0.1/sessions/s1/git/widgets", wantErr: true},
	} {
		args, env, err := controlPlanePushHardening(tc.url)
		if tc.wantErr {
			if err == nil {
				t.Errorf("controlPlanePushHardening(%q) = %q, want an error", tc.url, args)
			}
			continue
		}
		if err != nil || strings.Join(args, " ") != tc.wantArgs || lastAllow(env) != tc.wantAllow {
			t.Errorf("controlPlanePushHardening(%q) = %q, GIT_ALLOW_PROTOCOL %q, %v; want %q, %q", tc.url, args, lastAllow(env), err, tc.wantArgs, tc.wantAllow)
		}
	}
}

// TestPushOneRepo_ViaControlPlane_RemoteRefusedBeforeSpawn: a push
// command that sets viaControlPlane and names a remote is refused before
// any git runs -- the endpoint is the only destination it can mean.
func TestPushOneRepo_ViaControlPlane_RemoteRefusedBeforeSpawn(t *testing.T) {
	h := newPushTestHandler(t, t.TempDir(), "widgets")
	h.cfg.SessionConfig = &sessionconfig.SessionConfig{ControlPlaneWsUrl: "wss://cp.example.test/sessions/s1/ws", SessionId: "s1"}
	before := h.sup.SpawnCount()
	_, err := h.pushOneRepo(sandboxws.PushReposElem{Name: "widgets", Branch: "main", Remote: pushTestStrPtr("origin")}, true)
	if err == nil || !strings.Contains(err.Error(), "names no remote") {
		t.Fatalf("pushOneRepo = %v, want a refusal naming the remote", err)
	}
	if n := h.sup.SpawnCount() - before; n != 0 {
		t.Fatalf("pushOneRepo spawned %d process(es), want 0", n)
	}
}

// TestPushOneRepo_ViaControlPlane_PushesToTheEndpoint: told to push
// through the control plane, pushOneRepo pushes to the control plane's
// push endpoint for the repo, not to the repo's own remote (which, here,
// names a host that does not exist) -- over https, and over http for a
// loopback ws:// control plane, the one case git is allowed http, and past
// a proxy configured for that url in the private repository. The stand-in endpoint asks for no credential, so this exercises the
// destination and the transport, not the credential helper (the real
// binary's tests do).
func TestPushOneRepo_ViaControlPlane_PushesToTheEndpoint(t *testing.T) {
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend not available at %s: %v", backend, err)
	}
	for _, tls := range []bool{false, true} {
		t.Run(map[bool]string{false: "loopback http", true: "https"}[tls], func(t *testing.T) {
			if tls {
				t.Setenv("GIT_SSL_NO_VERIFY", "true")
			}
			reposParent := t.TempDir()
			bare := filepath.Join(reposParent, "widgets.git")
			initBareRepoForPushTest(t, bare)
			handler := &cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_HTTP_EXPORT_ALL=1", "GIT_PROJECT_ROOT=" + reposParent}}
			const prefix = "/sessions/s1/git/widgets"
			var reached atomic.Int32
			front := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, prefix+"/") {
					http.NotFound(w, r)
					return
				}
				reached.Add(1)
				body, _ := io.ReadAll(r.Body)
				up := r.Clone(r.Context())
				up.URL.Path = "/widgets.git" + strings.TrimPrefix(r.URL.Path, prefix)
				up.Body, up.ContentLength, up.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
				handler.ServeHTTP(w, up)
			})
			var srv *httptest.Server
			wsScheme := "ws"
			if tls {
				srv, wsScheme = httptest.NewTLSServer(front), "wss"
			} else {
				srv = httptest.NewServer(front)
			}
			t.Cleanup(srv.Close)

			workspace := t.TempDir()
			h := newPushTestHandler(t, workspace, "widgets")
			h.cfg.SessionConfig = &sessionconfig.SessionConfig{
				ControlPlaneWsUrl: wsScheme + "://" + strings.TrimPrefix(strings.TrimPrefix(srv.URL, "https://"), "http://") + "/sessions/s1/ws?type=sandbox",
				SessionId:         "s1",
			}
			// A proxy for the endpoint's exact url, in the private
			// repository's own configuration, which only sandbox-agent
			// writes: the push overrides it, and the control shows it works.
			endpoint, err := controlPlaneGitURL(h.cfg.SessionConfig.ControlPlaneWsUrl, "s1", "widgets")
			if err != nil {
				t.Fatalf("controlPlaneGitURL: %v", err)
			}
			store := h.layout.Store("widgets").GitDir
			if out, err := exec.Command("git", "--git-dir="+store, "config", "http."+endpoint+".proxy", "http://127.0.0.1:1").CombinedOutput(); err != nil {
				t.Fatalf("git config: %v\n%s", err, out)
			}
			if out, err := exec.Command("git", "--git-dir="+store, "ls-remote", endpoint).CombinedOutput(); err == nil {
				t.Fatalf("control: git reached %s past the proxy, so the proxy key proves nothing\n%s", endpoint, out)
			}
			wantOut, err := exec.Command("git", "-C", filepath.Join(workspace, "widgets"), "rev-parse", "HEAD").CombinedOutput()
			if err != nil {
				t.Fatalf("rev-parse: %v\n%s", err, wantOut)
			}
			sha, err := h.pushOneRepo(sandboxws.PushReposElem{Name: "widgets", Branch: "main"}, true)
			if err != nil {
				t.Fatalf("pushOneRepo through the control plane: %v", err)
			}
			want := strings.TrimSpace(string(wantOut))
			gotOut, err := exec.Command("git", "--git-dir="+bare, "rev-parse", "main").CombinedOutput()
			if err != nil || strings.TrimSpace(string(gotOut)) != want || sha != want {
				t.Fatalf("endpoint's main = %q (%v), reported %s; want %s", gotOut, err, sha, want)
			}
			if n := reached.Load(); n < 2 {
				t.Fatalf("the endpoint was reached %d times, want the advertisement and the push", n)
			}
		})
	}
}

// TestHelperCPClient_PushToRemoteAsksWithoutReadOnly: the credential
// helper git runs for a push to the repository's own remote (no
// viaControlPlane) asks scm-credentials without readOnly, as an agent that
// predates the push endpoint did, so a control plane that serves that push
// its creator's credential still does during a mixed-version rollout;
// every other request asks for the read-only token. pushOneRepo's push to
// the remote carries the variable that says so.
func TestHelperCPClient_PushToRemoteAsksWithoutReadOnly(t *testing.T) {
	var bodies []map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got map[string]any
		_ = json.NewDecoder(r.Body).Decode(&got)
		mu.Lock()
		bodies = append(bodies, got)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"username": "x-access-token", "password": "p", "expiresAt": time.Now().Add(time.Hour)})
	}))
	t.Cleanup(srv.Close)
	ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/sessions/s1/ws?type=sandbox"
	for _, pushToRemote := range []bool{false, true} {
		client, err := helperCPClient(ws, 5*time.Second, func(k string) string {
			if pushToRemote && k == credentials.PushToRemoteEnv {
				return "1"
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Fetch(context.Background(), "s1", "tok", 1, "github.com", "acme/widgets.git", false); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || bodies[0]["readOnly"] != true || bodies[1]["readOnly"] != nil {
		t.Fatalf("requests %v: want readOnly on the first, and none for the push to the remote", bodies)
	}
	if c := helperCache("/tmp/cache", func(k string) string {
		if k == credentials.PushToRemoteEnv {
			return "1"
		}
		return ""
	}); c.Scope != credentials.ScopePushToRemote {
		t.Fatalf("helperCache for a push to the remote has scope %q, want %q", c.Scope, credentials.ScopePushToRemote)
	}
	if c := helperCache("/tmp/cache", func(string) string { return "" }); c.Scope != "" {
		t.Fatalf("helperCache for any other request has scope %q, want none", c.Scope)
	}
	found := false
	for _, kv := range remotePushEnv() {
		if kv == credentials.PushToRemoteEnv+"=1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("remotePushEnv() lacks %s=1", credentials.PushToRemoteEnv)
	}
}
