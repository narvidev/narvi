package gitdir

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// sessionConfigEnvVar mirrors boot.SessionConfigEnvVar's own literal
// ("NARVI_SESSION_CONFIG") -- duplicated here, deliberately, rather than
// imported: internal/sandboxagent/boot itself imports this package (for
// the fingerprint and setup-rerun git calls it runs as the runtime), so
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

// storeFetchRefspec is the store's remote.origin.fetch: what a network
// fetch of origin writes, and a push to origin moves, origin's branches as
// remote-tracking refs.
const storeFetchRefspec = "+refs/heads/*:" + originRefs + "*"

// originRefs is where a store keeps origin's branches.
const originRefs = "refs/remotes/origin/"

// storeConfig is every key a store's config holds, in order; EnsureStore
// writes them into a fresh file at every boot, so a key from an image, a
// snapshot or an earlier binary never survives. core.sharedRepository
// 0600 makes git create the store's own files owner-only; hooks are
// pointed at nothing, no reflog is kept (nobody reads root's), and no
// automatic gc or maintenance runs inside a boot step. A fetch never
// writes refs/remotes/origin/HEAD (followRemoteHEAD=never, which a git
// older than 2.48 ignores): a cold boot points the runtime's at origin's
// default branch itself, and the store's would reach it as a plain ref.
// repoURL fills remote.origin.url.
func storeConfig(repoURL string) [][2]string {
	return [][2]string{
		{"core.repositoryformatversion", "0"},
		{"core.filemode", "true"},
		{"core.bare", "true"},
		{"core.sharedRepository", "0600"},
		{"core.logAllRefUpdates", "false"},
		{"core.hooksPath", "/dev/null"},
		{"gc.auto", "0"},
		{"maintenance.auto", "false"},
		{"remote.origin.url", repoURL},
		{"remote.origin.fetch", storeFetchRefspec},
		{"remote.origin.followRemoteHEAD", "never"},
	}
}

// EnsureStore makes store a private repository for the session repo whose
// clone URL is repoURL, and reports whether it already holds a ref (a
// store a warm boot can fetch into incrementally, rather than one it must
// first fill).
//
// store's parent is the git-dir root, which EnsureRoot has checked is a
// real directory owned by this process with no group or other write bit;
// EnsureStore checks it again, so a store is never built under a directory
// another uid controls. Then:
//
//   - An existing store is kept when it is a real directory whose entries
//     are none of them symlinks, whose objects and refs are directories,
//     and which git reads as a bare repository. Anything else at that path
//     is removed (os.RemoveAll, which removes a symlink without following
//     it) and a store is built in its place: notably the shared agent
//     git-dir an earlier sandbox-agent kept at this same path, whose
//     objects, refs, logs and packed-refs are symlinks into the runtime's
//     tree. No git command runs against such a directory: the symlink
//     check comes first.
//   - What an earlier receive, cut in the middle, left in a store that is
//     kept is removed before anything is written there (removeCutReceives),
//     so a store that filled the disk does not keep it full. A boot,
//     and a checkout that found no store, run no other git on this one; if
//     one did, its receive would fail and leave nothing.
//   - A new store is `git init --bare --template= --shared=0600`, chmod
//     0700.
//   - The config is rewritten whole from storeConfig at every call.
//
// Every git command here is local; none reaches the network.
func EnsureStore(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, repoURL string, timeout, stopGrace time.Duration) (bool, error) {
	if err := reposource.ValidateRepoURL(repoURL); err != nil {
		return false, fmt.Errorf("gitdir: ensure store: invalid repo url: %w", err)
	}
	if !filepath.IsAbs(store.GitDir) {
		return false, fmt.Errorf("gitdir: ensure store: %q is not an absolute path", store.GitDir)
	}
	if err := assertDirIsOurs(filepath.Dir(store.GitDir)); err != nil {
		return false, fmt.Errorf("gitdir: ensure store: %w", err)
	}

	keep, err := isStore(ctx, sup, store, timeout, stopGrace)
	if err != nil {
		return false, err
	}
	if keep {
		// Before the first write: these are what can have filled the disk.
		if err := removeCutReceives(store); err != nil {
			return false, fmt.Errorf("gitdir: ensure store: remove what a cut receive left: %w", err)
		}
	} else {
		if err := os.RemoveAll(store.GitDir); err != nil {
			return false, fmt.Errorf("gitdir: ensure store: remove %s: %w", store.GitDir, err)
		}
		if _, err := storeGit(ctx, sup, filepath.Dir(store.GitDir), timeout, stopGrace,
			"init", "-q", "--bare", "--template=", "--shared=0600", store.GitDir); err != nil {
			return false, fmt.Errorf("gitdir: ensure store: %w", err)
		}
	}
	if err := os.Chmod(store.GitDir, 0o700); err != nil {
		return false, fmt.Errorf("gitdir: ensure store: chmod %s: %w", store.GitDir, err)
	}
	if err := writeStoreConfig(ctx, sup, store, repoURL, timeout, stopGrace); err != nil {
		return false, err
	}

	out, err := storeGit(ctx, sup, store.GitDir, timeout, stopGrace,
		store.Args("for-each-ref", "--count=1", "--format=%(refname)")...)
	if err != nil {
		return false, fmt.Errorf("gitdir: ensure store: %w", err)
	}
	return strings.TrimSpace(out) != "", nil
}

// StoreBuilt reports whether store.GitDir has a store's shape, checked
// without running git: a real directory, no entry of which is a symlink,
// whose objects and refs are directories. EnsureStore builds one where
// this is false; a caller that only needs a store to exist, and finds
// one built, can skip EnsureStore's own git commands. A path that does
// not exist, or that cannot be read, is not one.
func StoreBuilt(store githarden.Store) bool {
	built, err := storeShape(store)
	return err == nil && built
}

// storeShape is StoreBuilt with the error of a path that exists and cannot
// be read.
func storeShape(store githarden.Store) (bool, error) {
	info, err := os.Lstat(store.GitDir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gitdir: ensure store: stat %s: %w", store.GitDir, err)
	}
	if !info.IsDir() {
		return false, nil
	}
	entries, err := os.ReadDir(store.GitDir)
	if err != nil {
		return false, fmt.Errorf("gitdir: ensure store: list %s: %w", store.GitDir, err)
	}
	dirs := map[string]bool{}
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			return false, nil
		}
		dirs[entry.Name()] = entry.IsDir()
	}
	return dirs["objects"] && dirs["refs"], nil
}

// isStore reports whether store.GitDir already is a store EnsureStore
// keeps: StoreBuilt's shape, which git reads as a bare repository. A path
// that does not exist is not one, and is not an error.
func isStore(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, timeout, stopGrace time.Duration) (bool, error) {
	built, err := storeShape(store)
	if err != nil || !built {
		return false, err
	}
	out, err := storeGit(ctx, sup, store.GitDir, timeout, stopGrace,
		store.Args("rev-parse", "--is-bare-repository")...)
	if err != nil {
		// git does not read it as a repository at all: rebuild it.
		return false, nil
	}
	return strings.TrimSpace(out) == "true", nil
}

// writeStoreConfig writes storeConfig into a fresh file beside the
// store's config, through git (which quotes every value), and renames it
// into place, so no key outside storeConfig survives and a half-written
// config is never the store's.
func writeStoreConfig(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, repoURL string, timeout, stopGrace time.Duration) error {
	fresh := filepath.Join(store.GitDir, "config.narvi-new")
	if err := os.Remove(fresh); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("gitdir: ensure store: remove %s: %w", fresh, err)
	}
	for _, kv := range storeConfig(repoURL) {
		if _, err := storeGit(ctx, sup, store.GitDir, timeout, stopGrace,
			"config", "--file", fresh, kv[0], kv[1]); err != nil {
			return fmt.Errorf("gitdir: ensure store: write %s: %w", kv[0], err)
		}
	}
	if err := os.Chmod(fresh, 0o600); err != nil {
		return fmt.Errorf("gitdir: ensure store: chmod %s: %w", fresh, err)
	}
	if err := os.Rename(fresh, filepath.Join(store.GitDir, "config")); err != nil {
		return fmt.Errorf("gitdir: ensure store: replace config: %w", err)
	}
	return nil
}

// StoreRef is the object ref names in store, "" where store has no ref of
// that name.
func StoreRef(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, ref string, timeout, stopGrace time.Duration) (string, error) {
	out, err := storeGit(ctx, sup, store.GitDir, timeout, stopGrace, store.Args("for-each-ref", "--format=%(objectname)", ref)...)
	if err != nil {
		return "", fmt.Errorf("gitdir: read %s: %w", ref, err)
	}
	return strings.TrimSpace(out), nil
}

// FetchOrigin fetches every branch of store's origin into its
// refs/remotes/origin/, and deletes there the branches origin no longer
// has. gitArgs come ahead of the subcommand: the credential helper, which
// reads the session config from this process's environment. A fetch that
// fails or is cut leaves nothing in store (incoming).
func FetchOrigin(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, gitArgs []string, timeout, stopGrace time.Duration) error {
	return receive(ctx, sup, store, originRefs, timeout, stopGrace, func(in incoming, timeout time.Duration) error {
		_, err := runGit(ctx, sup, in.fetchSpec("origin", []string{storeFetchRefspec}, gitArgs, githarden.Env(nil)), timeout, stopGrace)
		return err
	})
}

// storeGit runs one local git command as sandbox-agent in dir (the store,
// or its parent for init), with localEnv, and returns its stdout.
func storeGit(ctx context.Context, sup *supervisor.Supervisor, dir string, timeout, stopGrace time.Duration, args ...string) (string, error) {
	return runGit(ctx, sup, supervisor.Spec{Args: args, Dir: dir, Env: localEnv()}, timeout, stopGrace)
}

// localEnv is sandbox-agent's environment for git on a store, less the
// session config, which no local command needs.
func localEnv() []string {
	return githarden.Env(supervisor.EnvWithout(sessionConfigEnvVar))
}

// runGit runs git as spec says, as sandbox-agent, stopping it at timeout,
// and returns its stdout. A non-zero exit is an error carrying the tail of
// stderr.
func runGit(ctx context.Context, sup *supervisor.Supervisor, spec supervisor.Spec, timeout, stopGrace time.Duration) (string, error) {
	var stdout bytes.Buffer
	stderr := newTail(stderrTailBytes)
	spec.Path, spec.Stdout, spec.Stderr = "git", &stdout, stderr
	name := gitCommandName(spec.Args)
	proc, err := sup.Spawn(spec)
	if err != nil {
		return "", fmt.Errorf("spawn git %s: %w", name, err)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, waitErr := proc.Wait(runCtx)
	if waitErr != nil {
		_ = proc.Stop(ctx, stopGrace)
		return "", fmt.Errorf("git %s did not complete within %s: %w", name, timeout, waitErr)
	}
	if result.Err != nil {
		return "", fmt.Errorf("git %s: %w", name, result.Err)
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("git %s: exited %d: %s", name, result.ExitCode, stderr.String())
	}
	return stdout.String(), nil
}

// gitCommandName is the subcommand in args, the first argument that is
// not an option or an option's value, for an error message that never
// repeats a whole command line.
func gitCommandName(args []string) string {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-c" || arg == "-C":
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			return arg
		}
	}
	return "(no subcommand)"
}
