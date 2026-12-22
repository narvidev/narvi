package gitclone_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// These tests spawn real `git` subprocesses -- git is always present on
// both macOS and Linux CI runners (§6.4's own git-based workflow assumes
// this too).

const (
	testCloneTimeout = 30 * time.Second
	testStopGrace    = 2 * time.Second
)

// TestMain sets GIT_SSL_NO_VERIFY=true ONCE, before any test runs (never
// racing any test's own t.Parallel() goroutines, unlike an os.Setenv call
// from inside a test would): every successful-clone test below now clones
// over a real, but self-signed-TLS, local git-http-backend server (see
// startGitHTTPSServer) rather than a bare filesystem path, because
// reposource.ValidateRepoURL (wired into CloneAll this Step) accepts only
// an absolute "https://" URL -- a plain local path or a non-https scheme
// is correctly rejected before ever reaching git at all. Trusting the
// self-signed cert here is acceptable ONLY because these are throwaway
// test servers, never anything resembling production configuration --
// the same technique, for the same reason, as cmd/sandbox-agent's own
// push_integration_test.go.
//
// This package used to ALSO register a global OTel SDK MeterProvider/
// ManualReader here (audit-remediation batch B7, Finding 3), so
// telemetry.go's own gitFetchDurationHistogram/gitCheckoutDurationHistogram
// -- lazily resolved via sync.OnceValue on first use -- observed a real
// reader regardless of which test in this package ran first. §33.3 deleted
// that local histogram machinery entirely: this package now
// reports fetch/checkout timing via OnGitFetchTiming/OnGitCheckoutTiming
// callbacks (sync.go) instead of recording anything itself, so there is no
// longer any OTel state for this test binary to set up.
func TestMain(m *testing.M) {
	_ = os.Setenv("GIT_SSL_NO_VERIFY", "true")
	os.Exit(m.Run())
}

// startGitHTTPSServer serves reposParent via git's own smart-HTTP backend
// (git-http-backend, via net/http/cgi -- a real git server, not a mock of
// one) over TLS, so these tests can clone a genuine "https://" URL end to
// end, exactly like a real production remote. Skips (not fails) the
// calling test if git-http-backend isn't available in this environment.
func startGitHTTPSServer(t *testing.T, reposParent string) *httptest.Server {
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
		},
	}

	server := httptest.NewUnstartedServer(cgiHandler)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// runGit runs git with args in dir, failing the test immediately on any
// error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s (dir=%s) failed: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

// initRepo creates a fresh git repo at dir on branch "main" with one
// commit (a README.md), configuring a throwaway local user identity so the
// commit itself never depends on any ambient git config.
func initRepo(t *testing.T, dir string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", dir, err)
	}

	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")

	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial commit")
}

// currentBranch returns the checked-out branch name at dir.
func currentBranch(t *testing.T, dir string) string {
	t.Helper()

	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git -C %s rev-parse --abbrev-ref HEAD: %v", dir, err)
	}
	return strings.TrimSpace(string(out))
}

func TestCloneAll_SinglePrimarySucceeds(t *testing.T) {
	t.Parallel()

	reposParent := t.TempDir()
	initRepo(t, filepath.Join(reposParent, "repo1-src"))
	server := startGitHTTPSServer(t, reposParent)

	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "repo1", Url: server.URL + "/repo1-src"},
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err != nil {
		t.Fatalf("CloneAll() error = %v, want nil", err)
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}

	got := results[0]
	if got.Err != nil {
		t.Errorf("results[0].Err = %v, want nil", got.Err)
	}
	if !got.Primary {
		t.Error("results[0].Primary = false, want true (position 0)")
	}

	wantDir := filepath.Join(workspaceDir, "repo1")
	if got.Dir != wantDir {
		t.Errorf("results[0].Dir = %q, want %q", got.Dir, wantDir)
	}
	if _, statErr := os.Stat(filepath.Join(wantDir, "README.md")); statErr != nil {
		t.Errorf("cloned repo missing README.md: %v", statErr)
	}
}

// networkInvocation is one network git command a cold boot spawned, as
// fakeNetworkGit recorded it: its argv and its GIT_ALLOW_PROTOCOL.
type networkInvocation struct {
	kind          string
	argv          []string
	allowProtocol string
}

// fakeNetworkGit puts first on PATH a git that records, then fakes
// offline, every network command a cold boot spawns: the store's fetch
// (exits 0, fetching nothing), ls-remote (exits 0, reporting no HEAD, so
// the boot asks the way a clone does) and that bare clone (a bare
// repository whose HEAD names main, at its target). Every other command
// runs the real git, so the store, the runtime's repository and the agent
// git-dir are built for real. It returns a func that reads what was
// recorded. The test must not be parallel: PATH is process-wide.
func fakeNetworkGit(t *testing.T) func() []networkInvocation {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("exec.LookPath(git): %v", err)
	}
	fakeGitDir := t.TempDir()
	captureFile := filepath.Join(t.TempDir(), "capture.txt")
	fakeGit := "#!/bin/sh\n" +
		"kind=''; fetch=0; origin=0\n" +
		"for a in \"$@\"; do\n" +
		"  case \"$a\" in clone) kind=clone;; ls-remote) kind=ls-remote;; fetch) fetch=1;; origin) origin=1;; esac\n" +
		"done\n" +
		"if [ -z \"$kind\" ] && [ $fetch = 1 ] && [ $origin = 1 ]; then kind=fetch; fi\n" +
		"if [ -n \"$kind\" ]; then\n" +
		"  { printf '%s%s\\n' ---- \"$kind\"; for a in \"$@\"; do printf '%s\\n' \"$a\"; done; printf 'env:%s\\n' \"$GIT_ALLOW_PROTOCOL\"; } >> '" + captureFile + "'\n" +
		"  if [ \"$kind\" = clone ]; then\n" +
		"    last=''; for a in \"$@\"; do last=\"$a\"; done\n" +
		"    '" + realGit + "' init -q --bare -b main \"$last\" >/dev/null || exit 1\n" +
		"  fi\n" +
		"  exit 0\n" +
		"fi\n" +
		"exec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(fakeGitDir, "git"), []byte(fakeGit), 0o755); err != nil {
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", fakeGitDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []networkInvocation {
		t.Helper()
		raw, err := os.ReadFile(captureFile)
		if err != nil {
			t.Fatalf("no network git command was spawned (no capture file): %v", err)
		}
		var got []networkInvocation
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
			switch {
			case strings.HasPrefix(line, "----"):
				got = append(got, networkInvocation{kind: strings.TrimPrefix(line, "----")})
			case len(got) == 0:
				t.Fatalf("capture starts with %q, want a record header", line)
			case strings.HasPrefix(line, "env:"):
				got[len(got)-1].allowProtocol = strings.TrimPrefix(line, "env:")
			default:
				got[len(got)-1].argv = append(got[len(got)-1].argv, line)
			}
		}
		return got
	}
}

// coldBootUnderFakeNetwork runs CloneAll for one repo whose url nothing
// serves, under fakeNetworkGit, and returns the network commands it
// spawned, one of each kind.
func coldBootUnderFakeNetwork(t *testing.T, repoURL string) map[string]networkInvocation {
	t.Helper()
	recorded := fakeNetworkGit(t)
	repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: repoURL}}
	layout := gitdir.Layout{Root: t.TempDir(), WorkspaceDir: t.TempDir()}
	results, err := gitclone.CloneAll(context.Background(), supervisor.New(), layout, runtimeOf(layout), repos, nil, testCloneTimeout, testStopGrace)
	if err != nil || len(results) != 1 || results[0].Err != nil {
		t.Fatalf("CloneAll() = %+v, %v, want one successful result (every network command is faked)", results, err)
	}
	byKind := map[string]networkInvocation{}
	for _, inv := range recorded() {
		if _, dup := byKind[inv.kind]; dup {
			t.Fatalf("a second %s was spawned: %v", inv.kind, inv.argv)
		}
		byKind[inv.kind] = inv
	}
	for _, kind := range []string{"fetch", "ls-remote", "clone"} {
		if _, ok := byKind[kind]; !ok {
			t.Fatalf("no %s was spawned (spawned: %v)", kind, byKind)
		}
	}
	return byKind
}

// TestCloneAll_HardensEveryNetworkInvocation: every network command a
// cold boot spawns -- the store's fetch, ls-remote, and the bare clone
// that reads an empty repository's HEAD -- carries the hardening flags
// and GIT_ALLOW_PROTOCOL=https, read off the argv and environment the
// real git binary would have received. The clone also carries the
// URL-keyed proxy reset: it contacts the url on its own command line,
// where the store's commands contact the remote named origin, whose
// proxy remote.origin.proxy= resets.
func TestCloneAll_HardensEveryNetworkInvocation(t *testing.T) {
	repoURL := "https://example.invalid/owner/repo.git"
	byKind := coldBootUnderFakeNetwork(t, repoURL)

	hardening := []string{
		"core.hooksPath=/dev/null",
		"credential.helper=",
		// The helper is handed the URL's path, so scm-credentials mints
		// for this one repository (technical plan §30.4).
		"credential.useHttpPath=true",
		"protocol.allow=never",
		"protocol.https.allow=always",
		"protocol.ext.allow=never",
		"protocol.ftp.allow=never",
		"remote.origin.proxy=",
	}
	for kind, inv := range byKind {
		want := hardening
		if kind == "clone" {
			want = append(slices.Clone(hardening), "http."+repoURL+".proxy=")
		}
		for _, value := range want {
			at := slices.Index(inv.argv, value)
			if at < 1 || inv.argv[at-1] != "-c" {
				t.Errorf("%s argv %q: missing -c %s", kind, inv.argv, value)
			}
		}
		if inv.allowProtocol != "https" {
			t.Errorf("%s ran with GIT_ALLOW_PROTOCOL=%q, want https", kind, inv.allowProtocol)
		}
	}
}

// TestCloneAll_CredentialHelperSurvivesTheHardeningReset pins where every
// network command's credential helper sits in its argv: a top-level -c,
// after the hardening flags' empty "credential.helper=" reset and before
// the subcommand, the one place git keeps it. Given after "clone" (clone's
// own -c), git writes it into the new repository's config, which it reads
// before the command line, so the reset discarded it and a clone that
// needed a credential failed for want of one -- verified against real git.
// The real-binary half, a fetch the server serves only to a token, is
// TestHandleCheckout_PrivateForkWithoutTheApp_ReadFromTheBasePullRef.
func TestCloneAll_CredentialHelperSurvivesTheHardeningReset(t *testing.T) {
	byKind := coldBootUnderFakeNetwork(t, "https://example.invalid/owner/repo.git")
	for kind, inv := range byKind {
		argv := inv.argv
		subAt, resetAt, helperAt := slices.Index(argv, kind), -1, -1
		for i, arg := range argv {
			switch {
			case arg == "credential.helper=" && i > 0 && argv[i-1] == "-c":
				resetAt = i
			case strings.HasPrefix(arg, "credential.helper=") && strings.HasSuffix(arg, " credential-helper"):
				helperAt = i
			}
		}
		if subAt < 0 || resetAt < 0 || helperAt < 0 {
			t.Errorf("%s argv = %q: want the reset, the helper and %q all present", kind, argv, kind)
			continue
		}
		if resetAt > helperAt || helperAt > subAt || argv[helperAt-1] != "-c" {
			t.Errorf("%s argv = %q: the helper (at %d) must be a top-level -c after the reset (at %d) and before %q (at %d)",
				kind, argv, helperAt, resetAt, kind, subAt)
		}
	}
}

func TestCloneAll_ExplicitBranchChecksOutThatBranch(t *testing.T) {
	t.Parallel()

	reposParent := t.TempDir()
	srcDir := filepath.Join(reposParent, "repo1-src")
	initRepo(t, srcDir) // default branch "main"

	runGit(t, srcDir, "checkout", "-b", "feature-x")
	if err := os.WriteFile(filepath.Join(srcDir, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatalf("write feature.txt: %v", err)
	}
	runGit(t, srcDir, "add", ".")
	runGit(t, srcDir, "commit", "-m", "feature commit")
	runGit(t, srcDir, "checkout", "main")

	server := startGitHTTPSServer(t, reposParent)

	branch := "feature-x"
	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "repo1", Url: server.URL + "/repo1-src", Branch: &branch},
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err != nil {
		t.Fatalf("CloneAll() error = %v, want nil", err)
	}

	clonedDir := results[0].Dir
	if head := currentBranch(t, clonedDir); head != "feature-x" {
		t.Errorf("cloned repo branch = %q, want %q", head, "feature-x")
	}
	if _, statErr := os.Stat(filepath.Join(clonedDir, "feature.txt")); statErr != nil {
		t.Errorf("cloned repo missing feature.txt (wrong branch checked out?): %v", statErr)
	}
}

func TestCloneAll_NilBranchClonesDefaultBranch(t *testing.T) {
	t.Parallel()

	reposParent := t.TempDir()
	initRepo(t, filepath.Join(reposParent, "repo1-src")) // default branch "main"
	server := startGitHTTPSServer(t, reposParent)

	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "repo1", Url: server.URL + "/repo1-src"}, // Branch left nil
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err != nil {
		t.Fatalf("CloneAll() error = %v, want nil", err)
	}

	if head := currentBranch(t, results[0].Dir); head != "main" {
		t.Errorf("cloned repo branch = %q, want %q (the source's own default, no --branch flag)", head, "main")
	}
}

// TestCloneAll_PrimaryFailureStopsImmediately proves a fatal primary
// failure stops CloneAll before a LATER repo is ever even attempted --
// proven by that repo's target directory never existing at all.
func TestCloneAll_PrimaryFailureStopsImmediately(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		// Port 1 is never a listener in any real test/CI environment --
		// this connects (and fails, connection refused) near-instantly,
		// with no DNS lookup and no dependency on outbound network
		// access, unlike a real unreachable hostname would risk.
		{Name: "bad-primary", Url: "https://127.0.0.1:1/nowhere-xyz.git"},
		{Name: "never-attempted", Url: "https://example.invalid/never.git"},
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err == nil {
		t.Fatal("CloneAll() error = nil, want a fatal error for the failed primary repo")
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1 (only the primary should have been attempted)", len(results))
	}
	if results[0].Err == nil {
		t.Error("results[0].Err = nil, want a clone error")
	}

	if _, statErr := os.Stat(filepath.Join(workspaceDir, "never-attempted")); !os.IsNotExist(statErr) {
		t.Errorf("second repo's directory stat = %v, want IsNotExist (repo never attempted)", statErr)
	}
}

// TestCloneAll_SecondaryFailureContinues proves a secondary repo's clone
// failure is a logged warning, not fatal -- CloneAll returns nil and a
// LATER repo after it still gets cloned.
func TestCloneAll_SecondaryFailureContinues(t *testing.T) {
	t.Parallel()

	reposParent := t.TempDir()
	initRepo(t, filepath.Join(reposParent, "primary-src"))
	initRepo(t, filepath.Join(reposParent, "later-src"))
	server := startGitHTTPSServer(t, reposParent)

	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "primary", Url: server.URL + "/primary-src"},
		// Port 1 is never a listener in any real test/CI environment --
		// this connects (and fails, connection refused) near-instantly,
		// with no DNS lookup and no dependency on outbound network
		// access.
		{Name: "bad-secondary", Url: "https://127.0.0.1:1/nowhere-xyz.git"},
		{Name: "later", Url: server.URL + "/later-src"},
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err != nil {
		t.Fatalf("CloneAll() error = %v, want nil (a secondary failure is a warning, not fatal)", err)
	}
	if len(results) != 3 {
		t.Fatalf("len(results) = %d, want 3 (every repo attempted)", len(results))
	}

	if results[0].Err != nil {
		t.Errorf("results[0] (primary) Err = %v, want nil", results[0].Err)
	}
	if results[1].Err == nil {
		t.Error("results[1] (bad secondary) Err = nil, want a clone error")
	}
	if results[2].Err != nil {
		t.Errorf("results[2] (later) Err = %v, want nil -- loop must continue past the secondary failure", results[2].Err)
	}
	if _, statErr := os.Stat(filepath.Join(workspaceDir, "later", "README.md")); statErr != nil {
		t.Errorf("later repo not actually cloned: %v", statErr)
	}
}

// TestCloneAll_MaliciousRepoNameRejectedBeforeAnySpawn proves a repo.Name
// attempting path traversal (a ".." segment) is rejected by
// reposource.ValidateRepoName BEFORE CloneAll's own filepath.Join, let
// alone cloneOne's sup.Spawn call, ever runs for it -- proven two ways:
// results[0].Dir stays the empty string (no filepath.Join was ever
// performed against the malicious name at all, per CloneResult.Dir's own
// doc comment), and the traversal target itself is never created.
func TestCloneAll_MaliciousRepoNameRejectedBeforeAnySpawn(t *testing.T) {
	t.Parallel()

	parentDir := t.TempDir()
	workspaceDir := filepath.Join(parentDir, "workspace")
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "../escaped-outside-workspace", Url: "https://example.invalid/never.git"},
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err == nil {
		t.Fatal("CloneAll() error = nil, want a fatal validation error for the malicious repo name")
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	if results[0].Err == nil {
		t.Error("results[0].Err = nil, want a validation error")
	}
	if results[0].Dir != "" {
		t.Errorf("results[0].Dir = %q, want empty -- an invalid Name must never even reach filepath.Join", results[0].Dir)
	}

	escapeTarget := filepath.Join(parentDir, "escaped-outside-workspace")
	if _, statErr := os.Stat(escapeTarget); !os.IsNotExist(statErr) {
		t.Errorf("escape target stat = %v, want IsNotExist (a path-traversal target must never be created)", statErr)
	}
}

// TestCloneAll_MaliciousRepoURLRejectedBeforeAnySpawn proves a repo.Url
// using git's own "ext::" alternate transport -- which, if it ever
// reached a real `git clone` subprocess, would execute an arbitrary
// shell command (here, one that creates a marker file) -- is rejected by
// reposource.ValidateRepoURL BEFORE cloneOne's sup.Spawn call ever runs
// for it.
//
// This is proven via the marker file's own absence, not merely "the
// eventual git invocation fails harmlessly": the marker file could ONLY
// ever be created by a REAL git process actually executing the ext::
// command, and that only happens inside cloneOne -- a function CloneAll
// never even calls once validateRepoSpec has already rejected this repo.
// This is a strictly stronger, more concrete proof than "zero processes
// spawned" bookkeeping would be, since supervisor.Supervisor exposes no
// process count to assert against directly.
func TestCloneAll_MaliciousRepoURLRejectedBeforeAnySpawn(t *testing.T) {
	t.Parallel()

	markerPath := filepath.Join(t.TempDir(), "should-never-exist")
	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "widgets", Url: fmt.Sprintf(`ext::sh -c "touch %s"`, markerPath)},
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err == nil {
		t.Fatal("CloneAll() error = nil, want a fatal validation error for the ext:: repo url")
	}
	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1", len(results))
	}
	if results[0].Err == nil {
		t.Error("results[0].Err = nil, want a validation error")
	}
	if _, statErr := os.Stat(markerPath); !os.IsNotExist(statErr) {
		t.Errorf("marker file stat = %v, want IsNotExist -- the ext:: url was actually executed by a real git process, "+
			"proving validation did NOT run before sup.Spawn", statErr)
	}
}

// TestGitCloneDashDash_RealDefenseInDepth proves, against the REAL git
// binary (verified directly, not assumed from documentation), that "--"
// placed in cloneOne's own exact position (after every -c/--branch flag,
// immediately before the repo URL and target dir) genuinely stops git's
// own option parser from treating a leading-"-" repo URL as an OPTION at
// all, in favor of a literal positional value.
//
// This is isolated from reposource.ValidateRepoURL's own separate
// rejection of any such value (which, in production, never lets such a
// value reach cloneOne at all -- ValidateRepoURL's https-only allowlist
// rejects it first): this test invokes git directly, bypassing CloneAll/
// reposource entirely, to lock in "--"'s own real CLI behavior as the
// second, independent layer of this Step's defense in depth, exactly as
// this Step's own brief asks ("reason about it directly against real git
// CLI semantics").
//
// The proof deliberately uses a made-up, unrecognized "--...-xyz" string
// rather than a real flag like "--upload-pack": this isolates the
// MECHANICAL option-vs-positional parsing question "--" answers, via
// git's own two structurally different, LOCALE-INDEPENDENT failure
// modes -- exit code 129 ("unknown option", git's own usage-error path,
// triggered only when the string is read as an OPTION at all) without
// "--", versus exit code 128 ("repository does not exist", git's own
// fatal-application-error path, triggered once the SAME string is
// instead read as a literal <repository> positional) with "--" -- rather
// than on a real flag's own downstream side effect, which (verified
// directly against this git version) additionally depends on whatever
// positional argument is LEFT OVER after the flag is consumed happening
// to already be a valid, reachable repository -- a precondition that
// does not hold for cloneOne's own real two-positional shape
// (repo.Url, dir), where dir is always a fresh clone destination that
// does not exist yet.
func TestGitCloneDashDash_RealDefenseInDepth(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	maliciousValue := "--this-is-not-a-real-git-clone-flag-xyz"

	cmdWithout := exec.Command("git", "clone", maliciousValue, filepath.Join(tmp, "dest-without-sep"))
	errWithout := cmdWithout.Run()
	exitWithout := exitCode(t, errWithout)
	if exitWithout != 129 {
		t.Fatalf("sanity check failed: without --, `git clone %s ...` exited %d, want 129 (\"unknown option\") -- "+
			"this test's own premise no longer holds against this git version", maliciousValue, exitWithout)
	}

	cmdWith := exec.Command("git", "clone", "--", maliciousValue, filepath.Join(tmp, "dest-with-sep"))
	errWith := cmdWith.Run()
	exitWith := exitCode(t, errWith)
	if exitWith == 129 {
		t.Errorf(`git clone -- %s ... exited 129 ("unknown option") -- "--" did NOT stop option parsing; `+
			"the malicious value was still read as an option", maliciousValue)
	}
	if exitWith == 0 {
		t.Fatalf("git clone -- %s ... unexpectedly succeeded (exit 0)", maliciousValue)
	}
}

// exitCode extracts a subprocess's exit code from the error exec.Cmd.Run
// returns (nil only on a genuine exit-0 success).
func exitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Run() error = %v, want an *exec.ExitError", err)
	}
	return exitErr.ExitCode()
}

func TestWriteAgentsManifest(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	branch := "feature-x"
	results := []gitclone.CloneResult{
		{
			Repo:    sessionconfig.SessionConfigReposElem{Name: "primary-repo"},
			Primary: true,
			Dir:     filepath.Join(workspaceDir, "primary-repo"),
		},
		{
			Repo:    sessionconfig.SessionConfigReposElem{Name: "secondary-repo", Branch: &branch},
			Primary: false,
			Dir:     filepath.Join(workspaceDir, "secondary-repo"),
		},
		{
			Repo:    sessionconfig.SessionConfigReposElem{Name: "failed-repo"},
			Primary: false,
			Dir:     filepath.Join(workspaceDir, "failed-repo"),
			Err:     errors.New("clone failed"),
		},
	}

	if err := gitclone.WriteAgentsManifest(workspaceDir, results, nil); err != nil {
		t.Fatalf("WriteAgentsManifest() error = %v", err)
	}

	data, err := os.ReadFile(filepath.Join(workspaceDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	content := string(data)

	for _, want := range []string{"primary-repo", "primary", "secondary-repo", "feature-x", "(default)"} {
		if !strings.Contains(content, want) {
			t.Errorf("manifest missing %q; content:\n%s", want, content)
		}
	}
	// pi reads no AGENTS.md (--no-context-files): it is given the same
	// text, rendered once, in its instructions.
	if rendered := gitclone.RenderAgentsManifest(results, nil); rendered != content {
		t.Errorf("RenderAgentsManifest =\n%s\nwant what WriteAgentsManifest wrote:\n%s", rendered, content)
	}
	if strings.Contains(content, "failed-repo") {
		t.Errorf("manifest includes failed-repo, want it skipped; content:\n%s", content)
	}
	if strings.Contains(content, "Boot-time degrade notices") {
		t.Errorf("manifest includes a degrade-notices section with nil degradeNotes, want it omitted entirely; content:\n%s", content)
	}
}

// TestWriteAgentsManifest_DegradeNotes proves §27.1's own adversarial-
// review LOW fix (§27.1: "recorded in the boot log and AGENTS.md"): a
// non-empty degradeNotes slice produces an additive section in the
// generated manifest, alongside (never instead of) the ordinary repo
// table.
func TestWriteAgentsManifest_DegradeNotes(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	results := []gitclone.CloneResult{
		{
			Repo:    sessionconfig.SessionConfigReposElem{Name: "primary-repo"},
			Primary: true,
			Dir:     filepath.Join(workspaceDir, "primary-repo"),
		},
	}
	degradeNotes := []string{
		"sandbox secrets: boot-time fetch failed after retrying; this session booted with NO sandbox secrets injected",
	}

	if err := gitclone.WriteAgentsManifest(workspaceDir, results, degradeNotes); err != nil {
		t.Fatalf("WriteAgentsManifest() error = %v", err)
	}

	data, err := os.ReadFile(filepath.Join(workspaceDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("read AGENTS.md: %v", err)
	}
	content := string(data)

	for _, want := range []string{"primary-repo", "Boot-time degrade notices", "sandbox secrets: boot-time fetch failed after retrying"} {
		if !strings.Contains(content, want) {
			t.Errorf("manifest missing %q; content:\n%s", want, content)
		}
	}
}

// TestCloneAll_ScopedEnvironment_AppliesSparseCheckout proves §14.1's own
// clone-step enforcement end to end, against a real git clone + real
// sparse-checkout: a non-empty pathScope restricts the cloned working tree
// to exactly the given patterns -- files outside them never materialize on
// disk at all.
func TestCloneAll_ScopedEnvironment_AppliesSparseCheckout(t *testing.T) {
	t.Parallel()

	reposParent := t.TempDir()
	srcDir := filepath.Join(reposParent, "repo1-src")
	initRepo(t, srcDir) // README.md at the root, branch "main"

	for _, dir := range []string{"apps/web", "apps/api", "contracts/api"} {
		if err := os.MkdirAll(filepath.Join(srcDir, dir), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(srcDir, "apps/web/index.js"), []byte("web\n"), 0o644); err != nil {
		t.Fatalf("write apps/web/index.js: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "apps/api/index.js"), []byte("api\n"), 0o644); err != nil {
		t.Fatalf("write apps/api/index.js: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "contracts/api/openapi.yaml"), []byte("spec\n"), 0o644); err != nil {
		t.Fatalf("write contracts/api/openapi.yaml: %v", err)
	}
	runGit(t, srcDir, "add", ".")
	runGit(t, srcDir, "commit", "-m", "add apps/web, apps/api, contracts/api")

	server := startGitHTTPSServer(t, reposParent)

	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "repo1", Url: server.URL + "/repo1-src"},
	}
	pathScope := []string{"/apps/web/*", "/contracts/api/*"}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, pathScope, testCloneTimeout, testStopGrace)
	if err != nil {
		t.Fatalf("CloneAll() error = %v, want nil", err)
	}
	if results[0].Err != nil {
		t.Fatalf("results[0].Err = %v, want nil", results[0].Err)
	}

	clonedDir := results[0].Dir
	for _, want := range []string{"apps/web/index.js", "contracts/api/openapi.yaml"} {
		if _, statErr := os.Stat(filepath.Join(clonedDir, want)); statErr != nil {
			t.Errorf("expected %s to materialize (in scope): %v", want, statErr)
		}
	}
	for _, wantAbsent := range []string{"apps/api/index.js", "README.md"} {
		if _, statErr := os.Stat(filepath.Join(clonedDir, wantAbsent)); !os.IsNotExist(statErr) {
			t.Errorf("expected %s to NOT materialize (out of scope), stat = %v", wantAbsent, statErr)
		}
	}
}

// TestCloneAll_UnscopedEnvironment_NoSparseCheckoutInvoked proves a nil
// pathScope (the overwhelming common, unscoped case) produces ZERO
// behavior change: every file materializes, exactly as before this Step.
func TestCloneAll_UnscopedEnvironment_NoSparseCheckoutInvoked(t *testing.T) {
	t.Parallel()

	reposParent := t.TempDir()
	initRepo(t, filepath.Join(reposParent, "repo1-src"))
	server := startGitHTTPSServer(t, reposParent)

	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "repo1", Url: server.URL + "/repo1-src"},
	}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err != nil {
		t.Fatalf("CloneAll() error = %v, want nil", err)
	}
	if _, statErr := os.Stat(filepath.Join(results[0].Dir, "README.md")); statErr != nil {
		t.Errorf("README.md missing, want present (unscoped clone must be full): %v", statErr)
	}
}

// TestCloneAll_InvalidPathScopeRejectedBeforeAnyClone proves a malicious/
// invalid pathScope pattern (a ".." path-traversal segment,
// internal/domain/environment.ValidatePathScope's own rejection rule) is
// rejected BEFORE any repo is even attempted -- zero clones, zero
// directories created.
func TestCloneAll_InvalidPathScopeRejectedBeforeAnyClone(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "repo1", Url: "https://example.invalid/repo1.git"},
	}
	pathScope := []string{"../escape"}

	sup := supervisor.New()
	results, err := gitclone.CloneAll(context.Background(), sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, pathScope, testCloneTimeout, testStopGrace)
	if err == nil {
		t.Fatal("CloneAll() error = nil, want a fatal validation error for the invalid path scope")
	}
	if len(results) != 0 {
		t.Fatalf("len(results) = %d, want 0 (no repo should have been attempted)", len(results))
	}
	if _, statErr := os.Stat(filepath.Join(workspaceDir, "repo1")); !os.IsNotExist(statErr) {
		t.Errorf("repo1 dir stat = %v, want IsNotExist (no repo should have been cloned before validation)", statErr)
	}
}

// newEmptyOrigin serves, over https, a bare repository with no commit,
// whose HEAD names head: the unborn branch a clone of it is left on.
func newEmptyOrigin(t *testing.T, head string) string {
	t.Helper()
	parent := t.TempDir()
	runGit(t, parent, "init", "--bare", "-q", "-b", head, filepath.Join(parent, "empty.git"))
	return startGitHTTPSServer(t, parent).URL + "/empty.git"
}

// newDanglingHeadOrigin serves, over https, a bare repository with a
// commit on main whose HEAD names a branch it lacks, nope: a clone of it
// is left on nope, unborn, with nothing checked out.
func newDanglingHeadOrigin(t *testing.T) string {
	t.Helper()
	parent := t.TempDir()
	src := filepath.Join(t.TempDir(), "src")
	initRepo(t, src)
	bare := filepath.Join(parent, "dangling.git")
	runGit(t, parent, "clone", "-q", "--bare", src, bare)
	runGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/nope")
	return startGitHTTPSServer(t, parent).URL + "/dangling.git"
}

// plainGitEnv is the environment a test's own plain git runs with when its
// result is compared with the runtime's: this process's own, less every
// variable that would point git at another configuration, with home as
// HOME -- the runtime's, so both read the same configuration files.
func plainGitEnv(home string) []string {
	env := []string{"HOME=" + home, "LC_ALL=C"}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "HOME", name == "LC_ALL", name == "XDG_CONFIG_HOME":
		case strings.HasPrefix(name, "GIT_") && name != "GIT_SSL_NO_VERIFY":
		default:
			env = append(env, kv)
		}
	}
	return env
}

// plainGit runs git with env in dir and returns its stdout, failing the
// test on any error.
func plainGit(t *testing.T, env []string, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s (dir %s): %v: %s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return string(out)
}

// repositoryFacts describes the repository at dir by what a clone sets:
// every ref with its object and symbolic target, the refs kept one file
// each rather than in packed-refs, HEAD, the local configuration, the
// status against the tracked branch, the index, the files in the work
// tree and, when withReflog, HEAD's reflog: each entry's old and new
// objects and its message, everything but who wrote it and when.
func repositoryFacts(t *testing.T, env []string, dir string, withReflog bool) []string {
	t.Helper()
	var facts []string
	add := func(label, out string) {
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if line != "" {
				facts = append(facts, label+": "+line)
			}
		}
	}
	add("ref", plainGit(t, env, dir, "for-each-ref", "--format=%(refname) %(objectname) %(symref)"))
	for _, ref := range looseRefs(t, filepath.Join(dir, ".git")) {
		facts = append(facts, "loose ref: "+ref)
	}
	if head, err := exec.Command("git", "-C", dir, "symbolic-ref", "--quiet", "HEAD").Output(); err == nil {
		add("HEAD", string(head))
	} else {
		add("HEAD", "detached at "+plainGit(t, env, dir, "rev-parse", "HEAD"))
	}
	config := strings.Split(strings.TrimSpace(plainGit(t, env, dir, "config", "--local", "--list")), "\n")
	sort.Strings(config)
	add("config", strings.Join(config, "\n"))
	add("status", plainGit(t, env, dir, "status", "--porcelain=v2", "--branch", "--untracked-files=all"))
	add("index", plainGit(t, env, dir, "ls-files", "--stage"))
	add("index tag", plainGit(t, env, dir, "ls-files", "-t"))
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if rel == ".git" {
			return filepath.SkipDir
		}
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			facts = append(facts, fmt.Sprintf("file: %s %x", rel, sha256.Sum256(data)))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	if withReflog {
		data, err := os.ReadFile(filepath.Join(dir, ".git", "logs", "HEAD"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read HEAD's reflog: %v", err)
		}
		for _, entry := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			if entry == "" {
				continue
			}
			// "<old> <new> <name> <email> <time> <zone>\t<message>"
			head, message, _ := strings.Cut(entry, "\t")
			fields := strings.Fields(head)
			if len(fields) < 2 {
				t.Fatalf("HEAD's reflog entry %q has no old and new object", entry)
			}
			facts = append(facts, fmt.Sprintf("reflog: %s %s %s", fields[0], fields[1], message))
		}
	}
	return facts
}

// looseRefs lists the refs gitDir keeps one file each under refs/, rather
// than in packed-refs, by name.
func looseRefs(t *testing.T, gitDir string) []string {
	t.Helper()
	var refs []string
	err := filepath.WalkDir(filepath.Join(gitDir, "refs"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			rel, _ := filepath.Rel(gitDir, path)
			refs = append(refs, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s/refs: %v", gitDir, err)
	}
	sort.Strings(refs)
	return refs
}

// TestCloneAll_RuntimeRepositoryMatchesAPlainClone: a cold boot builds the
// repository `git clone` makes of the same origin -- with --branch when
// the spec names a branch and no ref -- by fetching into the private store
// and publishing into a repository the runtime initializes: the same
// branches, tags, origin/HEAD, HEAD, local configuration (tracking
// included), status, index, files and HEAD's reflog, and the same refs
// packed: origin's branches and tags in packed-refs, the checked-out
// branch and origin/HEAD one file each. The private store keeps none of
// origin's refs one file each either. The pull request and scoped rows
// apply the same last step to the plain clone with plain git. Each fact
// the publish or the checkout could drop is pinned: the tags (the store's
// fetch needs --tags), origin/HEAD, the branch's tracking configuration
// (`checkout -b` needs --track), the packing of the refs, and a branch
// taken over a tag of the same name.
func TestCloneAll_RuntimeRepositoryMatchesAPlainClone(t *testing.T) {
	t.Parallel()
	o := newPullRefOrigin(t)
	runGit(t, o.work, "tag", "-a", "v1", "-m", "release one", o.s1)
	runGit(t, o.work, "tag", "light", o.main)
	// A tag on a commit no branch of origin reaches: a clone fetches it,
	// a fetch that only follows tags does not.
	runGit(t, o.work, "tag", "orphan", o.s2)
	runGit(t, o.work, "push", "-q", "origin", "v1", "light", "orphan")
	// A name that is both a branch and a tag, on two commits: a clone
	// --branch takes the branch.
	runGit(t, o.work, "push", "-q", "origin", o.s2+":refs/heads/both", o.s3+":refs/tags/both")
	danglingURL := newDanglingHeadOrigin(t)
	emptyURL := newEmptyOrigin(t, "trunk")
	branch, tag, both, ref := testHeadBranch, "v1", "both", testPullRef

	tests := []struct {
		name      string
		repo      sessionconfig.SessionConfigReposElem
		pathScope []string
		// cloneArgs are the plain clone's options, after applies plain git
		// to it.
		cloneArgs []string
		after     [][]string
	}{
		{name: "a named branch", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url, Branch: &branch}, cloneArgs: []string{"--branch", branch}},
		{name: "origin's default branch", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url}},
		{name: "a tag named as the branch", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url, Branch: &tag}, cloneArgs: []string{"--branch", tag}},
		{name: "a name both a branch and a tag", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url, Branch: &both}, cloneArgs: []string{"--branch", both}},
		{name: "a pull request ref", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url, Ref: &ref}, after: [][]string{
			{"fetch", "-q", "--no-tags", "origin", "+" + testPullRef + ":" + gitclone.PullHeadLocalRef},
			{"sparse-checkout", "disable"},
			{"checkout", "-q", "--detach", gitclone.PullHeadLocalRef, "--"},
		}},
		{name: "a scoped session", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url}, pathScope: []string{"/main-only.txt"}, after: [][]string{
			{"sparse-checkout", "set", "--no-cone", "--", "/main-only.txt"},
		}},
		{name: "a HEAD naming a branch origin lacks", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: danglingURL}},
		{name: "an empty repository", repo: sessionconfig.SessionConfigReposElem{Name: "widgets", Url: emptyURL}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			layout := gitdir.Layout{Root: t.TempDir(), WorkspaceDir: t.TempDir()}
			rt := runtimeOf(layout)
			results, err := gitclone.CloneAll(context.Background(), supervisor.New(), layout, rt, []sessionconfig.SessionConfigReposElem{tc.repo}, tc.pathScope, testCloneTimeout, testStopGrace)
			if err != nil || len(results) != 1 || results[0].Err != nil {
				t.Fatalf("CloneAll() = %+v, %v, want one cloned repo", results, err)
			}

			env := plainGitEnv(rt.Home)
			plain := filepath.Join(t.TempDir(), "widgets")
			plainGit(t, env, "", append(append([]string{"clone", "-q"}, tc.cloneArgs...), "--", tc.repo.Url, plain)...)
			for _, args := range tc.after {
				plainGit(t, env, plain, args...)
			}

			withReflog := tc.repo.Ref == nil
			got, want := repositoryFacts(t, env, results[0].Dir, withReflog), repositoryFacts(t, env, plain, withReflog)
			if !slices.Equal(got, want) {
				t.Errorf("the cold boot's repository differs from a plain clone's:\ngot:\n  %s\nwant:\n  %s",
					strings.Join(got, "\n  "), strings.Join(want, "\n  "))
			}
			var storeLoose []string
			for _, ref := range looseRefs(t, layout.Store(tc.repo.Name).GitDir) {
				// The pull request's fetch, after the clone, writes one ref.
				if !strings.HasPrefix(ref, "refs/narvi/") {
					storeLoose = append(storeLoose, ref)
				}
			}
			if len(storeLoose) != 0 {
				t.Errorf("the private store keeps %v one file each, want origin's refs packed", storeLoose)
			}
			// What a cold boot leaves under the git-dir root: the private
			// store and the agent git-dir, nothing of the probe of an
			// unborn HEAD.
			entries, err := os.ReadDir(layout.Root)
			if err != nil {
				t.Fatalf("read the git-dir root: %v", err)
			}
			var left []string
			for _, entry := range entries {
				if name := entry.Name(); name != tc.repo.Name && name != tc.repo.Name+".store" {
					left = append(left, name)
				}
			}
			if len(left) != 0 {
				t.Errorf("the cold boot left %v under the git-dir root, want only the private store and the agent git-dir", left)
			}
		})
	}
}

// TestCloneAll_PrimaryBranchAbsentIsFatal: a spec naming a branch origin
// has neither as a branch nor as a tag fails its repo, as `git clone
// --branch` fails: fatally for the primary, before any later repo is
// attempted, and, decided on the private store, before the repo's
// directory exists.
func TestCloneAll_PrimaryBranchAbsentIsFatal(t *testing.T) {
	t.Parallel()
	reposParent := t.TempDir()
	initRepo(t, filepath.Join(reposParent, "primary-src"))
	initRepo(t, filepath.Join(reposParent, "later-src"))
	server := startGitHTTPSServer(t, reposParent)

	workspaceDir := t.TempDir()
	branch := "no-such-branch"
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "primary", Url: server.URL + "/primary-src", Branch: &branch},
		{Name: "later", Url: server.URL + "/later-src"},
	}
	results, err := gitclone.CloneAll(context.Background(), supervisor.New(), gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err == nil || len(results) != 1 || results[0].Err == nil {
		t.Fatalf("CloneAll() = %+v, %v, want the primary repo failed and nothing after it attempted", results, err)
	}
	if !strings.Contains(results[0].Err.Error(), "branch no-such-branch not found in origin") {
		t.Errorf("error = %v, want it to name the branch origin lacks", results[0].Err)
	}
	if _, statErr := os.Lstat(filepath.Join(workspaceDir, "primary")); !os.IsNotExist(statErr) {
		t.Errorf("primary repo's directory stat = %v, want IsNotExist (`git clone --branch` leaves none)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(workspaceDir, "later")); !os.IsNotExist(statErr) {
		t.Errorf("later repo's directory stat = %v, want IsNotExist (never attempted)", statErr)
	}
}

// TestCloneAll_SecondaryBranchAbsentLeavesNoDirectory: a secondary repo
// whose spec names a branch origin lacks fails before its directory
// exists, as `git clone --branch` leaves none, so a later boot finds no
// half-built repository there; the boot goes on to the next repo.
func TestCloneAll_SecondaryBranchAbsentLeavesNoDirectory(t *testing.T) {
	t.Parallel()
	reposParent := t.TempDir()
	initRepo(t, filepath.Join(reposParent, "primary-src"))
	initRepo(t, filepath.Join(reposParent, "second-src"))
	initRepo(t, filepath.Join(reposParent, "later-src"))
	server := startGitHTTPSServer(t, reposParent)

	workspaceDir := t.TempDir()
	branch := "no-such-branch"
	repos := []sessionconfig.SessionConfigReposElem{
		{Name: "primary", Url: server.URL + "/primary-src"},
		{Name: "second", Url: server.URL + "/second-src", Branch: &branch},
		{Name: "later", Url: server.URL + "/later-src"},
	}
	results, err := gitclone.CloneAll(context.Background(), supervisor.New(), gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
	if err != nil || len(results) != 3 || results[0].Err != nil || results[2].Err != nil {
		t.Fatalf("CloneAll() = %+v, %v, want the primary and later repos cloned", results, err)
	}
	if results[1].Err == nil || !strings.Contains(results[1].Err.Error(), "branch no-such-branch not found in origin") {
		t.Errorf("second repo's error = %v, want it to name the branch origin lacks", results[1].Err)
	}
	if _, statErr := os.Lstat(filepath.Join(workspaceDir, "second")); !os.IsNotExist(statErr) {
		t.Errorf("second repo's directory stat = %v, want IsNotExist (`git clone --branch` leaves none)", statErr)
	}
}

// TestCloneAll_ARepositoryNameThatExistsIsRefused: a cold boot builds each
// repository in a directory it creates, and refuses a name that already
// exists in the workspace in any form -- a symlink to a directory
// elsewhere, an empty directory, a file -- writing nothing through it or
// into it. TestPlantedSymlink_RepoDirectory_ColdBootRefuses is the
// two-uid half.
func TestCloneAll_ARepositoryNameThatExistsIsRefused(t *testing.T) {
	t.Parallel()
	reposParent := t.TempDir()
	initRepo(t, filepath.Join(reposParent, "repo1-src"))
	server := startGitHTTPSServer(t, reposParent)
	tests := []struct {
		name  string
		plant func(path, elsewhere string) error
	}{
		{name: "a symlink to a directory elsewhere", plant: func(path, elsewhere string) error { return os.Symlink(elsewhere, path) }},
		{name: "an empty directory", plant: func(path, _ string) error { return os.Mkdir(path, 0o755) }},
		{name: "a file", plant: func(path, _ string) error { return os.WriteFile(path, []byte("left here\n"), 0o644) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workspaceDir, elsewhere := t.TempDir(), t.TempDir()
			path := filepath.Join(workspaceDir, "repo1")
			if err := tc.plant(path, elsewhere); err != nil {
				t.Fatalf("plant %s: %v", path, err)
			}
			beforePath, beforeElsewhere := gitdirtest.Snapshot(t, path), gitdirtest.Snapshot(t, elsewhere)

			repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: server.URL + "/repo1-src"}}
			results, err := gitclone.CloneAll(context.Background(), supervisor.New(), gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), repos, nil, testCloneTimeout, testStopGrace)
			if err == nil || len(results) != 1 || results[0].Err == nil {
				t.Fatalf("CloneAll() = %+v, %v, want the existing name refused", results, err)
			}
			if !strings.Contains(results[0].Err.Error(), "a cold boot builds each repository in a directory it creates") {
				t.Errorf("error = %v, want it to say the name already exists", results[0].Err)
			}
			if after := gitdirtest.Snapshot(t, path); !maps.Equal(beforePath, after) {
				t.Errorf("the name was written: %v -> %v", beforePath, after)
			}
			if after := gitdirtest.Snapshot(t, elsewhere); !maps.Equal(beforeElsewhere, after) {
				t.Errorf("the directory the symlink names was written: %v -> %v", beforeElsewhere, after)
			}
		})
	}
}
