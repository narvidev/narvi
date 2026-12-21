package gitdir

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// sessionConfigEnvVar mirrors boot.SessionConfigEnvVar's own literal
// ("NARVI_SESSION_CONFIG") -- duplicated here, deliberately, rather than
// imported: internal/sandboxagent/boot itself imports this package (for
// the fingerprint/deps-ladder git calls it runs as the runtime), so
// importing boot back would cycle. If boot.SessionConfigEnvVar's own
// literal value ever changes, this must change with it.
const sessionConfigEnvVar = "NARVI_SESSION_CONFIG"

// SessionConfigEnvVarForTest exposes sessionConfigEnvVar's own literal
// value for exactly one purpose: an EXTERNAL test (package gitdir_test,
// which CAN import internal/sandboxagent/boot without cycling back into
// this package the way this package itself cannot) asserting it still
// equals boot.SessionConfigEnvVar. The store's own git (storeGit, the
// bridge's store side) strips it from sandbox-agent's environment; a
// silent drift here would hand the sandbox's plaintext bearer token to
// every one of those processes. Not meant for any other use.
func SessionConfigEnvVarForTest() string { return sessionConfigEnvVar }

// runAgentGit spawns `git <args...>` as sandbox-agent's OWN identity, with
// no Credential and full env inheritance -- used only for the local,
// no-network plumbing Seed performs directly against an agent-owned
// git-dir (git init --bare, git config), never against a runtime-owned
// path.
func runAgentGit(ctx context.Context, sup *supervisor.Supervisor, timeout, stopGrace time.Duration, args ...string) (supervisor.ExitResult, error) {
	proc, err := sup.Spawn(supervisor.Spec{Path: "git", Args: args})
	if err != nil {
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: spawn git %s: %w", strings.Join(args, " "), err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	result, waitErr := proc.Wait(runCtx)
	if waitErr != nil {
		_ = proc.Stop(ctx, stopGrace)
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: git %s did not complete within %s: %w", strings.Join(args, " "), timeout, waitErr)
	}
	if result.Err != nil {
		return result, fmt.Errorf("gitdir: git %s: %w", strings.Join(args, " "), result.Err)
	}
	if result.ExitCode != 0 {
		return result, fmt.Errorf("gitdir: git %s: exited %d", strings.Join(args, " "), result.ExitCode)
	}
	return result, nil
}

// RunNetwork spawns spec, a network git command sandbox-agent runs
// against repo's shared agent git-dir (githarden.Args(repo, ...): the
// pushes), and waits for it, bounded by timeout and stopped with
// stopGrace when it overruns. Every local git command runs as the runtime
// on its own .git instead (Runtime.Run), and the boot and checkout fetches
// on the private store (EnsureStore); the pushes are the commands still on
// the agent git-dir until the private store takes them (technical plan
// §30.5).
//
// None of them reads or moves HEAD, so nothing is synced to or from the
// runtime's: the agent git-dir's HEAD is the one git init gave it.
//
// repo.WorkTree and its .git must both be real directories, checked on
// every call: a runtime that swapped either for a symlink would redirect
// these root commands, whose shared entries name paths under them.
func RunNetwork(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, spec supervisor.Spec, timeout, stopGrace time.Duration) (supervisor.ExitResult, error) {
	if err := assertRealDir(repo.WorkTree); err != nil {
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: run: worktree: %w", err)
	}
	if err := assertRealDir(filepath.Join(repo.WorkTree, ".git")); err != nil {
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: run: worktree .git: %w", err)
	}

	proc, err := sup.Spawn(spec)
	if err != nil {
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: run: spawn: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	result, waitErr := proc.Wait(runCtx)
	if waitErr != nil {
		_ = proc.Stop(ctx, stopGrace)
		return supervisor.ExitResult{}, fmt.Errorf("gitdir: run: did not complete within %s: %w", timeout, waitErr)
	}
	return result, nil
}
