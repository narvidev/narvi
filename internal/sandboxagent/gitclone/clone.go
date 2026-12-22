package gitclone

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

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

// CloneAll builds every repo in repos, IN ORDER, at workspaceDir/<name>
// (layout.WorkspaceDir): the repository `git clone` would have made there,
// the runtime's own from its first byte (technical plan §30.5) -- see
// doc.go for the criticality and credential semantics. workspaceDir is
// created (MkdirAll) if it does not already exist.
//
// Each repo is built by cloneOne: sandbox-agent fetches origin's branches
// and tags into the repo's private store and reads origin's HEAD there,
// then creates workspaceDir/<name> for the runtime (makeRuntimeRepoDir);
// the runtime initializes its repository in it, receives the store's
// branches and tags through a publish, and checks out as `git clone`
// would. No git process of sandbox-agent's opens anything in the
// workspace, so nothing there is sandbox-agent's and nothing needs
// re-owning before the runtime's own steps.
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
// Every git step in the runtime's tree runs as the runtime, rt, on its own
// .git; the network steps run as sandbox-agent on the private store. layout
// is this sandbox's own gitdir.Layout (Root = boot.Config.GitDirRoot,
// WorkspaceDir = workspaceDir); rt's WorkspaceDir must be the layout's.
// Every step is bounded by cloneTimeout.
//
// On a primary (repos[0]) clone (or, when scoped, sparse-checkout, or
// pull request checkout) failure, CloneAll returns immediately with a
// fatal error -- no repo after it is attempted, matching RunHooks' own
// "any fatal failure stops immediately" semantics exactly. A secondary
// repo's failure is logged as a warning and does not stop the loop;
// subsequent repos still get cloned. results always reflects every repo
// actually attempted (in order), regardless of outcome.
func CloneAll(
	ctx context.Context,
	sup *supervisor.Supervisor,
	layout gitdir.Layout,
	rt gitdir.Runtime,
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
	if err := checkSameWorkspace(layout, rt); err != nil {
		return nil, err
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
			cloneErr = cloneOne(ctx, sup, layout, rt, credHelperArg, repo, cloneTimeout, stopGrace)
		}

		// §30.5: this repo's own agent-owned git-dir, which the pushes
		// still use.
		if cloneErr == nil {
			cloneErr = gitdir.Seed(ctx, sup, layout.Repo(repo.Name), repo.Url, cloneTimeout, stopGrace)
		}
		if cloneErr == nil && repo.Ref != nil {
			// A pull request's review session (technical plan §21.1,
			// §30.4): check out the ref's tip, which also applies the path
			// scope. A review never boots on a tree other than its head: a
			// ref that cannot be fetched falls back to the spec's head
			// branch, as the clone would have checked it out before refs
			// existed, and with no head branch to fall back to the repo
			// fails. The ref's fetch runs on the private store cloneOne
			// filled.
			checkout := CheckoutPullRef(ctx, sup, layout, rt, repo, *repo.Ref, "", pathScope, cloneTimeout, cloneTimeout, stopGrace)
			switch checkout.Outcome {
			case PullCheckoutCheckedOut:
			case PullCheckoutFetchFailed:
				cloneErr = checkOutClonedHeadBranch(ctx, sup, rt, repo, checkout.Err, cloneTimeout, stopGrace)
				if cloneErr == nil && scoped {
					cloneErr = applySparseCheckout(ctx, sup, rt, dir, pathScope, cloneTimeout, stopGrace)
				}
			default:
				cloneErr = checkout.Err
			}
		} else if cloneErr == nil && scoped {
			cloneErr = applySparseCheckout(ctx, sup, rt, dir, pathScope, cloneTimeout, stopGrace)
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
// every caller: stderr is captured, and the runtime's environment fixes
// the "C" locale (LC_ALL=C, gitdir.Runtime's allowlist) so that git's own
// warning text is captured deterministically rather than depending on the
// sandbox's ambient locale. Any stderr output at all,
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
func applySparseCheckout(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, patterns []string, timeout, stopGrace time.Duration) error {
	left, err := sparseCheckoutSet(ctx, sup, rt, workTree, patterns, timeout, stopGrace)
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
	return nil
}

// sparseCheckoutSet runs the `sparse-checkout set --no-cone -- <patterns>`
// applySparseCheckout is built on, and nothing else: it does not judge
// git's warnings. It returns git's stderr, trimmed, when git exits 0 --
// empty on an unqualified success, and otherwise naming every path git
// left on disk despite the patterns (a changed file, an unmerged entry, an
// untracked file in the way) -- and an error when git could not run or
// exited non-zero. applySparseCheckout fails on any such path;
// CheckoutPullRef tolerates them before its forced checkout, which
// discards them, and fails on any that are left after it.
//
// `sparse-checkout set` materializes newly-in-scope paths into the working
// tree -- exactly the class of operation that can run a content filter,
// merge driver, or transport command a repository's own .gitattributes/
// .git/config names. It runs as the runtime, on the runtime's own .git
// (technical plan §30.5), so whatever the runtime configured runs with the
// runtime's own rights, and git's own sparse-checkout machinery writes the
// runtime's own config and info/sparse-checkout, which every later git of
// the runtime reads: nothing has to be copied anywhere afterwards. Its
// environment is the runtime's allowlist, whose LC_ALL=C keeps git's
// warning text the stable, English string applySparseCheckout reads.
func sparseCheckoutSet(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, patterns []string, timeout, stopGrace time.Duration) (string, error) {
	args := append([]string{"sparse-checkout", "set", "--no-cone", "--"}, patterns...)
	_, stderr, exitCode, err := localGitRun(ctx, sup, rt, workTree, args, nil, timeout, stopGrace)
	if err != nil {
		return "", fmt.Errorf("git sparse-checkout set: %w", err)
	}
	if exitCode != 0 {
		return "", fmt.Errorf("git sparse-checkout set: exited %d: %s", exitCode, stderrTail(stderr))
	}
	return strings.TrimSpace(stderr), nil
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
func isSparseCheckoutEnabled(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, timeout, stopGrace time.Duration) (bool, error) {
	stdout, _, exitCode, err := localGitRun(ctx, sup, rt, workTree, []string{"config", "--type=bool", "core.sparseCheckout"}, nil, timeout, stopGrace)
	if err != nil {
		return false, fmt.Errorf("git config core.sparseCheckout: %w", err)
	}
	switch exitCode {
	case 0:
		return strings.TrimSpace(stdout) == "true", nil
	case 1:
		// The key is simply unset -- sparse-checkout has never been enabled
		// for this working tree. Not an error.
		return false, nil
	default:
		return false, fmt.Errorf("git config core.sparseCheckout: exited %d", exitCode)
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
func disableSparseCheckoutIfEnabled(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, timeout, stopGrace time.Duration) error {
	enabled, err := isSparseCheckoutEnabled(ctx, sup, rt, workTree, timeout, stopGrace)
	if err != nil {
		return fmt.Errorf("determine whether sparse-checkout is enabled: %w", err)
	}
	if !enabled {
		return nil
	}
	return disableSparseCheckout(ctx, sup, rt, workTree, timeout, stopGrace)
}

// disableSparseCheckout runs `sparse-checkout disable`, as the runtime on
// its own .git, whatever the config says. git clears every skip-worktree
// bit in the index doing so -- one a previous turn set with `update-index
// --skip-worktree` too, with no sparse config at all (verified against real
// git) -- and turns sparse-checkout off in the runtime's config. It exits
// 0 when a path whose bit it clears is already present, leaving that file
// as an ordinary change. CheckoutPullRef runs it before every unscoped
// checkout, for those bits. `sparse-checkout disable` re-materializes
// every previously-excluded path into the working tree -- the same class
// of operation as sparseCheckoutSet's, run as the runtime for the same
// reason.
func disableSparseCheckout(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree string, timeout, stopGrace time.Duration) error {
	if _, err := localGitStep(ctx, sup, rt, workTree, []string{"sparse-checkout", "disable"}, timeout, stopGrace); err != nil {
		return fmt.Errorf("git sparse-checkout disable: %w", err)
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
// own failure, carried into both the warning and the error. It runs as
// the runtime, on its own .git, so the tracking configuration `checkout
// -B` sets from origin/<branch> is the runtime's own config.
func checkOutClonedHeadBranch(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, spec sessionconfig.SessionConfigReposElem, refErr error, stepTimeout, stopGrace time.Duration) error {
	if spec.Branch == nil {
		return fmt.Errorf("gitclone: %s for %s could not be fetched, and the spec names no head branch to fall back to (a review never boots on another tree): %w", *spec.Ref, spec.Name, refErr)
	}
	branch := *spec.Branch
	workTree := workTreeOf(rt, spec.Name)
	onOrigin, err := remoteBranchExists(ctx, sup, rt, workTree, branch, stepTimeout, stopGrace)
	if err != nil {
		return fmt.Errorf("gitclone: look up head branch %s of %s: %w", branch, spec.Name, err)
	}
	if !onOrigin {
		return fmt.Errorf("gitclone: %s for %s could not be fetched, and its head branch %s is not in the base repository (a review never boots on another tree): %w", *spec.Ref, spec.Name, branch, refErr)
	}
	platform.Logger(ctx).Warn("gitclone: pull request ref could not be fetched at boot, checking out its head branch from the clone",
		"repo", spec.Name, "ref", *spec.Ref, "branch", branch, "error", refErr)
	if _, err := localGitStep(ctx, sup, rt, workTree, []string{"checkout", "--quiet", "--force", "-B", branch, "refs/remotes/origin/" + branch, "--"}, stepTimeout, stopGrace); err != nil {
		return fmt.Errorf("gitclone: check out head branch %s of %s: %w", branch, spec.Name, err)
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

// cloneRefspecs publish, at a cold boot, everything the store's fetch
// brought: origin's branches as the runtime's remote-tracking refs, and
// origin's tags. They are the refs `git clone` writes, forced as its
// fetch would be.
var cloneRefspecs = []string{
	"+refs/remotes/origin/*:refs/remotes/origin/*",
	"+refs/tags/*:refs/tags/*",
}

// packRefs moves every ref a cold boot's fetch or publish wrote, one file
// each, into packed-refs, where `git clone` writes them: a repository with
// thousands of tags otherwise keeps thousands of files under refs/, which
// every later command that lists refs reads one by one.
var packRefs = []string{"pack-refs", "--all"}

// cloneOne builds repo's work tree at <rt.WorkspaceDir>/<repo.Name> from
// its private store, each step bounded by timeout:
//
//  1. Sandbox-agent builds the store (gitdir.EnsureStore), fetches every
//     branch and tag of origin into it (`fetch --tags origin`, with the
//     per-invocation credential helper), packs their refs, and reads what
//     to check out
//     (cloneTargetOf), refusing a branch origin lacks: the network steps a
//     `git clone` made, and its check of --branch. A failure here leaves
//     nothing in the workspace.
//  2. It creates the directory for the runtime (makeRuntimeRepoDir),
//     refusing a name that already exists.
//  3. The runtime, in that directory, runs `init`, `remote add origin`,
//     receives cloneRefspecs from the store (publish), packs them, points
//     refs/remotes/origin/HEAD at origin's default branch, and checks out
//     as `git clone` would (checkOutAsAClone).
//
// The repository that results is the one `git clone` (with --branch when
// the spec names a branch and no ref) makes: the same branches, tags,
// origin/HEAD, HEAD, tracking configuration and clean status, origin's
// branches and tags packed and the checked-out branch and origin/HEAD
// loose, as a clone leaves them. The runtime's own git writes every byte
// of it, so whatever the runtime does to the directory while it is
// built, a symlink included, redirects only the runtime's own writes. A
// failure after step 2 leaves the partial repository in place.
//
// Every argument naming the repo comes from validateRepoSpec's checked
// spec; the store's remote.origin.url is the session's url, rewritten at
// every boot (gitdir.EnsureStore), and "--" ends option parsing before
// every positional argument a command takes.
func cloneOne(
	ctx context.Context,
	sup *supervisor.Supervisor,
	layout gitdir.Layout,
	rt gitdir.Runtime,
	credHelperArg string,
	repo sessionconfig.SessionConfigReposElem,
	timeout, stopGrace time.Duration,
) error {
	store := layout.Store(repo.Name)
	if _, err := gitdir.EnsureStore(ctx, sup, store, repo.Url, timeout, stopGrace); err != nil {
		return fmt.Errorf("private repository for %s: %w", repo.Name, err)
	}
	fetch := append(CredHelperArgs(credHelperArg), "fetch", "--tags", "origin")
	if _, err := storeGitStep(ctx, sup, store, fetch, timeout, stopGrace); err != nil {
		return fmt.Errorf("fetch %s into its private repository: %w", repo.Name, err)
	}
	if _, err := storeGitStep(ctx, sup, store, packRefs, timeout, stopGrace); err != nil {
		return fmt.Errorf("pack the refs of %s's private repository: %w", repo.Name, err)
	}
	target, err := cloneTargetOf(ctx, sup, layout.Root, credHelperArg, store, repo, timeout, stopGrace)
	if err != nil {
		return err
	}

	if err := makeRuntimeRepoDir(rt.WorkspaceDir, repo.Name, rt.Credential); err != nil {
		return err
	}
	workTree := workTreeOf(rt, repo.Name)
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "--", repo.Url}} {
		if _, err := localGitStep(ctx, sup, rt, workTree, args, timeout, stopGrace); err != nil {
			return fmt.Errorf("prepare %s: %w", repo.Name, err)
		}
	}
	if err := publish(ctx, sup, store, rt, workTree, cloneRefspecs, timeout, stopGrace); err != nil {
		return fmt.Errorf("%s: %w", repo.Name, err)
	}
	if _, err := localGitStep(ctx, sup, rt, workTree, packRefs, timeout, stopGrace); err != nil {
		return fmt.Errorf("pack the refs of %s: %w", repo.Name, err)
	}
	if target.defaultBranch != "" {
		args := []string{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/" + target.defaultBranch}
		if _, err := localGitStep(ctx, sup, rt, workTree, args, timeout, stopGrace); err != nil {
			return fmt.Errorf("point origin/HEAD of %s at %s: %w", repo.Name, target.defaultBranch, err)
		}
	}
	return checkOutAsAClone(ctx, sup, rt, workTree, repo.Url, repo.Name, target, timeout, stopGrace)
}

// cloneTarget is what a cold boot checks out, decided from the store
// before the runtime's tree exists.
type cloneTarget struct {
	// defaultBranch is the branch origin's HEAD names, which
	// refs/remotes/origin/HEAD points at; empty when origin's HEAD names
	// none of its branches (an empty repository, a detached HEAD, a HEAD
	// naming a branch origin lacks), as `git clone` then leaves
	// origin/HEAD unset.
	defaultBranch string
	// branch is what HEAD becomes: the spec's branch, or origin's HEAD.
	branch string
	// kind is what branch is on origin, read on the store.
	kind cloneTargetKind
}

// cloneTargetKind is what the branch a cold boot checks out is on origin.
type cloneTargetKind int

const (
	// targetBranch: one of origin's branches.
	targetBranch cloneTargetKind = iota
	// targetTag: one of origin's tags and none of its branches, which
	// `git clone --branch` checks out detached.
	targetTag
	// targetUnborn: origin's HEAD names a branch origin lacks (an empty
	// repository above all), left unborn as `git clone` leaves it.
	targetUnborn
)

// cloneTargetOf reads origin's HEAD on the store (resolveDefaultBranch)
// and decides what to check out: the spec's branch when it names one and
// no ref (a ref's checkout follows, from origin's default branch, as a
// clone without --branch did), else origin's default branch. When origin's
// HEAD names no branch ls-remote can report, the branch a clone would
// leave HEAD on comes from probeRemoteHead -- needed only when the spec
// names none. A failed ls-remote fails the clone unless the spec names
// the branch, when it only leaves origin/HEAD unset. What the branch is on
// origin is read on the store too (storeRefsNamed): a spec's branch origin
// has neither as a branch nor as a tag fails here, as `git clone --branch`
// fails, before the runtime's directory exists.
func cloneTargetOf(ctx context.Context, sup *supervisor.Supervisor, gitDirRoot, credHelperArg string, store githarden.Store, repo sessionconfig.SessionConfigReposElem, timeout, stopGrace time.Duration) (cloneTarget, error) {
	named := repo.Branch != nil && repo.Ref == nil
	defaultBranch, err := resolveDefaultBranch(ctx, sup, credHelperArg, store, timeout, stopGrace)
	switch {
	case err == nil:
	case errors.Is(err, errNoRemoteHead):
		defaultBranch = ""
	case named:
		platform.Logger(ctx).Warn("gitclone: reading origin's HEAD failed; the clone leaves origin/HEAD unset",
			"repo", repo.Name, "error", err)
		defaultBranch = ""
	default:
		return cloneTarget{}, fmt.Errorf("read origin's HEAD for %s: %w", repo.Name, err)
	}
	target := cloneTarget{defaultBranch: defaultBranch, branch: defaultBranch}
	switch {
	case named:
		target.branch = *repo.Branch
	case defaultBranch == "":
		branch, err := probeRemoteHead(ctx, sup, gitDirRoot, credHelperArg, repo, timeout, stopGrace)
		if err != nil {
			return cloneTarget{}, err
		}
		target.branch = branch
	}

	branchRef, tagRef := "refs/remotes/origin/"+target.branch, "refs/tags/"+target.branch
	held, err := storeRefsNamed(ctx, sup, store, []string{branchRef, tagRef}, timeout, stopGrace)
	if err != nil {
		return cloneTarget{}, fmt.Errorf("look up %s of %s: %w", target.branch, repo.Name, err)
	}
	switch {
	case held[branchRef]:
		target.kind = targetBranch
	case named && held[tagRef]:
		target.kind = targetTag
	case named:
		return cloneTarget{}, fmt.Errorf("branch %s not found in origin of %s", target.branch, repo.Name)
	default:
		target.kind = targetUnborn
	}
	return target, nil
}

// storeRefsNamed reports which of refs, each a full ref name, the store
// holds, as sandbox-agent on its own repository.
func storeRefsNamed(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, refs []string, timeout, stopGrace time.Duration) (map[string]bool, error) {
	out, err := storeGitStep(ctx, sup, store, append([]string{"for-each-ref", "--format=%(refname)"}, refs...), timeout, stopGrace)
	if err != nil {
		return nil, err
	}
	held := make(map[string]bool, len(refs))
	for _, line := range strings.Split(out, "\n") {
		for _, ref := range refs {
			if line == ref {
				held[ref] = true
			}
		}
	}
	return held, nil
}

// probeRemoteHead returns the branch a `git clone` of repo leaves HEAD on
// when ls-remote reports no branch for origin's HEAD: an empty
// repository's unborn branch, which git's protocol tells a clone and not
// ls-remote, or a HEAD naming a branch origin lacks. It asks the way a
// clone does, with a bare clone, as sandbox-agent, into a directory of its
// own under the git-dir root, which it reads and removes. Only such a
// repository pays for it; an empty one transfers nothing. The clone
// carries the hardening flags, the URL-keyed proxy reset and the
// per-invocation credential helper after their reset.
func probeRemoteHead(ctx context.Context, sup *supervisor.Supervisor, gitDirRoot, credHelperArg string, repo sessionconfig.SessionConfigReposElem, timeout, stopGrace time.Duration) (string, error) {
	dir, err := os.MkdirTemp(gitDirRoot, ".head-probe-")
	if err != nil {
		return "", fmt.Errorf("read origin's HEAD for %s: %w", repo.Name, err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	topLevel := append(githarden.RepoURLProxyArg(repo.Url), CredHelperArgs(credHelperArg)...)
	clone := githarden.ArgsForClone(append(topLevel, "clone", "--bare", "--template=", "--quiet", "--", repo.Url, dir)...)
	if _, err := sandboxAgentGit(ctx, sup, gitDirRoot, clone, timeout, stopGrace); err != nil {
		return "", fmt.Errorf("read origin's HEAD for %s: %w", repo.Name, err)
	}
	head, err := storeGitStep(ctx, sup, githarden.Store{GitDir: dir}, []string{"symbolic-ref", "--quiet", "HEAD"}, timeout, stopGrace)
	if err != nil {
		return "", fmt.Errorf("read origin's HEAD for %s: %w", repo.Name, err)
	}
	branch, ok := strings.CutPrefix(head, "refs/heads/")
	if !ok {
		return "", fmt.Errorf("read origin's HEAD for %s: a clone leaves HEAD on %q, not a branch", repo.Name, head)
	}
	if err := reposource.ValidateBranch(branch); err != nil {
		return "", fmt.Errorf("read origin's HEAD for %s: invalid branch name %q: %w", repo.Name, branch, err)
	}
	return branch, nil
}

// checkOutAsAClone checks out target in the runtime's freshly published
// workTree, as the runtime, with the steps `git clone` takes, so even
// HEAD's reflog is a clone's (one entry, "clone: from <url>"):
//
//   - a branch origin has: HEAD names the branch, the branch is created at
//     origin's commit, the index and the files are written from it
//     (read-tree --reset -u), and the branch tracks origin's;
//   - a branch the spec names that origin has only as a tag: HEAD
//     detached at the tag's commit, as `git clone --branch <tag>`;
//   - origin's HEAD naming a branch origin lacks (an empty repository
//     above all): HEAD left on it, unborn, tracking origin's, and nothing
//     checked out.
//
// A branch the spec names that origin lacks never reaches here:
// cloneTargetOf refuses it on the store. `checkout -b <branch> --track`
// would do the first in one command, but writes HEAD's reflog twice when
// `git init` already left HEAD on that branch name.
func checkOutAsAClone(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree, url, name string, target cloneTarget, timeout, stopGrace time.Duration) error {
	branch := target.branch
	reflog := "clone: from " + url
	tracking := [][]string{
		{"config", "branch." + branch + ".remote", "origin"},
		{"config", "branch." + branch + ".merge", "refs/heads/" + branch},
	}
	var steps [][]string
	switch target.kind {
	case targetBranch:
		steps = append([][]string{
			{"symbolic-ref", "HEAD", "refs/heads/" + branch},
			{"update-ref", "-m", reflog, "refs/heads/" + branch, "refs/remotes/origin/" + branch},
			{"read-tree", "--reset", "-u", "HEAD"},
		}, tracking...)
	case targetTag:
		steps = [][]string{
			{"update-ref", "--no-deref", "-m", reflog, "HEAD", "refs/tags/" + branch + "^{commit}"},
			{"read-tree", "--reset", "-u", "HEAD"},
		}
	default:
		steps = append([][]string{{"symbolic-ref", "HEAD", "refs/heads/" + branch}}, tracking...)
	}
	for _, args := range steps {
		if _, err := localGitStep(ctx, sup, rt, workTree, args, timeout, stopGrace); err != nil {
			return fmt.Errorf("check out %s of %s: %w", branch, name, err)
		}
	}
	return nil
}

// afterRepoDirMkdir runs between the creation of a repository's directory
// and the opening that hands it to the runtime. A test replaces it to play
// the runtime swapping the directory in that window; it does nothing
// otherwise.
var afterRepoDirMkdir = func(string) {}

// makeRuntimeRepoDir creates <workspaceDir>/<name>, the directory a cold
// boot builds a repository in, and hands it to the runtime: made with
// mkdirat relative to the workspace directory, which fails when the name
// already exists in any form (a symlink the runtime planted included,
// which mkdirat never follows); then opened from the same directory with
// O_NOFOLLOW and O_DIRECTORY, and given to cred's uid and gid through that
// descriptor. Nothing is written through a path the runtime could have
// changed in between: a symlink swapped in fails the open, and a
// directory swapped in is one the runtime already writes. Everything
// later written inside it is the runtime's own git's. name is a validated
// repo name (reposource.ValidateRepoName): one component, never "." or
// "..".
func makeRuntimeRepoDir(workspaceDir, name string, cred *syscall.Credential) error {
	if cred == nil {
		return fmt.Errorf("create %s for the runtime: no runtime credential", name)
	}
	var ws int
	err := retryOnEINTR(func() (err error) {
		ws, err = unix.Open(workspaceDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		return err
	})
	if err != nil {
		return fmt.Errorf("open workspace %s: %w", workspaceDir, err)
	}
	defer func() { _ = unix.Close(ws) }()

	if err := retryOnEINTR(func() error { return unix.Mkdirat(ws, name, 0o755) }); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("create %s for the runtime: %w (a cold boot builds each repository in a directory it creates)", name, err)
		}
		return fmt.Errorf("create %s for the runtime: %w", name, err)
	}
	afterRepoDirMkdir(filepath.Join(workspaceDir, name))
	var dir int
	err = retryOnEINTR(func() (err error) {
		dir, err = unix.Openat(ws, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		return err
	})
	if err != nil {
		return fmt.Errorf("open %s after creating it: %w", name, err)
	}
	defer func() { _ = unix.Close(dir) }()
	if err := retryOnEINTR(func() error { return unix.Fchown(dir, int(cred.Uid), int(cred.Gid)) }); err != nil {
		return fmt.Errorf("give %s to the runtime: %w", name, err)
	}
	return nil
}

// retryOnEINTR runs call again for as long as it is interrupted by a
// signal.
func retryOnEINTR(call func() error) error {
	for {
		if err := call(); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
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
