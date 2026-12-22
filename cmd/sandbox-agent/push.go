package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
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
//     wrote. A fetch from a shallow history the private repository cannot
//     complete leaves the ref where it was and still exits 0, so a name
//     used twice could push what an earlier push read; and a branch "a"
//     pushed before a branch "a/b" would be in its way. Each read's ref
//     stays, so the next read moves only what is new.
//  2. `git push` runs as sandbox-agent on the private repository, with
//     gitArgs ahead of it and env as its environment, never forced: the
//     refspec carries no "+".
//  3. After a push to "origin" by name, git has moved the private
//     repository's refs/remotes/origin/<branch>, which is published into
//     the runtime's tree, so its `git status` reads up to date. The remote
//     has accepted the push by then: a publish that fails is logged and
//     does not fail it.
//
// Sandbox-agent opens no path of the runtime's tree at any step. The three
// steps share one deadline, RepoCloneTimeout, the bound of the one `git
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
	if err := gitdir.Transfer(h.runCtx, h.sup, gitdir.RuntimeSide(rt, workTree), gitdir.StoreSide(store),
		[]string{"+" + branchRef + ":" + readRef}, time.Until(deadline), stopGrace); err != nil {
		return "", fmt.Errorf("git push %s: read branch %s: %w", repoSpec.Name, repoSpec.Branch, err)
	}

	// "--" ends option parsing: an already-validated destination or branch
	// is never positionally ambiguous to git's own argument parser either.
	args := append(append([]string{}, gitArgs...), "push", "--", destination, readRef+":"+branchRef)
	var stderr bytes.Buffer
	result, err := h.runToExit(supervisor.Spec{Path: "git", Args: store.Args(args...), Dir: store.GitDir, Env: env, Stderr: &stderr}, time.Until(deadline))
	if err != nil {
		return "", fmt.Errorf("git push %s: %w", repoSpec.Name, err)
	}
	if result.ExitCode != 0 {
		reason := strings.TrimSpace(stderr.String())
		if strings.Contains(reason, "src refspec "+readRef) {
			return "", fmt.Errorf("git push %s: the history of branch %s is shallow and cannot be pushed: its older commits are missing from the repository", repoSpec.Name, repoSpec.Branch)
		}
		// git names the ref it pushed from; the reader knows the branch.
		return "", fmt.Errorf("git push %s: exited %d: %s", repoSpec.Name, result.ExitCode, strings.ReplaceAll(reason, readRef, repoSpec.Branch))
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

// runToExit spawns spec and waits for it, bounded by timeout and stopped
// when it overruns. The exit code is the caller's to judge.
func (h *commandHandler) runToExit(spec supervisor.Spec, timeout time.Duration) (supervisor.ExitResult, error) {
	proc, err := h.sup.Spawn(spec)
	if err != nil {
		return supervisor.ExitResult{}, fmt.Errorf("spawn: %w", err)
	}
	ctx, cancel := context.WithTimeout(h.runCtx, timeout)
	defer cancel()
	result, waitErr := proc.Wait(ctx)
	if waitErr != nil {
		_ = proc.Stop(h.runCtx, h.timeouts.ProcessStopGracePeriod)
		return supervisor.ExitResult{}, fmt.Errorf("did not complete within %s: %w", timeout, waitErr)
	}
	return result, result.Err
}
