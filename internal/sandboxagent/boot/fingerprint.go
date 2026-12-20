package boot

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/narvidev/narvi/internal/domain/sandboxboot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// CollectFingerprint assembles the boot fingerprint §5.3 requires
// sandbox-agent log first -- before any other line -- directly from cfg,
// plus a best-effort repo-SHA discovery pass over rt.WorkspaceDir (see
// DiscoverRepoSHAs). repoSHATimeout bounds each individual repo's `git
// rev-parse` call; callers pass platform.Timeouts.RepoSHADiscoveryTimeout
// (never a literal -- this package must not import time.Duration unit
// literals per §5.4/§11, enforced by tools/lint/narvichecks/notimeliteral).
// stopGrace is platform.Timeouts.ProcessStopGracePeriod, threaded through
// to gitdir.Runtime.Run's own bounded Stop call on a hang.
func CollectFingerprint(ctx context.Context, sup *supervisor.Supervisor, cfg Config, rt gitdir.Runtime, repoSHATimeout, stopGrace time.Duration, openCodeVersion string) sandboxboot.BootFingerprint {
	return sandboxboot.BootFingerprint{
		AgentVersion:    cfg.AgentVersion,
		ImageDigest:     cfg.ImageDigest,
		BootMode:        cfg.BootMode,
		RepoSHAs:        DiscoverRepoSHAs(ctx, sup, rt, repoSHATimeout, stopGrace),
		OpenCodeVersion: openCodeVersion,
	}
}

// DiscoverRepoSHAs globs the immediate subdirectories of rt.WorkspaceDir;
// for each that contains a .git entry, reads its current HEAD via
// repoHeadSHA, as the runtime, bounded by timeout. Never returns an error:
// any single repo's SHA that can't be determined (workspaceDir itself
// missing, not a git repo, git binary missing, command failed, timed out)
// is simply omitted from the returned map. This function does no logging
// of its own -- it stays a pure-ish, easily-testable function that returns
// data; the CALLER decides whether/how to log an omission (at most
// debug-level, per this Step's own instructions).
//
// It runs on a warm boot before anything else has touched the workspace,
// on whatever the image or snapshot holds: each read runs as the runtime,
// on the runtime's own .git (technical plan §30.5), so nothing the runtime
// left there is read or followed with any right it does not have.
func DiscoverRepoSHAs(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, timeout, stopGrace time.Duration) map[string]string {
	shas := make(map[string]string)

	entries, err := os.ReadDir(rt.WorkspaceDir)
	if err != nil {
		return shas
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		repoDir := filepath.Join(rt.WorkspaceDir, entry.Name())
		if _, statErr := os.Stat(filepath.Join(repoDir, ".git")); statErr != nil {
			continue
		}

		sha, ok := repoHeadSHA(ctx, sup, rt, repoDir, timeout, stopGrace)
		if !ok {
			continue
		}
		shas[entry.Name()] = sha
	}

	return shas
}

// repoHeadSHA runs `git rev-parse HEAD` as the runtime in repoDir
// (gitdir.Runtime.Run), bounded by timeout, returning (sha, true) on
// success or ("", false) on any failure whatsoever (non-git directory, git
// missing, non-zero exit, timeout, a work tree outside the workspace).
func repoHeadSHA(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, repoDir string, timeout, stopGrace time.Duration) (string, bool) {
	var stdout bytes.Buffer
	result, err := rt.Run(ctx, sup, gitdir.LocalGit{WorkTree: repoDir, Args: []string{"rev-parse", "HEAD"}, Stdout: &stdout}, timeout, stopGrace)
	if err != nil || result.Err != nil || result.ExitCode != 0 {
		return "", false
	}

	sha := strings.TrimSpace(stdout.String())
	if sha == "" {
		return "", false
	}
	return sha, true
}
