package gitclone_test

import (
	"context"
	"encoding/hex"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/gitstate"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// storeRig is a warm boot's repo1: a work tree cloned from an origin
// served over https, whose remote is that origin, and the layout and
// runtime a boot uses (the runtime is this process's own uid).
type storeRig struct {
	origin string
	url    string
	wt     string
	layout gitdir.Layout
	rt     gitdir.Runtime
}

func newStoreRig(t *testing.T) storeRig {
	t.Helper()
	origin := newLocalOrigin(t)
	url := newLocalOriginServer(t, origin)
	workspace := t.TempDir()
	wt := filepath.Join(workspace, "repo1")
	runGit(t, workspace, "clone", "-q", origin, wt)
	runGit(t, wt, "remote", "set-url", "origin", url)
	runGit(t, wt, "config", "user.email", "test@example.com")
	runGit(t, wt, "config", "user.name", "Test")
	layout := gitdir.Layout{Root: t.TempDir(), WorkspaceDir: workspace}
	return storeRig{origin: origin, url: url, wt: wt, layout: layout, rt: selfRuntime(workspace)}
}

// boot runs a warm boot of repo1 on branch (nil: the session's own), its
// origin url, and returns its one result and the degraded flag of its
// fetch timing.
func (r storeRig) boot(t *testing.T, url string, branch *string) (gitclone.SyncResult, bool) {
	t.Helper()
	degraded := false
	repos := []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: url, Branch: branch}}
	results, _ := gitclone.SyncAll(context.Background(), supervisor.New(), r.layout, r.rt, repos, nil, "store",
		testCloneTimeout, testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {},
		func(_ string, _ float64, d bool) { degraded = d }, noopGitCheckoutTiming)
	if len(results) != 1 {
		t.Fatalf("SyncAll() = %+v, want one result", results)
	}
	return results[0], degraded
}

// store runs git on repo1's private store and returns its trimmed output,
// "" when git fails.
func (r storeRig) store(t *testing.T, args ...string) string {
	t.Helper()
	return strings.TrimSpace(gitOutputAllowFailure(t, r.layout.Store("repo1").GitDir, args...))
}

// runtime runs git in repo1's work tree and returns its trimmed output,
// "" when git fails.
func (r storeRig) runtime(t *testing.T, args ...string) string {
	t.Helper()
	return strings.TrimSpace(gitOutputAllowFailure(t, r.wt, args...))
}

// originCommit commits file on origin's checked-out branch and returns
// the commit.
func originCommit(t *testing.T, origin, file, content string) string {
	t.Helper()
	writeWorktreeFile(t, origin, file, content)
	runGit(t, origin, "add", "--", file)
	runGit(t, origin, "commit", "-q", "-m", "commit "+file)
	return strings.TrimSpace(gitOutput(t, origin, "rev-parse", "HEAD"))
}

// TestSyncAll_FetchesThroughTheStoreAndPublishes: a warm boot fetches
// origin into the repo's private store, at <git-dir root>/<name>,
// and publishes what it fetched into the runtime's tree; nothing of the
// store's own namespace reaches the tree, and no tag either: the boot's
// fetch of one branch follows none, as it never did.
func TestSyncAll_FetchesThroughTheStoreAndPublishes(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	tip := originCommit(t, r.origin, "b.txt", "two\n")
	runGit(t, r.origin, "tag", "-a", "-m", "release", "v1", tip)

	result, _ := r.boot(t, r.url, strPtr("main"))

	if result.Err != nil || result.State != gitstate.StateReady {
		t.Fatalf("the boot = state %q, error %v, want ready", result.State, result.Err)
	}
	if _, err := os.Stat(filepath.Join(r.layout.Root, "repo1", "objects")); err != nil {
		t.Fatalf("no store at <git-dir root>/repo1: %v", err)
	}
	if got := r.store(t, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Errorf("store origin/main = %q, want origin's %s", got, tip)
	}
	if got := r.runtime(t, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Errorf("runtime origin/main = %q, want the published %s", got, tip)
	}
	if got := r.runtime(t, "for-each-ref", "refs/tags/"); got != "" {
		t.Errorf("runtime refs/tags/ = %q, want none: the boot's fetch follows no tag", got)
	}
	if got := r.runtime(t, "for-each-ref", "refs/narvi/"); got != "" {
		t.Errorf("runtime refs/narvi/ = %q, want none of the store's own refs", got)
	}
}

// TestSyncAll_SeedsAnAbsentStoreFromTheRuntimeTree: a store a warm boot
// finds absent is first filled from the runtime's tree, so the network
// fetch then brings only what the tree lacks: the one new commit, its
// tree and its blob. The trace's pack headers count what each receive
// took in; the last one is the network fetch's.
func TestSyncAll_SeedsAnAbsentStoreFromTheRuntimeTree(t *testing.T) {
	r := newStoreRig(t)
	for i := range 3 {
		originCommit(t, r.origin, "history.txt", strings.Repeat("line\n", i+1))
	}
	runGit(t, r.wt, "fetch", "-q", r.origin, "+refs/heads/main:refs/remotes/origin/main")
	tip := originCommit(t, r.origin, "b.txt", "two\n")
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE", trace)

	result, _ := r.boot(t, r.url, strPtr("main"))

	if result.Err != nil {
		t.Fatalf("the boot = %v, want success", result.Err)
	}
	if got := r.store(t, "rev-parse", "refs/narvi/seed/origin/main"); got == "" {
		t.Errorf("the store holds no refs/narvi/seed/origin/main, want the runtime's copy of origin seeded")
	}
	if got := r.store(t, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Fatalf("store origin/main = %q, want %s", got, tip)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("read the trace: %v", err)
	}
	headers := regexp.MustCompile(`--pack_header=2,(\d+)`).FindAllStringSubmatch(string(data), -1)
	if len(headers) < 2 {
		t.Fatalf("the trace holds %d pack headers, want the seed's and the fetch's:\n%s", len(headers), data)
	}
	if got, _ := strconv.Atoi(headers[len(headers)-1][1]); got != 3 {
		t.Errorf("the network fetch took in %d objects, want 3: only the new commit, its tree and its blob", got)
	}
}

// TestSyncAll_SeedsAHistoryHoldingALegacyObject: origin's history holds a
// commit whose tree pads a mode with a zero, as an early git wrote it. The
// seed takes it all the same, so the network fetch again brings only the
// one new commit, its tree and its blob, not the whole history.
func TestSyncAll_SeedsAHistoryHoldingALegacyObject(t *testing.T) {
	r := newStoreRig(t)
	base := strings.TrimSpace(gitOutput(t, r.origin, "rev-parse", "HEAD"))
	baseTree := strings.TrimSpace(gitOutput(t, r.origin, "rev-parse", "HEAD^{tree}"))
	rawTree, err := hex.DecodeString(baseTree)
	if err != nil {
		t.Fatalf("decode %q: %v", baseTree, err)
	}
	// The base tree's own entries, then one more, padded: base's tree again,
	// under a name that sorts after every entry of it.
	scratch := t.TempDir()
	writeWorktreeFile(t, scratch, "tree", gitOutput(t, r.origin, "cat-file", "tree", baseTree)+"040000 zz-old\x00"+string(rawTree))
	legacyTree := strings.TrimSpace(gitOutput(t, r.origin, "hash-object", "-t", "tree", "--literally", "-w", filepath.Join(scratch, "tree")))
	legacy := strings.TrimSpace(gitOutput(t, r.origin, "commit-tree", legacyTree, "-p", base, "-m", "an early git's tree"))
	runGit(t, r.origin, "update-ref", "refs/heads/main", legacy)
	runGit(t, r.wt, "fetch", "-q", r.origin, "+refs/heads/main:refs/remotes/origin/main")
	tip := originCommit(t, r.origin, "b.txt", "two\n")
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE", trace)

	result, _ := r.boot(t, r.url, strPtr("main"))

	if result.Err != nil {
		t.Fatalf("the boot = %v, want success", result.Err)
	}
	if got := r.store(t, "rev-parse", "refs/narvi/seed/origin/main"); got != legacy {
		t.Errorf("store refs/narvi/seed/origin/main = %q, want the runtime's %s seeded", got, legacy)
	}
	if got := r.store(t, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Fatalf("store origin/main = %q, want %s", got, tip)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("read the trace: %v", err)
	}
	headers := regexp.MustCompile(`--pack_header=2,(\d+)`).FindAllStringSubmatch(string(data), -1)
	if len(headers) == 0 {
		t.Fatalf("the trace holds no pack header:\n%s", data)
	}
	if got, _ := strconv.Atoi(headers[len(headers)-1][1]); got != 3 {
		t.Errorf("the network fetch took in %d objects, want 3: only the new commit, its tree and its blob", got)
	}
}

// TestSyncAll_ReusesAPersistedStore: a store that holds refs is kept as
// it is, never seeded again: a branch the runtime made after it was
// filled never reaches it.
func TestSyncAll_ReusesAPersistedStore(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	if result, _ := r.boot(t, r.url, strPtr("main")); result.Err != nil {
		t.Fatalf("the first boot = %v", result.Err)
	}
	seeded := r.store(t, "rev-parse", "refs/narvi/seed/heads/main")
	runGit(t, r.wt, "checkout", "-q", "-b", "later")
	writeWorktreeFile(t, r.wt, "later.txt", "later\n")
	runGit(t, r.wt, "add", "later.txt")
	runGit(t, r.wt, "commit", "-q", "-m", "later")
	runGit(t, r.wt, "checkout", "-q", "main")

	if result, _ := r.boot(t, r.url, strPtr("main")); result.Err != nil {
		t.Fatalf("the second boot = %v", result.Err)
	}

	if seeded == "" {
		t.Fatalf("the first boot seeded nothing, so this test proves nothing")
	}
	if got := r.store(t, "rev-parse", "--verify", "--quiet", "refs/narvi/seed/heads/later"); got != "" {
		t.Errorf("store refs/narvi/seed/heads/later = %q, want none: a persisted store is not seeded again", got)
	}
}

// TestSyncAll_SeedFailureFallsBackToAFullFetch: a seed the store refuses
// (a malformed object in the runtime's tree) is logged and skipped; the
// network fetch fills the store whole, and the boot succeeds.
func TestSyncAll_SeedFailureFallsBackToAFullFetch(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	tree := strings.TrimSpace(gitOutput(t, r.wt, "rev-parse", "HEAD^{tree}"))
	commit := filepath.Join(t.TempDir(), "commit")
	writeWorktreeFile(t, filepath.Dir(commit), filepath.Base(commit), "tree "+tree+"\ncommitter Nobody <nobody@example.invalid> 0 +0000\n\na commit with no author\n")
	bad := strings.TrimSpace(gitOutput(t, r.wt, "hash-object", "-t", "commit", "--literally", "-w", commit))
	runGit(t, r.wt, "update-ref", "refs/heads/bad", bad)
	tip := originCommit(t, r.origin, "b.txt", "two\n")

	result, _ := r.boot(t, r.url, strPtr("main"))

	if result.Err != nil || result.State != gitstate.StateReady {
		t.Fatalf("the boot = state %q, error %v, want ready", result.State, result.Err)
	}
	if got := r.store(t, "for-each-ref", "refs/narvi/seed/"); got != "" {
		t.Errorf("store refs/narvi/seed/ = %q, want none: the seed was refused", got)
	}
	if got := r.runtime(t, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Errorf("runtime origin/main = %q, want %s, fetched whole and published", got, tip)
	}
}

// TestSyncAll_SeedRefsNeverBecomeOriginRefs: what the runtime's tree calls
// origin's branches is seeded under refs/narvi/seed/origin/, never into
// the store's refs/remotes/origin/, which hold only what a network fetch
// wrote: with origin unreachable, the store has none.
func TestSyncAll_SeedRefsNeverBecomeOriginRefs(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	writeWorktreeFile(t, r.wt, "forged.txt", "not origin's\n")
	runGit(t, r.wt, "add", "forged.txt")
	runGit(t, r.wt, "commit", "-q", "-m", "not origin's")
	forged := strings.TrimSpace(gitOutput(t, r.wt, "rev-parse", "HEAD"))
	runGit(t, r.wt, "update-ref", "refs/remotes/origin/main", forged)

	r.boot(t, unreachableOrigin, strPtr("main"))

	if got := r.store(t, "for-each-ref", "refs/remotes/origin/"); got != "" {
		t.Errorf("store refs/remotes/origin/ = %q, want none: no network fetch succeeded", got)
	}
	if got := r.store(t, "rev-parse", "refs/narvi/seed/origin/main"); got != forged {
		t.Errorf("store refs/narvi/seed/origin/main = %q, want the runtime's %s", got, forged)
	}
}

// TestSyncAll_OriginForcePushed_RuntimeFollows: a branch origin rewrote
// moves in the runtime's tree too: the publish is forced, as a fetch of
// origin is.
func TestSyncAll_OriginForcePushed_RuntimeFollows(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	runGit(t, r.origin, "commit", "-q", "--amend", "-m", "rewritten")
	rewritten := strings.TrimSpace(gitOutput(t, r.origin, "rev-parse", "HEAD"))

	result, _ := r.boot(t, r.url, strPtr("main"))

	if result.Err != nil {
		t.Fatalf("the boot = %v, want success", result.Err)
	}
	if got := r.runtime(t, "rev-parse", "refs/remotes/origin/main"); got != rewritten {
		t.Errorf("runtime origin/main = %q, want origin's rewritten %s", got, rewritten)
	}
}

// TestSyncAll_RuntimeFetchHeadUntouched: a publish writes no FETCH_HEAD in
// the runtime's tree, as the boot fetch never did.
func TestSyncAll_RuntimeFetchHeadUntouched(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	fetchHead := filepath.Join(r.wt, ".git", "FETCH_HEAD")
	if err := os.WriteFile(fetchHead, []byte("the runtime's own\n"), 0o644); err != nil {
		t.Fatalf("write FETCH_HEAD: %v", err)
	}
	tip := originCommit(t, r.origin, "b.txt", "two\n")

	result, _ := r.boot(t, r.url, strPtr("main"))

	if result.Err != nil || r.runtime(t, "rev-parse", "refs/remotes/origin/main") != tip {
		t.Fatalf("the boot = %v, origin/main %q, want %s published", result.Err, r.runtime(t, "rev-parse", "refs/remotes/origin/main"), tip)
	}
	if data, err := os.ReadFile(fetchHead); err != nil || string(data) != "the runtime's own\n" {
		t.Errorf("FETCH_HEAD = %q (%v), want the runtime's own, untouched", data, err)
	}
}

// TestSyncAll_FailedPublishIsAFailedFetch: a fetch whose publish fails
// counts as failed: a branch the session names, neither local nor
// published, fails the repo (§19.3's degrade policy), and the fetch
// timing says degraded.
func TestSyncAll_FailedPublishIsAFailedFetch(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	addOriginBranch(t, r.origin, "feature", "feature\n")
	// The ref's lock is held: the runtime's fetch cannot write it.
	lock := filepath.Join(r.wt, ".git", "refs", "remotes", "origin", "feature.lock")
	writeWorktreeFile(t, filepath.Dir(lock), filepath.Base(lock), "")

	result, degraded := r.boot(t, r.url, strPtr("feature"))

	if result.State != gitstate.StateFetchFailed || result.Err == nil {
		t.Errorf("the boot = state %q, error %v, want %q: the publish failed", result.State, result.Err, gitstate.StateFetchFailed)
	}
	if !degraded {
		t.Errorf("the fetch timing said not degraded, want degraded")
	}
	if got := r.store(t, "rev-parse", "refs/remotes/origin/feature"); got == "" {
		t.Errorf("the store holds no origin/feature, want the network fetch to have succeeded")
	}
}

// TestCheckoutPullRef_FetchesIntoTheStoreAndPublishesPullHead: the
// checkout command fetches the ref into the store and publishes
// refs/narvi/pull-head into the runtime's tree, with no FETCH_HEAD there.
func TestCheckoutPullRef_FetchesIntoTheStoreAndPublishesPullHead(t *testing.T) {
	t.Parallel()
	o := newPullRefOrigin(t)
	layout, repo, dir := clonedBase(t, o)

	got := gitclone.CheckoutPullRef(context.Background(), supervisor.New(), layout, runtimeOf(layout), repo, testPullRef, o.s1, nil,
		testFetchStepTimeout, testSyncStepTimeout, testStopGrace)

	if got.Outcome != gitclone.PullCheckoutCheckedOut {
		t.Fatalf("CheckoutPullRef() = %+v, want checked_out", got)
	}
	if ref := strings.TrimSpace(gitOutputAllowFailure(t, layout.Store("widgets").GitDir, "rev-parse", gitclone.PullHeadLocalRef)); ref != o.s1 {
		t.Errorf("store %s = %q, want %s", gitclone.PullHeadLocalRef, ref, o.s1)
	}
	if ref := strings.TrimSpace(gitOutputAllowFailure(t, dir, "rev-parse", gitclone.PullHeadLocalRef)); ref != o.s1 {
		t.Errorf("runtime %s = %q, want the published %s", gitclone.PullHeadLocalRef, ref, o.s1)
	}
	if exists(filepath.Join(dir, ".git", "FETCH_HEAD")) {
		t.Errorf("the runtime's tree has a FETCH_HEAD, want none")
	}
}

// TestCheckoutPullRef_FailedPublishIsAFetchFailure: the ref moved and the
// store fetched it, but the runtime's tree cannot take it (the ref's lock
// is held). The checkout is fetch_failed, the tree left at the previous
// head: a boot's checkout, which has no head of its own to ask for, never
// takes the runtime's stale refs/narvi/pull-head for the ref's tip.
func TestCheckoutPullRef_FailedPublishIsAFetchFailure(t *testing.T) {
	t.Parallel()
	o := newPullRefOrigin(t)
	layout, repo, dir := clonedBase(t, o)
	if got := checkoutPullRef(layout, repo, testPullRef, "", nil); got.Outcome != gitclone.PullCheckoutCheckedOut || got.HeadSHA != o.s1 {
		t.Fatalf("first CheckoutPullRef() = %+v, want checked_out at %s", got, o.s1)
	}
	o.advancePullRef(t, o.s2)
	writeWorktreeFile(t, filepath.Join(dir, ".git", "refs", "narvi"), "pull-head.lock", "")

	got := checkoutPullRef(layout, repo, testPullRef, "", nil)

	if got.Outcome != gitclone.PullCheckoutFetchFailed || got.Err == nil {
		t.Errorf("CheckoutPullRef() = %+v, want fetch_failed: the publish failed", got)
	}
	if got.HeadSHA != "" || got.RefSHA != "" {
		t.Errorf("HeadSHA, RefSHA = %q, %q, want none", got.HeadSHA, got.RefSHA)
	}
	if head := headOf(t, dir); head != o.s1 {
		t.Errorf("worktree HEAD = %s, want it left at %s", head, o.s1)
	}
	if ref := strings.TrimSpace(gitOutputAllowFailure(t, layout.Store("widgets").GitDir, "rev-parse", gitclone.PullHeadLocalRef)); ref != o.s2 {
		t.Errorf("store %s = %q, want %s: the network fetch succeeded", gitclone.PullHeadLocalRef, ref, o.s2)
	}
}

// TestCheckoutPullRef_BuildsAMissingStoreWithinOneBound: a checkout of a
// repo whose boot left no private store builds and seeds it first, and
// checks out. The whole build is one step of the checkout, bounded by the
// fetch's timeout: with each config write slowed to a second, ten of them
// outlast a three-second bound, and the checkout fails at that bound
// rather than after them, the worktree untouched.
func TestCheckoutPullRef_BuildsAMissingStoreWithinOneBound(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("exec.LookPath(git): %v", err)
	}
	tests := []struct {
		name         string
		slowConfig   bool
		fetchTimeout time.Duration
		want         gitclone.PullCheckoutOutcome
	}{
		{name: "built, then checked out", fetchTimeout: testFetchStepTimeout, want: gitclone.PullCheckoutCheckedOut},
		{name: "a build that outlasts the bound", slowConfig: true, fetchTimeout: 3 * time.Second, want: gitclone.PullCheckoutFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := newPullRefOrigin(t)
			layout, repo, dir := clonedBase(t, o)
			store := layout.Store("widgets")
			if err := os.RemoveAll(store.GitDir); err != nil {
				t.Fatalf("remove the store: %v", err)
			}
			before := headOf(t, dir)
			if tc.slowConfig {
				fakeDir := t.TempDir()
				script := "#!/bin/sh\ncase \"$*\" in *config.narvi-new*) sleep 1 ;; esac\nexec \"" + realGit + "\" \"$@\"\n"
				if err := os.WriteFile(filepath.Join(fakeDir, "git"), []byte(script), 0o755); err != nil {
					t.Fatalf("write the slow git: %v", err)
				}
				t.Setenv("PATH", fakeDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			}

			start := time.Now()
			got := gitclone.CheckoutPullRef(context.Background(), supervisor.New(), layout, runtimeOf(layout), repo, testPullRef, o.s1, nil,
				tc.fetchTimeout, testSyncStepTimeout, testStopGrace)
			took := time.Since(start)

			if got.Outcome != tc.want {
				t.Fatalf("CheckoutPullRef() = %+v, want %s", got, tc.want)
			}
			if tc.want == gitclone.PullCheckoutCheckedOut {
				if !gitdir.StoreBuilt(store) {
					t.Errorf("no store at %s after the checkout", store.GitDir)
				}
				if seeded := strings.TrimSpace(gitOutputAllowFailure(t, store.GitDir, "for-each-ref", "refs/narvi/seed/")); seeded == "" {
					t.Errorf("the store holds no refs/narvi/seed/, want it seeded from the runtime's tree")
				}
				return
			}
			if got.Err == nil || !strings.Contains(got.Err.Error(), "did not complete within "+tc.fetchTimeout.String()) {
				t.Errorf("error = %v, want it to name the build's bound, %s", got.Err, tc.fetchTimeout)
			}
			if took > 8*time.Second {
				t.Errorf("the checkout took %s, want it ended near its %s bound, not after every slowed step", took, tc.fetchTimeout)
			}
			if head := headOf(t, dir); head != before {
				t.Errorf("worktree HEAD = %s, want it untouched at %s", head, before)
			}
		})
	}
}

// TestEnsureStore_LegacyAgentGitDirRemovedAtBoot: an image or a snapshot
// taken by an earlier sandbox-agent carries, at the store's own path, the
// git-dir it shared with the runtime, whose objects, refs and logs are
// links into the runtime's .git. A warm boot removes it before any git
// command opens it, builds a store in its place, and leaves the runtime's
// repository whole.
func TestEnsureStore_LegacyAgentGitDirRemovedAtBoot(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	local := originCommit(t, r.wt, "local.txt", "the runtime's own\n")
	store := r.layout.Store("repo1").GitDir
	gitdirtest.NewLayout(t, gitdirtest.Self()).SharedShape(t, r.wt, store)
	var onStore []string
	sup := supervisor.New()
	sup.Observe(func(spec supervisor.Spec) {
		if spec.Dir == store || slices.ContainsFunc(spec.Args, func(arg string) bool { return strings.Contains(arg, store) }) {
			onStore = append(onStore, strings.Join(spec.Args, " "))
		}
	})

	_, err := gitclone.SyncAll(context.Background(), sup, r.layout, r.rt, []sessionconfig.SessionConfigReposElem{{Name: "repo1", Url: r.url}}, nil, "legacy",
		testCloneTimeout, testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {},
		func(string, float64, bool) {}, noopGitCheckoutTiming)

	if err != nil {
		t.Fatalf("the boot = %v, want success", err)
	}
	if len(onStore) == 0 || !strings.HasPrefix(onStore[0], "init ") {
		t.Errorf("git commands on the store's path = %q, want init first: nothing opens the shared git-dir", onStore)
	}
	entries, err := os.ReadDir(store)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			t.Errorf("the store still holds the link %s", entry.Name())
		}
	}
	if got := r.store(t, "rev-parse", "--is-bare-repository"); got != "true" {
		t.Errorf("the store's is-bare-repository = %q, want true", got)
	}
	if got := r.runtime(t, "rev-parse", "refs/heads/main"); got != local {
		t.Errorf("the runtime's main = %q, want its own %s kept", got, local)
	}
	runGit(t, r.wt, "fsck", "--connectivity-only")
}

// TestCleanForImageBuild_LeavesTheStoreIntact: the clean before an image
// is captured discards what setup.sh left in the runtime's tree and
// changes nothing of the repo's store, so a boot from the image fetches
// into it incrementally.
func TestCleanForImageBuild_LeavesTheStoreIntact(t *testing.T) {
	t.Parallel()
	r := newStoreRig(t)
	if result, _ := r.boot(t, r.url, strPtr("main")); result.Err != nil {
		t.Fatalf("the boot = %v, want success", result.Err)
	}
	writeWorktreeFile(t, r.wt, "residue.txt", "setup's\n")
	store := r.layout.Store("repo1")
	before := gitdirtest.Snapshot(t, store.GitDir)

	err := gitclone.CleanForImageBuild(context.Background(), supervisor.New(), r.rt, []string{"repo1"}, filepath.Join(t.TempDir(), "credentials"),
		testSyncStepTimeout, testStopGrace)

	if err != nil {
		t.Fatalf("CleanForImageBuild = %v, want nil", err)
	}
	if _, err := os.Lstat(filepath.Join(r.wt, "residue.txt")); !os.IsNotExist(err) {
		t.Errorf("residue.txt after the clean: %v, want it gone", err)
	}
	if after := gitdirtest.Snapshot(t, store.GitDir); !maps.Equal(before, after) {
		t.Errorf("the clean changed the store:\nbefore %v\nafter  %v", before, after)
	}
	if !gitdir.StoreBuilt(store) {
		t.Errorf("no store at %s after the clean", store.GitDir)
	}
}
