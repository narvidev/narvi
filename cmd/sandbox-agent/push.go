package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// pushFromStore pushes the runtime's branch repoSpec names to destination,
// a remote of the private repository or a url, under the same name, and
// returns the sha of the runtime's HEAD (technical plan §30.5):
//
//  1. The branch is read into the repo's private repository through
//     gitdir.Transfer: the runtime's own upload-pack reads the runtime's
//     tree, sandbox-agent's fetch checks every object it receives. It lands
//     under refs/narvi/push/<a fresh id>/<branch>, a name no earlier read
//     wrote: a branch "a" pushed before a branch "a/b" would be in its way.
//     Each read's ref stays, so the next read moves only what is new.
//  2. `git push` runs as sandbox-agent on the private repository, with
//     gitArgs ahead of it and env as its environment, never forced: the
//     refspec carries no "+".
//  3. After a push to "origin" by name, git has moved the private
//     repository's refs/remotes/origin/<branch>, which is published into
//     the runtime's tree, so its `git status` reads up to date. The remote
//     has accepted the push by then: a publish that fails is logged and
//     does not fail it.
//
// The runtime can have built its branch on a commit it fetched without its
// history (`git fetch --depth=1 origin main`, then a rebase or a merge).
// The private repository takes no such branch while it lacks that history:
// the read exits 0 and writes no ref. It then fetches origin's branches,
// which bring the history when the commit is on one of them, and reads
// again; a branch it still cannot complete is refused.
//
// Sandbox-agent opens no path of the runtime's tree at any step. All of
// them share one deadline, RepoCloneTimeout, the bound of the one `git
// push` they stand for: what waits on a push counts that much for it
// (platform.Timeouts.MCPStatusDeliveryWindow).
func (h *commandHandler) pushFromStore(repoSpec sandboxws.PushReposElem, destination string, gitArgs, env []string) (string, error) {
	store := h.layout.Store(repoSpec.Name)
	if !gitdir.StoreBuilt(store) {
		return "", fmt.Errorf("git push %s: this sandbox has no private repository for it, which its boot builds", repoSpec.Name)
	}
	rt := gitRuntimeFor(h.cfg, h.cred)
	workTree := filepath.Join(h.cfg.WorkspaceDir, repoSpec.Name)
	stopGrace := h.timeouts.ProcessStopGracePeriod
	deadline := time.Now().Add(h.timeouts.RepoCloneTimeout)

	branchRef := "refs/heads/" + repoSpec.Branch
	readRef := "refs/narvi/push/" + uuid.NewString() + "/" + repoSpec.Branch
	// read reports whether the private repository now holds readRef.
	read := func() (bool, error) {
		if err := gitdir.Transfer(h.runCtx, h.sup, gitdir.RuntimeSide(rt, workTree), gitdir.StoreSide(store),
			[]string{"+" + branchRef + ":" + readRef}, time.Until(deadline), stopGrace); err != nil {
			return false, fmt.Errorf("git push %s: read branch %s: %w", repoSpec.Name, repoSpec.Branch, err)
		}
		exit, _, err := h.storeGit(store, githarden.Env(nil), deadline, "rev-parse", "--verify", "--quiet", readRef)
		if err != nil {
			return false, fmt.Errorf("git push %s: read branch %s: %w", repoSpec.Name, repoSpec.Branch, err)
		}
		return exit == 0, nil
	}
	held, err := read()
	if err != nil {
		return "", err
	}
	if !held {
		if err := h.fetchOrigin(store, deadline); err != nil {
			return "", fmt.Errorf("git push %s: complete the shallow history of branch %s: %w", repoSpec.Name, repoSpec.Branch, err)
		}
		if held, err = read(); err != nil {
			return "", err
		}
	}
	if !held {
		return "", fmt.Errorf("git push %s: the history of branch %s is shallow and origin's branches do not complete it: `git fetch --unshallow` in the repository does", repoSpec.Name, repoSpec.Branch)
	}

	// "--" ends option parsing: an already-validated destination or branch
	// is never positionally ambiguous to git's own argument parser either.
	exit, reason, err := h.storeGit(store, env, deadline, append(slices.Clone(gitArgs), "push", "--", destination, readRef+":"+branchRef)...)
	if err != nil {
		return "", fmt.Errorf("git push %s: %w", repoSpec.Name, err)
	}
	if exit != 0 {
		// git names the ref it pushed from; the reader knows the branch.
		return "", fmt.Errorf("git push %s: exited %d: %s", repoSpec.Name, exit, strings.ReplaceAll(reason, readRef, repoSpec.Branch))
	}

	if destination == originRemote {
		tracking := "refs/remotes/" + originRemote + "/" + repoSpec.Branch
		if err := gitdir.Transfer(h.runCtx, h.sup, gitdir.StoreSide(store), gitdir.RuntimeSide(rt, workTree),
			[]string{"+" + tracking + ":" + tracking}, time.Until(deadline), stopGrace); err != nil {
			slog.Warn("sandbox-agent: the push succeeded, but its tracking ref could not be published into the runtime's tree",
				"repo", repoSpec.Name, "branch", repoSpec.Branch, "error", err)
		}
	}

	sha, err := h.headSHA(rt, workTree)
	if err != nil {
		return "", fmt.Errorf("determine head sha for %s: %w", repoSpec.Name, err)
	}
	return sha, nil
}

// fetchOrigin fetches origin's branches into store, with the credential
// helper and environment of a boot's fetch.
func (h *commandHandler) fetchOrigin(store githarden.Store, deadline time.Time) error {
	credHelperArg, err := gitclone.CredHelperGitArg()
	if err != nil {
		return fmt.Errorf("determine credential helper: %w", err)
	}
	exit, reason, err := h.storeGit(store, githarden.Env(nil), deadline, append(gitclone.CredHelperArgs(credHelperArg), "fetch", "--no-tags", originRemote)...)
	if err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	if exit != 0 {
		return fmt.Errorf("git fetch: exited %d: %s", exit, reason)
	}
	return nil
}

// storeGit runs git as sandbox-agent on store until deadline, stopping it
// there, and returns its exit code, which is the caller's to judge, and
// its trimmed stderr.
func (h *commandHandler) storeGit(store githarden.Store, env []string, deadline time.Time, args ...string) (int, string, error) {
	var stderr bytes.Buffer
	proc, err := h.sup.Spawn(supervisor.Spec{Path: "git", Args: store.Args(args...), Dir: store.GitDir, Env: env, Stderr: &stderr})
	if err != nil {
		return 0, "", fmt.Errorf("spawn: %w", err)
	}
	timeout := time.Until(deadline)
	ctx, cancel := context.WithTimeout(h.runCtx, timeout)
	defer cancel()
	result, waitErr := proc.Wait(ctx)
	if waitErr != nil {
		_ = proc.Stop(h.runCtx, h.timeouts.ProcessStopGracePeriod)
		return 0, "", fmt.Errorf("did not complete within %s: %w", timeout, waitErr)
	}
	return result.ExitCode, strings.TrimSpace(stderr.String()), result.Err
}
