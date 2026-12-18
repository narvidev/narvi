package gitdir

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// Runtime is the identity sandbox-agent's local git runs under (technical
// plan §30.5): the runtime's own uid and gid, its home, and the
// workspace its repositories live in. A git command sandbox-agent runs in
// the runtime's tree runs as this identity, against the runtime's own
// .git, so whatever the runtime planted there (a symlink at any depth, a
// filter, a git hook) acts only with the runtime's own rights: a redirected
// write lands where the runtime could already write. It depends on nothing
// about which agent runtime runs: the uid, gid and home are §30.5's.
type Runtime struct {
	// Credential is the runtime's uid and gid (cmd/sandbox-agent's
	// runtimeCredentialFor). Never nil: a nil Credential would run the
	// command as sandbox-agent, root in production, which is the one thing
	// this type exists to prevent.
	Credential *syscall.Credential
	// Home is the runtime's home (boot.RuntimeHomePath), the HOME every
	// command gets, so git reads the runtime's own ~/.gitconfig.
	Home string
	// WorkspaceDir holds every work tree; it is the commands'
	// GIT_CEILING_DIRECTORIES, so a work tree whose .git is gone fails
	// instead of resolving to a repository that encloses it.
	WorkspaceDir string
}

// LocalGit is one git command Runtime.Run runs in one of the runtime's
// work trees: `git -C WorkTree <behaviour flags> Args...`.
type LocalGit struct {
	WorkTree string
	Args     []string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
}

// behaviourFlags are the values the shared agent git-dir's config set
// for every local command sandbox-agent ran (seed.go), passed here so a
// boot step behaves as it did: a repository's own git hooks never run
// inside one (git's exit status after post-checkout is the hook's), and neither
// does an automatic gc or maintenance run. They are not hardening: the
// runtime runs its own git with whatever configuration it likes.
var behaviourFlags = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "gc.auto=0",
	"-c", "maintenance.auto=false",
}

// Run spawns cmd as the runtime and waits for it, bounded by timeout and
// stopped with stopGrace when it overruns. The result's exit code is the
// caller's to judge; an error means the command could not be run or did
// not finish.
func (rt Runtime) Run(ctx context.Context, sup *supervisor.Supervisor, cmd LocalGit, timeout, stopGrace time.Duration) (supervisor.ExitResult, error) {
	spec, err := rt.spec(cmd)
	if err != nil {
		return supervisor.ExitResult{}, err
	}
	proc, err := sup.Spawn(spec)
	if err != nil {
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: spawn runtime git %s: %w", strings.Join(cmd.Args, " "), err)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, waitErr := proc.Wait(runCtx)
	if waitErr != nil {
		_ = proc.Stop(ctx, stopGrace)
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: runtime git %s did not complete within %s: %w", strings.Join(cmd.Args, " "), timeout, waitErr)
	}
	return result, nil
}

// spec builds the supervisor.Spec Run spawns.
func (rt Runtime) spec(cmd LocalGit) (supervisor.Spec, error) {
	if err := rt.check(cmd.WorkTree); err != nil {
		return supervisor.Spec{}, err
	}
	args := append([]string{"-C", cmd.WorkTree}, behaviourFlags...)
	return supervisor.Spec{
		Path:       "git",
		Args:       append(args, cmd.Args...),
		Dir:        cmd.WorkTree,
		Env:        rt.env(),
		Stdin:      cmd.Stdin,
		Stdout:     cmd.Stdout,
		Stderr:     cmd.Stderr,
		Credential: rt.Credential,
	}, nil
}

// check refuses an identity that would not run as the runtime, or a work
// tree its ceiling would not cover.
func (rt Runtime) check(workTree string) error {
	if rt.Credential == nil {
		return errors.New("gitdir: runtime git needs the runtime's credential; a nil one would run it as sandbox-agent")
	}
	for name, path := range map[string]string{"home": rt.Home, "workspace": rt.WorkspaceDir, "work tree": workTree} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("gitdir: runtime git: %s %q is not an absolute path", name, path)
		}
	}
	rel, err := filepath.Rel(rt.WorkspaceDir, workTree)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("gitdir: runtime git: work tree %s is not inside the workspace %s", workTree, rt.WorkspaceDir)
	}
	return nil
}

// env is the runtime-uid git's whole environment: an allowlist, never
// sandbox-agent's own environment with names taken out. The runtime's
// configuration can run commands inside these processes (a filter, a
// hook, core.fsmonitor), so they hold nothing the runtime is not already
// given: PATH (to find git; its directories are the image's), the
// runtime's HOME, a fixed locale, the ceiling, and no terminal prompt.
// extra entries (GIT_PROTOCOL, GIT_ALLOW_PROTOCOL on the bridge) come
// last.
func (rt Runtime) env(extra ...string) []string {
	env := []string{
		"HOME=" + rt.Home,
		"LC_ALL=C",
		"GIT_CEILING_DIRECTORIES=" + rt.WorkspaceDir,
		"GIT_TERMINAL_PROMPT=0",
	}
	if path, ok := os.LookupEnv("PATH"); ok {
		env = append(env, "PATH="+path)
	}
	return append(env, extra...)
}
