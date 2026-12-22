package gitclone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// Every git command this package runs is one of two kinds (technical plan
// §30.5):
//
//   - local (status, stash, checkout, sparse-checkout, clean, the index
//     plumbing of a pull request checkout, rev-parse): run as the runtime,
//     on the runtime's own .git, through gitdir.Runtime.Run -- `git -C
//     <work tree>` with the runtime's credential, home and allowlisted
//     environment. Whatever the runtime planted in its repository runs or
//     is followed with the runtime's own rights only.
//   - network (the boot and checkout fetches, ls-remote): run as
//     sandbox-agent on the repository's private store (storeGitStep, in
//     store.go), with the per-invocation credential helper; what they
//     bring reaches the runtime's tree through a publish, whose receiving
//     end runs as the runtime. A cold boot's repository is built the same
//     way (cloneOne, clone.go): the store's fetch, then the runtime's own
//     init, publish and checkout. The one other network command is the
//     bare clone that reads an empty repository's HEAD (probeRemoteHead),
//     into a directory of sandbox-agent's own.

// errGitStepExit marks a git step that ran and exited non-zero, as opposed
// to one that could not be spawned or did not finish.
var errGitStepExit = errors.New("git exited non-zero")

// gitStepStderrMaxBytes bounds how much of a failed step's stderr its
// error carries: the end, where git says why.
const gitStepStderrMaxBytes = 1024

// workTreeOf is name's work tree in rt's workspace.
func workTreeOf(rt gitdir.Runtime, name string) string {
	return filepath.Join(rt.WorkspaceDir, name)
}

// checkSameWorkspace refuses a layout and a runtime that disagree on the
// workspace: the network commands reach a work tree through the layout,
// the local ones through the runtime, and both must name the same tree.
func checkSameWorkspace(layout gitdir.Layout, rt gitdir.Runtime) error {
	if filepath.Clean(layout.WorkspaceDir) != filepath.Clean(rt.WorkspaceDir) {
		return fmt.Errorf("gitclone: the git-dir layout's workspace %s is not the runtime's %s", layout.WorkspaceDir, rt.WorkspaceDir)
	}
	return nil
}

// localGitRun runs `git <args...>` as the runtime in workTree, its own
// repository, bounded by timeout, with stdin fed to git when it is not
// nil. It returns git's stdout and stderr as written and its exit code; an
// error means git could not be run, did not finish, or could not be
// waited on.
func localGitRun(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, args []string, stdin []byte, timeout, stopGrace time.Duration) (stdout, stderr string, exitCode int, err error) {
	var out, errOut bytes.Buffer
	cmd := gitdir.LocalGit{WorkTree: workTree, Args: args, Stdout: &out, Stderr: &errOut}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	result, err := rt.Run(ctx, sup, cmd, timeout, stopGrace)
	name := gitStepName(args)
	if err != nil {
		return "", "", 0, fmt.Errorf("git %s: %w", name, err)
	}
	if result.Err != nil {
		return "", "", 0, fmt.Errorf("git %s: %w", name, result.Err)
	}
	return out.String(), errOut.String(), result.ExitCode, nil
}

// localGitStepRaw is localGitRun for a step that must exit 0: a non-zero
// exit is an error wrapping errGitStepExit and carrying the end of git's
// stderr. It returns git's stdout as it is, for a -z output whose first
// or last path may start or end with a space.
func localGitStepRaw(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, args []string, stdin []byte, timeout, stopGrace time.Duration) (string, error) {
	stdout, stderr, exitCode, err := localGitRun(ctx, sup, rt, workTree, args, stdin, timeout, stopGrace)
	if err != nil {
		return "", err
	}
	if exitCode != 0 {
		return "", fmt.Errorf("git %s: %w (%d): %s", gitStepName(args), errGitStepExit, exitCode, stderrTail(stderr))
	}
	return stdout, nil
}

// localGitStep is localGitStepRaw with no stdin and its stdout trimmed.
func localGitStep(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, args []string, timeout, stopGrace time.Duration) (string, error) {
	out, err := localGitStepRaw(ctx, sup, rt, workTree, args, nil, timeout, stopGrace)
	return strings.TrimSpace(out), err
}

// gitStepName is the subcommand args runs, for an error: the first
// argument that is not a "-c <key=value>" pair. The credential helper's
// path never reaches an error this way.
func gitStepName(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return "(none)"
}

// stderrTail is the end of s, trimmed, at most gitStepStderrMaxBytes.
func stderrTail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= gitStepStderrMaxBytes {
		return s
	}
	return "..." + s[len(s)-gitStepStderrMaxBytes:]
}
