package main

import (
	"bytes"
	"context"
	"errors"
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
// returns the commit it pushed (technical plan §30.5):
//
//  1. The branch is read into the repo's private repository through
//     gitdir.Transfer: the runtime's own upload-pack reads the runtime's
//     tree, sandbox-agent's fetch checks every object it receives. It lands
//     under refs/narvi/push/<a fresh id>/<branch>, a name no earlier read
//     wrote: a branch "a" pushed before a branch "a/b" would be in its way.
//     Each read's ref stays, so the next read moves only what is new. A read
//     that fails leaves nothing.
//  2. `git push` runs as sandbox-agent on the private repository, with
//     gitArgs ahead of it and env as its environment, never forced: the
//     refspec carries no "+".
//  3. After a push to "origin" by name, git has moved the private
//     repository's refs/remotes/origin/<branch>, which is published into
//     the runtime's tree, so its `git status` reads up to date. The remote
//     has accepted the push by then: a publish that fails is logged and
//     does not fail it.
//
// The runtime can have built its branch on commits of origin's that it
// holds only in part, or that this read refuses: it fetched them without
// their history (`git fetch --depth=1 origin main`, then a rebase or a
// merge), where the read exits 0 and writes no ref; without their files
// (`--filter=blob:none`), which its upload-pack then cannot send; or one of
// them fails a check every receive makes. So a read that gives no commit
// is followed, once, by a fetch of origin's branches into the private
// repository, after which the runtime has only its own commits to send, and
// by a second read, whose answer stands.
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
	// read returns the commit the private repository now holds as readRef,
	// "" when it did not take the branch.
	read := func() (string, error) {
		if err := gitdir.Transfer(h.runCtx, h.sup, gitdir.RuntimeSide(rt, workTree), gitdir.StoreSide(store),
			[]string{"+" + branchRef + ":" + readRef}, time.Until(deadline), stopGrace); err != nil {
			return "", fmt.Errorf("git push %s: read branch %s: %w", repoSpec.Name, repoSpec.Branch, err)
		}
		sha, err := gitdir.StoreRef(h.runCtx, h.sup, store, readRef, time.Until(deadline), stopGrace)
		if err != nil {
			return "", fmt.Errorf("git push %s: read branch %s: %w", repoSpec.Name, repoSpec.Branch, err)
		}
		return sha, nil
	}
	sha, readErr := read()
	if sha == "" && time.Now().Before(deadline) {
		if err := h.fetchOrigin(store, time.Until(deadline)); err != nil {
			return "", fmt.Errorf("git push %s: complete branch %s from origin: %w", repoSpec.Name, repoSpec.Branch, errors.Join(err, readErr))
		}
		sha, readErr = read()
	}
	if readErr != nil {
		return "", readErr
	}
	if sha == "" {
		remote := originRemote
		if repoSpec.Remote != nil && *repoSpec.Remote != "" {
			remote = *repoSpec.Remote
		}
		return "", fmt.Errorf("git push %s: the history of branch %s is shallow and origin's branches do not complete it: `git fetch --unshallow %s` in the repository does, or the same naming the remote its shallow commit was fetched from",
			repoSpec.Name, repoSpec.Branch, remote)
	}

	// "--" ends option parsing: an already-validated destination or branch
	// is never positionally ambiguous to git's own argument parser either.
	exit, reason, err := h.pushStore(store, env, deadline, append(slices.Clone(gitArgs), "push", "--", destination, readRef+":"+branchRef)...)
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
	return sha, nil
}

// fetchOrigin fetches origin's branches into store (gitdir.FetchOrigin),
// with the credential helper of a boot's fetch.
func (h *commandHandler) fetchOrigin(store githarden.Store, timeout time.Duration) error {
	credHelperArg, err := gitclone.CredHelperGitArg()
	if err != nil {
		return fmt.Errorf("determine credential helper: %w", err)
	}
	return gitdir.FetchOrigin(h.runCtx, h.sup, store, gitclone.CredHelperArgs(credHelperArg), timeout, h.timeouts.ProcessStopGracePeriod)
}

// pushStore runs `git push`, args, as sandbox-agent on store until
// deadline, stopping it there, and returns its exit code and its trimmed
// stderr, whole: what the remote answered is the caller's to report.
func (h *commandHandler) pushStore(store githarden.Store, env []string, deadline time.Time, args ...string) (int, string, error) {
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
