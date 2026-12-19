package gitdir_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

func runGitForRunTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (dir=%s): %v\n%s", args, dir, err, out)
	}
}

// initRunTestRepo creates a real, tiny git repo at dir with one commit.
func initRunTestRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	runGitForRunTest(t, dir, "init", "-q", "-b", "main")
	runGitForRunTest(t, dir, "config", "user.email", "t@example.com")
	runGitForRunTest(t, dir, "config", "user.name", "T")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	runGitForRunTest(t, dir, "add", ".")
	runGitForRunTest(t, dir, "commit", "-qm", "initial")
}

// runHardened runs a hardened git command (githarden.Args(repo, args...))
// through gitdir.RunNetwork and fails the test unless the command actually
// exited 0, capturing stdout/stderr into the failure message. RunNetwork
// itself only ever reports a guard/spawn/wait error -- it never inspects
// git's own exit code -- so a caller that checks only the returned error
// treats a FAILED git invocation (e.g. an agent-side commit with no
// configured identity, which git refuses with a non-zero exit and no
// Go-level error at all) exactly like a successful one. Every call site in
// this file that expects success goes through this helper instead.
func runHardened(ctx context.Context, t *testing.T, sup *supervisor.Supervisor, repo githarden.Repo, args ...string) (stdout, stderr string) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	spec := supervisor.Spec{Path: "git", Args: githarden.Args(repo, args...), Stdout: &outBuf, Stderr: &errBuf}
	result, err := gitdir.RunNetwork(ctx, sup, repo, spec, 10*time.Second, 5*time.Second)
	if err != nil {
		t.Fatalf("gitdir.RunNetwork(%v): %v\nstdout: %s\nstderr: %s", args, err, outBuf.String(), errBuf.String())
	}
	if result.ExitCode != 0 {
		t.Fatalf("gitdir.RunNetwork(%v): git exited %d\nstdout: %s\nstderr: %s", args, result.ExitCode, outBuf.String(), errBuf.String())
	}
	return outBuf.String(), errBuf.String()
}

// TestRunNetwork_RefusesASymlinkSwappedWorktree: if the runtime replaces
// repo.WorkTree/.git with a symlink to a DIFFERENT repository's .git
// AFTER Seed already ran once, RunNetwork must refuse outright rather than
// run a root git command whose shared entries now resolve through that
// symlink. Seed itself only checks this once, at seed time (its own step
// 0); RunNetwork re-checks on EVERY call, which is what this test actually
// exercises.
func TestRunNetwork_RefusesASymlinkSwappedWorktree(t *testing.T) {
	base := t.TempDir()
	workspaceDir := filepath.Join(base, "workspace")
	wt := filepath.Join(workspaceDir, "repo1")
	initRunTestRepo(t, wt)

	// A second, entirely unrelated repository -- the "other repo" the
	// swapped symlink will point at.
	otherRepo := filepath.Join(base, "other-repo")
	initRunTestRepo(t, otherRepo)

	gitDirRoot := filepath.Join(base, "gitdirs")
	if err := gitdir.EnsureRoot(gitDirRoot); err != nil {
		t.Fatalf("gitdir.EnsureRoot: %v", err)
	}
	layout := gitdir.Layout{Root: gitDirRoot, WorkspaceDir: workspaceDir}
	repo := layout.Repo("repo1")
	sup := supervisor.New()
	ctx := context.Background()

	if err := gitdir.Seed(ctx, sup, repo, "https://example.invalid/repo1.git", 10*time.Second, 5*time.Second); err != nil {
		t.Fatalf("gitdir.Seed: %v", err)
	}

	// A benign Run call must succeed before the swap -- proves the guard
	// isn't simply refusing everything.
	spec := supervisor.Spec{Path: "git", Args: githarden.Args(repo, "status", "--porcelain")}
	if result, err := gitdir.RunNetwork(ctx, sup, repo, spec, 10*time.Second, 5*time.Second); err != nil {
		t.Fatalf("RunNetwork() before swap: unexpected error: %v", err)
	} else if result.ExitCode != 0 {
		t.Fatalf("RunNetwork() before swap: git exited %d", result.ExitCode)
	}

	// The swap: replace wt/.git with a symlink to the OTHER repo's own
	// .git.
	wtGit := filepath.Join(wt, ".git")
	if err := os.RemoveAll(wtGit); err != nil {
		t.Fatalf("remove wt/.git: %v", err)
	}
	if err := os.Symlink(filepath.Join(otherRepo, ".git"), wtGit); err != nil {
		t.Fatalf("symlink wt/.git -> other repo: %v", err)
	}

	// A marker file in the OTHER repo's worktree that must never be
	// touched by anything this call spawns -- if Run's guard is missing,
	// a command reading/writing through the swapped .git could reach it.
	marker := filepath.Join(otherRepo, "MUST-NOT-BE-TOUCHED")
	if err := os.WriteFile(marker, []byte("untouched\n"), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}

	_, err := gitdir.RunNetwork(ctx, sup, repo, spec, 10*time.Second, 5*time.Second)
	if err == nil {
		t.Fatal("RunNetwork() after wt/.git was swapped for a symlink: error = nil, want a refusal -- the symlink-swap guard did not fire")
	}

	if data, readErr := os.ReadFile(marker); readErr != nil || string(data) != "untouched\n" {
		t.Errorf("marker in the OTHER repo was modified (readErr=%v, data=%q) -- RunNetwork spawned something against the swapped target instead of refusing outright", readErr, data)
	}
}

// TestRunNetwork_RefusesASymlinkSwappedWorktreeItself is
// TestRunNetwork_RefusesASymlinkSwappedWorktree's own missing case (finding on
// the interrupted work): that test only ever swaps wt/.git for a
// symlink, never wt itself. RunNetwork calls assertRealDir on BOTH
// repo.WorkTree and repo.WorkTree/.git, but os.Lstat only refuses a
// symlink at the FINAL path component of whatever it is given -- so
// Lstat(wt/.git), on its own, silently FOLLOWS a symlinked wt as an
// intermediate component and lands on the OTHER repo's real .git
// directory, passing that check cleanly. Only the separate
// assertRealDir(repo.WorkTree) call catches a swapped wt itself. Without
// this test, deleting that one call left the sibling test fully green
// (verified directly, see this package's own review notes) -- this test
// is the one that actually pins it.
func TestRunNetwork_RefusesASymlinkSwappedWorktreeItself(t *testing.T) {
	base := t.TempDir()
	workspaceDir := filepath.Join(base, "workspace")
	wt := filepath.Join(workspaceDir, "repo1")
	initRunTestRepo(t, wt)

	// A second, entirely unrelated repository -- the "other repo" the
	// swapped wt symlink will point at directly (not just its .git).
	otherRepo := filepath.Join(base, "other-repo")
	initRunTestRepo(t, otherRepo)

	gitDirRoot := filepath.Join(base, "gitdirs")
	if err := gitdir.EnsureRoot(gitDirRoot); err != nil {
		t.Fatalf("gitdir.EnsureRoot: %v", err)
	}
	layout := gitdir.Layout{Root: gitDirRoot, WorkspaceDir: workspaceDir}
	repo := layout.Repo("repo1")
	sup := supervisor.New()
	ctx := context.Background()

	if err := gitdir.Seed(ctx, sup, repo, "https://example.invalid/repo1.git", 10*time.Second, 5*time.Second); err != nil {
		t.Fatalf("gitdir.Seed: %v", err)
	}

	// A benign Run call must succeed before the swap -- proves the guard
	// isn't simply refusing everything.
	spec := supervisor.Spec{Path: "git", Args: githarden.Args(repo, "status", "--porcelain")}
	if result, err := gitdir.RunNetwork(ctx, sup, repo, spec, 10*time.Second, 5*time.Second); err != nil {
		t.Fatalf("RunNetwork() before swap: unexpected error: %v", err)
	} else if result.ExitCode != 0 {
		t.Fatalf("RunNetwork() before swap: git exited %d", result.ExitCode)
	}

	// The swap: replace wt ITSELF (not just wt/.git) with a symlink to
	// the OTHER repo's own worktree directory. wt/.git therefore resolves
	// -- via the symlinked wt as an intermediate path component -- to a
	// perfectly real directory (the other repo's own .git), which the
	// wt/.git-only guard would pass cleanly.
	if err := os.RemoveAll(wt); err != nil {
		t.Fatalf("remove wt: %v", err)
	}
	if err := os.Symlink(otherRepo, wt); err != nil {
		t.Fatalf("symlink wt -> other repo: %v", err)
	}

	// A marker file in the OTHER repo's worktree that must never be
	// touched by anything this call spawns.
	marker := filepath.Join(otherRepo, "MUST-NOT-BE-TOUCHED")
	if err := os.WriteFile(marker, []byte("untouched\n"), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}

	_, err := gitdir.RunNetwork(ctx, sup, repo, spec, 10*time.Second, 5*time.Second)
	if err == nil {
		t.Fatal("RunNetwork() after wt itself was swapped for a symlink: error = nil, want a refusal -- the wt-swap guard did not fire")
	}

	if data, readErr := os.ReadFile(marker); readErr != nil || string(data) != "untouched\n" {
		t.Errorf("marker in the OTHER repo was modified (readErr=%v, data=%q) -- RunNetwork spawned something against the swapped target instead of refusing outright", readErr, data)
	}
}

// TestRunNetwork_AllowsAnOrdinaryRealWorktree is the negative control for the
// test above: an ordinary, never-swapped worktree must keep working
// exactly as before -- the guard must not be so broad it refuses
// legitimate repositories.
func TestRunNetwork_AllowsAnOrdinaryRealWorktree(t *testing.T) {
	base := t.TempDir()
	workspaceDir := filepath.Join(base, "workspace")
	wt := filepath.Join(workspaceDir, "repo1")
	initRunTestRepo(t, wt)

	gitDirRoot := filepath.Join(base, "gitdirs")
	if err := gitdir.EnsureRoot(gitDirRoot); err != nil {
		t.Fatalf("gitdir.EnsureRoot: %v", err)
	}
	layout := gitdir.Layout{Root: gitDirRoot, WorkspaceDir: workspaceDir}
	repo := layout.Repo("repo1")
	sup := supervisor.New()
	ctx := context.Background()

	if err := gitdir.Seed(ctx, sup, repo, "https://example.invalid/repo1.git", 10*time.Second, 5*time.Second); err != nil {
		t.Fatalf("gitdir.Seed: %v", err)
	}

	runHardened(ctx, t, sup, repo, "status", "--porcelain")
}

// TestSessionConfigEnvVar_MatchesBoot pins gitdir's own duplicated
// sessionConfigEnvVar constant (run.go's own doc comment explains the
// import-cycle reason it is duplicated rather than imported from boot)
// against boot.SessionConfigEnvVar -- the value it must never silently
// drift from. A drift here would leak the sandbox's own plaintext bearer
// token into every store-side git process (storeGit and the bridge's
// store side strip only this one var; a wrong literal here strips nothing
// at all).
//
// This lives in package gitdir_test (an EXTERNAL test package), not
// gitdir's own internal test files, specifically so it CAN import
// internal/sandboxagent/boot: boot itself imports gitdir (for the
// fingerprint/deps-ladder git reads, boot/fingerprint.go and boot/
// depsladder.go), so gitdir's own production code must never import boot
// back -- but this test file is compiled into a separate test binary and
// is free to depend on both.
func TestSessionConfigEnvVar_MatchesBoot(t *testing.T) {
	got := gitdir.SessionConfigEnvVarForTest()
	want := boot.SessionConfigEnvVar
	if got != want {
		t.Fatalf("gitdir's own duplicated sessionConfigEnvVar = %q, want %q (boot.SessionConfigEnvVar) -- these must never drift, see run.go's own doc comment", got, want)
	}
}

// assertSymlink fails the test unless path is STILL a symlink (os.Lstat,
// never following it).
func assertSymlink(t *testing.T, path, context string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("Lstat(%s) after %s: %v", path, context, err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is no longer a symlink after %s (mode=%s) -- a real git maintenance operation replaced the agent-side symlink with a real file, breaking the shared-file model this package's own doc comment (gitdir.go) depends on", path, context, info.Mode())
	}
}

// TestSharedFileSymlinks_SurviveRealGitMaintenanceOperations is a
// PERMANENT pin (queued from this package's own implementer notes) of a
// property this package has always relied on but never directly tested:
// the agent-side packed-refs/index symlinks are FILE symlinks (unlike
// objects/refs/logs/info, which are DIRECTORY symlinks a plain rename
// could never silently replace). git's own lockfile-and-rename write
// path -- used by `pack-refs`, `gc`, and a stash pop's own index
// reapplication -- resolves a symlink at the final path component and
// renames its own lockfile OVER THE RESOLVED TARGET, never replacing the
// symlink itself with a real file (seed.go's own doc comment, and the F1
// finding notes this package's own review left on record, both measured
// this directly for `index`). This test pins the SAME property for real,
// routine git maintenance operations run through the agent-owned
// git-dir -- `git pack-refs --all`, `git gc --prune=now`, and a `stash
// pop --index` whose OWN refs/stash entry is itself PACKED (not loose)
// -- so a future git release that changes this lockfile semantics (e.g.
// unlinks and recreates the final path instead of renaming over it) goes
// RED here immediately, rather than silently corrupting the split
// git-dir shape in production.
func TestSharedFileSymlinks_SurviveRealGitMaintenanceOperations(t *testing.T) {
	base := t.TempDir()
	workspaceDir := filepath.Join(base, "workspace")
	wt := filepath.Join(workspaceDir, "repo1")
	initRunTestRepo(t, wt)

	gitDirRoot := filepath.Join(base, "gitdirs")
	if err := gitdir.EnsureRoot(gitDirRoot); err != nil {
		t.Fatalf("gitdir.EnsureRoot: %v", err)
	}
	layout := gitdir.Layout{Root: gitDirRoot, WorkspaceDir: workspaceDir}
	repo := layout.Repo("repo1")
	sup := supervisor.New()
	ctx := context.Background()

	if err := gitdir.Seed(ctx, sup, repo, "https://example.invalid/repo1.git", 10*time.Second, 5*time.Second); err != nil {
		t.Fatalf("gitdir.Seed: %v", err)
	}

	// Production runs only network commands on the agent git-dir, and none
	// reads its HEAD, which stays the one git init gave it (master or main,
	// by the git's own default). This test runs local maintenance through
	// it, a commit included, so it points that HEAD at the runtime's branch
	// itself.
	runGitForRunTest(t, wt, "--git-dir", repo.GitDir, "symbolic-ref", "HEAD", "refs/heads/main")

	packedRefsPath := filepath.Join(repo.GitDir, "packed-refs")
	indexPath := filepath.Join(repo.GitDir, "index")
	assertSymlink(t, packedRefsPath, "Seed")
	assertSymlink(t, indexPath, "Seed")

	// runAgent's own -c user.name/user.email pair gives the agent-side
	// commit below (step (2)) an identity: the agent-owned git-dir's
	// config carries none (only the RUNTIME repo's own .git/config, set
	// by initRunTestRepo, does), and unlike macOS, Linux never
	// auto-detects one from the host -- without this, `git commit`
	// refuses (exit 128, "unable to auto-detect email address") on every
	// Linux CI runner, silently, because runHardened is the only thing
	// that now notices (see this package's own review notes: the OLD
	// runAgent checked only the runner's returned error, never git's own
	// exit code, so this exact failure passed CI green on macOS -- where
	// user.email auto-detects from the host -- and only failed on Linux,
	// at the LATER `git log` assertion, several lines removed from its
	// real cause). Test-only identity: production Seed/agent config never
	// sets one, because production sandbox-agent never commits.
	runAgent := func(args ...string) {
		t.Helper()
		full := append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)
		runHardened(ctx, t, sup, repo, full...)
	}

	// (1) `git pack-refs --all`, through the agent-owned git-dir --
	// rewrites packed-refs via lockfile-and-rename.
	runAgent("pack-refs", "--all")
	assertSymlink(t, packedRefsPath, "pack-refs --all")

	// (2) An agent-side commit (writes the index via `git add`), then
	// `git gc --prune=now`, through the agent-owned git-dir -- rewrites
	// packed-refs, objects, AND index.
	if err := os.WriteFile(filepath.Join(wt, "gc-trigger.txt"), []byte("gc\n"), 0o644); err != nil {
		t.Fatalf("write gc-trigger.txt: %v", err)
	}
	runAgent("add", "gc-trigger.txt")
	assertSymlink(t, indexPath, "add")
	runAgent("commit", "-qm", "trigger gc")
	runAgent("gc", "--prune=now")
	assertSymlink(t, packedRefsPath, "gc --prune=now")
	assertSymlink(t, indexPath, "gc --prune=now")

	// The runtime's own, entirely unhardened git must still resolve the
	// gc'd history -- proves the shared objects/refs survived compaction,
	// not just that the symlinks themselves are intact.
	if out, err := exec.Command("git", "-C", wt, "log", "--oneline", "-1").CombinedOutput(); err != nil {
		t.Fatalf("git -C %s log --oneline -1 (after gc): %v\n%s", wt, err, out)
	} else if !strings.Contains(string(out), "trigger gc") {
		t.Errorf("git log after gc = %q, want it to contain the gc-triggering commit", out)
	}

	// (3) A stash whose OWN refs/stash entry is itself PACKED (not
	// loose): the runtime stashes a change, the agent packs ALL refs
	// (including refs/stash, verified directly against real git), then
	// the agent pops it -- `stash pop --index` reapplies the INDEX via
	// the same lockfile-and-rename path.
	if err := os.WriteFile(filepath.Join(wt, "f.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatalf("write f.txt: %v", err)
	}
	runGitForRunTest(t, wt, "add", "f.txt")
	runGitForRunTest(t, wt, "commit", "-qm", "seed f.txt")
	if err := os.WriteFile(filepath.Join(wt, "f.txt"), []byte("stashed\n"), 0o644); err != nil {
		t.Fatalf("write stashed f.txt: %v", err)
	}
	runGitForRunTest(t, wt, "stash", "push", "-q", "-m", "wip")

	runAgent("pack-refs", "--all")
	assertSymlink(t, packedRefsPath, "pack-refs --all (with refs/stash)")
	// Confirm refs/stash itself is really packed now, not loose --
	// otherwise this test would not actually be exercising the packed
	// case P1 exists to pin.
	if _, statErr := os.Lstat(filepath.Join(wt, ".git", "refs", "stash")); !os.IsNotExist(statErr) {
		t.Fatalf("loose .git/refs/stash still exists after pack-refs --all (stat err = %v) -- "+
			"this test's own premise (a PACKED refs/stash) no longer holds", statErr)
	}
	packedRefsContent, err := os.ReadFile(filepath.Join(wt, ".git", "packed-refs"))
	if err != nil {
		t.Fatalf("read wt/.git/packed-refs: %v", err)
	}
	if !strings.Contains(string(packedRefsContent), "refs/stash") {
		t.Fatalf("packed-refs does not contain refs/stash -- this test's own premise (a PACKED refs/stash) no longer holds:\n%s", packedRefsContent)
	}

	runAgent("stash", "pop", "--index")
	assertSymlink(t, packedRefsPath, "stash pop --index (packed refs/stash)")
	assertSymlink(t, indexPath, "stash pop --index (packed refs/stash)")

	// The runtime's own worktree must show the popped content.
	data, err := os.ReadFile(filepath.Join(wt, "f.txt"))
	if err != nil {
		t.Fatalf("read f.txt after stash pop: %v", err)
	}
	if string(data) != "stashed\n" {
		t.Errorf("f.txt after popping the packed stash = %q, want %q", data, "stashed\n")
	}
	if out, err := exec.Command("git", "-C", wt, "stash", "list").CombinedOutput(); err != nil {
		t.Fatalf("git -C %s stash list: %v\n%s", wt, err, out)
	} else if strings.TrimSpace(string(out)) != "" {
		t.Errorf("git stash list after pop = %q, want empty (the packed stash entry must be gone)", out)
	}
}
