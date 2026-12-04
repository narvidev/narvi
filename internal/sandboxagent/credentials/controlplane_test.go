package credentials_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/credentials"
)

// cpOrigin is the control plane's own origin in the tests below: a wss
// control plane on a non-default port.
var cpOrigin = credentials.Origin{Scheme: "https", Host: "cp.narvi.example.test:8443"}

func descriptorWithPath(protocol, host, path string) *strings.Reader {
	return strings.NewReader("protocol=" + protocol + "\nhost=" + host + "\npath=" + path + "\n\n")
}

// TestGet_ControlPlaneHost_OnlyExactHostGetsTheBearer: git asking for the
// control plane's own origin (pushing to its push endpoint, technical plan
// §30.4) is answered locally with the gen and the sandbox bearer; a host
// that only resembles it, another port, or another protocol never is --
// such a request takes the ordinary mint, which the control plane refuses
// for any host but a supported code host.
func TestGet_ControlPlaneHost_OnlyExactHostGetsTheBearer(t *testing.T) {
	t.Parallel()
	minted := credentials.Credential{Username: "x-access-token", Password: "read-only-installation-token", ExpiresAt: time.Now().Add(time.Hour)}
	for _, tc := range []struct {
		name       string
		protocol   string
		host       string
		wantBearer bool
	}{
		{name: "the control plane's origin", protocol: "https", host: "cp.narvi.example.test:8443", wantBearer: true},
		{name: "the same origin in another case", protocol: "https", host: "CP.Narvi.Example.Test:8443", wantBearer: true},
		{name: "a host the origin's host ends", protocol: "https", host: "evilcp.narvi.example.test:8443"},
		{name: "a host the origin's host starts", protocol: "https", host: "cp.narvi.example.test.evil.test:8443"},
		{name: "a subdomain of the origin's host", protocol: "https", host: "x.cp.narvi.example.test:8443"},
		{name: "the origin's host without its port", protocol: "https", host: "cp.narvi.example.test"},
		{name: "the origin's host on another port", protocol: "https", host: "cp.narvi.example.test:443"},
		{name: "the origin over plain http", protocol: "http", host: "cp.narvi.example.test:8443"},
		{name: "the code host", protocol: "https", host: "github.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cache := &credentials.Cache{Dir: filepath.Join(t.TempDir(), "cache")}
			fetcher := &fakeFetcher{t: t, fetchResult: minted}
			got, ok, err := credentials.Get(context.Background(), descriptorWithPath(tc.protocol, tc.host, "sessions/s/git/widgets"), cache, fetcher,
				"sess-1", "the-sandbox-bearer", 3, testExpiryBuffer, false, cpOrigin)
			if err != nil {
				t.Fatalf("Get() error = %v", err)
			}
			gotBearer := ok && got.Password == "the-sandbox-bearer"
			if gotBearer != tc.wantBearer {
				t.Fatalf("Get() = %+v, %v; bearer answered %v, want %v", got, ok, gotBearer, tc.wantBearer)
			}
			if tc.wantBearer {
				if got.Username != "3" || fetcher.calls != 0 {
					t.Fatalf("username %q, %d fetches; want the gen, 3, and no fetch", got.Username, fetcher.calls)
				}
				return
			}
			if tc.protocol == "https" && fetcher.calls != 1 {
				t.Fatalf("%d fetches, want the ordinary mint", fetcher.calls)
			}
		})
	}

	// No origin at all (a zero Origin) answers nothing locally.
	cache := &credentials.Cache{Dir: filepath.Join(t.TempDir(), "cache")}
	fetcher := &fakeFetcher{t: t, fetchResult: minted}
	got, _, err := credentials.Get(context.Background(), descriptorWithPath("https", cpOrigin.Host, ""), cache, fetcher,
		"sess-1", "the-sandbox-bearer", 3, testExpiryBuffer, false, credentials.Origin{})
	if err != nil || got.Password == "the-sandbox-bearer" {
		t.Fatalf("Get() with no origin = %+v, %v; want the ordinary mint", got, err)
	}
}

// TestGet_ControlPlaneHost_NotCached: the bearer answer is never written
// to the credential cache, and a stale entry for the origin, should one
// exist, is never what answers it.
func TestGet_ControlPlaneHost_NotCached(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "cache")
	cache := &credentials.Cache{Dir: dir}
	if err := cache.Store(cpOrigin.Host+"/sessions/s/git/widgets", credentials.Credential{Username: "cached", Password: "cached-secret", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("Store: %v", err)
	}
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, ok, err := credentials.Get(context.Background(), descriptorWithPath("https", cpOrigin.Host, "sessions/s/git/widgets"), cache, &fakeFetcher{t: t, failOnFetch: true},
			"sess-1", "the-sandbox-bearer", 3, testExpiryBuffer, false, cpOrigin)
		if err != nil || !ok || got.Password != "the-sandbox-bearer" {
			t.Fatalf("Get() = %+v, %v, %v; want the bearer", got, ok, err)
		}
	}
	after, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("cache entries %d before, %d after; the bearer answer must never be cached", len(before), len(after))
	}
	for _, e := range after {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("the-sandbox-bearer")) {
			t.Fatalf("cache entry %s holds the sandbox bearer", e.Name())
		}
	}
}

// TestGet_PathKeysTheCache: each repository's read-only token is its own
// cache entry, so a second repository on the same host is fetched for
// rather than served the first one's token.
func TestGet_PathKeysTheCache(t *testing.T) {
	t.Parallel()
	cache := &credentials.Cache{Dir: filepath.Join(t.TempDir(), "cache")}
	fetcher := &fakeFetcher{t: t, fetchResult: credentials.Credential{Username: "x-access-token", Password: "tok", ExpiresAt: time.Now().Add(time.Hour)}}
	for _, step := range []struct {
		path        string
		wantFetches int
	}{
		{path: "acme/one.git", wantFetches: 1},
		{path: "acme/one.git", wantFetches: 1},
		{path: "other/two.git", wantFetches: 2},
	} {
		if _, _, err := credentials.Get(context.Background(), descriptorWithPath("https", "github.com", step.path), cache, fetcher,
			"sess-1", "tok", testGen, testExpiryBuffer, false, cpOrigin); err != nil {
			t.Fatalf("Get(%s): %v", step.path, err)
		}
		if fetcher.calls != step.wantFetches {
			t.Fatalf("after %s: %d fetches (last path %q), want %d", step.path, fetcher.calls, fetcher.lastPath, step.wantFetches)
		}
	}
	if fetcher.lastPath != "other/two.git" || fetcher.lastHost != "github.com" {
		t.Fatalf("last fetch for %s %s, want github.com other/two.git", fetcher.lastHost, fetcher.lastPath)
	}
}

// TestRunCredentialHelper_SendsReadOnlyAndPath: the helper's request to
// scm-credentials, through the real CPClient, asks for the read-only
// credential and names git's credential path, so the control plane mints
// for that one repository (technical plan §30.4).
func TestRunCredentialHelper_SendsReadOnlyAndPath(t *testing.T) {
	t.Parallel()
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"username": "x-access-token", "password": "read-only", "expiresAt": time.Now().Add(time.Hour)})
	}))
	t.Cleanup(srv.Close)
	client, err := credentials.NewCPClient("ws"+strings.TrimPrefix(srv.URL, "http")+"/sessions/s/ws?type=sandbox", 5*time.Second)
	if err != nil {
		t.Fatalf("NewCPClient: %v", err)
	}
	var stdout bytes.Buffer
	if err := credentials.RunGet(context.Background(), descriptorWithPath("https", "github.com", "acme/widgets.git"), &stdout,
		&credentials.Cache{Dir: filepath.Join(t.TempDir(), "cache")}, client, "s", "tok", 1, testExpiryBuffer, false, cpOrigin); err != nil {
		t.Fatalf("RunGet: %v", err)
	}
	if got["readOnly"] != true || got["path"] != "acme/widgets.git" || got["host"] != "github.com" {
		t.Fatalf("scm-credentials request = %v, want host github.com, readOnly true and path acme/widgets.git", got)
	}
	// For a push to the repository's own remote, no readOnly.
	got = nil
	if _, err := client.WithoutReadOnly().Fetch(context.Background(), "s", "tok", 1, "github.com", "acme/widgets.git", false); err != nil {
		t.Fatalf("Fetch without readOnly: %v", err)
	}
	if _, present := got["readOnly"]; present || got["path"] != "acme/widgets.git" {
		t.Fatalf("scm-credentials request for a push to the remote = %v, want no readOnly", got)
	}
	if !strings.Contains(stdout.String(), "password=read-only\n") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestControlPlaneOrigin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ws      string
		want    credentials.Origin
		wantErr bool
	}{
		{ws: "wss://cp.example.test/sessions/s/ws?type=sandbox", want: credentials.Origin{Scheme: "https", Host: "cp.example.test"}},
		{ws: "wss://cp.example.test:8443/sessions/s/ws", want: credentials.Origin{Scheme: "https", Host: "cp.example.test:8443"}},
		{ws: "ws://127.0.0.1:8080/sessions/s/ws", want: credentials.Origin{Scheme: "http", Host: "127.0.0.1:8080"}},
		{ws: "ws://cp.example.test/sessions/s/ws", wantErr: true},
		{ws: "https://cp.example.test/", wantErr: true},
	} {
		got, err := credentials.ControlPlaneOrigin(tc.ws)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("ControlPlaneOrigin(%q) = %+v, %v; want %+v, error %v", tc.ws, got, err, tc.want, tc.wantErr)
		}
	}
}

// TestGet_PushToRemoteNeverServedTheReadOnlyCachedToken: after a boot
// clone cached a read-only token for a repository, the credential helper
// of a push to that repository's own remote (its own cache scope, asking
// without readOnly) fetches its own credential rather than being served
// the cached read-only one, and the read-only entry stays the clone's.
func TestGet_PushToRemoteNeverServedTheReadOnlyCachedToken(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "cache")
	readOnly := credentials.Credential{Username: "x-access-token", Password: "read-only-token", ExpiresAt: time.Now().Add(time.Hour)}
	creator := credentials.Credential{Username: "x-access-token", Password: "push-credential", ExpiresAt: time.Now().Add(time.Hour)}

	clone := &fakeFetcher{t: t, fetchResult: readOnly}
	if got, _, err := credentials.Get(context.Background(), descriptorWithPath("https", "github.com", "acme/widgets.git"), &credentials.Cache{Dir: dir}, clone,
		"s", "tok", testGen, testExpiryBuffer, false, cpOrigin); err != nil || got.Password != "read-only-token" {
		t.Fatalf("the clone's Get = %+v, %v", got, err)
	}

	push := &fakeFetcher{t: t, fetchResult: creator}
	got, _, err := credentials.Get(context.Background(), descriptorWithPath("https", "github.com", "acme/widgets.git"), &credentials.Cache{Dir: dir, Scope: credentials.ScopePushToRemote}, push,
		"s", "tok", testGen, testExpiryBuffer, false, cpOrigin)
	if err != nil || got.Password != "push-credential" || push.calls != 1 {
		t.Fatalf("the push's Get = %+v, %v after %d fetches; want its own fetched credential, never the cached read-only token", got, err, push.calls)
	}

	again := &fakeFetcher{t: t, failOnFetch: true}
	if got, _, err := credentials.Get(context.Background(), descriptorWithPath("https", "github.com", "acme/widgets.git"), &credentials.Cache{Dir: dir}, again,
		"s", "tok", testGen, testExpiryBuffer, false, cpOrigin); err != nil || got.Password != "read-only-token" {
		t.Fatalf("a later fetch's Get = %+v, %v; want the read-only entry, untouched by the push", got, err)
	}
}
