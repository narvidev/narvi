package gitclone

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/environment"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// CloneResult is one repo's outcome from CloneAll.
type CloneResult struct {
	Repo sessionconfig.SessionConfigReposElem
	// Primary is true for exactly the repo at position 0 in the manifest
	// (§3.4: "position 0 = primary").
	Primary bool
	// Dir is workspaceDir/<Repo.Name> -- set even when Err is non-nil, so
	// callers (WriteAgentsManifest, boot logging) know where this repo
	// was supposed to land, with exactly one exception: when Repo.Name/
	// Url/Branch itself fails reposource validation (see validateRepoSpec
	// below), Dir is left as the empty string rather than computed via
	// filepath.Join -- an invalid Name is precisely a potential path-
	// traversal payload, so no directory join is ever performed against
	// it at all, not even a "harmless" string-only one.
	Dir string
	// Err is non-nil if this repo's clone failed.
	Err error
}

// CloneAll clones every repo in repos, IN ORDER, into workspaceDir/<name>,
// via a real `git clone` subprocess spawned through sup (never a bare
// exec.Command) -- see doc.go for the full criticality/credential-helper/
// branch semantics. workspaceDir is created (MkdirAll) if it does not
// already exist, since `git clone` itself requires its target's PARENT
// directory to already exist.
//
// pathScope is the session's own Environment.PathScope (§14.1), when one
// is attached -- nil or empty means unscoped, the overwhelming common
// case, and produces ZERO behavior change: no sparse-checkout invocation
// at all. When non-empty, EVERY repo's clone (§3.4/§14.1: a session's
// Environment applies uniformly across its always-a-list repos, there is
// no per-repo scoping concept anywhere in this codebase) is immediately
// followed by `git sparse-checkout set --no-cone -- <patterns...>` --
// applySparseCheckout's own doc comment explains why --no-cone is
// required. pathScope is validated (internal/domain/environment.
// ValidatePathScope) ONCE, before any repo is even attempted: an invalid
// session-wide setting is a fatal configuration error for the whole spawn,
// not a single repo's problem.
//
// A repo with a Ref (a pull request's review session, technical plan
// §21.1, §30.4) is cloned without its Branch, then CheckoutPullRef checks
// out the ref's tip, detached, and applies pathScope in
// applySparseCheckout's place. A review never boots on a tree other than
// its head: when the ref cannot be fetched, the spec's head branch is
// checked out from the clone (checkOutClonedHeadBranch), and with none to
// check out the repo fails, fatally for the primary one.
//
// On a primary (repos[0]) clone (or, when scoped, sparse-checkout, or
// pull request checkout) failure, CloneAll returns immediately with a
// fatal error -- no repo
// after it is attempted, matching RunHooks' own "any fatal failure stops
// immediately" semantics exactly. A secondary repo's failure is logged as
// a warning and does not stop the loop; subsequent repos still get
// cloned. results always reflects every repo actually attempted (in
// order), regardless of outcome.
// layout is this sandbox's own gitdir.Layout (Root = boot.Config.
// GitDirRoot, WorkspaceDir = workspaceDir -- the two must agree; callers
// build layout with the SAME workspaceDir this function derives its own
// dir from). cred is the runtime's own *syscall.Credential
// (§30.5) -- threaded through to gitdir.Seed (whose own sparse-checkout
// import reads the runtime's worktree config AS the runtime) and to
// applySparseCheckout's own gitdir.Run/MirrorSparseCheckout calls.
// chownRepo re-owns one freshly-cloned-and-seeded repo's own worktree for
// the isolated agent runtime (boot.ChownWorkspaceForRuntime, threaded in
// as a plain func to avoid this package importing boot at all) --
// deliberately called HERE, per repo, immediately after Seed, rather than
// once at the very end of the whole boot sequence the way the flow this
// replaces did: sandbox-agent's own later writes into this same
// repo (hooks, the AGENTS.md manifest) still succeed regardless of this
// chown's outcome when sandbox-agent runs as root (the real production
// case) or as the same uid as the runtime (tests) -- see
// boot.ChownWorkspaceForRuntime's own doc comment for why the runtime
// needs this at all. nil is accepted (skips the chown -- the dev/test
// default) for callers with no runtime identity to re-own for.
func CloneAll(
	ctx context.Context,
	sup *supervisor.Supervisor,
	layout gitdir.Layout,
	cred *syscall.Credential,
	chownRepo func(dir string) error,
	repos []sessionconfig.SessionConfigReposElem,
	pathScope []string,
	cloneTimeout, stopGrace time.Duration,
) ([]CloneResult, error) {
	if len(repos) == 0 {
		return nil, nil
	}

	if err := environment.ValidatePathScope(pathScope); err != nil {
		return nil, fmt.Errorf("gitclone: invalid path scope: %w", err)
	}

	workspaceDir := layout.WorkspaceDir
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return nil, fmt.Errorf("gitclone: create workspace dir %s: %w", workspaceDir, err)
	}

	credHelperArg, err := CredHelperGitArg()
	if err != nil {
		return nil, fmt.Errorf("gitclone: determine credential helper: %w", err)
	}

	scoped := len(pathScope) > 0

	results := make([]CloneResult, 0, len(repos))
	for i, repo := range repos {
		primary := i == 0

		// Validate BEFORE any filepath.Join or sup.Spawn happens for this
		// repo -- repo.Name/Url/Branch are all session-controlled and
		// reach this loop with no upstream validation of their own (see
		// reposource's own package doc comment for the full argument-
		// injection/path-traversal reasoning this closes).
		var dir string
		cloneErr := validateRepoSpec(repo)
		if cloneErr == nil {
			dir = filepath.Join(workspaceDir, repo.Name)
			cloneErr = cloneOne(ctx, sup, credHelperArg, repo, dir, cloneTimeout, stopGrace)
		}

		// §30.5: seed this repo's own agent-owned git-dir
		// IMMEDIATELY after a successful clone, before any later git
		// invocation (applySparseCheckout, below, or anything a caller
		// does afterward) ever runs against it -- see
		// internal/sandboxagent/gitdir's own package doc comment for the
		// shape this builds.
		var repoHandle githarden.Repo
		if cloneErr == nil {
			repoHandle = layout.Repo(repo.Name)
			cloneErr = gitdir.Seed(ctx, sup, repoHandle, repo.Url, cred, cloneTimeout, stopGrace)
		}
		if cloneErr == nil && chownRepo != nil {
			cloneErr = chownRepo(dir)
		}
		if cloneErr == nil && repo.Ref != nil {
			// A pull request's review session (technical plan §21.1,
			// §30.4): check out the ref's tip, which also applies the path
			// scope. A review never boots on a tree other than its head: a
			// ref that cannot be fetched falls back to the spec's head
			// branch, as the clone would have checked it out before refs
			// existed, and with no head branch to fall back to the repo
			// fails.
			checkout := CheckoutPullRef(ctx, sup, layout, cred, chownRepo, repo, *repo.Ref, "", pathScope, cloneTimeout, cloneTimeout, stopGrace)
			switch checkout.Outcome {
			case PullCheckoutCheckedOut:
			case PullCheckoutFetchFailed:
				cloneErr = checkOutClonedHeadBranch(ctx, sup, repoHandle, cred, repo, checkout.Err, cloneTimeout, stopGrace)
				if cloneErr == nil && scoped {
					cloneErr = applySparseCheckout(ctx, sup, repoHandle, cred, pathScope, cloneTimeout, stopGrace)
				}
				if cloneErr == nil && chownRepo != nil {
					cloneErr = chownRepo(dir)
				}
			default:
				cloneErr = checkout.Err
			}
		} else if cloneErr == nil && scoped {
			cloneErr = applySparseCheckout(ctx, sup, repoHandle, cred, pathScope, cloneTimeout, stopGrace)
		}
		results = append(results, CloneResult{Repo: repo, Primary: primary, Dir: dir, Err: cloneErr})

		if cloneErr == nil {
			continue
		}

		if primary {
			return results, fmt.Errorf("gitclone: primary repo %q failed to clone (fatal): %w", repo.Name, cloneErr)
		}
		platform.Logger(ctx).Warn("gitclone: secondary repo failed to clone, continuing",
			"repo", repo.Name, "error", cloneErr)
	}

	return results, nil
}

// applySparseCheckout runs `git -C <dir> sparse-checkout set --no-cone --
// <patterns...>` for one already-cloned OR already-existing repo (§14.1:
// "domain/gitstate's clone step runs `git sparse-checkout set <globs>` per
// repo when path_scope is present"). Excluded paths never materialize on
// the sandbox filesystem afterward -- §14.1's own enforcement guarantee --
// with exactly one caveat, verified directly against real git behavior
// (sync_test.go), that this function itself now closes: a real `git
// sparse-checkout set` exits 0 (success) yet LEAVES an out-of-scope path on
// disk, untouched, whenever that path carries uncommitted local changes at
// the moment the patterns are applied -- git's own documented reluctance to
// discard dirty content, not a bug in this codebase. That path is reachable
// today ONLY via SyncAll's own stash -> checkout -> pop sequence
// (sync.go), never via CloneAll's fresh, guaranteed-clean checkout -- but
// letting it pass silently here would be exactly the §14.1 bypass this
// whole function exists to prevent, so this is guarded here, once, for
// every caller: stderr is captured, and this call is forced to the "C"
// locale (LC_ALL=C, appended so it wins over any ambient value -- see
// exec.Cmd's own "last duplicate wins" documented Env behavior) so that
// git's own warning text is captured deterministically rather than
// depending on the sandbox's ambient locale. Any stderr output at all,
// alongside a successful (0) exit code, is treated as this exact failure
// mode and returned as a real error -- git's own sparse-checkout set
// produces NO stderr output at all on an unqualified success (verified
// directly, sync_test.go), so this never false-positives on the ordinary
// path.
//
// --no-cone is required -- verified directly against real git behavior,
// not assumed (sync_test.go's own house style, applied here too): git's
// default cone mode REJECTS exactly the gitignore-style glob syntax
// internal/domain/environment.ValidatePathScope already validates (e.g. a
// leading "/" combined with a "*" wildcard, such as "/apps/web/*"),
// demanding directory-only patterns instead ("specify directories rather
// than patterns"); non-cone mode is the one that actually supports
// arbitrary path.Match-syntax globs. "--" ends option parsing for
// everything after it, mirroring cloneOne's own exact defense-in-depth
// convention: even an already-validated pattern should never be
// positionally ambiguous to git's own argument parser -- a pattern
// beginning with "-" passes ValidatePathScope's own glob-SYNTAX check
// (path.Match's own grammar does not forbid a leading "-"), so this is a
// real, not merely theoretical, defense-in-depth gap were "--" omitted.
func applySparseCheckout(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, cred *syscall.Credential, patterns []string, timeout, stopGrace time.Duration) error {
	left, err := sparseCheckoutSet(ctx, sup, repo, cred, patterns, timeout, stopGrace)
	if err != nil {
		return err
	}
	// A successful (0) exit code is NOT sufficient on its own -- see this
	// function's own doc comment above: git leaves a dirty out-of-scope
	// path on disk, untouched, and merely warns on stderr, rather than
	// failing outright. Any stderr output at all here means at least one
	// path did not actually leave the sandbox filesystem despite being out
	// of pathScope -- exactly the §14.1 bypass this whole function exists
	// to prevent -- so this is reported as a real, fatal error rather than
	// accepted silently.
	if left != "" {
		return fmt.Errorf(
			"git sparse-checkout set: succeeded but left at least one out-of-scope path on disk (uncommitted local changes prevented removal): %s",
			left,
		)
	}

	// §14.1's own path-scope enforcement must be visible to BOTH sides
	// (the agent's own later `git status`, a runtime `git diff`, each
	// consulting its own copy of core.sparseCheckout) -- mirror the value
	// this call just set into the runtime's own worktree config too. See
	// gitdir.MirrorSparseCheckout's own doc comment.
	if err := gitdir.MirrorSparseCheckout(ctx, sup, repo, cred, timeout, stopGrace); err != nil {
		return fmt.Errorf("git sparse-checkout set: mirror to runtime config: %w", err)
	}
	return nil
}

// sparseCheckoutSet runs the `sparse-checkout set --no-cone -- <patterns>`
// applySparseCheckout is built on, and nothing else: it neither mirrors the
// result to the runtime's config nor judges git's warnings. It returns
// git's stderr, trimmed, when git exits 0 -- empty on an unqualified
// success, and otherwise naming every path git left on disk despite the
// patterns (a changed file, an unmerged entry, an untracked file in the
// way) -- and an error when git could not run or exited non-zero.
// applySparseCheckout fails on any such path; CheckoutPullRef tolerates
// them before its forced checkout, which discards them, and fails on any
// that are left after it.
func sparseCheckoutSet(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, cred *syscall.Credential, patterns []string, timeout, stopGrace time.Duration) (string, error) {
	// `sparse-checkout set` materializes newly-in-scope paths into the
	// working tree -- exactly the class of operation that can run a
	// content filter, merge driver, or transport command a repository's
	// own .gitattributes/.git/config names (see internal/sandboxagent/
	// githarden's own doc comment). §30.5 closes that
	// structurally: this call now runs against repo's own agent-owned
	// git-dir (githarden.Args(repo, ...), via gitdir.Run), never the
	// runtime-owned worktree .git this function used to spawn against
	// directly -- true both on cloneOne's fresh-clone call just above in
	// this file AND on syncOne's identical call (sync.go) against an
	// already-existing repo, where the agent runtime has already had a
	// full turn to write its own worktree .git/config.
	args := append([]string{"sparse-checkout", "set", "--no-cone", "--"}, patterns...)

	var stderr bytes.Buffer
	spec := supervisor.Spec{
		Path: "git",
		Args: githarden.Args(repo, args...),
		// Inherit the ambient environment (matching every other call site
		// in this package -- see cloneOne's own doc comment for the full
		// "why nil/inherit is deliberate" reasoning) EXCEPT locale: LC_ALL=C
		// is appended last so it always wins (exec.Cmd's own documented
		// "last duplicate key wins" Env behavior), forcing git's own
		// warning text below to a known, stable, English string regardless
		// of the sandbox's ambient locale. Wrapped in githarden.Env so
		// GIT_ALLOW_PROTOCOL still wins last, after LC_ALL -- order between
		// those two does not matter (distinct keys), but every hardened
		// invocation builds its env through Env so the value can never
		// drift or be forgotten at one call site.
		Env:    githarden.Env(append(os.Environ(), "LC_ALL=C")),
		Stderr: &stderr,
	}

	result, err := gitdir.Run(ctx, sup, repo, cred, spec, timeout, stopGrace)
	if err != nil {
		return "", fmt.Errorf("git sparse-checkout set: %w", err)
	}
	if result.Err != nil {
		return "", fmt.Errorf("git sparse-checkout set: %w", result.Err)
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("git sparse-checkout set: exited %d", result.ExitCode)
	}
	return strings.TrimSpace(stderr.String()), nil
}

// isSparseCheckoutEnabled runs `git -C <dir> config --type=bool
// core.sparseCheckout` and reports whether sparse-checkout is CURRENTLY
// active for dir -- verified directly against real git behavior (see
// TestDisableSparseCheckoutIfEnabled_* in sync_test.go), not assumed:
// core.sparseCheckout is unset entirely (a non-zero, exit-1 `git config`
// failure -- "the key does not exist") on a working tree that has never
// had sparse-checkout enabled at all, exits 0 printing "true" once `git
// sparse-checkout set` has ever run, and exits 0 printing "false" once
// `git sparse-checkout disable` has explicitly run afterward (git sets the
// key to false rather than removing it again). A genuinely unexpected
// command failure (any exit code other than the well-understood "unset"
// case) is returned as a real error rather than silently treated as
// "not enabled" -- callers must not blindly run `sparse-checkout disable`
// without first confirming it is actually needed (§19.7: "never blindly
// running disable when it was never enabled, to avoid a wasted subprocess
// on the overwhelming common case"), but an ambiguous/broken check is not
// safe to treat as "definitely not enabled" either.
func isSparseCheckoutEnabled(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, cred *syscall.Credential, timeout, stopGrace time.Duration) (bool, error) {
	var stdout bytes.Buffer
	spec := supervisor.Spec{
		Path:   "git",
		Args:   githarden.Args(repo, "config", "--type=bool", "core.sparseCheckout"),
		Env:    githarden.Env(nil),
		Stdout: &stdout,
	}
	result, err := gitdir.Run(ctx, sup, repo, cred, spec, timeout, stopGrace)
	if err != nil {
		return false, fmt.Errorf("git config core.sparseCheckout: %w", err)
	}
	if result.Err != nil {
		return false, fmt.Errorf("git config core.sparseCheckout: %w", result.Err)
	}
	switch result.ExitCode {
	case 0:
		return strings.TrimSpace(stdout.String()) == "true", nil
	case 1:
		// The key is simply unset -- sparse-checkout has never been enabled
		// for this working tree. Not an error.
		return false, nil
	default:
		return false, fmt.Errorf("git config core.sparseCheckout: exited %d", result.ExitCode)
	}
}

// disableSparseCheckoutIfEnabled implements §19.7's own sparse-checkout-
// disable hardening: when a session's own pathScope is EMPTY (the
// unscoped case -- SyncAll's own caller, syncOne, only invokes this
// branch when len(pathScope) == 0) but the on-disk workspace at dir is
// CURRENTLY sparse-checked-out (from whatever baked/restored state it
// came from -- §19.1: shared images are always built unscoped, but a
// snapshot_restore boot can restore a SCOPED session's own snapshot into
// an unscoped session's config, and a repo_image boot's own workspace may
// simply have been left sparse by an earlier scoped session that shared
// the same on-disk state), this disables sparse-checkout so the full tree
// actually materializes -- the reverse direction of applySparseCheckout
// above, which this codebase had no branch for at all before this Step.
//
// Cheap and unconditional to CALL for every unscoped session (§19.7: "it
// must run for EVERY unscoped session, unconditionally checking whether
// disabling is even needed") -- but never blindly runs `sparse-checkout
// disable` itself: isSparseCheckoutEnabled is checked FIRST, so the
// overwhelming common case (a workspace that was never sparse to begin
// with) costs exactly one cheap `git config` subprocess, never a second,
// wasted `sparse-checkout disable` invocation.
func disableSparseCheckoutIfEnabled(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, cred *syscall.Credential, timeout, stopGrace time.Duration) error {
	enabled, err := isSparseCheckoutEnabled(ctx, sup, repo, cred, timeout, stopGrace)
	if err != nil {
		return fmt.Errorf("determine whether sparse-checkout is enabled: %w", err)
	}
	if !enabled {
		return nil
	}
	return disableSparseCheckout(ctx, sup, repo, cred, timeout, stopGrace)
}

// disableSparseCheckout runs `sparse-checkout disable` whatever the
// agent-owned config says, then mirrors the result to the runtime's config.
// git clears every skip-worktree bit in the index doing so -- one a previous
// turn set with `update-index --skip-worktree` too, with no sparse config
// at all (verified against real git) -- and turns sparse-checkout off. It
// exits 0 when a path whose bit it clears is already present, leaving that
// file as an ordinary change. CheckoutPullRef runs it before every unscoped
// checkout: the agent-owned config, which disableSparseCheckoutIfEnabled
// reads, learns of a runtime's own sparse-checkout only at the next Seed.
func disableSparseCheckout(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, cred *syscall.Credential, timeout, stopGrace time.Duration) error {
	// `sparse-checkout disable` re-materializes every previously-excluded
	// path into the working tree -- the same class of operation as
	// applySparseCheckout's own identical call just above in this file,
	// and reached the same way, from syncOne against an already-existing
	// repo. §30.5 closes the class this used to be exposed to
	// the same way applySparseCheckout's own call does: through repo's
	// own agent-owned git-dir, via gitdir.Run, never the runtime-owned
	// worktree .git directly.
	spec := supervisor.Spec{
		Path: "git",
		Args: githarden.Args(repo, "sparse-checkout", "disable"),
		Env:  githarden.Env(nil),
	}
	result, err := gitdir.Run(ctx, sup, repo, cred, spec, timeout, stopGrace)
	if err != nil {
		return fmt.Errorf("git sparse-checkout disable: %w", err)
	}
	if result.Err != nil {
		return fmt.Errorf("git sparse-checkout disable: %w", result.Err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("git sparse-checkout disable: exited %d", result.ExitCode)
	}

	// Mirror the disabled state to the runtime's own worktree config too --
	// same reasoning as applySparseCheckout's own identical mirror call.
	if err := gitdir.MirrorSparseCheckout(ctx, sup, repo, cred, timeout, stopGrace); err != nil {
		return fmt.Errorf("git sparse-checkout disable: mirror to runtime config: %w", err)
	}
	return nil
}

// checkOutClonedHeadBranch is CloneAll's fallback when a repo's pull
// request ref cannot be fetched right after its clone: it checks out the
// spec's head branch from the clone's own origin/<branch> -- the clone
// fetched every branch, so that is the commit `git clone --branch` checked
// out before refs existed -- as a local branch, forced. With no head branch
// in the spec (a pull request from a fork, or one whose head could not be
// resolved), or one the base repository does not have, it is an error: the
// clone's default branch is never a review's tree. refErr is the fetch's
// own failure, carried into both the warning and the error.
func checkOutClonedHeadBranch(ctx context.Context, sup *supervisor.Supervisor, repo githarden.Repo, cred *syscall.Credential, spec sessionconfig.SessionConfigReposElem, refErr error, stepTimeout, stopGrace time.Duration) error {
	if spec.Branch == nil {
		return fmt.Errorf("gitclone: %s for %s could not be fetched, and the spec names no head branch to fall back to (a review never boots on another tree): %w", *spec.Ref, spec.Name, refErr)
	}
	branch := *spec.Branch
	onOrigin, err := remoteBranchExists(ctx, sup, repo, cred, branch, stepTimeout, stopGrace)
	if err != nil {
		return fmt.Errorf("gitclone: look up head branch %s of %s: %w", branch, spec.Name, err)
	}
	if !onOrigin {
		return fmt.Errorf("gitclone: %s for %s could not be fetched, and its head branch %s is not in the base repository (a review never boots on another tree): %w", *spec.Ref, spec.Name, branch, refErr)
	}
	platform.Logger(ctx).Warn("gitclone: pull request ref could not be fetched at boot, checking out its head branch from the clone",
		"repo", spec.Name, "ref", *spec.Ref, "branch", branch, "error", refErr)
	if _, err := runGitStep(ctx, sup, repo, cred, []string{"checkout", "--quiet", "--force", "-B", branch, "refs/remotes/origin/" + branch, "--"}, stepTimeout, stopGrace); err != nil {
		return fmt.Errorf("gitclone: check out head branch %s of %s: %w", branch, spec.Name, err)
	}
	if err := mirrorBranchUpstreamFunc(ctx, sup, repo, cred, branch, stepTimeout, stopGrace); err != nil {
		platform.Logger(ctx).Warn("gitclone: mirror upstream tracking onto runtime config failed, checkout itself already succeeded",
			"repo", spec.Name, "branch", branch, "error", err)
	}
	return nil
}

// validateRepoSpec runs every internal/domain/reposource validator this
// repo's fields need, in order, stopping at the first failure -- Branch
// is validated only when non-nil (§3.4: nil means "the repo's own
// default branch", reposource.ValidateBranch is never invoked for that
// case), and Ref likewise (absent on every session but a pull request's
// review session). Called BEFORE any filepath.Join or sup.Spawn happens
// for this repo (see CloneAll's own loop and reposource's own package doc
// comment for the argument-injection/path-traversal reasoning this
// closes).
func validateRepoSpec(repo sessionconfig.SessionConfigReposElem) error {
	if err := reposource.ValidateRepoName(repo.Name); err != nil {
		return fmt.Errorf("gitclone: invalid repo name: %w", err)
	}
	if err := reposource.ValidateRepoURL(repo.Url); err != nil {
		return fmt.Errorf("gitclone: invalid repo url: %w", err)
	}
	if repo.Branch != nil {
		if err := reposource.ValidateBranch(*repo.Branch); err != nil {
			return fmt.Errorf("gitclone: invalid repo branch: %w", err)
		}
	}
	if repo.Ref != nil {
		if err := reposource.ValidatePullHeadRef(*repo.Ref); err != nil {
			return fmt.Errorf("gitclone: invalid repo ref: %w", err)
		}
	}
	return nil
}

// cloneOne spawns `git clone` for exactly one repo and waits for it,
// bounded by cloneTimeout -- mirroring internal/sandboxagent/boot's own
// runHook precisely: a hang is stopped (bounded by stopGrace, using the
// OUTER ctx for the Stop call, not the already-expired clone-scoped
// context) and reported as a timeout failure; a non-zero exit or a wait
// failure is likewise a real, returned error.
//
// dir does not exist yet when this runs (CloneAll's own doc comment:
// workspaceDir's PARENT is created via MkdirAll, but `git clone` itself
// requires its OWN target to be empty or absent), so .git/config is
// created by THIS clone, empty, with nothing having had any chance to
// write a filter driver, merge driver, or transport command into it yet.
// The internal checkout `git clone` performs as its own last step is
// safe for the same reason a missing filter driver is a no-op passthrough
// (gitattributes(5)): there is no config yet for .gitattributes' filter=
// attribute to resolve against. Every LATER git invocation against this
// same, now-runtime-owned, repository does not get that same protection
// for free -- see internal/sandboxagent/githarden's own doc comment.
func cloneOne(
	ctx context.Context,
	sup *supervisor.Supervisor,
	credHelperArg string,
	repo sessionconfig.SessionConfigReposElem,
	dir string,
	cloneTimeout, stopGrace time.Duration,
) error {
	// Top-level -c overrides (hardeningFlags, plus the two proxy overrides
	// below) MUST precede the "clone" subcommand -- git requires every
	// top-level option before the subcommand name. They are built via
	// githarden.ArgsForClone, never githarden.Harden: `git clone`'s own
	// target directory is a trailing POSITIONAL argument, never reachable
	// via "-C <dir>" (dir does not exist yet, and -C requires its target
	// to already exist), so Harden's own "-C" scan finds nothing here and
	// used to return this call's args COMPLETELY UNCHANGED -- every
	// hardening flag silently absent despite the call site looking
	// hardened. See ArgsForClone's own doc comment for the full story.
	//
	// The credential helper is one of those top-level overrides, placed
	// after hardeningFlags' own empty "credential.helper=" reset, so it is
	// the one helper that survives it -- the order every other
	// credentialed git call here (gitFetchRef, pushOneRepo) already has.
	// It used to be clone's own "-c" (after "clone"), which writes it into
	// the new repository's config, and repository config is read before
	// the command line: the reset discarded it, so a clone that needed a
	// credential was never given one and failed ("could not read
	// Username"), verified against real git. As a top-level override it is
	// also never written into the runtime's .git/config.
	clone := []string{"clone"}
	// A repo with a pull request ref never clones its branch: the ref is
	// checked out right after (CloneAll), and for a pull request from a
	// fork the branch names the fork's head branch, which the base
	// repository may not have at all, or may have as another commit.
	if repo.Branch != nil && repo.Ref == nil {
		clone = append(clone, "--branch", *repo.Branch)
	}
	// "--" ends option parsing for everything after it (verified directly
	// against real `git clone` behavior, not assumed) -- defense in depth
	// alongside validateRepoSpec's own rejection above: even an already-
	// validated repo.Url/dir should never be positionally ambiguous to
	// git's own argument parser.
	clone = append(clone, "--", repo.Url, dir)

	// The remote this clone creates is always named "origin" -- git-clone(1)'s
	// own default, and this codebase never passes --origin/-o to override
	// it -- so hardeningFlags' own unconditional "remote.origin.proxy="
	// already covers the remote-name-keyed proxy vector here; only the
	// URL-keyed one (RepoURLProxyArg) needs adding explicitly, since
	// hardeningFlags has no per-repo URL of its own to key it with. See
	// githarden's own http.proxy/RepoURLProxyArg doc comments for why a
	// command-line override for the EXACT clone url always closes this,
	// even against a repository-authored entry for that same url.
	topLevel := append(githarden.RepoURLProxyArg(repo.Url), CredHelperArgs(credHelperArg)...)

	proc, err := sup.Spawn(supervisor.Spec{
		Path: "git",
		Args: githarden.ArgsForClone(append(topLevel, clone...)...),
		// Built explicitly (githarden.Env(nil): this process's own
		// os.Environ() plus GIT_ALLOW_PROTOCOL) rather than left at
		// Spec.Env's nil zero value -- GIT_ALLOW_PROTOCOL is now the
		// actual guarantee behind the transport class (see githarden's
		// own doc comment), so every hardened git invocation carries it,
		// including this one. Everything else about env inheritance here
		// is UNCHANGED from before this Step, and still deliberate, not
		// an oversight: git's own credential.helper mechanism
		// (credHelperArg, configured above via CredHelperGitArg) re-execs
		// THIS SAME sandbox-agent binary as `<binary> credential-helper
		// get`, as git's OWN child process, inheriting whatever env git
		// itself received here -- i.e. exactly what this Spec.Env
		// carries, nothing more. cmd/sandbox-agent's own
		// runCredentialHelper calls boot.Load(), which reads
		// NARVI_SESSION_CONFIG via os.Getenv and fails outright ("nothing
		// to fetch credentials for") if it is absent, so stripping it
		// here would BREAK git authentication for every private repo
		// clone -- a real functional regression, not a hardening win. A
		// hand-built allowlist would also risk silently omitting
		// something the real `git` binary or its transport (http/ssh)
		// legitimately needs (PATH, HOME, an ssh-agent socket, ...) that
		// isn't yet enumerated anywhere in this codebase.
		Env: githarden.Env(nil),
	})
	if err != nil {
		return fmt.Errorf("spawn git clone for %s: %w", repo.Name, err)
	}

	cloneCtx, cancel := context.WithTimeout(ctx, cloneTimeout)
	defer cancel()

	result, waitErr := proc.Wait(cloneCtx)
	if waitErr != nil {
		_ = proc.Stop(ctx, stopGrace)
		return fmt.Errorf("git clone %s: did not complete within %s: %w", repo.Name, cloneTimeout, waitErr)
	}

	if result.Err != nil {
		return fmt.Errorf("git clone %s: %w", repo.Name, result.Err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("git clone %s: exited %d", repo.Name, result.ExitCode)
	}
	return nil
}

// CredHelperGitArg builds the exact `-c credential.helper=...` value: the
// CURRENTLY RUNNING binary's own absolute path (os.Executable()) plus the
// "credential-helper" subcommand, prefixed with `!` so git runs this exact
// shell command rather than treating it as a suffix appended to
// "git-credential-" (git itself appends the final "get"/"store"/"erase"
// argument when it invokes the helper). Exported (§9.3, "e2e happy
// path") so cmd/sandbox-agent's own HandlePush can configure the SAME
// per-invocation credential helper for `git push` that CloneAll already
// configures for `git clone` -- one shared implementation, two callers,
// never a second copy of this exact string-building logic.
func CredHelperGitArg() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("os.Executable: %w", err)
	}
	return fmt.Sprintf("!'%s' credential-helper", exePath), nil
}

// CredHelperArgs is the pair of -c overrides every credentialed git
// invocation here carries: the helper (credHelperArg, from
// CredHelperGitArg), and credential.useHttpPath=true, so git hands the
// helper the URL's path ("owner/repo.git") as well as its host. The helper
// sends that path to scm-credentials, which mints the read-only
// installation token for that one repository (technical plan §30.4), and
// keys its cache on it; for the control plane's own push endpoint the path
// is that endpoint's, and the helper answers it locally.
func CredHelperArgs(credHelperArg string) []string {
	return []string{"-c", "credential.helper=" + credHelperArg, "-c", "credential.useHttpPath=true"}
}
