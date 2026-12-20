package gitclone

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

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/environment"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// PullCheckoutOutcome is what CheckoutPullRef did for one repo. Its values
// are the ones the sandbox WebSocket's checkout_result carries
// (contracts/sandbox-ws/v1/events.schema.json, CheckoutResult), less
// "busy", which the agent answers before it ever calls CheckoutPullRef.
type PullCheckoutOutcome string

const (
	// PullCheckoutCheckedOut means the worktree holds HeadSHA, the commit
	// asked for, with every tracked change discarded, every path the
	// previous index tracked and HeadSHA lacks deleted (ignored or not, as
	// a plain forced checkout deletes it), every untracked file that is not
	// ignored removed, no operation a turn started (a merge, a rebase, a
	// cherry-pick, ...) left in progress, and, in a scoped session, no path
	// of HeadSHA outside the scope on disk.
	PullCheckoutCheckedOut PullCheckoutOutcome = "checked_out"
	// PullCheckoutSHAAbsent means the ref was fetched, and the commit asked for
	// is not in the repository. The worktree is untouched.
	PullCheckoutSHAAbsent PullCheckoutOutcome = "sha_absent"
	// PullCheckoutFetchFailed means the ref could not be fetched. The worktree
	// is untouched.
	PullCheckoutFetchFailed PullCheckoutOutcome = "fetch_failed"
	// PullCheckoutFailed means anything else, named in Err.
	PullCheckoutFailed PullCheckoutOutcome = "failed"
)

// PullHeadLocalRef is the local ref CheckoutPullRef fetches a pull
// request's head into, force-updated on every fetch: outside refs/heads,
// refs/remotes and refs/tags, so no branch, remote-tracking ref or tag of
// the repository is ever moved by it.
const PullHeadLocalRef = "refs/narvi/pull-head"

// PullCheckoutNetworkGitSpawns and PullCheckoutMaxLocalGitSpawns bound one
// CheckoutPullRef call: two network steps, the fetch into the private
// store and its publish into the runtime's tree, each bounded by
// fetchTimeout (a publish is one step, its two processes sharing one
// bound), then at most
// PullCheckoutMaxLocalGitSpawns local git processes, each bounded by its
// own stepTimeout, and each by stopGrace more when it has to be stopped.
// The longest path is a scoped repo whose index tracks a path the target
// lacks and holds a skip-worktree entry whose file is present: rev-parse of
// the ref and of the target (2), the diff-index that lists what the index
// tracks and the target lacks (1), the read-tree that resets the index to
// the target and the update-index that puts those entries back (2),
// ls-files and the update-index that clears those bits (2), the
// sparse-checkout set (1), the forced checkout (1), clean (1), the
// sparse-checkout set that checks the scope holds (1) and rev-parse HEAD
// (1). Each of those two update-index steps runs only when it has an entry
// to write. An unscoped repo takes at most 9: the sparse-checkout disable
// (1) in place of the three sparse steps before the checkout, and no check
// after it. Clearing an operation a turn left in progress spawns nothing.
// TestCheckoutPullRef_SpawnCount pins every path.
//
// PullCheckoutStoreBuildSteps is the one step more a checkout takes for a
// repo whose boot left no private store: building and seeding it
// (OpenStore), every process of it, however many, under one bound,
// fetchTimeout (TestCheckoutPullRef_BuildsAMissingStoreWithinOneBound).
const (
	PullCheckoutNetworkGitSpawns  = 2
	PullCheckoutMaxLocalGitSpawns = 12
	PullCheckoutStoreBuildSteps   = 1
)

// PullCheckoutResult is one repo's outcome from CheckoutPullRef.
type PullCheckoutResult struct {
	Outcome PullCheckoutOutcome
	// HeadSHA is the worktree's HEAD after a PullCheckoutCheckedOut
	// outcome, and "" otherwise.
	HeadSHA string
	// RefSHA is the ref's tip as fetched, whatever the outcome, and "" when
	// it was never read.
	RefSHA string
	// Err says why the outcome is not PullCheckoutCheckedOut; nil when it
	// is.
	Err error
}

// CheckoutPullRef checks out, in the one repo repo names, the pull request
// head ref names, read from repo.Url -- the pull request's base repository,
// which keeps every pull request's head as refs/pull/<number>/head
// (technical plan §21.1, §30.4) -- and leaves the worktree exactly at
// wantSHA, or at the ref's tip when wantSHA is "" (the boot, which has no
// recorded head to ask for). The fetch runs as sandbox-agent on the
// private store, and its publish and every later git step run as the
// runtime, rt, on the runtime's own .git (technical plan §30.5):
//
//  1. repo.Name, ref, wantSHA and pathScope are validated before anything
//     is spawned; an invalid one is PullCheckoutFailed.
//  2. `fetch origin --no-tags -- +<ref>:refs/narvi/pull-head` on the
//     private store, with the per-invocation credential helper, then its
//     publish, `+refs/narvi/pull-head:refs/narvi/pull-head` into the
//     runtime's tree, each bounded by fetchTimeout. A
//     failure of either is PullCheckoutFetchFailed. The store is the one
//     the boot opened; a repo whose store was never built gets it built
//     first (buildStore, the whole build bounded by fetchTimeout), and a
//     build that fails is PullCheckoutFailed.
//  3. `rev-parse --verify --quiet refs/narvi/pull-head^{commit}` gives
//     RefSHA.
//  4. The target is wantSHA, or RefSHA when wantSHA is "". A wantSHA that
//     `rev-parse --verify --quiet <target>^{commit}` does not find -- a
//     ref that lags the push that made it, or a head that moved past it
//     and was never fetched -- is PullCheckoutSHAAbsent, and the worktree
//     is left as it was.
//  5. Whatever a previous turn left in the index and in the runtime's .git
//     is reset before anything is checked out, and no file is written into
//     the worktree doing so. An operation the turn left in progress (a
//     merge, cherry-pick, revert, rebase, am or bisect that stopped) is
//     forgotten by clearInterruptedOperation: the runtime's own
//     --continue, --abort or `bisect reset` would otherwise act on it over
//     the checked-out tree and move it off the target. Then the index is
//     made the union of the target's tree and every entry the index had
//     that the target lacks. `diff-index --cached` lists those entries,
//     `read-tree --reset -i <target>` makes the index the target's tree,
//     discarding unmerged entries, and `update-index --index-info` puts the
//     listed entries back at stage 0 (droppedIndexInfo). -i keeps the
//     read-tree from checking the worktree, which it never writes, so a
//     changed skip-worktree file cannot stop it. A path the target has is
//     then an index entry the forced checkout rewrites or, outside the
//     scope, removes, even where the turn left an untracked file in its
//     place; and a path the target lacks is one it deletes, as a plain
//     forced checkout from the previous index does, ignored or not. Left
//     out of the index, an added path's untracked file would be kept as its
//     content, a deleted path that the target's .gitignore matches would
//     stay on disk, and an unmerged entry would make the scope's set fail
//     on every attempt. Last, the sparse state the runtime may have changed
//     since the boot, and every skip-worktree bit, are reset: a forced
//     checkout never rewrites an entry carrying the bit, nor does clean
//     remove its file. An unscoped session runs `sparse-checkout disable`,
//     which clears every bit. A scoped one clears the bit of every entry
//     whose file is present and removes a directory a turn made where the
//     index has a file (prepareScopedEntries), then runs `sparse-checkout
//     set` with its own patterns, which recomputes every other bit without
//     ever writing an out-of-scope path (§14.1). Here set may leave a
//     changed file, or an untracked one in the way, and says so: the forced
//     checkout discards them, and step 7 fails the checkout if it did not.
//  6. `checkout --force --detach <target> --`, then `clean -ffd`: every
//     tracked change, staged or not, is discarded, and every untracked
//     file that is not ignored is removed, nested repositories included.
//     Ignored files are kept, so what setup.sh installed survives.
//  7. A scoped session's patterns are set again, and a path git leaves on
//     disk despite them fails the checkout: the worktree is then not the
//     target's scoped tree (§14.1).
//  8. `rev-parse HEAD` gives HeadSHA, which must be the target.
//
// It is never a caller's job to know the ref is fresh: the fetch is the
// first step every time. A review session is read-only and never pushes
// (technical plan §30.4), so discarding a worktree's changes here loses
// nothing a turn could deliver (§3.4).
func CheckoutPullRef(
	ctx context.Context,
	sup *supervisor.Supervisor,
	layout gitdir.Layout,
	rt gitdir.Runtime,
	repo sessionconfig.SessionConfigReposElem,
	ref, wantSHA string,
	pathScope []string,
	fetchTimeout, stepTimeout, stopGrace time.Duration,
) PullCheckoutResult {
	if err := validatePullCheckout(repo, ref, wantSHA, pathScope); err != nil {
		return PullCheckoutResult{Outcome: PullCheckoutFailed, Err: err}
	}
	if err := checkSameWorkspace(layout, rt); err != nil {
		return PullCheckoutResult{Outcome: PullCheckoutFailed, Err: err}
	}
	credHelperArg, err := CredHelperGitArg()
	if err != nil {
		return PullCheckoutResult{Outcome: PullCheckoutFailed, Err: fmt.Errorf("gitclone: determine credential helper: %w", err)}
	}
	workTree := workTreeOf(rt, repo.Name)
	store := layout.Store(repo.Name)
	if !gitdir.StoreBuilt(store) {
		if err := buildStore(ctx, sup, layout, rt, repo, fetchTimeout, stepTimeout, stopGrace); err != nil {
			return PullCheckoutResult{Outcome: PullCheckoutFailed, Err: err}
		}
	}

	fetchArgs := append(CredHelperArgs(credHelperArg), "fetch", "origin", "--no-tags", "--", "+"+ref+":"+PullHeadLocalRef)
	if _, err := storeGitStep(ctx, sup, store, fetchArgs, fetchTimeout, stopGrace); err != nil {
		return PullCheckoutResult{Outcome: PullCheckoutFetchFailed, Err: fmt.Errorf("gitclone: fetch %s for %s: %w", ref, repo.Name, err)}
	}
	if err := publish(ctx, sup, store, rt, workTree, []string{"+" + PullHeadLocalRef + ":" + PullHeadLocalRef}, fetchTimeout, stopGrace); err != nil {
		return PullCheckoutResult{Outcome: PullCheckoutFetchFailed, Err: fmt.Errorf("gitclone: fetch %s for %s: %w", ref, repo.Name, err)}
	}

	refSHA, found, err := resolveCommit(ctx, sup, rt, workTree, PullHeadLocalRef, stepTimeout, stopGrace)
	if err != nil {
		return PullCheckoutResult{Outcome: PullCheckoutFailed, Err: fmt.Errorf("gitclone: read %s for %s: %w", ref, repo.Name, err)}
	}
	if !found {
		return PullCheckoutResult{Outcome: PullCheckoutFailed, Err: fmt.Errorf("gitclone: %s for %s was fetched but names no commit", ref, repo.Name)}
	}
	result := PullCheckoutResult{RefSHA: refSHA}

	target := refSHA
	if wantSHA != "" {
		target = wantSHA
		if _, found, err := resolveCommit(ctx, sup, rt, workTree, target, stepTimeout, stopGrace); err != nil {
			result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: look up %s in %s: %w", target, repo.Name, err)
			return result
		} else if !found {
			result.Outcome = PullCheckoutSHAAbsent
			result.Err = fmt.Errorf("gitclone: commit %s is not in %s; %s is at %s", target, repo.Name, ref, refSHA)
			return result
		}
	}

	if err := clearInterruptedOperation(rt.WorkspaceDir, repo.Name); err != nil {
		result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: clear the operation a turn left in progress in %s: %w", repo.Name, err)
		return result
	}
	if err := resetIndexToTarget(ctx, sup, rt, workTree, target, stepTimeout, stopGrace); err != nil {
		result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: reset the index of %s to %s: %w", repo.Name, target, err)
		return result
	}

	scoped := len(pathScope) > 0
	if scoped {
		err = prepareScopedEntries(ctx, sup, rt, repo.Name, stepTimeout, stopGrace)
		if err == nil {
			// What set leaves on disk here -- a changed out-of-scope file,
			// an untracked file in the way -- the forced checkout discards,
			// and the check after it fails the checkout on anything left.
			_, err = sparseCheckoutSet(ctx, sup, rt, workTree, pathScope, stepTimeout, stopGrace)
		}
	} else {
		err = disableSparseCheckout(ctx, sup, rt, workTree, stepTimeout, stopGrace)
	}
	if err != nil {
		result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: reset the sparse state of %s: %w", repo.Name, err)
		return result
	}

	if _, err := localGitStep(ctx, sup, rt, workTree, []string{"checkout", "--quiet", "--force", "--detach", target, "--"}, stepTimeout, stopGrace); err != nil {
		result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: check out %s in %s: %w", target, repo.Name, err)
		return result
	}
	if _, err := localGitStep(ctx, sup, rt, workTree, []string{"clean", "-ffd", "--quiet"}, stepTimeout, stopGrace); err != nil {
		result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: clean %s: %w", repo.Name, err)
		return result
	}
	if scoped {
		left, err := sparseCheckoutSet(ctx, sup, rt, workTree, pathScope, stepTimeout, stopGrace)
		if err != nil {
			result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: check the path scope of %s: %w", repo.Name, err)
			return result
		}
		if left != "" {
			result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: %s is not %s's scoped tree: git left paths on disk despite the path scope: %s", repo.Name, target, left)
			return result
		}
	}

	headSHA, err := localGitStep(ctx, sup, rt, workTree, []string{"rev-parse", "HEAD"}, stepTimeout, stopGrace)
	if err != nil {
		result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: read HEAD of %s: %w", repo.Name, err)
		return result
	}
	if headSHA != target {
		result.Outcome, result.Err = PullCheckoutFailed, fmt.Errorf("gitclone: %s holds %s after checking out %s", repo.Name, headSHA, target)
		return result
	}

	result.Outcome, result.HeadSHA = PullCheckoutCheckedOut, headSHA
	return result
}

// buildStore builds and seeds repo's private store for a checkout whose
// boot left none (OpenStore), every process of it under one deadline,
// timeout: one step of the checkout (PullCheckoutStoreBuildSteps), however
// many local commands the build runs. A seed cut short leaves the store
// built and empty, which the fetch then fills.
func buildStore(ctx context.Context, sup *supervisor.Supervisor, layout gitdir.Layout, rt gitdir.Runtime, repo sessionconfig.SessionConfigReposElem, timeout, stepTimeout, stopGrace time.Duration) error {
	buildCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := OpenStore(buildCtx, sup, layout, rt, repo, timeout, stepTimeout, stopGrace); err != nil {
		if ctx.Err() == nil && errors.Is(buildCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("gitclone: building the private repository for %s did not complete within %s: %w", repo.Name, timeout, err)
		}
		return err
	}
	return nil
}

// resetIndexToTarget makes repo's index the union of target's tree and
// every entry the index had that target lacks, each at stage 0 (step 5 of
// CheckoutPullRef): `diff-index --cached` lists those entries while the
// index still has them, `read-tree --reset -i <target>` makes the index
// target's tree, discarding every unmerged entry, and `update-index -z
// --index-info` writes the listed entries back, through its stdin, so
// their number is not bounded by an argv. It runs only when there is an
// entry to write. An entry that collides with one of target's paths (a
// file where target has a directory, or the reverse) replaces it, as it
// stood in the previous index.
func resetIndexToTarget(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree, target string, timeout, stopGrace time.Duration) error {
	listed, err := localGitStepRaw(ctx, sup, rt, workTree, []string{"diff-index", "--cached", "-z", "--no-renames", "--diff-filter=AU", target, "--"}, nil, timeout, stopGrace)
	if err != nil {
		return err
	}
	info, err := droppedIndexInfo(listed)
	if err != nil {
		return fmt.Errorf("read what the index tracks and %s lacks: %w", target, err)
	}
	if _, err := localGitStep(ctx, sup, rt, workTree, []string{"read-tree", "--reset", "-i", target}, timeout, stopGrace); err != nil {
		return err
	}
	if len(info) == 0 {
		return nil
	}
	_, err = localGitStepRaw(ctx, sup, rt, workTree, []string{"update-index", "-z", "--index-info"}, info, timeout, stopGrace)
	return err
}

// emptyBlobSHA1 is the object name of the empty blob in a SHA-1
// repository. A SHA-256 repository is not supported: its target sha would
// fail reposource.ValidateCommitSHA before any git runs.
const emptyBlobSHA1 = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"

// droppedIndexInfo turns the -z output of `diff-index --cached --no-renames
// --diff-filter=AU <target>` into the `update-index -z --index-info` input
// that puts each listed entry back at stage 0:
//
//   - An entry the index has and target lacks (A) keeps its own mode and
//     object.
//   - An unmerged path target lacks (U, with no mode on target's side) has
//     no single object; it is written with the empty blob's name. The
//     forced checkout only deletes it, and never reads that object.
//   - An unmerged path target has is left out: read-tree has put target's
//     entry there.
//
// A path that is not local to the worktree, or that has a .git component,
// is left out too: git never writes either, and update-index refuses both.
// Anything else that is not diff-index's raw shape is an error.
func droppedIndexInfo(listed string) ([]byte, error) {
	var info bytes.Buffer
	fields := strings.Split(listed, "\x00")
	if n := len(fields); n > 0 && fields[n-1] == "" {
		fields = fields[:n-1]
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("unexpected diff-index output: %d fields", len(fields))
	}
	for i := 0; i < len(fields); i += 2 {
		meta, path := fields[i], fields[i+1]
		parts := strings.Fields(strings.TrimPrefix(meta, ":"))
		if !strings.HasPrefix(meta, ":") || len(parts) != 5 {
			return nil, fmt.Errorf("unexpected diff-index record %q", meta)
		}
		targetMode, mode, object, status := parts[0], parts[1], parts[3], parts[4]
		if !filepath.IsLocal(path) || hasDotGitComponent(path) {
			continue
		}
		switch {
		case status == "A":
		case status == "U" && targetMode == "000000":
			mode, object = "100644", emptyBlobSHA1
		default:
			continue
		}
		fmt.Fprintf(&info, "%s %s\t%s\x00", mode, object, path)
	}
	return info.Bytes(), nil
}

// hasDotGitComponent reports whether a slash-separated path has a
// component that names a .git directory, in any case.
func hasDotGitComponent(path string) bool {
	for _, component := range strings.Split(path, "/") {
		if strings.EqualFold(component, ".git") {
			return true
		}
	}
	return false
}

// interruptedOperationState is every entry under a worktree's .git that
// records an operation git started there and did not finish: a merge, a
// cherry-pick or revert of one commit or of a sequence, a rebase of either
// backend or an am, and a bisect. git's status reads them to say the
// operation is in progress, and its --continue, --abort and `bisect reset`
// act on them.
var interruptedOperationState = []string{
	"MERGE_HEAD", "MERGE_MSG", "MERGE_MODE", "MERGE_RR", "AUTO_MERGE", "SQUASH_MSG",
	"CHERRY_PICK_HEAD", "REVERT_HEAD", "sequencer",
	"REBASE_HEAD", "rebase-merge", "rebase-apply",
	"BISECT_START", "BISECT_LOG", "BISECT_TERMS", "BISECT_EXPECTED_REV", "BISECT_ANCESTORS_OK",
	"BISECT_NAMES", "BISECT_RUN", "BISECT_FIRST_PARENT", "BISECT_HEAD",
}

// clearInterruptedOperation removes every interruptedOperationState entry
// from the .git of repoName's worktree under workspaceDir; git itself
// offers no command that forgets them all without acting on them. The
// worktree and its .git are reached through
// openRealDir, from an os.Root opened at the workspace directory, which the
// session config names: a symlink the runtime made of either is never
// followed, to another repo of the workspace or out of it, and makes the
// clear fail.
func clearInterruptedOperation(workspaceDir, repoName string) error {
	root, err := os.OpenRoot(workspaceDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	gitDir, err := openRealDir(root, repoName, ".git")
	if err != nil {
		return err
	}
	if gitDir == nil {
		return fmt.Errorf("%s/.git is not a directory reached without a symlink", repoName)
	}
	defer func() { _ = gitDir.Close() }()
	for _, name := range interruptedOperationState {
		if err := gitDir.RemoveAll(name); err != nil {
			return err
		}
	}
	return nil
}

// openRealDir opens, as an os.Root, the directory components names under
// root, one component at a time, each from its parent's own Root. It
// returns nil, and no error, when one of them is absent, a symlink or not a
// directory: git never follows a symlink in a path's leading directories
// (it replaces the symlink instead), and neither does anything that removes
// a path here. A component swapped for a symlink between its Lstat and its
// open is still resolved only inside its parent.
func openRealDir(root *os.Root, components ...string) (*os.Root, error) {
	cur, owned := root, false
	release := func() {
		if owned {
			_ = cur.Close()
		}
	}
	for _, component := range components {
		if component == "" || component == "." {
			continue
		}
		info, err := cur.Lstat(component)
		if errors.Is(err, fs.ErrNotExist) {
			release()
			return nil, nil
		}
		if err != nil {
			release()
			return nil, err
		}
		if !info.IsDir() {
			release()
			return nil, nil
		}
		next, err := cur.OpenRoot(component)
		release()
		if err != nil {
			return nil, err
		}
		cur, owned = next, true
	}
	if !owned {
		return nil, errors.New("no directory named")
	}
	return cur, nil
}

// removeTurnsDirectory removes the directory at path, an index entry's path
// in repoName's worktree, when it is a real directory reached through real
// directories only (openRealDir). A path below a symlink is left to the
// forced checkout, which replaces the symlink as git does.
func removeTurnsDirectory(root *os.Root, repoName, path string) error {
	components := []string{repoName}
	if dir := filepath.Dir(path); dir != "." {
		components = append(components, strings.Split(filepath.ToSlash(dir), "/")...)
	}
	parent, err := openRealDir(root, components...)
	if err != nil || parent == nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	base := filepath.Base(path)
	info, err := parent.Lstat(base)
	if err != nil || !info.IsDir() {
		return nil
	}
	return parent.RemoveAll(base)
}

// prepareScopedEntries readies a scoped session's index and worktree for
// the forced checkout, entry by entry, from one `ls-files -s -v -z`:
//
//   - A directory a turn made where the index has a file or a symlink is
//     removed (removeTurnsDirectory). The forced checkout replaces such a
//     directory with the entry only where it writes the entry, never where
//     the scope leaves the path out; clean leaves it, and sparse-checkout
//     set reports it as left on disk, so out of the scope it would fail
//     every later checkout. A directory reached through a symlink in the
//     path's leading directories is not that path's, and is left alone,
//     as git leaves it. A submodule's directory is a directory in the index
//     too, and is left alone; so a directory a turn fills at the path of a
//     submodule outside the scope still fails each scoped checkout until it
//     is removed (no review session is scoped today).
//   - The skip-worktree bit of every entry whose file is present is
//     cleared -- an entry a previous turn marked with `update-index
//     --skip-worktree` and wrote, in scope or not. Only those: every other
//     bit is the scoped session's own, and `sparse-checkout set`
//     recomputes it. git clears such a bit itself when it reads the index
//     with sparse-checkout on in the repository's config; but the runtime
//     may have turned it off since, and a git older than that rule never
//     clears it. Left set on a present file the target
//     does not change, the bit would keep the file through the forced
//     checkout as it is; cleared, the file is an ordinary change the
//     forced checkout discards, rewriting it in scope and removing it out
//     of scope.
//
// Every path is looked up, and a directory removed, through an os.Root
// opened at the workspace directory, as clearInterruptedOperation's
// removals are. An index path that is not local to the worktree is
// refused: git never writes one, so the index was written by hand.
func prepareScopedEntries(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, name string, timeout, stopGrace time.Duration) error {
	workTree := workTreeOf(rt, name)
	out, err := localGitStep(ctx, sup, rt, workTree, []string{"ls-files", "-s", "-v", "-z"}, timeout, stopGrace)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(rt.WorkspaceDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	var present []string
	for _, entry := range strings.Split(out, "\x00") {
		// "<tag> <mode> <object> <stage>\t<path>"
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 4 {
			return fmt.Errorf("unexpected index entry %q", entry)
		}
		if !filepath.IsLocal(path) {
			return fmt.Errorf("index entry %q is not a path inside the worktree", path)
		}
		inWorkspace := filepath.Join(name, path)
		info, err := root.Lstat(inWorkspace)
		if err != nil {
			continue
		}
		if info.IsDir() && fields[1] != gitlinkMode {
			if err := removeTurnsDirectory(root, name, path); err != nil {
				return fmt.Errorf("remove the directory at %s, a file in the index: %w", path, err)
			}
			continue
		}
		if fields[0] == "S" || fields[0] == "s" {
			present = append(present, path)
		}
	}
	if len(present) == 0 {
		return nil
	}
	_, err = localGitStep(ctx, sup, rt, workTree, append([]string{"update-index", "--no-skip-worktree", "--"}, present...), timeout, stopGrace)
	return err
}

// gitlinkMode is the index mode of a submodule's commit.
const gitlinkMode = "160000"

// validatePullCheckout runs every check CheckoutPullRef makes before it
// spawns anything: the repo name and url (validateRepoSpec), the ref
// (reposource.ValidatePullHeadRef), the commit asked for when there is one
// (reposource.ValidateCommitSHA), and the path scope.
func validatePullCheckout(repo sessionconfig.SessionConfigReposElem, ref, wantSHA string, pathScope []string) error {
	if err := validateRepoSpec(repo); err != nil {
		return err
	}
	if err := reposource.ValidatePullHeadRef(ref); err != nil {
		return fmt.Errorf("gitclone: invalid pull request ref: %w", err)
	}
	if wantSHA != "" {
		if err := reposource.ValidateCommitSHA(wantSHA); err != nil {
			return fmt.Errorf("gitclone: invalid commit: %w", err)
		}
	}
	if err := environment.ValidatePathScope(pathScope); err != nil {
		return fmt.Errorf("gitclone: invalid path scope: %w", err)
	}
	return nil
}

// resolveCommit runs `git rev-parse --verify --quiet <rev>^{commit}`: the
// commit rev names and true when there is one, "" and false when there is
// none (exit 1), and an error for anything else. The ^{commit} peel makes
// git read the object, so a full sha absent from the repository is not
// echoed back as if it were there.
func resolveCommit(ctx context.Context, sup *supervisor.Supervisor, rt gitdir.Runtime, workTree, rev string, timeout, stopGrace time.Duration) (string, bool, error) {
	stdout, _, exitCode, err := localGitRun(ctx, sup, rt, workTree, []string{"rev-parse", "--verify", "--quiet", rev + "^{commit}"}, nil, timeout, stopGrace)
	if err != nil {
		return "", false, err
	}
	switch exitCode {
	case 0:
		return strings.TrimSpace(stdout), true, nil
	case 1:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("git rev-parse --verify: exited %d", exitCode)
	}
}
