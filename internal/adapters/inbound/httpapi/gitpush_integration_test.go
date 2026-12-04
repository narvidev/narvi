//go:build integration

package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/egressmode"
	"github.com/narvidev/narvi/internal/domain/gitpush"
	"github.com/narvidev/narvi/internal/platform"
)

// This file pins the control plane's push endpoint (technical plan
// §30.4) end to end: a real git client pushes, over TLS, to the real
// handlers wired to real Postgres rows, which forward to a real git
// smart-HTTP server (git http-backend behind net/http/cgi) standing in for
// the code host. What reached the code host is read back from its bare
// repository with git itself.

const (
	gitPushCreatorToken = "gho_creatorTokenThatStaysOnTheControlPlane"
	gitPushBearer       = "sandbox-bearer-for-the-push-endpoint"
	gitPushBranch       = "feature-x"
	gitPushRepoName     = "widgets"
)

// gitCodeHost is the code host: git http-backend serving root, behind a
// recorder of every request's credential and user agent, which also
// refuses a receive-pack request whose credential is not the creator's,
// as the code host does.
type gitCodeHost struct {
	root string
	cgi  *cgi.Handler

	mu       sync.Mutex
	requests []codeHostRequest
	// status, when set, answers every request with it, a
	// WWW-Authenticate challenge and a cookie.
	status int
}

type codeHostRequest struct {
	method, path, query, auth, userAgent string
	body                                 []byte
}

func (u *gitCodeHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Method == http.MethodPost {
		// The endpoint sends its push chunked, as git does for a large
		// one, and the code host accepts that; net/http/cgi refuses a
		// chunked body, so the stand-in buffers it and hands git
		// http-backend a length.
		body, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.TransferEncoding = nil
	}
	u.mu.Lock()
	u.requests = append(u.requests, codeHostRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization"), userAgent: r.UserAgent(), body: body})
	status := u.status
	u.mu.Unlock()
	if status != 0 {
		w.Header().Set("WWW-Authenticate", `Basic realm="code-host"`)
		http.SetCookie(w, &http.Cookie{Name: "code-host-session", Value: "secret"})
		http.Error(w, "code host says no", status)
		return
	}
	if _, password, ok := r.BasicAuth(); !ok || password != gitPushCreatorToken {
		w.Header().Set("WWW-Authenticate", `Basic realm="code-host"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	u.cgi.ServeHTTP(w, r)
}

func (u *gitCodeHost) snapshot() []codeHostRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]codeHostRequest(nil), u.requests...)
}

// posts counts the receive-pack POSTs that reached the code host.
func (u *gitCodeHost) posts() int {
	n := 0
	for _, r := range u.snapshot() {
		if r.method == http.MethodPost {
			n++
		}
	}
	return n
}

// gitPushRig is one session pushing one repo through the endpoint.
type gitPushRig struct {
	rig       testRig
	codeHost  *gitCodeHost
	front     *httptest.Server
	caFile    string
	session   sqlcgen.Session
	owner     string
	repo      string
	bare      string
	pushURL   string
	scratch   string
	gitEnv    []string
	reposJSON string
}

// gitPushOptions shapes a rig.
type gitPushOptions struct {
	// noDelivery leaves the sandbox with no push delivery under way.
	noDelivery bool
	// deps, when set, edits the handlers' dependencies.
	deps func(*httpapi.GitPushDeps)
	// reposJSON, when set, replaces the session's repos; "%s" is the
	// repo's owner/name.
	reposJSON string
	// bodyRead, when set, is closed the first time the push handler
	// reads a request's body: once it has authorized the request.
	bodyRead chan struct{}
}

// signalingBody closes signal on its first Read.
type signalingBody struct {
	io.ReadCloser
	once   sync.Once
	signal chan struct{}
}

func (b *signalingBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.signal) })
	return b.ReadCloser.Read(p)
}

func newGitPushRig(t *testing.T, opts gitPushOptions) *gitPushRig {
	t.Helper()
	ctx := context.Background()
	backend := gitHTTPBackend(t)
	g := &gitPushRig{
		rig:     newTestRig(t),
		owner:   "push-owner",
		repo:    fmt.Sprintf("widgets-%d", time.Now().UnixNano()),
		scratch: t.TempDir(),
	}
	g.gitEnv = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")

	root := filepath.Join(g.scratch, "code-host")
	g.bare = filepath.Join(root, g.owner, g.repo+".git")
	g.git(t, "", "init", "--bare", "-b", "main", g.bare)
	g.git(t, g.bare, "config", "http.receivepack", "true")
	// The code host offers push options, so the endpoint's narrowing of
	// its advertisement is what keeps a client from sending them.
	g.git(t, g.bare, "config", "receive.advertisePushOptions", "true")
	seed := filepath.Join(g.scratch, "seed")
	g.git(t, "", "clone", "-q", g.bare, seed)
	g.commit(t, seed, "README.md", "seed\n")
	g.git(t, seed, "push", "-q", "origin", "main", "main:"+gitPushBranch)

	g.codeHost = &gitCodeHost{root: root, cgi: &cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_HTTP_EXPORT_ALL=1", "GIT_PROJECT_ROOT=" + root}}}
	codeHostServer := httptest.NewServer(g.codeHost)
	t.Cleanup(codeHostServer.Close)

	g.reposJSON = fmt.Sprintf(`[{"name":%q,"url":"https://github.com/%s/%s.git","branch":%q}]`, gitPushRepoName, g.owner, g.repo, gitPushBranch)
	if opts.reposJSON != "" {
		g.reposJSON = strings.ReplaceAll(opts.reposJSON, "%s", g.owner+"/"+g.repo)
	}
	g.session = createSessionWithGitHubIdentityAndRepos(ctx, t, g.rig, gitPushCreatorToken, g.reposJSON)
	createSandboxWithToken(ctx, t, g.rig, g.session.ID, gitPushBearer)
	moveSandboxStatus(ctx, t, g.rig, g.session.ID, sqlcgen.SandboxStatusReady)
	if !opts.noDelivery {
		pushDecided(false).apply(ctx, t, g.rig, g.session.ID)
		deliveryStarted.apply(ctx, t, g.rig, g.session.ID)
	}

	deps := httpapi.GitPushDeps{
		Sessions:           g.rig.sessions,
		Sandboxes:          g.rig.sandboxes,
		Users:              g.rig.users,
		Identities:         g.rig.identities,
		PRSessions:         g.rig.prSessions,
		Outbox:             g.rig.outbox,
		TokenEncryptionKey: g.rig.tokenEncryptionKey,
		CodeHost: githubapi.NewGitPushCodeHost(func(ctx context.Context, repoFullName string) bool {
			return egressmode.Resolve(ctx, egressmode.Deps{RepoSettings: g.rig.repoSettings}, repoFullName).Live()
		}, func(owner, repo string) string { return codeHostServer.URL + "/" + owner + "/" + repo + ".git" }),
		Timeouts: platform.DefaultTimeouts(),
	}
	if opts.deps != nil {
		opts.deps(&deps)
	}
	router := chi.NewRouter()
	router.Get("/sessions/{sessionID}/git/{repoName}/info/refs", httpapi.GitPushInfoRefs(deps))
	receivePack := httpapi.GitPushReceivePack(deps)
	router.Post("/sessions/{sessionID}/git/{repoName}/git-receive-pack", func(w http.ResponseWriter, r *http.Request) {
		if opts.bodyRead != nil {
			r.Body = &signalingBody{ReadCloser: r.Body, signal: opts.bodyRead}
		}
		receivePack(w, r)
	})
	g.front = httptest.NewTLSServer(router)
	t.Cleanup(g.front.Close)
	g.caFile = filepath.Join(g.scratch, "ca.pem")
	if err := os.WriteFile(g.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: g.front.Certificate().Raw}), 0o600); err != nil {
		t.Fatalf("write the front's certificate: %v", err)
	}
	g.pushURL = g.front.URL + "/sessions/" + g.session.ID.String() + "/git/" + gitPushRepoName
	return g
}

// gitHTTPBackend is git's own smart-HTTP CGI, or a skip.
func gitHTTPBackend(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend not available at %s: %v", backend, err)
	}
	return backend
}

// git runs git in dir with a throwaway identity, failing the test on error.
func (g *gitPushRig) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := g.tryGit(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

func (g *gitPushRig) tryGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	cmd.Env = g.gitEnv
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// commit writes name with content in dir and commits it.
func (g *gitPushRig) commit(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	g.git(t, dir, "add", name)
	g.git(t, dir, "commit", "-q", "-m", "change "+name)
	return g.git(t, dir, "rev-parse", "HEAD")
}

// workClone is a clone of the code host's repository on the session's
// branch, standing in for the sandbox's worktree.
func (g *gitPushRig) workClone(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(g.scratch, fmt.Sprintf("work-%d", time.Now().UnixNano()))
	g.git(t, "", "clone", "-q", "-b", gitPushBranch, g.bare, dir)
	return dir
}

// push runs `git push <extra...> <the endpoint> <refspecs...>` from dir,
// trusting the front's certificate and answering its challenge with the
// gen and bearer, as sandbox-agent's credential helper does.
func (g *gitPushRig) push(dir string, extra []string, refspecs ...string) (string, error) {
	helper := fmt.Sprintf("!f() { echo username=1; echo password=%s; }; f", gitPushBearer)
	args := []string{"-c", "http.sslCAInfo=" + g.caFile, "-c", "credential.helper=", "-c", "credential.helper=" + helper, "push"}
	args = append(args, extra...)
	args = append(append(args, g.pushURL), refspecs...)
	return g.tryGit(dir, args...)
}

// ref is the code host's value of ref, or "" when it has none.
func (g *gitPushRig) ref(t *testing.T, ref string) string {
	t.Helper()
	out, err := g.tryGit("", "--git-dir="+g.bare, "rev-parse", "--verify", "-q", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func TestGitPush_RealGit_UpdatesTheSessionBranch(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	head := g.commit(t, work, "a.txt", "a\n")
	if out, err := g.push(work, nil, gitPushBranch); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != head {
		t.Fatalf("code host's %s = %q, want the pushed %s", gitPushBranch, got, head)
	}
}

// TestGitPush_CodeHostSeesOnlyTheCreatorCredential: every request that
// reached the code host carried the creator's credential and the
// endpoint's own user agent, never the sandbox's bearer or its gen.
func TestGitPush_CodeHostSeesOnlyTheCreatorCredential(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	g.commit(t, work, "a.txt", "a\n")
	if out, err := g.push(work, nil, gitPushBranch); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	reqs := g.codeHost.snapshot()
	if len(reqs) < 2 {
		t.Fatalf("the code host saw %d requests, want the advertisement and the push", len(reqs))
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+gitPushCreatorToken))
	for _, r := range reqs {
		if r.auth != want {
			t.Errorf("%s %s reached the code host with Authorization %q, want only the creator's credential", r.method, r.path, r.auth)
		}
		if strings.Contains(r.auth, base64.StdEncoding.EncodeToString([]byte("1:"+gitPushBearer))) || strings.HasPrefix(r.userAgent, "git/") {
			t.Errorf("%s %s carried the sandbox's own credential or user agent (%q)", r.method, r.path, r.userAgent)
		}
	}
}

func TestGitPush_RealGit_OtherBranchRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	g.commit(t, work, "a.txt", "a\n")
	mainBefore := g.ref(t, "refs/heads/main")
	for _, refspec := range []string{"HEAD:refs/heads/main", "HEAD:refs/heads/" + gitPushBranch + "-2", "HEAD:refs/heads/" + gitPushBranch + "/x"} {
		if out, err := g.push(work, nil, refspec); err == nil {
			t.Fatalf("push %s succeeded:\n%s", refspec, out)
		}
	}
	if got := g.ref(t, "refs/heads/main"); got != mainBefore {
		t.Fatalf("code host's main moved to %q", got)
	}
	for _, ref := range []string{"refs/heads/" + gitPushBranch + "-2", "refs/heads/" + gitPushBranch + "/x"} {
		if got := g.ref(t, ref); got != "" {
			t.Fatalf("code host has %s = %q", ref, got)
		}
	}
	if n := g.codeHost.posts(); n != 0 {
		t.Fatalf("%d pushes reached the code host, want none", n)
	}
}

func TestGitPush_RealGit_DeleteRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	before := g.ref(t, "refs/heads/"+gitPushBranch)
	if out, err := g.push(work, nil, ":"+gitPushBranch); err == nil {
		t.Fatalf("deleting the session's branch succeeded:\n%s", out)
	}
	if out, err := g.push(work, []string{"--delete"}, gitPushBranch); err == nil {
		t.Fatalf("push --delete succeeded:\n%s", out)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != before {
		t.Fatalf("code host's %s = %q, want it kept at %s", gitPushBranch, got, before)
	}
}

func TestGitPush_RealGit_TagRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	g.git(t, work, "tag", "v1")
	for _, refspec := range []string{"refs/tags/v1", "HEAD:refs/tags/" + gitPushBranch} {
		if out, err := g.push(work, nil, refspec); err == nil {
			t.Fatalf("push %s succeeded:\n%s", refspec, out)
		}
	}
	if got := g.ref(t, "refs/tags/v1"); got != "" {
		t.Fatalf("code host has tag v1 = %q", got)
	}
}

func TestGitPush_RealGit_TwoRefspecsRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	before := g.ref(t, "refs/heads/"+gitPushBranch)
	g.commit(t, work, "a.txt", "a\n")
	if out, err := g.push(work, nil, gitPushBranch, "HEAD:refs/heads/other"); err == nil {
		t.Fatalf("a push of two refs succeeded:\n%s", out)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != before {
		t.Fatalf("code host's %s moved to %q: the session's own update rode along with a foreign one", gitPushBranch, got)
	}
	if got := g.ref(t, "refs/heads/other"); got != "" {
		t.Fatalf("code host has other = %q", got)
	}
}

// TestGitPush_RealGit_PushOptionRefusedByClient: the advertisement
// carries no push-options, so git refuses -o itself, before sending.
func TestGitPush_RealGit_PushOptionRefusedByClient(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	before := g.ref(t, "refs/heads/"+gitPushBranch)
	g.commit(t, work, "a.txt", "a\n")
	out, err := g.push(work, []string{"-o", "ci.skip"}, gitPushBranch)
	if err == nil {
		t.Fatalf("a push with a push option succeeded:\n%s", out)
	}
	if !strings.Contains(out, "push options") {
		t.Errorf("git's refusal %q does not name push options", out)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != before {
		t.Fatalf("code host's %s moved to %q", gitPushBranch, got)
	}
}

// TestGitPush_RealGit_BehindItsRemote_RefusedNotForced: the code host's
// branch moved since the sandbox's clone; the advertisement is forwarded
// faithfully, so git refuses the push as non-fast-forward, and nothing
// reaches the code host.
func TestGitPush_RealGit_BehindItsRemote_RefusedNotForced(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	other := g.workClone(t)
	moved := g.commit(t, other, "theirs.txt", "theirs\n")
	g.git(t, other, "push", "-q", "origin", gitPushBranch)
	g.commit(t, work, "ours.txt", "ours\n")

	out, err := g.push(work, nil, gitPushBranch)
	if err == nil {
		t.Fatalf("a push behind its remote succeeded:\n%s", out)
	}
	if !strings.Contains(out, "rejected") {
		t.Errorf("git's refusal %q does not say rejected", out)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != moved {
		t.Fatalf("code host's %s = %q, want it kept at %s", gitPushBranch, got, moved)
	}
	if n := g.codeHost.posts(); n != 0 {
		t.Fatalf("%d pushes reached the code host, want none", n)
	}
}

// TestGitPush_RealGit_ForcedUpdateOfOwnBranch_IsTheStatedResidual pins
// what the endpoint does not decide: a client that forces may rewrite the
// session's own branch inside the delivery, since a command carries no
// ancestry. The pushing agent never forces; this is the residual §30.4
// states, and this test fails if it changes silently either way.
func TestGitPush_RealGit_ForcedUpdateOfOwnBranch_IsTheStatedResidual(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	other := g.workClone(t)
	g.commit(t, other, "theirs.txt", "theirs\n")
	g.git(t, other, "push", "-q", "origin", gitPushBranch)
	ours := g.commit(t, work, "ours.txt", "ours\n")

	if out, err := g.push(work, []string{"--force"}, gitPushBranch); err != nil {
		t.Fatalf("a forced push of the session's own branch failed: %v\n%s", err, out)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != ours {
		t.Fatalf("code host's %s = %q, want the forced %s", gitPushBranch, got, ours)
	}
}

// TestGitPush_RealGit_LargePackOverPostBuffer: a pack larger than git's
// default http.postBuffer (1 MiB) is sent chunked, after a flush-only
// probe; both pass through.
func TestGitPush_RealGit_LargePackOverPostBuffer(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	work := g.workClone(t)
	blob := make([]byte, 3<<20)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	head := g.commit(t, work, "large.bin", string(blob))
	if out, err := g.push(work, nil, gitPushBranch); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != head {
		t.Fatalf("code host's %s = %q, want %s", gitPushBranch, got, head)
	}
	probe := false
	for _, r := range g.codeHost.snapshot() {
		if r.method == http.MethodPost && string(r.body) == "0000" {
			probe = true
		}
	}
	if !probe || g.codeHost.posts() < 2 {
		t.Fatalf("the code host saw %d pushes, probe %v; want git's flush-only probe forwarded, then the push", g.codeHost.posts(), probe)
	}
}

// gitPushRequest sends one request to the rig's endpoint and returns the
// response, its body read.
func (g *gitPushRig) request(t *testing.T, method, suffix string, body io.Reader, edit func(*http.Request)) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, g.pushURL+suffix, body)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("1", gitPushBearer)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	}
	if edit != nil {
		edit(req)
	}
	resp, err := g.front.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, suffix, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

const advertSuffix = "/info/refs?service=git-receive-pack"

// pktBody frames lines as pkt-lines, "" being a flush.
func pktBody(t *testing.T, lines ...string) []byte {
	t.Helper()
	var out []byte
	for _, l := range lines {
		if l == "" {
			out = gitpush.AppendFlush(out)
			continue
		}
		var err error
		if out, err = gitpush.AppendPkt(out, []byte(l)); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestGitPush_RawRequests: commands git itself would not send through the
// narrowed advertisement are refused by the endpoint, and never reach the
// code host.
func TestGitPush_RawRequests(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	head := g.ref(t, "refs/heads/"+gitPushBranch)
	zero := strings.Repeat("0", 40)
	for _, tc := range []struct {
		name string
		body []byte
		want int
	}{
		{name: "a deletion of the session's branch", body: pktBody(t, head+" "+zero+" refs/heads/"+gitPushBranch+"\x00 report-status delete-refs", ""), want: http.StatusForbidden},
		{name: "a deletion without capabilities", body: pktBody(t, head+" "+zero+" refs/heads/"+gitPushBranch, ""), want: http.StatusForbidden},
		{name: "the session's branch and a foreign one", body: pktBody(t, head+" "+head+" refs/heads/"+gitPushBranch+"\x00 report-status", zero+" "+head+" refs/heads/main", ""), want: http.StatusForbidden},
		{name: "a tag", body: pktBody(t, zero+" "+head+" refs/tags/v1\x00 report-status", ""), want: http.StatusForbidden},
		{name: "push options asked for", body: pktBody(t, head+" "+head+" refs/heads/"+gitPushBranch+"\x00 report-status push-options", ""), want: http.StatusForbidden},
		{name: "a push certificate", body: pktBody(t, "push-cert\x00 report-status\n", "certificate version 0.1\n", "push-cert-end\n", ""), want: http.StatusForbidden},
		{name: "a malformed command", body: pktBody(t, "not-a-command", ""), want: http.StatusBadRequest},
		{name: "bytes after a probe", body: append(pktBody(t, ""), "PACK"...), want: http.StatusBadRequest},
		{name: "no flush", body: pktBody(t, head+" "+head+" refs/heads/"+gitPushBranch), want: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := g.request(t, http.MethodPost, "/git-receive-pack", bytes.NewReader(tc.body), nil)
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
	resp, _ := g.request(t, http.MethodPost, "/git-receive-pack", bytes.NewReader([]byte("0000")), func(r *http.Request) { r.Header.Set("Content-Type", "application/json") })
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a request of another content type: status %d, want 400", resp.StatusCode)
	}
	if n := g.codeHost.posts(); n != 0 {
		t.Fatalf("%d refused pushes reached the code host, want none", n)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != head {
		t.Fatalf("code host's %s moved to %q", gitPushBranch, got)
	}
}

func TestGitPush_UploadPackRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	for _, suffix := range []string{"/info/refs?service=git-upload-pack", "/info/refs"} {
		if resp, _ := g.request(t, http.MethodGet, suffix, nil, nil); resp.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s: status %d, want 403", suffix, resp.StatusCode)
		}
	}
	if resp, _ := g.request(t, http.MethodPost, "/git-upload-pack", bytes.NewReader(pktBody(t, "")), nil); resp.StatusCode < 400 {
		t.Errorf("POST git-upload-pack: status %d, want a refusal", resp.StatusCode)
	}
	if n := len(g.codeHost.snapshot()); n != 0 {
		t.Fatalf("%d requests reached the code host, want none", n)
	}
}

// TestGitPush_Fences: the sandbox's own fences, those of scm-credentials,
// on both routes.
func TestGitPush_Fences(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		url    string
		edit   func(*http.Request)
		want   int
		header string
	}{
		{name: "no credential", edit: func(r *http.Request) { r.Header.Del("Authorization") }, want: http.StatusUnauthorized, header: `Basic realm="narvi"`},
		{name: "a bearer header", edit: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+gitPushBearer) }, want: http.StatusUnauthorized, header: `Basic realm="narvi"`},
		{name: "another bearer", edit: func(r *http.Request) { r.SetBasicAuth("1", "not-the-bearer") }, want: http.StatusUnauthorized},
		{name: "another gen", edit: func(r *http.Request) { r.SetBasicAuth("2", gitPushBearer) }, want: http.StatusForbidden},
		{name: "a gen that is not a number", edit: func(r *http.Request) { r.SetBasicAuth("x-access-token", gitPushBearer) }, want: http.StatusForbidden},
		{name: "a malformed session id", url: g.front.URL + "/sessions/not-a-uuid/git/" + gitPushRepoName, want: http.StatusNotFound},
		{name: "a session with no sandbox", url: g.front.URL + "/sessions/" + "00000000-0000-0000-0000-000000000001" + "/git/" + gitPushRepoName, want: http.StatusNotFound},
		{name: "a repo the session does not name", url: g.front.URL + "/sessions/" + g.session.ID.String() + "/git/other", want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				base := g.pushURL
				if tc.url != "" {
					base = tc.url
				}
				suffix := advertSuffix
				if method == http.MethodPost {
					suffix = "/git-receive-pack"
				}
				req, err := http.NewRequestWithContext(ctx, method, base+suffix, bytes.NewReader(pktBody(t, "")))
				if err != nil {
					t.Fatal(err)
				}
				req.SetBasicAuth("1", gitPushBearer)
				req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
				if tc.edit != nil {
					tc.edit(req)
				}
				resp, err := g.front.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != tc.want {
					t.Errorf("%s: status %d, want %d", method, resp.StatusCode, tc.want)
				}
				if tc.header != "" && resp.Header.Get("WWW-Authenticate") != tc.header {
					t.Errorf("%s: WWW-Authenticate %q, want %q", method, resp.Header.Get("WWW-Authenticate"), tc.header)
				}
			}
		})
	}
	// A stopped sandbox: 410.
	moveSandboxStatus(ctx, t, g.rig, g.session.ID, sqlcgen.SandboxStatusStopped)
	if resp, _ := g.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusGone {
		t.Errorf("a stopped sandbox: status %d, want 410", resp.StatusCode)
	}
	if n := len(g.codeHost.snapshot()); n != 0 {
		t.Fatalf("%d requests reached the code host, want none", n)
	}
}

// TestGitPush_OutsideDeliveryRefused: only inside the delivery the
// control plane started for this gen -- live, not cancelled, not ended,
// not past its bound.
func TestGitPush_OutsideDeliveryRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		push     []pushWrite
		stampAge string
		respawn  bool
	}{
		{name: "no push decided"},
		{name: "decided, delivery not started", push: []pushWrite{pushDecided(false)}},
		{name: "decided shadow", push: []pushWrite{pushDecided(true), deliveryStarted}},
		{name: "cancelled by a demotion", push: []pushWrite{pushDecided(false), deliveryStarted, pushCancelled}},
		{name: "ended by a push error", push: []pushWrite{pushDecided(false), deliveryStarted, deliveryEnded}},
		{name: "consumed by the pull request", push: []pushWrite{pushDecided(false), deliveryStarted, pushConsumed}},
		{name: "past its bound", push: []pushWrite{pushDecided(false), deliveryStarted}, stampAge: "11 minutes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			g := newGitPushRig(t, gitPushOptions{noDelivery: true})
			for _, w := range tc.push {
				w.apply(ctx, t, g.rig, g.session.ID)
			}
			if tc.stampAge != "" {
				if _, err := g.rig.pool.Exec(ctx, `UPDATE sandboxes SET pr_delivery_started_at = now() - $2::interval WHERE session_id = $1`, g.session.ID, tc.stampAge); err != nil {
					t.Fatal(err)
				}
			}
			if resp, _ := g.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusForbidden {
				t.Fatalf("GET: status %d, want 403", resp.StatusCode)
			}
			if resp, _ := g.request(t, http.MethodPost, "/git-receive-pack", bytes.NewReader(pktBody(t, "")), nil); resp.StatusCode != http.StatusForbidden {
				t.Fatalf("POST: status %d, want 403", resp.StatusCode)
			}
			if n := len(g.codeHost.snapshot()); n != 0 {
				t.Fatalf("%d requests reached the code host, want none", n)
			}
		})
	}
}

// TestGitPush_ShadowSessionRefused: a session whose repository resolves
// shadow now -- demoted since its delivery started -- is refused by the
// endpoint's own check, before the transport gate.
func TestGitPush_ShadowSessionRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	if _, err := g.rig.repoSettings.UpsertLiveEgressEnabled(context.Background(), g.owner+"/"+g.repo, false); err != nil {
		t.Fatal(err)
	}
	if resp, _ := g.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET: status %d, want 403", resp.StatusCode)
	}
	if resp, _ := g.request(t, http.MethodPost, "/git-receive-pack", bytes.NewReader(pktBody(t, "")), nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST: status %d, want 403", resp.StatusCode)
	}
	if n := len(g.codeHost.snapshot()); n != 0 {
		t.Fatalf("%d requests reached the code host, want none", n)
	}
}

func TestGitPush_ReviewSessionRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	if _, err := g.rig.pool.Exec(context.Background(),
		`INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ($1, 7, $2)`, g.owner+"/"+g.repo, g.session.ID); err != nil {
		t.Fatalf("make it a review session: %v", err)
	}
	if resp, _ := g.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET: status %d, want 403", resp.StatusCode)
	}
	if n := len(g.codeHost.snapshot()); n != 0 {
		t.Fatalf("%d requests reached the code host, want none", n)
	}
}

type failingPRSessions struct{}

func (failingPRSessions) GetBySessionID(context.Context, pgtype.UUID) (sqlcgen.GithubPrSession, error) {
	return sqlcgen.GithubPrSession{}, errors.New("the database went away")
}

type absentPRSessions struct{}

func (absentPRSessions) GetBySessionID(context.Context, pgtype.UUID) (sqlcgen.GithubPrSession, error) {
	return sqlcgen.GithubPrSession{}, pgx.ErrNoRows
}

func TestGitPush_ReviewLookupFails_500(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{deps: func(d *httpapi.GitPushDeps) { d.PRSessions = failingPRSessions{} }})
	if resp, _ := g.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("GET: status %d, want 500, never a fall-through", resp.StatusCode)
	}
	if n := len(g.codeHost.snapshot()); n != 0 {
		t.Fatalf("%d requests reached the code host, want none", n)
	}
	// The same rig with a lookup that finds no row serves.
	g2 := newGitPushRig(t, gitPushOptions{deps: func(d *httpapi.GitPushDeps) { d.PRSessions = absentPRSessions{} }})
	if resp, body := g2.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET with no review row: status %d (%s), want 200", resp.StatusCode, body)
	}
}

func TestGitPush_CreatorGuard(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(ctx context.Context, t *testing.T, g *gitPushRig)
	}{
		{name: "disabled", mutate: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			if _, err := g.rig.pool.Exec(ctx, `UPDATE users SET disabled = true WHERE id = $1`, g.session.CreatedBy); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "viewer", mutate: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			if _, err := g.rig.pool.Exec(ctx, `UPDATE users SET role = 'viewer' WHERE id = $1`, g.session.CreatedBy); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no creator", mutate: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			if _, err := g.rig.pool.Exec(ctx, `UPDATE sessions SET created_by = NULL WHERE id = $1`, g.session.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no github identity", mutate: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			if _, err := g.rig.pool.Exec(ctx, `DELETE FROM identities WHERE user_id = $1`, g.session.CreatedBy); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no stored token", mutate: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			if _, err := g.rig.pool.Exec(ctx, `UPDATE identities SET access_token_encrypted = NULL WHERE user_id = $1`, g.session.CreatedBy); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "undecryptable token", mutate: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			if _, err := g.rig.pool.Exec(ctx, `UPDATE identities SET access_token_encrypted = '\x0102030405'::bytea WHERE user_id = $1`, g.session.CreatedBy); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGitPushRig(t, gitPushOptions{})
			tc.mutate(context.Background(), t, g)
			if resp, _ := g.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusForbidden {
				t.Fatalf("GET: status %d, want 403", resp.StatusCode)
			}
			if n := len(g.codeHost.snapshot()); n != 0 {
				t.Fatalf("%d requests reached the code host, want none", n)
			}
		})
	}
}

// TestGitPush_RepoChecks: the repo must be a session repo with an explicit
// branch the push rule accepts, on a supported code host.
func TestGitPush_RepoChecks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		repos string
	}{
		{name: "no explicit branch", repos: `[{"name":"widgets","url":"https://github.com/%s.git","branch":null}]`},
		{name: "a branch the push rule refuses", repos: `[{"name":"widgets","url":"https://github.com/%s.git","branch":"+feature-x"}]`},
		{name: "another code host", repos: `[{"name":"widgets","url":"https://git.example.test/%s.git","branch":"feature-x"},{"name":"anchor","url":"https://github.com/%s.git","branch":"feature-x"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGitPushRig(t, gitPushOptions{reposJSON: tc.repos})
			if resp, _ := g.request(t, http.MethodGet, advertSuffix, nil, nil); resp.StatusCode != http.StatusForbidden {
				t.Fatalf("GET: status %d, want 403", resp.StatusCode)
			}
			if n := len(g.codeHost.snapshot()); n != 0 {
				t.Fatalf("%d requests reached the code host, want none", n)
			}
		})
	}
}

func TestGitPush_CodeHostAuthFailureMapsTo403(t *testing.T) {
	for _, tc := range []struct {
		codeHost int
		want     int
	}{
		{codeHost: http.StatusUnauthorized, want: http.StatusForbidden},
		{codeHost: http.StatusForbidden, want: http.StatusForbidden},
		{codeHost: http.StatusNotFound, want: http.StatusForbidden},
		{codeHost: http.StatusInternalServerError, want: http.StatusBadGateway},
	} {
		t.Run(fmt.Sprint(tc.codeHost), func(t *testing.T) {
			g := newGitPushRig(t, gitPushOptions{})
			g.codeHost.mu.Lock()
			g.codeHost.status = tc.codeHost
			g.codeHost.mu.Unlock()
			resp, body := g.request(t, http.MethodGet, advertSuffix, nil, nil)
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
			if resp.Header.Get("WWW-Authenticate") != "" || resp.Header.Get("Set-Cookie") != "" || strings.Contains(body, "code host says no") {
				t.Fatalf("the code host's challenge, cookie or body was copied: %v %q", resp.Header, body)
			}
		})
	}
}

func TestGitPush_OversizedRequestRefused(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{deps: func(d *httpapi.GitPushDeps) { d.MaxRequestBytes = 64 }})
	head := g.ref(t, "refs/heads/"+gitPushBranch)
	body := pktBody(t, head+" "+head+" refs/heads/"+gitPushBranch+"\x00 report-status side-band-64k quiet object-format=sha1 agent=git/2.54.0", "")
	resp, _ := g.request(t, http.MethodPost, "/git-receive-pack", bytes.NewReader(body), nil)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", resp.StatusCode)
	}
	if n := g.codeHost.posts(); n != 0 {
		t.Fatalf("%d pushes reached the code host, want none", n)
	}
}

// TestGitPush_AdvertisementNarrowed: the advertisement reaching the
// client lists the code host's refs unchanged, with only the allowed
// capabilities.
func TestGitPush_AdvertisementNarrowed(t *testing.T) {
	g := newGitPushRig(t, gitPushOptions{})
	resp, body := g.request(t, http.MethodGet, advertSuffix, nil, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-git-receive-pack-advertisement" {
		t.Fatalf("status %d, content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if strings.Contains(body, "delete-refs") || strings.Contains(body, "push-options") {
		t.Fatalf("the advertisement still offers a dropped capability: %q", body)
	}
	for _, want := range []string{"refs/heads/main", "refs/heads/" + gitPushBranch, "report-status"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the advertisement lacks %q: %q", want, body)
		}
	}
}

// pushBody is a whole receive-pack request updating the session's branch
// from the code host's value to a new commit made in a fresh clone: the
// command section and a real pack, as git would send them.
func (g *gitPushRig) pushBody(t *testing.T) (body []byte, newSHA string) {
	t.Helper()
	work := g.workClone(t)
	old := g.ref(t, "refs/heads/"+gitPushBranch)
	newSHA = g.commit(t, work, "held.txt", "held\n")
	objects := g.git(t, work, "rev-list", "--objects", old+".."+newSHA)
	pack := exec.Command("git", "pack-objects", "--stdout", "-q")
	pack.Dir, pack.Env, pack.Stdin = work, g.gitEnv, strings.NewReader(objects+"\n")
	packBytes, err := pack.Output()
	if err != nil {
		t.Fatalf("pack-objects: %v", err)
	}
	body = pktBody(t, old+" "+newSHA+" refs/heads/"+gitPushBranch+"\x00 report-status", "")
	return append(body, packBytes...), newSHA
}

// heldPush sends body through a pipe: its first two bytes, then, once the
// handler has authorized the request and started reading it, change(),
// then -- unless stall -- the rest. It returns the status, or 0 when no
// answer came within wait.
func (g *gitPushRig) heldPush(t *testing.T, bodyRead chan struct{}, body []byte, change func(), stall bool, wait time.Duration) int {
	t.Helper()
	pr, pw := io.Pipe()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, g.pushURL+"/git-receive-pack", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("1", gitPushBearer)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	answered := make(chan int, 1)
	var group errgroup.Group
	group.Go(func() error {
		resp, err := g.front.Client().Do(req)
		if err != nil {
			answered <- -1
			return nil
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		answered <- resp.StatusCode
		return nil
	})
	defer func() {
		_ = pw.Close()
		_ = group.Wait()
	}()
	if _, err := pw.Write(body[:2]); err != nil {
		t.Fatalf("write the first bytes: %v", err)
	}
	select {
	case <-bodyRead:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never started reading the body")
	}
	change()
	if !stall {
		if _, err := pw.Write(body[2:]); err != nil {
			t.Fatalf("write the rest: %v", err)
		}
		_ = pw.Close()
	}
	select {
	case status := <-answered:
		return status
	case <-time.After(wait):
		return 0
	}
}

// TestGitPush_HeldRequest_RefusedOnFactsReadAgain: a push authorized while
// its delivery is open, whose command section arrives only after the facts
// changed, is refused, and the branch does not move.
func TestGitPush_HeldRequest_RefusedOnFactsReadAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(ctx context.Context, t *testing.T, g *gitPushRig)
		want   int
	}{
		{name: "the delivery ended", want: http.StatusForbidden, change: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			pushConsumed.apply(ctx, t, g.rig, g.session.ID)
			deliveryEnded.apply(ctx, t, g.rig, g.session.ID)
		}},
		{name: "the sandbox stopped", want: http.StatusGone, change: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			moveSandboxStatus(ctx, t, g.rig, g.session.ID, sqlcgen.SandboxStatusStopped)
		}},
		{name: "a new gen", want: http.StatusForbidden, change: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			bumpSandboxGen(ctx, t, g.rig, g.session.ID, "the-next-gens-bearer")
		}},
		{name: "the creator disabled", want: http.StatusForbidden, change: func(ctx context.Context, t *testing.T, g *gitPushRig) {
			if _, err := g.rig.pool.Exec(ctx, `UPDATE users SET disabled = true WHERE id = $1`, g.session.CreatedBy); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodyRead := make(chan struct{})
			g := newGitPushRig(t, gitPushOptions{bodyRead: bodyRead})
			before := g.ref(t, "refs/heads/"+gitPushBranch)
			body, _ := g.pushBody(t)
			status := g.heldPush(t, bodyRead, body, func() { tc.change(context.Background(), t, g) }, false, 30*time.Second)
			if status != tc.want {
				t.Fatalf("status %d, want %d", status, tc.want)
			}
			if got := g.ref(t, "refs/heads/"+gitPushBranch); got != before {
				t.Fatalf("code host's %s moved to %q", gitPushBranch, got)
			}
			if n := g.codeHost.posts(); n != 0 {
				t.Fatalf("%d pushes reached the code host, want none", n)
			}
		})
	}

	// The same held request with nothing changed goes through: the
	// re-check refuses on the facts, not on the wait.
	bodyRead := make(chan struct{})
	g := newGitPushRig(t, gitPushOptions{bodyRead: bodyRead})
	body, newSHA := g.pushBody(t)
	if status := g.heldPush(t, bodyRead, body, func() {}, false, 30*time.Second); status != http.StatusOK {
		t.Fatalf("an unchanged held push: status %d, want 200", status)
	}
	if got := g.ref(t, "refs/heads/"+gitPushBranch); got != newSHA {
		t.Fatalf("code host's %s = %q, want %s", gitPushBranch, got, newSHA)
	}
}

// TestGitPush_SlowCommandSection_Refused: a command section that does not
// arrive within GitPushCommandSectionTimeout of the checks is refused
// (408), and nothing reaches the code host.
func TestGitPush_SlowCommandSection_Refused(t *testing.T) {
	bodyRead := make(chan struct{})
	g := newGitPushRig(t, gitPushOptions{bodyRead: bodyRead, deps: func(d *httpapi.GitPushDeps) {
		d.Timeouts.GitPushCommandSectionTimeout = 300 * time.Millisecond
	}})
	body, _ := g.pushBody(t)
	status := g.heldPush(t, bodyRead, body, func() {}, true, 10*time.Second)
	if status != http.StatusRequestTimeout {
		t.Fatalf("status %d, want 408 (0: no answer while the section stalled)", status)
	}
	if n := len(g.codeHost.snapshot()); n != 0 {
		t.Fatalf("%d requests reached the code host, want none", n)
	}
}
