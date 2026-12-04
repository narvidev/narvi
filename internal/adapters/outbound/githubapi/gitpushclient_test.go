package githubapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// countingBody records whether anything read it, and whether it was
// closed.
type countingBody struct {
	r      io.Reader
	read   atomic.Int32
	closed atomic.Bool
}

func (b *countingBody) Read(p []byte) (int, error) { b.read.Add(1); return b.r.Read(p) }
func (b *countingBody) Close() error               { b.closed.Store(true); return nil }

// gitPushClientRig is a code host that counts the requests reaching it,
// and a client gated on liveRepo being the one live repository.
func gitPushClientRig(t *testing.T, liveRepo string) (*http.Client, *httptest.Server, *atomic.Int32) {
	t.Helper()
	var reached atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	client := NewGitPushClient(func(_ context.Context, repo string) bool { return repo == liveRepo })
	return client, srv, &reached
}

func TestGitPushClient_ShadowPostRefusedWithoutReadingBody(t *testing.T) {
	t.Parallel()
	client, srv, reached := gitPushClientRig(t, "acme/live")

	for _, path := range []string{"/acme/shadow.git/git-receive-pack", "/acme/shadow/git-receive-pack"} {
		body := &countingBody{r: strings.NewReader("0000PACK")}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatalf("POST %s to a repository that is not live: status %d, want an error", path, resp.StatusCode)
		}
		if n := body.read.Load(); n != 0 {
			t.Errorf("POST %s: the body was read %d times, want never", path, n)
		}
		if !body.closed.Load() {
			t.Errorf("POST %s: the refused request's body was not closed", path)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the code host was reached %d times, want never", n)
	}

	// The live repository's push and any GET pass.
	resp, err := client.Post(srv.URL+"/acme/live.git/git-receive-pack", "application/x-git-receive-pack-request", strings.NewReader("0000"))
	if err != nil {
		t.Fatalf("POST to the live repository: %v", err)
	}
	_ = resp.Body.Close()
	resp, err = client.Get(srv.URL + "/acme/shadow.git/info/refs?service=git-receive-pack")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	_ = resp.Body.Close()
	if n := reached.Load(); n != 2 {
		t.Fatalf("the code host was reached %d times, want 2 (the live push and the GET)", n)
	}
}

func TestGitPushClient_UnattributablePathRefused(t *testing.T) {
	t.Parallel()
	client, srv, reached := gitPushClientRig(t, "acme/live")
	for _, path := range []string{
		"/acme/live.git/git-upload-pack",
		"/live.git/git-receive-pack",
		"/x/acme/live.git/git-receive-pack",
		"/repos/acme/live/pulls",
		"//live.git/git-receive-pack",
		"/acme/.git/git-receive-pack",
	} {
		resp, err := client.Post(srv.URL+path, "application/x-git-receive-pack-request", strings.NewReader("0000"))
		if err == nil {
			_ = resp.Body.Close()
			t.Errorf("POST %s: status %d, want an error", path, resp.StatusCode)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Fatalf("the code host was reached %d times, want never", n)
	}
}

func TestGitPushClient_NeverFollowsRedirects(t *testing.T) {
	t.Parallel()
	var reachedTarget atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reachedTarget.Add(1) }))
	t.Cleanup(target.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusMovedPermanently)
	}))
	t.Cleanup(redirector.Close)

	resp, err := NewGitPushClient(nil).Get(redirector.URL + "/acme/live.git/info/refs?service=git-receive-pack")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMovedPermanently || reachedTarget.Load() != 0 {
		t.Fatalf("status %d, target reached %d times; want the 301 itself and the target never reached", resp.StatusCode, reachedTarget.Load())
	}
}
