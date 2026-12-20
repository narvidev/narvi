package gitclone_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/gitstate"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// specLog records every Spec a Supervisor is handed (supervisor.Observe).
type specLog struct {
	mu    sync.Mutex
	specs []supervisor.Spec
}

func observe(sup *supervisor.Supervisor) *specLog {
	log := &specLog{}
	sup.Observe(func(spec supervisor.Spec) {
		log.mu.Lock()
		defer log.mu.Unlock()
		log.specs = append(log.specs, spec)
	})
	return log
}

func (l *specLog) all() []supervisor.Spec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.specs)
}

// gitSubcommand is the git subcommand spec runs: the first argument that
// is not a global option (-C, -c, --git-dir and their values,
// --work-tree=).
func gitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-C" || arg == "-c" || arg == "--git-dir":
			i++
		case strings.HasPrefix(arg, "--git-dir=") || strings.HasPrefix(arg, "--work-tree="):
		default:
			return arg
		}
	}
	return ""
}

// agentGitDirOf is the git-dir args name outside workspaceDir -- the
// agent-owned git-dir a network command or Seed's own plumbing runs on --
// or "" when they name none.
func agentGitDirOf(args []string, workspaceDir string) string {
	inWorkspace := func(path string) bool {
		rel, err := filepath.Rel(workspaceDir, path)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
	}
	for i, arg := range args {
		var dir string
		switch {
		case strings.HasPrefix(arg, "--git-dir="):
			dir = strings.TrimPrefix(arg, "--git-dir=")
		case arg == "--git-dir" && i+1 < len(args):
			dir = args[i+1]
		case arg == "init" && len(args) > 0:
			dir = args[len(args)-1]
		default:
			continue
		}
		if filepath.IsAbs(dir) && !inWorkspace(dir) {
			return dir
		}
	}
	return ""
}

// runtimeEnvOf is the whole environment gitdir.Runtime.Run gives a
// runtime-uid git command.
func runtimeEnvOf(rt gitdir.Runtime) []string {
	env := []string{"HOME=" + rt.Home, "LC_ALL=C", "GIT_CEILING_DIRECTORIES=" + rt.WorkspaceDir, "GIT_TERMINAL_PROMPT=0"}
	if path, ok := os.LookupEnv("PATH"); ok {
		env = append(env, "PATH="+path)
	}
	sort.Strings(env)
	return env
}

// assertLocalAsTheRuntime checks every spec in specs. sandbox-agent's
// own git -- the clone, and on an agent-owned git-dir outside the
// workspace only the network commands (ls-remote, fetch) and Seed's own
// plumbing (init, config) -- runs as sandbox-agent; every other git
// command runs as the runtime -- rt's credential, `git -C <a work tree of
// the workspace>`, no git-dir or work tree of sandbox-agent's, the
// runtime's allowlisted environment -- and nothing else is spawned. It
// returns the local subcommands seen.
func assertLocalAsTheRuntime(t *testing.T, rt gitdir.Runtime, specs []supervisor.Spec) map[string]bool {
	t.Helper()
	local := map[string]bool{}
	wantEnv := runtimeEnvOf(rt)
	agentCommands := map[string]bool{"clone": true, "ls-remote": true, "fetch": true, "init": true, "config": true}
	for _, spec := range specs {
		sub := gitSubcommand(spec.Args)
		agentDir := agentGitDirOf(spec.Args, rt.WorkspaceDir)
		switch {
		case spec.Path != "git":
			t.Errorf("spawned %s %v, want only git", spec.Path, spec.Args)
		case sub == "clone" || agentDir != "":
			if !agentCommands[sub] {
				t.Errorf("git %s ran on sandbox-agent's git-dir %s (%v): only network commands and Seed's plumbing may", sub, agentDir, spec.Args)
			}
			if spec.Credential != nil {
				t.Errorf("sandbox-agent's git %s ran with credential %+v, want its own", sub, spec.Credential)
			}
		default:
			local[sub] = true
			if spec.Credential != rt.Credential {
				t.Errorf("local git %v ran with credential %p, want the runtime's %p", spec.Args, spec.Credential, rt.Credential)
			}
			if len(spec.Args) < 2 || spec.Args[0] != "-C" || filepath.Dir(spec.Args[1]) != rt.WorkspaceDir {
				t.Errorf("local git %v, want `git -C <a work tree of %s>`", spec.Args, rt.WorkspaceDir)
			}
			if slices.ContainsFunc(spec.Args, func(arg string) bool {
				return strings.HasPrefix(arg, "--git-dir") || strings.HasPrefix(arg, "--work-tree")
			}) {
				t.Errorf("local git %v names a git-dir or work tree", spec.Args)
			}
			env := slices.Clone(spec.Env)
			sort.Strings(env)
			if !slices.Equal(env, wantEnv) {
				t.Errorf("local git %s ran with environment %v, want exactly the runtime's %v", sub, env, wantEnv)
			}
		}
	}
	return local
}

// TestLocalGit_EverySpecRunsAsTheRuntime: every local git command the
// sandbox agent's git paths spawn -- a warm boot's sync (scoped, dirty,
// and left sparse but unscoped), a cold boot's pull request checkout and
// its fallback to the head branch, the checkout command, the image-build
// clean, the boot fingerprint and the setup-rerun ladder -- runs as the
// runtime on its own .git (technical plan §30.5), while the network ones
// stay sandbox-agent's on the agent git-dir. A spy supervisor reads who
// each command runs as, which a one-uid run cannot read off the process.
func TestLocalGit_EverySpecRunsAsTheRuntime(t *testing.T) {
	ctx := context.Background()
	o := newPullRefOrigin(t)
	seen := map[string]bool{}

	cases := []struct {
		name string
		run  func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime
	}{
		{name: "a warm boot of a dirty repo, scoped", run: func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime {
			workspaceDir := t.TempDir()
			repoDir := filepath.Join(workspaceDir, "repo1")
			initRepo(t, repoDir)
			originURL := newLocalOriginServer(t, newLocalOrigin(t))
			runGit(t, repoDir, "remote", "add", "origin", originURL)
			writeWorktreeFile(t, repoDir, "README.md", "a turn's edit\n")
			rt := selfRuntime(workspaceDir)
			repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: originURL}}
			results, err := gitclone.SyncAll(ctx, sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, rt, nil, repos, []string{"/README.md"}, "spy-scoped",
				testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
			if err != nil || results[0].Err != nil || results[0].State != gitstate.StateReady {
				t.Fatalf("SyncAll() = %+v, %v, want ready", results, err)
			}
			return rt
		}},
		{name: "a warm boot of a repo left sparse, unscoped", run: func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime {
			workspaceDir := t.TempDir()
			repoDir := filepath.Join(workspaceDir, "repo1")
			initRepo(t, repoDir)
			runGit(t, repoDir, "sparse-checkout", "set", "--no-cone", "/nothing")
			rt := selfRuntime(workspaceDir)
			repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: "https://example.invalid/repo1.git"}}
			results, err := gitclone.SyncAll(ctx, sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, rt, nil, repos, nil, "spy-unscoped",
				testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
			if err != nil || results[0].Err != nil {
				t.Fatalf("SyncAll() = %+v, %v, want success", results, err)
			}
			return rt
		}},
		{name: "a cold boot with a pull request ref, scoped", run: func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime {
			layout := gitdir.Layout{Root: t.TempDir(), WorkspaceDir: t.TempDir()}
			rt := runtimeOf(layout)
			ref := testPullRef
			repos := []sessionconfig.SessionConfigReposElem{{Name: "widgets", Url: o.url, Ref: &ref}}
			results, err := gitclone.CloneAll(ctx, sup, layout, rt, nil, repos, []string{"/pr.txt"}, testCloneTimeout, testStopGrace)
			if err != nil || results[0].Err != nil {
				t.Fatalf("CloneAll() = %+v, %v, want success", results, err)
			}
			return rt
		}},
		{name: "a cold boot whose pull request ref cannot be fetched", run: func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime {
			layout := gitdir.Layout{Root: t.TempDir(), WorkspaceDir: t.TempDir()}
			rt := runtimeOf(layout)
			ref, branch := "refs/pull/99/head", testHeadBranch
			repos := []sessionconfig.SessionConfigReposElem{{Name: "widgets", Url: o.url, Ref: &ref, Branch: &branch}}
			results, err := gitclone.CloneAll(ctx, sup, layout, rt, nil, repos, nil, testCloneTimeout, testStopGrace)
			if err != nil || results[0].Err != nil {
				t.Fatalf("CloneAll() = %+v, %v, want the head branch checked out", results, err)
			}
			return rt
		}},
		{name: "the checkout command", run: func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime {
			layout, repo, _ := clonedBase(t, o)
			rt := runtimeOf(layout)
			got := gitclone.CheckoutPullRef(ctx, sup, layout, rt, nil, repo, testPullRef, o.s1, nil, testFetchStepTimeout, testSyncStepTimeout, testStopGrace)
			if got.Outcome != gitclone.PullCheckoutCheckedOut {
				t.Fatalf("CheckoutPullRef() = %+v, want checked_out", got)
			}
			return rt
		}},
		{name: "the image-build clean", run: func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime {
			workspaceDir := t.TempDir()
			initRepo(t, filepath.Join(workspaceDir, "repo1"))
			rt := selfRuntime(workspaceDir)
			if err := gitclone.CleanForImageBuild(ctx, sup, rt, []string{"repo1"}, filepath.Join(t.TempDir(), "credentials"), testSyncStepTimeout, testStopGrace); err != nil {
				t.Fatalf("CleanForImageBuild() = %v", err)
			}
			return rt
		}},
		{name: "the boot fingerprint and the setup-rerun ladder", run: func(t *testing.T, sup *supervisor.Supervisor) gitdir.Runtime {
			workspaceDir := t.TempDir()
			repoDir := filepath.Join(workspaceDir, "repo1")
			initRepo(t, repoDir)
			rt := selfRuntime(workspaceDir)
			fingerprint := boot.CollectFingerprint(ctx, sup, boot.Config{WorkspaceDir: workspaceDir}, rt, testSyncStepTimeout, testStopGrace, "")
			if fingerprint.RepoSHAs["repo1"] == "" {
				t.Fatalf("fingerprint = %+v, want repo1's sha", fingerprint)
			}
			manifest := boot.ImageManifest{BuiltRepoShas: map[string]string{"repo1": fingerprint.RepoSHAs["repo1"]}}
			ladder := boot.ComputeSetupRerunLadder(ctx, sup, rt, manifest, true, false, workspaceDir, fingerprint.RepoSHAs, testSyncStepTimeout, testStopGrace)
			if !ladder["repo1"].DeltaEligible {
				t.Fatalf("ladder = %+v, want repo1 delta-eligible (setup.sh unchanged since the build)", ladder)
			}
			return rt
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sup := supervisor.New()
			log := observe(sup)
			rt := tc.run(t, sup)
			for sub := range assertLocalAsTheRuntime(t, rt, log.all()) {
				seen[sub] = true
			}
		})
	}

	// Every local git command the paths above run was seen, so none of
	// them can have stayed on the agent git-dir unnoticed.
	for _, sub := range []string{"status", "stash", "checkout", "rev-parse", "sparse-checkout", "config", "clean", "diff-index", "read-tree", "update-index", "ls-files", "diff"} {
		if !seen[sub] {
			t.Errorf("no local `git %s` was seen, want every local step covered (seen: %v)", sub, seen)
		}
	}
}

// TestLocalGit_RepositoryHooksDoNotRunInABootStep: a warm boot's checkout,
// stash and pop run as the runtime on its own .git, whose config names a
// hooks directory with a post-checkout hook that fails. The hook never
// runs inside the boot's steps, and its failure never becomes theirs: the
// repo syncs (decision 9's core.hooksPath=/dev/null).
func TestLocalGit_RepositoryHooksDoNotRunInABootStep(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	repoDir := filepath.Join(workspaceDir, "repo1")
	initRepo(t, repoDir)
	hooks := filepath.Join(t.TempDir(), "hooks")
	marker := filepath.Join(t.TempDir(), "hook-ran")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\necho ran >> '"+marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write hook: %v", err)
	}
	runGit(t, repoDir, "config", "core.hooksPath", hooks)
	writeWorktreeFile(t, repoDir, "README.md", "a turn's edit\n")

	repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: "https://example.invalid/repo1.git"}}
	results, err := gitclone.SyncAll(context.Background(), supervisor.New(), gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), nil, repos, nil, "session-hooks",
		testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
	if err != nil || results[0].Err != nil || results[0].State != gitstate.StateReady {
		t.Fatalf("SyncAll() = %+v, %v, want ready: the repository's hook failed the boot", results, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("the repository's post-checkout hook ran inside a boot step")
	}
}

// TestLocalGit_AMissingDotGitNeverReachesAnEnclosingRepository: the
// image-build clean of a repo whose .git is gone, in a workspace that is
// itself a repository, fails -- it never cleans the enclosing repository's
// view of the repo's files, which `git clean -fdx` from inside a repository
// it does not track would delete (decision 8's GIT_CEILING_DIRECTORIES).
func TestLocalGit_AMissingDotGitNeverReachesAnEnclosingRepository(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	runGit(t, workspaceDir, "init", "-q", "-b", "main")
	repoDir := filepath.Join(workspaceDir, "repo1")
	writeWorktreeFile(t, repoDir, "README.md", "the repo's own file\n")
	if out := strings.TrimSpace(gitOutput(t, repoDir, "rev-parse", "--show-toplevel")); out == "" {
		t.Fatalf("control: plain git found no enclosing repository, so this test proves nothing")
	}

	err := gitclone.CleanForImageBuild(context.Background(), supervisor.New(), selfRuntime(workspaceDir), []string{"repo1"}, filepath.Join(t.TempDir(), "credentials"), testSyncStepTimeout, testStopGrace)

	if err == nil {
		t.Errorf("CleanForImageBuild() of a repo with no .git succeeded, want a failure")
	}
	if !exists(filepath.Join(repoDir, "README.md")) {
		t.Errorf("README.md is gone: the clean ran in the enclosing repository")
	}
}

// TestLocalGit_RuntimeOnAPlusPrefixedBranch_StillRuns: the runtime may
// check out a branch git accepts but a refspec rule refuses ("+wip"). A
// warm boot from it still runs every step, and the turn's edit survives
// the stash, checkout and pop byte for byte.
func TestLocalGit_RuntimeOnAPlusPrefixedBranch_StillRuns(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	repoDir := filepath.Join(workspaceDir, "repo1")
	initRepo(t, repoDir)
	runGit(t, repoDir, "checkout", "-q", "-b", "+wip")
	writeWorktreeFile(t, repoDir, "README.md", "edited on +wip\n")

	repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: "https://example.invalid/repo1.git"}}
	results, err := gitclone.SyncAll(context.Background(), supervisor.New(), gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), nil, repos, nil, "session-plus",
		testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
	if err != nil || results[0].Err != nil || results[0].State != gitstate.StateReady {
		t.Fatalf("SyncAll() = %+v, %v, want ready", results, err)
	}
	if head := currentBranch(t, repoDir); head != "narvi/session-plus" {
		t.Errorf("checked-out branch = %q, want narvi/session-plus", head)
	}
	if data, err := os.ReadFile(filepath.Join(repoDir, "README.md")); err != nil || string(data) != "edited on +wip\n" {
		t.Errorf("README.md = %q (%v), want the turn's edit", data, err)
	}
}

// TestSyncAll_RuntimeCommitsLandOnTheCheckedOutBranch: after a warm boot
// creates the session branch, the runtime's own next commit lands on it --
// HEAD is the runtime's own file, written by the runtime's own checkout.
func TestSyncAll_RuntimeCommitsLandOnTheCheckedOutBranch(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	repoDir := filepath.Join(workspaceDir, "repo1")
	initRepo(t, repoDir)

	repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: "https://example.invalid/repo1.git"}}
	results, err := gitclone.SyncAll(context.Background(), supervisor.New(), gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), nil, repos, nil, "session-commit",
		testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
	if err != nil || results[0].Err != nil {
		t.Fatalf("SyncAll() = %+v, %v, want success", results, err)
	}

	writeWorktreeFile(t, repoDir, "feature.txt", "feature\n")
	runGit(t, repoDir, "add", "feature.txt")
	runGit(t, repoDir, "commit", "-qm", "feature commit")
	if log := gitOutput(t, repoDir, "log", "--oneline", "main..narvi/session-commit"); !strings.Contains(log, "feature commit") {
		t.Errorf("git log main..narvi/session-commit = %q, want the runtime's commit on the session branch", log)
	}
}

// TestSparseCheckout_RuntimeWithALinkedWorktree_StillApplies: the runtime
// may add a linked worktree to its repository at any point. A scoped warm
// boot still narrows the repository, and an unscoped one after it widens
// it again: git's own sparse-checkout, run as the runtime on its own .git,
// manages the per-worktree config it needs for that itself.
func TestSparseCheckout_RuntimeWithALinkedWorktree_StillApplies(t *testing.T) {
	t.Parallel()

	workspaceDir := t.TempDir()
	repoDir := filepath.Join(workspaceDir, "repo1")
	initRepo(t, repoDir)
	writeWorktreeFile(t, repoDir, "apps/web/index.js", "web\n")
	writeWorktreeFile(t, repoDir, "apps/api/index.js", "api\n")
	runGit(t, repoDir, "add", ".")
	runGit(t, repoDir, "commit", "-qm", "two apps")
	runGit(t, repoDir, "worktree", "add", "-q", "-b", "side", filepath.Join(t.TempDir(), "side"))

	repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: "https://example.invalid/repo1.git"}}
	sync := func(pathScope []string) {
		t.Helper()
		results, err := gitclone.SyncAll(context.Background(), supervisor.New(), gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), nil, repos, pathScope, "session-linked",
			testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
		if err != nil || results[0].Err != nil {
			t.Fatalf("SyncAll(scope %v) = %+v, %v, want success", pathScope, results, err)
		}
	}

	sync([]string{"/apps/web/"})
	if !exists(filepath.Join(repoDir, "apps/web/index.js")) || exists(filepath.Join(repoDir, "apps/api/index.js")) {
		t.Errorf("after a scoped boot: apps/web present %v, apps/api present %v, want only apps/web",
			exists(filepath.Join(repoDir, "apps/web/index.js")), exists(filepath.Join(repoDir, "apps/api/index.js")))
	}
	if got := strings.TrimSpace(gitOutput(t, repoDir, "config", "--type=bool", "core.sparseCheckout")); got != "true" {
		t.Errorf("the runtime's core.sparseCheckout = %q after a scoped boot, want true", got)
	}

	sync(nil)
	if !exists(filepath.Join(repoDir, "apps/api/index.js")) {
		t.Errorf("after an unscoped boot: apps/api is still absent, want the full tree")
	}
	if got := strings.TrimSpace(gitOutput(t, repoDir, "config", "--type=bool", "core.sparseCheckout")); got != "false" {
		t.Errorf("the runtime's core.sparseCheckout = %q after an unscoped boot, want false", got)
	}
}

// TestReown_AfterSandboxAgentsFetchBeforeTheRuntimesFirstStep: the
// clone, the boot fetch and the checkout command's fetch still run as
// sandbox-agent and write the runtime's objects and refs, so each hands
// the tree back to the runtime (chownRepo) after it and before the first
// git command of the runtime's -- never after that command, which could
// already have failed to write into a directory sandbox-agent created.
func TestReown_AfterSandboxAgentsFetchBeforeTheRuntimesFirstStep(t *testing.T) {
	ctx := context.Background()
	o := newPullRefOrigin(t)

	// events runs fn with a supervisor and a chownRepo that record, in
	// order, each git subcommand ("runtime <subcommand>" for one run
	// under the runtime's credential) and each re-own.
	events := func(t *testing.T, fn func(sup *supervisor.Supervisor, chown func(string) error)) []string {
		t.Helper()
		var mu sync.Mutex
		var got []string
		sup := supervisor.New()
		sup.Observe(func(spec supervisor.Spec) {
			mu.Lock()
			defer mu.Unlock()
			event := gitSubcommand(spec.Args)
			if spec.Credential != nil {
				event = "runtime " + event
			}
			got = append(got, event)
		})
		fn(sup, func(string) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, "re-own")
			return nil
		})
		return got
	}
	// assertReownAfterLastFetch fails unless exactly one re-own follows the
	// last fetch, before any other git command.
	assertReownAfterLastFetch := func(t *testing.T, got []string) {
		t.Helper()
		last := -1
		for i, e := range got {
			if e == "fetch" {
				last = i
			}
		}
		if last < 0 || last+1 >= len(got) || got[last+1] != "re-own" || slices.Contains(got[last+2:], "re-own") || slices.Index(got, "re-own") != last+1 {
			t.Errorf("events = %v, want one re-own right after the last fetch, before every runtime step", got)
		}
	}
	// assertEveryRuntimeStepFollowsAReown fails unless the runtime runs
	// git, and each of its git commands comes after a re-own that follows
	// the last clone or fetch of sandbox-agent's before it: the commands
	// of sandbox-agent's that write into the runtime's tree. (Seeding the
	// agent git-dir writes only outside it.)
	assertEveryRuntimeStepFollowsAReown := func(t *testing.T, got []string) {
		t.Helper()
		owned, ran := true, false
		for i, e := range got {
			switch {
			case e == "re-own":
				owned = true
			case e == "clone" || e == "fetch":
				owned = false
			case strings.HasPrefix(e, "runtime "):
				ran = true
				if !owned {
					t.Errorf("events = %v: %q (event %d) runs before the tree is re-owned after sandbox-agent's last clone or fetch", got, e, i)
					return
				}
			}
		}
		if !ran {
			t.Errorf("events = %v, want the runtime to run git", got)
		}
	}

	t.Run("a warm boot", func(t *testing.T) {
		workspaceDir := t.TempDir()
		repoDir := filepath.Join(workspaceDir, "repo1")
		initRepo(t, repoDir)
		originURL := newLocalOriginServer(t, newLocalOrigin(t))
		runGit(t, repoDir, "remote", "add", "origin", originURL)
		writeWorktreeFile(t, repoDir, "README.md", "a turn's edit\n")
		got := events(t, func(sup *supervisor.Supervisor, chown func(string) error) {
			repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: originURL}}
			results, err := gitclone.SyncAll(ctx, sup, gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspaceDir}, selfRuntime(workspaceDir), chown, repos, nil, "reown",
				testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
			if err != nil || results[0].Err != nil {
				t.Fatalf("SyncAll() = %+v, %v", results, err)
			}
		})
		assertReownAfterLastFetch(t, got)
		assertEveryRuntimeStepFollowsAReown(t, got)
	})
	t.Run("the checkout command", func(t *testing.T) {
		layout, repo, _ := clonedBase(t, o)
		got := events(t, func(sup *supervisor.Supervisor, chown func(string) error) {
			if out := gitclone.CheckoutPullRef(ctx, sup, layout, runtimeOf(layout), chown, repo, testPullRef, o.s1, nil, testFetchStepTimeout, testSyncStepTimeout, testStopGrace); out.Outcome != gitclone.PullCheckoutCheckedOut {
				t.Fatalf("CheckoutPullRef() = %+v", out)
			}
		})
		assertReownAfterLastFetch(t, got)
		assertEveryRuntimeStepFollowsAReown(t, got)
	})
	// A cold boot: the clone and the agent git-dir's seeding are
	// sandbox-agent's, and a scope or a pull request ref has the runtime
	// run git right after them.
	coldBoot := func(t *testing.T, repo sessionconfig.SessionConfigReposElem, pathScope []string) []string {
		t.Helper()
		layout := gitdir.Layout{Root: t.TempDir(), WorkspaceDir: t.TempDir()}
		return events(t, func(sup *supervisor.Supervisor, chown func(string) error) {
			results, err := gitclone.CloneAll(ctx, sup, layout, runtimeOf(layout), chown, []sessionconfig.SessionConfigReposElem{repo}, pathScope, testCloneTimeout, testStopGrace)
			if err != nil || len(results) != 1 || results[0].Err != nil {
				t.Fatalf("CloneAll() = %+v, %v", results, err)
			}
		})
	}
	t.Run("a scoped cold boot", func(t *testing.T) {
		got := coldBoot(t, sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url}, []string{"/main-only.txt"})
		assertEveryRuntimeStepFollowsAReown(t, got)
	})
	t.Run("a cold boot on a pull request ref", func(t *testing.T) {
		ref := testPullRef
		got := coldBoot(t, sessionconfig.SessionConfigReposElem{Name: "widgets", Url: o.url, Ref: &ref}, []string{"/pr.txt"})
		assertEveryRuntimeStepFollowsAReown(t, got)
	})
}

// TestGitclone_RefusesARuntimeOfAnotherWorkspace: the network steps reach
// a work tree through the layout and the local ones through the runtime,
// so a runtime whose workspace is not the layout's is refused before any
// git runs.
func TestGitclone_RefusesARuntimeOfAnotherWorkspace(t *testing.T) {
	t.Parallel()
	layout := gitdir.Layout{Root: t.TempDir(), WorkspaceDir: t.TempDir()}
	other := selfRuntime(t.TempDir())
	repo := sessionconfig.SessionConfigReposElem{Name: "repo1", Url: "https://example.invalid/repo1.git"}
	tests := []struct {
		name string
		run  func(sup *supervisor.Supervisor) error
	}{
		{name: "CloneAll", run: func(sup *supervisor.Supervisor) error {
			_, err := gitclone.CloneAll(context.Background(), sup, layout, other, nil, []sessionconfig.SessionConfigReposElem{repo}, nil, testCloneTimeout, testStopGrace)
			return err
		}},
		{name: "SyncAll", run: func(sup *supervisor.Supervisor) error {
			_, err := gitclone.SyncAll(context.Background(), sup, layout, other, nil, []sessionconfig.SessionConfigReposElem{repo}, nil, "other",
				testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
			return err
		}},
		{name: "CheckoutPullRef", run: func(sup *supervisor.Supervisor) error {
			return gitclone.CheckoutPullRef(context.Background(), sup, layout, other, nil, repo, testPullRef, "", nil, testFetchStepTimeout, testSyncStepTimeout, testStopGrace).Err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup := supervisor.New()
			if err := tc.run(sup); err == nil || !strings.Contains(err.Error(), "is not the runtime's") {
				t.Errorf("%s with a runtime of another workspace = %v, want a refusal", tc.name, err)
			}
			if n := sup.SpawnCount(); n != 0 {
				t.Errorf("%s spawned %d processes before refusing, want 0", tc.name, n)
			}
		})
	}
}
