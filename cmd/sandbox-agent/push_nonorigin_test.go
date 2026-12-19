// This file covers pushOneRepo's own non-"origin" remote path (main.go,
// the else-branch added alongside §30.5): reading remote.<name>.url out
// of the RUNTIME's own worktree config (readRuntimeRemoteURL, AS THE
// RUNTIME uid), validating it (reposource.ValidateRepoURL), and pushing
// to that raw URL. Before this file, no test anywhere ever exercised
// this branch at all -- the only tests with a non-nil repoSpec.Remote
// (push_test.go) use values ValidateRemoteName itself rejects first, so
// readRuntimeRemoteURL was never even called. Deleting the
// ValidateRepoURL check leaves this file's own InvalidRuntimeURL cases
// failing (proven below).
//
// TestReadRuntimeRemoteURL_RunsAsTheRuntime, below, pins the exact
// gitdir.Runtime -- the handler's runtime credential, the runtime's home,
// the repo's own work tree -- pushOneRepo's own non-origin branch reads
// the remote's url as, through a dedicated seam (runtimeGitFunc, main.go):
// it drives pushOneRepo itself, so the spy observes the identity
// pushOneRepo actually chooses, not one the test supplied.
package main

import (
	"context"
	"errors"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// startPushTestGitHTTPSServer duplicates internal/sandboxagent/gitclone's
// own identically-named/-purposed test helper (that package's own
// startGitHTTPSServer) -- a DIFFERENT Go package, so nothing there is
// visible here. Serves every bare repo directly under reposParent over a
// REAL TLS listener via git-http-backend, so a real `git push` (not a
// stand-in) exercises the non-origin path end-to-end.
func startPushTestGitHTTPSServer(t *testing.T, reposParent string) *httptest.Server {
	t.Helper()

	execPathOut, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backendPath := filepath.Join(strings.TrimSpace(string(execPathOut)), "git-http-backend")
	if _, statErr := os.Stat(backendPath); statErr != nil {
		t.Skipf("git-http-backend not available at %s, skipping: %v", backendPath, statErr)
	}

	cgiHandler := &cgi.Handler{
		Path: backendPath,
		Root: "/",
		Env: []string{
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_PROJECT_ROOT=" + reposParent,
			// git-http-backend must be allowed to accept a push (git
			// receive-pack), unlike gitclone's own read-only server.
			"GIT_HTTP_RECEIVE_PACK=1",
		},
	}

	server := httptest.NewUnstartedServer(cgiHandler)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// initBareRepoForPushTest creates a real, empty --bare repo at dir with
// receive.denyCurrentBranch=updateInstead -- so a push of "main" to it,
// including while it is checked out, succeeds and is directly
// inspectable afterward without a separate checkout step.
func initBareRepoForPushTest(t *testing.T, dir string) {
	t.Helper()
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare %s: %v\n%s", dir, err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "config", "http.receivepack", "true").CombinedOutput(); err != nil {
		t.Fatalf("git -C %s config http.receivepack true: %v\n%s", dir, err, out)
	}
}

// TestPushOneRepo_NonOriginRemote_ValidHTTPSURL_Pushes proves the happy
// path of the non-origin branch end-to-end, with a REAL push over a real
// (self-signed) TLS listener: the runtime adds a remote named "upstream"
// (an ordinary, unprivileged `git remote add`, exactly what the coding
// agent is free to do mid-session) pointing at a valid https:// URL,
// and pushOneRepo({Remote: "upstream"}) must resolve that URL from the
// RUNTIME's own config and actually push the repo's real commit there.
func TestPushOneRepo_NonOriginRemote_ValidHTTPSURL_Pushes(t *testing.T) {
	t.Setenv("GIT_SSL_NO_VERIFY", "true")

	reposParent := t.TempDir()
	upstreamDir := filepath.Join(reposParent, "upstream.git")
	initBareRepoForPushTest(t, upstreamDir)

	server := startPushTestGitHTTPSServer(t, reposParent)
	upstreamURL := server.URL + "/upstream.git"

	workspaceDir := t.TempDir()
	h := newSeededPushTestHandler(t, workspaceDir, "widgets")
	repoDir := filepath.Join(workspaceDir, "widgets")

	shaOut, err := exec.Command("git", "-C", repoDir, "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s rev-parse HEAD: %v\n%s", repoDir, err, shaOut)
	}
	wantSHA := strings.TrimSpace(string(shaOut))

	// The RUNTIME's own, unprivileged remote add -- never through the
	// agent-owned git-dir.
	if out, err := exec.Command("git", "-C", repoDir, "remote", "add", "upstream", upstreamURL).CombinedOutput(); err != nil {
		t.Fatalf("git -C %s remote add upstream %s: %v\n%s", repoDir, upstreamURL, err, out)
	}

	var specs []supervisor.Spec
	h.sup.Observe(func(spec supervisor.Spec) { specs = append(specs, spec) })

	spec := sandboxws.PushReposElem{
		Name:   "widgets",
		Branch: "main",
		Remote: pushTestStrPtr("upstream"),
	}
	reported, err := h.pushOneRepo(spec, false)
	if err != nil {
		t.Fatalf("pushOneRepo(%+v) error = %v, want nil (a valid https upstream remote must push)", spec, err)
	}
	if reported != wantSHA {
		t.Errorf("pushOneRepo reported %q, want the runtime's HEAD %q", reported, wantSHA)
	}

	// Who ran what (technical plan §30.5): the remote's url and the
	// reported head are local reads, run as the runtime in its own work
	// tree; the push itself is sandbox-agent's, on the agent git-dir.
	var ran []string
	for _, s := range specs {
		local := len(s.Args) >= 3 && s.Args[0] == "-C" && !strings.HasPrefix(s.Args[2], "--git-dir=")
		switch {
		case local && s.Credential == h.cred && s.Args[1] == repoDir:
			ran = append(ran, "runtime "+s.Args[len(s.Args)-1])
		case !local && s.Credential == nil && slices.Contains(s.Args, "push"):
			ran = append(ran, "sandbox-agent push")
		default:
			t.Errorf("unexpected spawn: credential %p, args %v", s.Credential, s.Args)
		}
	}
	if want := []string{"runtime remote." + *spec.Remote + ".url", "sandbox-agent push", "runtime HEAD"}; !slices.Equal(ran, want) {
		t.Errorf("spawns = %v, want %v", ran, want)
	}

	gotOut, err := exec.Command("git", "-C", upstreamDir, "rev-parse", "--verify", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s rev-parse --verify HEAD (after push): %v\n%s", upstreamDir, err, gotOut)
	}
	if got := strings.TrimSpace(string(gotOut)); got != wantSHA {
		t.Errorf("upstream HEAD after push = %q, want %q (the widgets repo's real commit)", got, wantSHA)
	}
}

// TestPushOneRepo_NonOriginRemote_InvalidRuntimeURLRefusedBeforeSpawn
// proves the other half: an invalid URL sitting in the RUNTIME's own
// config for a validly-NAMED remote (so ValidateRemoteName itself does
// NOT reject it -- unlike every existing push_test.go case) must be
// refused by reposource.ValidateRepoURL BEFORE any push subprocess is
// ever spawned. Uses the SAME wall-clock-vs-baseline proof
// TestPushOneRepo_MaliciousInputsRejectedBeforeSpawn already established
// for the name/branch/remote-name cases, now for a runtime-config URL.
func TestPushOneRepo_NonOriginRemote_InvalidRuntimeURLRefusedBeforeSpawn(t *testing.T) {
	workspaceDir := t.TempDir()
	h := newSeededPushTestHandler(t, workspaceDir, "widgets")
	repoDir := filepath.Join(workspaceDir, "widgets")

	markerDir := t.TempDir()
	execMarker := filepath.Join(markerDir, "ext-helper-should-never-run")

	tests := []struct {
		name string
		url  string
	}{
		{name: "non-https scheme (file://)", url: "file:///etc/passwd"},
		{name: "ext:: arbitrary-command remote helper", url: "ext::sh -c 'touch " + execMarker + "'"},
		{name: "no scheme at all", url: "not-a-url-at-all"},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			remoteName := "bad" + string(rune('a'+i))
			// The RUNTIME's own, unprivileged remote add -- an ordinary
			// action the coding agent (or a prompt-injected one) can take
			// entirely on its own.
			if out, err := exec.Command("git", "-C", repoDir, "remote", "add", remoteName, tc.url).CombinedOutput(); err != nil {
				t.Fatalf("git -C %s remote add %s %s: %v\n%s", repoDir, remoteName, tc.url, err, out)
			}

			spec := sandboxws.PushReposElem{Name: "widgets", Branch: "main", Remote: pushTestStrPtr(remoteName)}
			_, err := h.pushOneRepo(spec, false)

			if err == nil {
				t.Fatalf("pushOneRepo(%+v) error = nil, want a validation error rejecting the runtime-config URL %q", spec, tc.url)
			}
			// The proof this branch's own ValidateRepoURL check -- not
			// some unrelated failure (a network error, a missing remote)
			// -- is what rejected it: pushOneRepo wraps
			// *reposource.InvalidRepoURLError verbatim, and that type is
			// returned ONLY by the explicit check that runs strictly
			// BEFORE the push Spawn call in the code (main.go's own
			// `if err := reposource.ValidateRepoURL(runtimeURL); err !=
			// nil` in the non-origin branch).
			var invalidErr *reposource.InvalidRepoURLError
			if !errors.As(err, &invalidErr) {
				t.Errorf("pushOneRepo(%+v) error = %v (%T), want it to wrap *reposource.InvalidRepoURLError -- "+
					"otherwise this isn't proven to be THIS validation check rejecting it before any spawn", spec, err, err)
			}
		})
	}

	// Real, non-timing-based proof for the ext:: case specifically: if a
	// push subprocess had ever actually been spawned against this URL,
	// git's own "ext::" remote helper would have run the shell command
	// and created this marker file. It must not exist.
	if _, statErr := os.Stat(execMarker); !os.IsNotExist(statErr) {
		t.Errorf("marker file for the ext:: remote helper exists (stat error = %v) -- "+
			"a real git push actually ran against the invalid runtime-config URL", statErr)
	}
}

// TestReadRuntimeRemoteURL_RunsAsTheRuntime proves, directly and without
// any wall-clock/timing proxy, that pushOneRepo's own non-origin branch
// (main.go) reads the remote's url as the runtime -- a gitdir.Runtime
// carrying h.cred, the runtime identity commandHandler was built with,
// never a nil/sandbox-agent identity -- in that repo's own work tree.
// It drives pushOneRepo itself, with a non-origin remote, so the spy
// observes exactly the identity pushOneRepo chooses -- not one the test
// supplied on readRuntimeRemoteURL's behalf.
//
// This substitutes a spy for runtimeGitFunc (main.go's own seam,
// restored via t.Cleanup before any other test in this package can run)
// instead of actually executing a privileged uid drop -- proving the
// VALUE that would be handed to the real spawn, without needing
// CAP_SETUID in CI. pushOneRepo's own later `git push` against the spy's
// returned URL (example.invalid, which never resolves) is expected to
// fail -- that failure happens strictly AFTER runtimeGitFunc already ran,
// which is all this test needs to observe; it is not itself asserted on.
func TestReadRuntimeRemoteURL_RunsAsTheRuntime(t *testing.T) {
	workspaceDir := t.TempDir()
	h := newSeededPushTestHandler(t, workspaceDir, "widgets")
	if h.cred == nil {
		t.Fatal("newSeededPushTestHandler built a handler with a nil cred -- want a real, non-nil runtime identity (see its own doc comment)")
	}

	const wantURL = "https://example.invalid/spy-observed-upstream.git"

	orig := runtimeGitFunc
	t.Cleanup(func() { runtimeGitFunc = orig })

	var got []gitdir.Runtime
	var gotCmds []gitdir.LocalGit
	runtimeGitFunc = func(_ context.Context, _ *supervisor.Supervisor, rt gitdir.Runtime, cmd gitdir.LocalGit, _, _ time.Duration) (supervisor.ExitResult, error) {
		got = append(got, rt)
		gotCmds = append(gotCmds, cmd)
		if cmd.Stdout != nil {
			_, _ = cmd.Stdout.Write([]byte(wantURL + "\n"))
		}
		return supervisor.ExitResult{ExitCode: 0}, nil
	}

	spec := sandboxws.PushReposElem{
		Name:   "widgets",
		Branch: "main",
		Remote: pushTestStrPtr("upstream"),
	}
	_, _ = h.pushOneRepo(spec, false)

	if len(got) != 1 {
		t.Fatalf("runtimeGitFunc called %d times, want exactly 1", len(got))
	}
	// The pinning assertion: the EXACT credential the handler was built
	// with (h.cred, the runtime identity) -- not nil, and not some other,
	// value-equal Credential -- the runtime's home, and the repo's own work
	// tree in the workspace.
	if got[0].Credential != h.cred {
		t.Errorf("runtimeGitFunc ran as Credential %p, want exactly h.cred %p", got[0].Credential, h.cred)
	}
	if want := gitRuntimeFor(h.cfg, h.cred); got[0] != want {
		t.Errorf("runtimeGitFunc ran as %+v, want %+v", got[0], want)
	}
	if want := filepath.Join(workspaceDir, "widgets"); gotCmds[0].WorkTree != want {
		t.Errorf("runtimeGitFunc read in work tree %q, want %q", gotCmds[0].WorkTree, want)
	}
}
