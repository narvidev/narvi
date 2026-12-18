package gitdir_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// runtimeFor is the runtime of a test whose runtime is id.
func runtimeFor(l gitdirtest.Layout, id gitdirtest.Identity) gitdir.Runtime {
	return gitdir.Runtime{Credential: id.Credential(), Home: l.Home, WorkspaceDir: l.Workspace}
}

// newWorkTree makes a repository with one commit on main in the
// workspace, as the test process, and returns its work tree.
func newWorkTree(t *testing.T, l gitdirtest.Layout, name string) string {
	t.Helper()
	workTree := filepath.Join(l.Workspace, name)
	l.Git(t, l.Root, "init", "-q", "-b", "main", workTree)
	commitFile(t, l, workTree, "a.txt", "one\n")
	return workTree
}

func runAsRuntime(t *testing.T, rt gitdir.Runtime, workTree string, args ...string) (string, supervisor.ExitResult) {
	t.Helper()
	var stdout bytes.Buffer
	result, err := rt.Run(context.Background(), supervisor.New(), gitdir.LocalGit{WorkTree: workTree, Args: args, Stdout: &stdout}, storeTimeout, stopGrace)
	if err != nil {
		t.Fatalf("Run(%v): %v", args, err)
	}
	return strings.TrimSpace(stdout.String()), result
}

// TestRuntimeGitEnv_IsAnAllowlist: a runtime-uid git command sees none
// of sandbox-agent's environment but PATH, since the runtime's own
// configuration can run commands inside it. It sees the runtime's HOME,
// the workspace as its ceiling, a fixed locale and no terminal prompt.
func TestRuntimeGitEnv_IsAnAllowlist(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	workTree := newWorkTree(t, l, "repo")
	sentinels := map[string]string{
		"NARVI_SESSION_CONFIG":    "the sandbox's bearer",
		"NARVI_TEST_SENTINEL":     "sandbox-agent's own",
		"GIT_ASKPASS":             "/bin/false",
		"GIT_NARVI_TEST_SENTINEL": "a git variable of sandbox-agent's",
	}
	for name, value := range sentinels {
		t.Setenv(name, value)
	}

	out, result := runAsRuntime(t, runtimeFor(l, gitdirtest.Self()), workTree, "-c", "alias.envdump=!env", "envdump")
	if result.ExitCode != 0 {
		t.Fatalf("envdump exited %d", result.ExitCode)
	}

	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			got[name] = value
		}
	}
	for name, want := range map[string]string{
		"HOME":                    l.Home,
		"GIT_CEILING_DIRECTORIES": l.Workspace,
		"LC_ALL":                  "C",
		"GIT_TERMINAL_PROMPT":     "0",
	} {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	// git puts its own exec path ahead of PATH before it runs an alias.
	if path := os.Getenv("PATH"); got["PATH"] != path && !strings.HasSuffix(got["PATH"], ":"+path) {
		t.Errorf("PATH = %q, want sandbox-agent's %q", got["PATH"], path)
	}
	for name := range sentinels {
		if value, leaked := got[name]; leaked {
			t.Errorf("sandbox-agent's %s reached the runtime-uid git (%q)", name, value)
		}
	}
	// Nothing else of sandbox-agent's environment reaches it either. Its
	// own names aside, the child may hold what its shell and git set for
	// themselves (git sets GIT_PREFIX and GIT_EXEC_PATH for an alias), and
	// on macOS what CoreFoundation sets in every process that loads it; no
	// other GIT_ variable is exempt.
	ownNames := map[string]bool{
		"HOME": true, "PATH": true, "LC_ALL": true, "GIT_CEILING_DIRECTORIES": true, "GIT_TERMINAL_PROMPT": true,
		"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true, "GIT_PREFIX": true, "GIT_EXEC_PATH": true,
		"__CF_USER_TEXT_ENCODING": true,
	}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if ownNames[name] {
			continue
		}
		if _, leaked := got[name]; leaked {
			t.Errorf("sandbox-agent's %s reached the runtime-uid git", name)
		}
	}
}

// TestLocalGit_RepositoryHooksDoNotRunInABootStep: a repository's hook
// never runs inside one of sandbox-agent's local commands, as under the
// shared agent git-dir's config; git's exit status after post-checkout would be
// the hook's.
func TestLocalGit_RepositoryHooksDoNotRunInABootStep(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	workTree := newWorkTree(t, l, "repo")
	hooks := filepath.Join(l.Root, "hooks")
	marker := filepath.Join(l.Root, "hook-ran")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\necho ran >> "+marker+"\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write hook: %v", err)
	}
	l.Git(t, workTree, "config", "core.hooksPath", hooks)
	_, _ = l.TryGit(workTree, "checkout", "-q", "-b", "armed") // exits 1: the hook's status
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("control: the planted hook did not run on a plain checkout (%v), so this test proves nothing", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatalf("remove marker: %v", err)
	}

	_, result := runAsRuntime(t, runtimeFor(l, gitdirtest.Self()), workTree, "checkout", "-q", "-b", "boot-step")

	if result.ExitCode != 0 {
		t.Errorf("checkout exited %d, want 0: the hook's failure became the step's", result.ExitCode)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("the repository's post-checkout hook ran inside a sandbox-agent local command")
	}
}

// TestLocalGit_AMissingDotGitNeverReachesAnEnclosingRepository: a work
// tree whose .git is gone fails, instead of resolving to a repository the
// workspace itself holds.
func TestLocalGit_AMissingDotGitNeverReachesAnEnclosingRepository(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	l.Git(t, l.Root, "init", "-q", "-b", "main", l.Workspace)
	workTree := filepath.Join(l.Workspace, "repo")
	if err := os.Mkdir(workTree, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if out := l.Git(t, workTree, "rev-parse", "--show-toplevel"); out == "" {
		t.Fatalf("control: plain git found no enclosing repository, so this test proves nothing")
	}

	out, result := runAsRuntime(t, runtimeFor(l, gitdirtest.Self()), workTree, "rev-parse", "--show-toplevel")

	if result.ExitCode == 0 {
		t.Errorf("rev-parse in a work tree with no .git succeeded (%q), want a failure", out)
	}
}

// TestRuntimeRun_Refuses: Run spawns nothing for an identity that would
// not be the runtime's, or a work tree its ceiling would not cover.
func TestRuntimeRun_Refuses(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	workTree := newWorkTree(t, l, "repo")
	good := runtimeFor(l, gitdirtest.Self())
	tests := []struct {
		name     string
		rt       func() gitdir.Runtime
		workTree string
	}{
		{name: "no credential", rt: func() gitdir.Runtime { rt := good; rt.Credential = nil; return rt }, workTree: workTree},
		{name: "a relative home", rt: func() gitdir.Runtime { rt := good; rt.Home = "home"; return rt }, workTree: workTree},
		{name: "a work tree outside the workspace", rt: func() gitdir.Runtime { return good }, workTree: l.Outside},
		{name: "the workspace itself", rt: func() gitdir.Runtime { return good }, workTree: l.Workspace},
		{name: "a relative work tree", rt: func() gitdir.Runtime { return good }, workTree: "repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sup := supervisor.New()
			if _, err := tt.rt().Run(context.Background(), sup, gitdir.LocalGit{WorkTree: tt.workTree, Args: []string{"status"}}, storeTimeout, stopGrace); err == nil {
				t.Fatalf("Run succeeded, want a refusal")
			}
			if n := sup.SpawnCount(); n != 0 {
				t.Errorf("Run spawned %d processes before refusing, want 0", n)
			}
		})
	}
}
