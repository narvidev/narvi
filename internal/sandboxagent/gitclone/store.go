package gitclone

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// The boot and checkout fetches run on sandbox-agent's private store, never
// on the runtime's tree (technical plan §30.5): ls-remote and each fetch
// run as sandbox-agent on the store, and what a fetch brought reaches the
// runtime's tree through a publish, gitdir.Transfer from the store to the
// tree, whose receiving end runs as the runtime -- a cold boot's whole
// history included (cloneOne). Sandbox-agent's git opens the store and
// nothing else, whatever the runtime planted in its tree.

// seedRefspecs fill an empty store from the runtime's tree: its branches
// and its copy of origin's, kept apart from what a network fetch writes
// (refs/remotes/origin/*), so the store's fetches negotiate from what the
// tree already holds instead of downloading the whole history.
var seedRefspecs = []string{
	"+refs/heads/*:refs/narvi/seed/heads/*",
	"+refs/remotes/origin/*:refs/narvi/seed/origin/*",
}

// OpenStore makes the private store of repo ready for its fetches: built
// or kept, its config rewritten from repo.Url (gitdir.EnsureStore, each
// local command bounded by stepTimeout), and, when it holds no ref, seeded
// from the runtime's tree (seedRefspecs, bounded by seedTimeout). A seed
// that fails is logged and the store is used as it is: its first fetch
// then downloads the whole history. The runtime's tree is read by the
// runtime's own upload-pack; sandbox-agent's side only receives, checks
// every object, and writes under refs/narvi/. A legacy object of origin's
// history (gitdir.StoreSideAcceptingLegacyObjects) is reported, not
// refused, so such a history is seeded too.
func OpenStore(ctx context.Context, sup *supervisor.Supervisor, layout gitdir.Layout, rt gitdir.Runtime, repo sessionconfig.SessionConfigReposElem, seedTimeout, stepTimeout, stopGrace time.Duration) (githarden.Store, error) {
	store := layout.Store(repo.Name)
	holdsRef, err := gitdir.EnsureStore(ctx, sup, store, repo.Url, stepTimeout, stopGrace)
	if err != nil {
		return store, fmt.Errorf("gitclone: private repository for %s: %w", repo.Name, err)
	}
	if holdsRef {
		return store, nil
	}
	if err := gitdir.Transfer(ctx, sup, gitdir.RuntimeSide(rt, workTreeOf(rt, repo.Name)), gitdir.StoreSideAcceptingLegacyObjects(store), seedRefspecs, seedTimeout, stopGrace); err != nil {
		platform.Logger(ctx).Warn("gitclone: seeding the private repository from the runtime's tree failed; its first fetch downloads the whole history",
			"repo", repo.Name, "error", err)
	}
	return store, nil
}

// storeGitStep runs `git <args...>` as sandbox-agent on store, in store,
// bounded by timeout, and returns its trimmed stdout (sandboxAgentGit).
func storeGitStep(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, args []string, timeout, stopGrace time.Duration) (string, error) {
	out, err := sandboxAgentGit(ctx, sup, store.GitDir, store.Args(args...), timeout, stopGrace)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", gitStepName(args), err)
	}
	return out, nil
}

// sandboxAgentGit runs git with argv as sandbox-agent, in dir, a directory
// of its own outside the workspace, bounded by timeout, and returns its
// trimmed stdout. A non-zero exit is an error wrapping errGitStepExit and
// carrying the end of git's stderr, so a failed fetch says why (an
// authentication refusal, a missing ref, ...). Its environment is this
// process's own plus GIT_ALLOW_PROTOCOL (githarden.Env): the credential
// helper git re-execs reads the session config from it.
func sandboxAgentGit(ctx context.Context, sup *supervisor.Supervisor, dir string, argv []string, timeout, stopGrace time.Duration) (string, error) {
	var stdout, stderr bytes.Buffer
	proc, err := sup.Spawn(supervisor.Spec{
		Path:   "git",
		Args:   argv,
		Dir:    dir,
		Env:    githarden.Env(nil),
		Stdout: &stdout,
		Stderr: &stderr,
	})
	if err != nil {
		return "", fmt.Errorf("spawn: %w", err)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, waitErr := proc.Wait(runCtx)
	if waitErr != nil {
		_ = proc.Stop(ctx, stopGrace)
		return "", fmt.Errorf("did not complete within %s: %w", timeout, waitErr)
	}
	if result.Err != nil {
		return "", result.Err
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("%w (%d): %s", errGitStepExit, result.ExitCode, stderrTail(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// publish moves refspecs from store into the runtime's tree at workTree,
// bounded by timeout: the store's upload-pack, as sandbox-agent, answers
// the runtime's fetch, as the runtime, which takes the refs refspecs name
// and nothing else (no tags, no FETCH_HEAD; gitdir.Transfer).
func publish(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, rt gitdir.Runtime, workTree string, refspecs []string, timeout, stopGrace time.Duration) error {
	if err := gitdir.Transfer(ctx, sup, gitdir.StoreSide(store), gitdir.RuntimeSide(rt, workTree), refspecs, timeout, stopGrace); err != nil {
		return fmt.Errorf("publish into the runtime's tree: %w", err)
	}
	return nil
}
