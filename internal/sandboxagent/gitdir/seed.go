package gitdir

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// unsupportedGitDirEntries names on-disk layouts Seed refuses to run
// against at all, rather than silently mis-sharing them: "reftable" is
// git's newer ref-storage format -- a wholesale replacement for the
// packed-refs-plus-loose-refs shape sharedEntries below assumes -- and
// "shallow" marks a shallow clone, whose object graph carries its own,
// separate completeness invariant this package has not measured the
// symlink shape against. Both are refused loudly here rather than
// producing a git-dir whose sharing this package cannot actually vouch
// for.
var unsupportedGitDirEntries = []string{"reftable", "shallow"}

// sharedEntries is every path Seed shares between the agent-owned git-dir
// and the runtime worktree's own .git via a symlink, so that the network
// commands still run on the agent git-dir (RunNetwork: the boot and
// checkout fetches, ls-remote, the pushes) read and write the runtime's
// objects and refs, and nothing else: none of them reads an index or
// info/ (exclude, attributes, sparse-checkout), which the runtime's own
// git alone uses now. isDir distinguishes a directory symlink
// (objects/refs/logs) from a file symlink (packed-refs); every symlink
// Seed creates is ABSOLUTE, never relative, so it resolves correctly
// regardless of which uid or working directory later reads through it.
// HEAD is deliberately absent from this list -- git refuses a symlinked
// HEAD outright, and no network command reads it: the agent git-dir keeps
// the HEAD git init gave it.
var sharedEntries = []struct {
	name  string
	isDir bool
}{
	{"objects", true},
	{"refs", true},
	{"logs", true},
	{"packed-refs", false},
}

// Seed builds repo.GitDir from scratch, idempotent -- safe to call again
// for an already-seeded repo (e.g. a warm boot reusing the same
// workspace): the whole function is destructive-then-rebuild
// (os.RemoveAll(repo.GitDir) at step 0), never an incremental patch, so
// there is no stale state a second call could leave half-applied. It
// serves the network commands alone (RunNetwork): every local git command
// runs as the runtime against the runtime's own .git (Runtime.Run), so
// nothing here reads the runtime's config or HEAD.
//
// repoURL is this repo's OWN clone url, from already-validated
// (reposource.ValidateRepoURL, re-checked here too) TRUSTED session
// config -- never read back from the runtime's own worktree.
func Seed(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, repoURL string, timeout, stopGrace time.Duration) error {
	if err := reposource.ValidateRepoURL(repoURL); err != nil {
		return fmt.Errorf("gitdir: seed: invalid repo url: %w", err)
	}

	// (0) Remove any agent git-dir already on repo.GitDir BEFORE any guard
	// below runs, so that a REFUSED Seed (unsupported layout, symlinked
	// worktree/.git) never leaves a previous boot's agent git-dir behind
	// for a later network command to run against. repo.GitDir lives under
	// a root gitdir.EnsureRoot has already validated (root-owned, 0700, not
	// a symlink) and is fully derived state this package owns end to end,
	// so removing it unconditionally, before even looking at repo.WorkTree,
	// is always safe. If this fails, Seed returns the error and the repo is
	// treated as failed.
	if err := os.RemoveAll(repo.GitDir); err != nil {
		return fmt.Errorf("gitdir: seed: remove existing agent git-dir %s: %w", repo.GitDir, err)
	}

	// (0b) wt and wt/.git must both be real directories, never symlinks --
	// the SAME Lstat guard RunNetwork re-checks on every later spawn.
	// Also refuse an unsupported on-disk .git layout before touching
	// anything else.
	if err := assertRealDir(repo.WorkTree); err != nil {
		return fmt.Errorf("gitdir: seed: %w", err)
	}
	runtimeGitDir := filepath.Join(repo.WorkTree, ".git")
	if err := assertRealDir(runtimeGitDir); err != nil {
		return fmt.Errorf("gitdir: seed: %w", err)
	}
	for _, entry := range unsupportedGitDirEntries {
		if _, statErr := os.Lstat(filepath.Join(runtimeGitDir, entry)); statErr == nil {
			return fmt.Errorf("gitdir: seed: %s uses an unsupported layout (%s present) -- this package's own symlink shape has not been measured against it", runtimeGitDir, entry)
		}
	}

	// (1) git init -q --bare --template= <agent>. --template= (empty)
	// suppresses whatever hooks/templates the SYSTEM git-init template
	// directory would otherwise seed hooks/ with.
	if _, err := runAgentGit(ctx, sup, timeout, stopGrace, "init", "-q", "--bare", "--template=", repo.GitDir); err != nil {
		return fmt.Errorf("gitdir: seed: %w", err)
	}

	// (2) remove agent/objects, agent/refs -- git init creates both as
	// real, empty directories; both are about to become directory symlinks
	// in step (3) below.
	if err := os.RemoveAll(filepath.Join(repo.GitDir, "objects")); err != nil {
		return fmt.Errorf("gitdir: seed: remove agent objects: %w", err)
	}
	if err := os.RemoveAll(filepath.Join(repo.GitDir, "refs")); err != nil {
		return fmt.Errorf("gitdir: seed: remove agent refs: %w", err)
	}

	// (3) the shared entries, symlinks with ABSOLUTE targets.
	for _, entry := range sharedEntries {
		target := filepath.Join(runtimeGitDir, entry.name)
		link := filepath.Join(repo.GitDir, entry.name)
		if err := os.RemoveAll(link); err != nil {
			return fmt.Errorf("gitdir: seed: remove %s before symlinking: %w", link, err)
		}
		if err := os.Symlink(target, link); err != nil {
			return fmt.Errorf("gitdir: seed: symlink %s -> %s: %w", link, target, err)
		}
	}

	// (4) mkdir agent/hooks -- agent-owned, empty. core.hooksPath below
	// also points at /dev/null (githarden's own hardeningFlags carries the
	// identical -c override per invocation).
	if err := os.MkdirAll(filepath.Join(repo.GitDir, "hooks"), 0o700); err != nil {
		return fmt.Errorf("gitdir: seed: create agent hooks dir: %w", err)
	}

	// (5) agent config.
	agentConfig := [][2]string{
		{"core.bare", "false"},
		{"core.logAllRefUpdates", "true"},
		{"core.hooksPath", "/dev/null"},
		{"gc.auto", "0"},
		{"remote.origin.url", repoURL},
		{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
	}
	for _, kv := range agentConfig {
		if _, err := runAgentGit(ctx, sup, timeout, stopGrace, "--git-dir", repo.GitDir, "config", kv[0], kv[1]); err != nil {
			return fmt.Errorf("gitdir: seed: %w", err)
		}
	}

	// (6) agent dir 0700, files 0600.
	if err := tightenPermissions(repo.GitDir); err != nil {
		return fmt.Errorf("gitdir: seed: %w", err)
	}

	return nil
}

// tightenPermissions restricts repo.GitDir itself and the two real,
// agent-written files directly inside it (config, HEAD) to owner-only --
// deliberately NOT recursive into the shared symlinks: a symlink's own
// mode is not a meaningful security boundary on Linux, and chmod-ing
// through one would follow it onto the runtime-owned target, which this
// function must never touch the permissions of.
func tightenPermissions(gitDir string) error {
	if err := os.Chmod(gitDir, 0o700); err != nil {
		return fmt.Errorf("chmod %s: %w", gitDir, err)
	}
	for _, name := range []string{"config", "HEAD"} {
		path := filepath.Join(gitDir, name)
		if err := os.Chmod(path, 0o600); err != nil {
			return fmt.Errorf("chmod %s: %w", path, err)
		}
	}
	return nil
}
