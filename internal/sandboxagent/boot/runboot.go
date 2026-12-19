package boot

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/narvidev/narvi/internal/domain/sandboxboot"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/services"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// RunBoot is the top-level per-repo boot dispatcher (§14.2): for each repo,
// in order, if <workspaceDir>/<repo.Name>/.narvi/services.yml is present,
// its declared services are supervised (internal/sandboxagent/services);
// otherwise this package's own per-repo hook logic (runRepoHooks, §6.4,
// §6.4) runs unchanged -- backward compatible, no forced migration
// (§14.2: "if services.yml is absent, sandbox-agent falls back to the
// current setup.sh/start.sh contract unchanged").
//
// On ANY fatal failure (from either path), RunBoot stops processing
// further repos and returns immediately -- exactly like RunHooks already
// does on its own, so a later repo is never even attempted once an earlier
// one has fatally failed.
//
// A genuine services.Locate error (a real stat failure, not "absent") is
// propagated as a real error, never silently treated as "fall back to
// hooks" -- mirroring hookScriptPresent's own stat-error distinction. A
// manifest that IS present but fails services.Load's own YAML-decode or
// servicemanifest.Validate validation is likewise a real, propagated error:
// a malformed services.yml is an authoring bug worth surfacing loudly, not
// masking behind a silent fallback to the hook contract.
//
// workspaceMoved (§19.4) is passed straight through to
// runRepoHooks for the services.yml-absent (hook-contract) branch -- see
// RunHooks's own doc comment. A repo supervised via services.yml never
// consults it at all: that path never runs setup.sh/start.sh through
// sandboxboot.EvaluateHook in the first place (§14.2's own "no new
// supervision code path" design), so workspaceMoved has nothing to gate
// there.
//
// ladder (§19.6) is passed straight through to runRepoHooks
// alongside workspaceMoved, for the identical reason and the identical
// services.yml-branch exemption.
//
// setupRetryDelay (§19.6 fix) is likewise passed straight through
// to runRepoHooks -- consulted only inside its own full-setup.sh retry
// path (runSetupRerunLadder's own doc comment), so it is a safe input
// regardless of which branch (services.yml or hook-contract) a given repo
// actually takes.
//
// secretEnv (§27.1, adversarial-review HIGH fix) is zero or more
// already-built "NAME=VALUE" entries -- a session's own resolved general
// sandbox_secrets rows -- in the environment of both branches, hooks and
// services.yml commands alike (RepoCodeEnv: after
// supervisor.EnvWithout(SessionConfigEnvVar), before the runtime's HOME) -- §27.1's own
// two remaining named spawn targets besides opencode serve (threaded at
// its own call site, cmd/sandbox-agent/main.go, since RunBoot has no
// opencode-serve call of its own). See runHook's/RunHooks' own doc
// comments for why this is threaded rather than os.Setenv onto
// sandbox-agent's own process.
//
// onHookRerunTiming (§33.3) is passed straight through to runRepoHooks for
// the services.yml-absent (hook-contract) branch, exactly like
// workspaceMoved/ladder/setupRetryDelay above -- a repo supervised via
// services.yml never runs a hook through runHook at all, so it has
// nothing for this callback to report. See OnHookRerunTiming's own doc
// comment (hooks.go) for what it replaces.
func RunBoot(
	ctx context.Context,
	sup *supervisor.Supervisor,
	workspaceDir string,
	repos []RepoInfo,
	mode sandboxboot.BootMode,
	workspaceMoved map[string]bool,
	ladder map[string]SetupRerunLadder,
	secretEnv []string,
	reporter services.ProgressReporter,
	onHookRerunTiming OnHookRerunTiming,
	hookTimeout, stopGrace, readinessTimeout, readinessPollInterval, setupRetryDelay time.Duration,
	// identity is who every repository's code runs as, in every boot
	// mode: its hooks and its services.yml commands alike
	// (RepoCodeIdentity, §30.5). Refused with ErrNoRepoCodeIdentity,
	// before anything runs, when repos is not empty and it names no
	// credential or no home: repository code never falls back to this
	// process's own identity.
	identity RepoCodeIdentity,
	// chownWorkspace re-owns repoDir to the runtime before its hooks run
	// and before its services.yml commands start.
	//
	// Required, and the ordering is the point. Hooks and services.yml
	// commands run as the runtime, but the writers before them -- gitclone
	// above all -- ran as sandbox-agent, so parts of the tree can be
	// root-owned. A process running as the runtime could read them and
	// not write them, so an ordinary hook or service that writes inside
	// its own checkout (a dependency install, a dev server's build cache,
	// a code generator) would fail with EACCES. Nil in tests that never
	// need it.
	chownWorkspace func(repoDir string) error,
) error {
	if len(repos) == 0 {
		return nil
	}
	if err := identity.validate(); err != nil {
		return err
	}
	env := RepoCodeEnv(secretEnv, identity.Home)
	hookAs := hookRunAs{cred: identity.Credential, env: env}

	// An image build's cache mounts, before the first setup.sh that would
	// use them. Not fatal: a cache the runtime cannot write costs that
	// build its cache, or fails a package manager that insists on one,
	// which the hook's own failure and output then report.
	if len(identity.CacheDirs) > 0 {
		if err := PrepareRuntimeCacheDirs(identity.Home, identity.CacheDirs, identity.Credential.Uid, identity.Credential.Gid); err != nil {
			platform.Logger(ctx).Warn("boot: could not give the runtime every build cache directory", "error", err)
		}
	}

	for _, repo := range repos {
		repoDir := filepath.Join(workspaceDir, repo.Name)

		manifestPath, found, err := services.Locate(repoDir)
		if err != nil {
			return fmt.Errorf("boot: locate services.yml for %s: %w", repo.Name, err)
		}

		if !found {
			// Before the first hook, as before the first service below:
			// see chownWorkspace's own parameter doc. Only when the
			// repository has a hook script at all: one with none runs
			// nothing, and the post-boot pass re-owns it anyway.
			if chownWorkspace != nil && hasHookScript(repoDir) {
				if err := chownWorkspace(repoDir); err != nil {
					return fmt.Errorf("boot: re-own %s for the runtime before running its hooks: %w", repo.Name, err)
				}
			}
			if err := runRepoHooks(ctx, sup, workspaceDir, repo, mode, workspaceMoved, ladder, hookAs, onHookRerunTiming, hookTimeout, stopGrace, setupRetryDelay); err != nil {
				return err
			}
			continue
		}

		manifest, err := services.Load(manifestPath)
		if err != nil {
			return fmt.Errorf("boot: load services.yml for %s: %w", repo.Name, err)
		}

		// env is RepoCodeEnv, the hooks' own: a repo's services.yml command
		// has no more legitimate need to see the sandbox's own plaintext
		// bearer token than its setup.sh/start.sh sibling does, and the
		// same need for the runtime's home as HOME -- see services.Run's
		// own doc comment for why this package computes the exclusion
		// itself rather than services.Run importing this package back
		// (which would create an import cycle, since this package already
		// imports services). secretEnv is part of it -- §27.1's own
		// explicit "services.yml services" spawn target.
		// Before the drop, not after boot: see chownWorkspace's own
		// parameter doc. Idempotent, and the post-boot chown still runs
		// for everything written after this point.
		if chownWorkspace != nil {
			if err := chownWorkspace(repoDir); err != nil {
				return fmt.Errorf("boot: re-own %s for the runtime before starting its services: %w", repo.Name, err)
			}
		}

		if err := services.Run(ctx, sup, repoDir, manifest, env, reporter, readinessTimeout, readinessPollInterval, identity.Credential); err != nil {
			return fmt.Errorf("boot: services.yml supervision for %s failed: %w", repo.Name, err)
		}
	}
	return nil
}

// hasHookScript reports whether repoDir holds any of the hook scripts a
// boot can run (setup.sh, sync.sh, start.sh). A stat that fails for any
// reason other than absence counts as present: the caller then re-owns
// the repository, which is never wrong, and runRepoHooks reports the stat
// failure itself.
func hasHookScript(repoDir string) bool {
	for _, hook := range []sandboxboot.Hook{sandboxboot.HookSetup, sandboxboot.HookDelta, sandboxboot.HookStart} {
		present, err := hookScriptPresent(filepath.Join(repoDir, string(hook)))
		if present || err != nil {
			return true
		}
	}
	return false
}
