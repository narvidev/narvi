package githarden_test

// §30.5: the shared agent git-dir the network commands still run on --
// this file lives in package githarden_test (an EXTERNAL test package),
// not githarden's own internal test file (githarden_test.go, package
// githarden), specifically so it CAN import internal/sandboxagent/gitdir:
// gitdir imports githarden (production), so githarden's OWN internal test
// files cannot import gitdir back without Go reporting an import cycle --
// but an external test package is a separate compilation unit that is
// free to depend on both, exactly like internal/sandboxagent/gitdir's own
// TestSessionConfigEnvVar_MatchesBoot (run_test.go) does for boot.
// Everything here therefore uses ONLY githarden's own EXPORTED surface
// (Args, ArgsForClone, Spec, Env, Repo) -- never hardeningFlags or the
// other unexported helpers githarden_test.go's own transport-class tests
// still need direct access to.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// -- §30.5: the shared agent git-dir --
//
// newSplitRepo builds the REAL, measured production shape the network
// commands still run on: a runtime worktree (a plain, non-bare git repo
// with one commit, exactly like a repository the agent runtime owns after
// §30.5's own chown) plus a REAL, seeded agent-owned git-dir
// (internal/sandboxagent/gitdir.Seed) -- never a stand-in for either half.
// The command classes a runtime's config can arm (a filter, a merge
// driver, a hook, core.fsmonitor) no longer meet sandbox-agent's own git
// at all: every local command runs as the runtime, on its own .git, and
// internal/sandboxagent/gitclone's TestTwoUID_RuntimeCommandsRunOnlyAsTheRuntime
// proves each class runs only as the runtime.
func newSplitRepo(t *testing.T) (githarden.Repo, *supervisor.Supervisor) {
	t.Helper()
	base := t.TempDir()
	wt := filepath.Join(base, "workspace", "repo1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	gitInRepo(t, wt, "init", "-q", "-b", "main")
	gitInRepo(t, wt, "config", "user.email", "t@example.invalid")
	gitInRepo(t, wt, "config", "user.name", "T")
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	gitInRepo(t, wt, "add", ".")
	gitInRepo(t, wt, "commit", "-qm", "initial")

	gitDirRoot := filepath.Join(base, "gitdirs")
	if err := gitdir.EnsureRoot(gitDirRoot); err != nil {
		t.Fatalf("gitdir.EnsureRoot: %v", err)
	}
	layout := gitdir.Layout{Root: gitDirRoot, WorkspaceDir: filepath.Join(base, "workspace")}
	repo := layout.Repo("repo1")
	sup := supervisor.New()
	if err := gitdir.Seed(context.Background(), sup, repo, "https://example.invalid/repo1.git", 10*time.Second, 5*time.Second); err != nil {
		t.Fatalf("gitdir.Seed: %v", err)
	}
	return repo, sup
}

// hardenedGit runs `git <Args(repo, args...)>` directly (a plain
// exec.Command, not through gitdir.RunNetwork) -- these proofs are about
// the shared agent git-dir's own shape in isolation.
func hardenedGit(t *testing.T, repo githarden.Repo, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", githarden.Args(repo, args...)...)
	cmd.Env = githarden.Env(gitEnv())
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestSharedObjects_VisibleBothWays pins the objects-symlink-not-alternates
// decision (docs/DECISIONS.md): a DIRECTORY symlink for objects/, not
// "objects/info/alternates" -- alternates was measured and rejected because
// it does not make agent-written objects visible to the runtime's own git
// (a real, both-ways requirement). This proves both directions with a real
// commit each way: the agent commits a new file, and the RUNTIME's own
// (unhardened, "-C wt") git can read it back; then the runtime commits a
// new file, and the AGENT's own git-dir can read THAT back.
func TestSharedObjects_VisibleBothWays(t *testing.T) {
	repo, _ := newSplitRepo(t)

	// Agent side: a real commit through the agent-owned git-dir.
	if err := os.WriteFile(filepath.Join(repo.WorkTree, "from-agent.txt"), []byte("agent wrote this\n"), 0o644); err != nil {
		t.Fatalf("write from-agent.txt: %v", err)
	}
	if out, err := hardenedGit(t, repo, "add", "from-agent.txt"); err != nil {
		t.Fatalf("git add (agent side): %v\n%s", err, out)
	}
	if out, err := hardenedGit(t, repo, "commit", "-m", "agent commit"); err != nil {
		t.Fatalf("git commit (agent side): %v\n%s", err, out)
	}
	agentSHA := strings.TrimSpace(mustHardenedGit(t, repo, "rev-parse", "HEAD"))

	// The RUNTIME's own, unhardened git (a plain "-C wt", no --git-dir
	// override at all) must be able to resolve that exact commit -- proof
	// the object is genuinely shared, not merely agent-local.
	cmd := exec.Command("git", "-C", repo.WorkTree, "cat-file", "-e", agentSHA)
	cmd.Env = gitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("runtime git cannot see the agent's own commit %s: %v\n%s", agentSHA, err, out)
	}

	// Runtime side: a real commit through the runtime's own, unhardened
	// git.
	if err := os.WriteFile(filepath.Join(repo.WorkTree, "from-runtime.txt"), []byte("runtime wrote this\n"), 0o644); err != nil {
		t.Fatalf("write from-runtime.txt: %v", err)
	}
	gitInRepo(t, repo.WorkTree, "add", "from-runtime.txt")
	gitInRepo(t, repo.WorkTree, "commit", "-qm", "runtime commit")
	runtimeCmd := exec.Command("git", "-C", repo.WorkTree, "rev-parse", "HEAD")
	runtimeCmd.Env = gitEnv()
	runtimeSHAOut, err := runtimeCmd.Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD (runtime side): %v", err)
	}
	runtimeSHA := strings.TrimSpace(string(runtimeSHAOut))

	// The AGENT's own git-dir must be able to resolve THAT commit too.
	if out, err := hardenedGit(t, repo, "cat-file", "-e", runtimeSHA); err != nil {
		t.Fatalf("agent git-dir cannot see the runtime's own commit %s: %v\n%s", runtimeSHA, err, out)
	}
}

// mustHardenedGit is hardenedGit's own "fail the test on error" variant,
// for call sites that only want the stdout, not an (out, err) pair to
// inspect themselves.
func mustHardenedGit(t *testing.T, repo githarden.Repo, args ...string) string {
	t.Helper()
	out, err := hardenedGit(t, repo, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// TestCleanFDX_LeavesGitDirsIntact proves `git clean -fdx` run through the
// agent-owned git-dir never touches EITHER .git -- git's own clean(1)
// always excludes ".git" from an untracked-file sweep, but this is the
// executable proof for the split shape specifically: the runtime's own
// real ".git" directory and the agent's own separately-rooted git-dir must
// both survive. (gitclone's CleanForImageBuild now runs its clean as the
// runtime on its own .git; the agent git-dir is outside the work tree it
// sweeps.)
func TestCleanFDX_LeavesGitDirsIntact(t *testing.T) {
	repo, _ := newSplitRepo(t)
	if err := os.WriteFile(filepath.Join(repo.WorkTree, "untracked-residue.txt"), []byte("residue\n"), 0o644); err != nil {
		t.Fatalf("write untracked residue: %v", err)
	}

	if out, err := hardenedGit(t, repo, "clean", "-fdx"); err != nil {
		t.Fatalf("git clean -fdx: %v\n%s", err, out)
	}

	if _, err := os.Stat(filepath.Join(repo.WorkTree, ".git")); err != nil {
		t.Errorf("runtime .git missing after clean -fdx: %v", err)
	}
	if _, err := os.Stat(repo.GitDir); err != nil {
		t.Errorf("agent git-dir missing after clean -fdx: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo.WorkTree, "untracked-residue.txt")); !os.IsNotExist(err) {
		t.Errorf("untracked-residue.txt survived clean -fdx (stat err = %v), want it gone", err)
	}
}

// gitEnv is os.Environ plus a fixed identity -- every git command this
// file spawns needs it.
func gitEnv() []string {
	return append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
	)
}

// gitInRepo runs git in dir with a fixed identity, failing the test on error.
func gitInRepo(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// payload returns a shell command that touches marker and then behaves.
func payload(marker, passthrough string) string {
	return "touch " + marker + "; " + passthrough
}

// TestTransportClass_AgentConfigArbitraryHelperBlockedByAllowProtocol is
// TestTransportClass_ArbitraryRemoteHelperBlockedByAllowProtocol's own
// §30.5 companion: the SAME "foo::" arbitrary-remote-helper
// attack, but planted directly in the AGENT's OWN seeded git-dir config
// (the one config source the split shape can no longer keep the runtime
// away from BY CONSTRUCTION -- gitdir.Seed itself only ever writes
// remote.origin.* plus the fixed core.*/gc.* keys named in its own doc
// comment, so this scenario models a hypothetical regression in Seed, or
// any other future code path, that let an arbitrary key reach the agent's
// own config) -- proving GIT_ALLOW_PROTOCOL remains the guarantee for this
// class regardless of WHICH config it was planted in, not merely a
// property of the runtime-facing side that the split now makes moot.
func TestTransportClass_AgentConfigArbitraryHelperBlockedByAllowProtocol(t *testing.T) {
	repo, _ := newSplitRepo(t)
	marker := filepath.Join(t.TempDir(), "EXECUTED")

	agentConfig := func(key, value string) {
		t.Helper()
		cmd := exec.Command("git", "--git-dir", repo.GitDir, "config", key, value)
		cmd.Env = gitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git --git-dir %s config %s %s: %v\n%s", repo.GitDir, key, value, err, out)
		}
	}
	agentConfig("protocol.foo.allow", "always")
	agentConfig("alias.remote-foo", "!"+payload(marker, "true"))
	agentConfig("remote.origin.url", "foo::whatever")

	// FIXED: Args()+Env() must block it even planted here.
	fixed := exec.Command("git", githarden.Args(repo, "fetch", "origin")...)
	fixed.Env = githarden.Env(gitEnv())
	_ = fixed.Run()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the foo:: alias ran through the agent's own git-dir even with Args()+Env() (GIT_ALLOW_PROTOCOL=https) in place")
	}

	// MUTATION: drop GIT_ALLOW_PROTOCOL -- must reopen.
	mutated := exec.Command("git", githarden.Args(repo, "fetch", "origin")...)
	mutated.Env = gitEnv()
	_ = mutated.Run()
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("mutation: removing GIT_ALLOW_PROTOCOL did not re-open the attack against the agent's own config (marker absent)")
	}
}
