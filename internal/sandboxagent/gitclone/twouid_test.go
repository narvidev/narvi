package gitclone_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/gitstate"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// The TestTwoUID_ and TestPlantedSymlink_ tests in this file need two
// uids (gitdirtest.Require): sandbox-agent is root and the runtime another
// uid, so a write can be told apart by who made it (technical plan
// §30.5). CI runs them as root (make test-two-uids); elsewhere they skip.
// Every one drives a warm boot (SyncAll) or the image-build clean the way
// production does: the runtime's tree handed to it, the boot's re-own
// (boot.ChownWorkspaceForRuntime) as chownRepo, and an origin no fetch
// reaches unless the case needs one, so the boot proceeds on the tree it
// has (§19.3's degrade).

// unreachableOrigin is an https url nothing listens on: the boot's
// ls-remote and fetches fail at once and the boot degrades.
const unreachableOrigin = "https://127.0.0.1:1/repo.git"

// twoUIDBoot is one two-uid test's layout and runtime.
type twoUIDBoot struct {
	l  gitdirtest.Layout
	id gitdirtest.Identity
	rt gitdir.Runtime
}

func newTwoUIDBoot(t *testing.T, id gitdirtest.Identity) twoUIDBoot {
	t.Helper()
	l := gitdirtest.NewLayout(t, id)
	return twoUIDBoot{l: l, id: id, rt: gitdir.Runtime{Credential: id.Credential(), Home: l.Home, WorkspaceDir: l.Workspace}}
}

// chown is the boot's re-own of one repo for the runtime.
func (b twoUIDBoot) chown(dir string) error {
	return boot.ChownWorkspaceForRuntime(dir, b.id.UID, b.id.GID)
}

// tree makes a repository named name in the workspace, as root, with one
// commit of a.txt on main; the caller prepares and plants, then hands it
// to the runtime.
func (b twoUIDBoot) tree(t *testing.T, name string) string {
	t.Helper()
	workTree := filepath.Join(b.l.Workspace, name)
	b.l.Git(t, b.l.Root, "init", "-q", "-b", "main", workTree)
	twoUIDCommit(t, b.l, workTree, "a.txt", "one\n")
	return workTree
}

// sync runs a warm boot of the one repo name, as production does.
func (b twoUIDBoot) sync(t *testing.T, name, url string, branch *string, pathScope []string) gitclone.SyncResult {
	t.Helper()
	repos := []sessionconfig.SessionConfigReposElem{{Name: name, Url: url, Branch: branch}}
	results, err := gitclone.SyncAll(context.Background(), supervisor.New(), gitdir.Layout{Root: b.l.GitDirRoot, WorkspaceDir: b.l.Workspace}, b.rt, b.chown, repos, pathScope, "twouid",
		testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
	if len(results) != 1 {
		t.Fatalf("SyncAll() = %+v, %v, want one result", results, err)
	}
	return results[0]
}

func twoUIDCommit(t *testing.T, l gitdirtest.Layout, workTree, file, content string) string {
	t.Helper()
	path := filepath.Join(workTree, file)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", file, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
	l.Git(t, workTree, "add", "-A")
	l.Git(t, workTree, "commit", "-q", "-m", "commit "+file)
	return l.Git(t, workTree, "rev-parse", "HEAD")
}

func twoUIDWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// readableOutside is a directory of root's the runtime can read but not
// write, outside its tree: an attack target there is one a runtime-uid
// git can read through a plant, so the boot gets as far as the write.
func (b twoUIDBoot) readableOutside(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(b.l.Root, "outside-"+name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod %s: %v", dir, err)
	}
	return dir
}

// copyAndLink copies the file at path to target and replaces path with a
// symlink to it.
func copyAndLink(t *testing.T, path, target string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	twoUIDWrite(t, target, string(data))
	linkTo(t, path, target)
}

// moveAndLink moves the directory at path to target and replaces path
// with a symlink to it.
func moveAndLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, target); err != nil {
		t.Fatalf("move %s to %s: %v", path, target, err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatalf("chmod %s: %v", target, err)
	}
	linkTo(t, path, target)
}

func linkTo(t *testing.T, path, target string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("remove %s: %v", path, err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("symlink %s -> %s: %v", path, target, err)
	}
}

// plantedCase is one symlink the runtime plants under its own .git, aimed
// at a target of root's, and the boot that runs over it.
type plantedCase struct {
	name string
	// prepare readies the tree before the plant, as root: a dirty file,
	// a commit, whatever the boot's steps need to reach the write.
	prepare func(t *testing.T, b twoUIDBoot, workTree string)
	// plant puts the symlink in workTree's .git aimed at a target under
	// outside, and returns the target.
	plant func(t *testing.T, b twoUIDBoot, workTree, outside string) string
	// control runs, as root through the shared agent git-dir (the shape
	// every local command used to run in), the git commands the boot
	// runs; controlWrites says whether
	// they write the target: true for every live attack, false for git's
	// own leaf-ref exception.
	control       [][]string
	controlWrites bool
	branch        *string
	pathScope     []string
}

// runPlantedCase proves the case: the control, root through the shared
// agent git-dir, does to the target what controlWrites says on this
// machine's git; then a warm boot over the same plant, every local step
// as the runtime, leaves the target byte for byte as it was, and root owns
// nothing in the runtime's tree.
func runPlantedCase(t *testing.T, b twoUIDBoot, tc plantedCase) {
	t.Helper()

	controlTree := b.tree(t, "control-"+tc.name)
	if tc.prepare != nil {
		tc.prepare(t, b, controlTree)
	}
	controlTarget := tc.plant(t, b, controlTree, b.readableOutside(t, "control-"+tc.name))
	agentDir := filepath.Join(b.l.GitDirRoot, "agent-"+tc.name)
	b.l.SharedShape(t, controlTree, agentDir)
	gitdirtest.Chown(t, controlTree, b.id)
	before := gitdirtest.Snapshot(t, controlTarget)
	for _, args := range tc.control {
		if out, err := b.l.SharedGit(controlTree, agentDir, args...); err != nil {
			t.Logf("control git %v: %v (%s)", args, err, out)
		}
	}
	if wrote := !maps.Equal(before, gitdirtest.Snapshot(t, controlTarget)); wrote != tc.controlWrites {
		t.Fatalf("control: root git through the shared agent git-dir wrote the target = %v, want %v: the plant is not what this case claims on this git", wrote, tc.controlWrites)
	}

	workTree := b.tree(t, tc.name)
	if tc.prepare != nil {
		tc.prepare(t, b, workTree)
	}
	target := tc.plant(t, b, workTree, b.readableOutside(t, tc.name))
	gitdirtest.Chown(t, workTree, b.id)
	before = gitdirtest.Snapshot(t, target)

	result := b.sync(t, tc.name, unreachableOrigin, tc.branch, tc.pathScope)
	t.Logf("boot over the plant: state %q, error %v", result.State, result.Err)

	if after := gitdirtest.Snapshot(t, target); !maps.Equal(before, after) {
		t.Errorf("the boot wrote the plant's target: %v -> %v", before, after)
	}
	if owned := gitdirtest.RootOwned(t, workTree); len(owned) != 0 {
		t.Errorf("root owns %v under the runtime's tree after the boot", owned)
	}
}

func dirtyA(t *testing.T, _ twoUIDBoot, workTree string) {
	t.Helper()
	twoUIDWrite(t, filepath.Join(workTree, "a.txt"), "a turn's edit\n")
}

// TestPlantedSymlink_Index_LocalStepsWriteNothingOutside: the runtime's
// .git/index planted as a symlink to a file of root's. Every index write
// of a warm boot (status's refresh, stash push, checkout, stash pop) runs
// as the runtime, which cannot write there.
func TestPlantedSymlink_Index_LocalStepsWriteNothingOutside(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))
	runPlantedCase(t, b, plantedCase{
		name:    "index",
		prepare: dirtyA,
		plant: func(t *testing.T, _ twoUIDBoot, workTree, outside string) string {
			target := filepath.Join(outside, "index")
			copyAndLink(t, filepath.Join(workTree, ".git", "index"), target)
			return target
		},
		control:       [][]string{{"stash", "push", "--include-untracked"}},
		controlWrites: true,
	})
}

// TestPlantedSymlink_Info_SparseCheckoutWritesNothingOutside: the
// runtime's .git/info planted as a symlink to a directory of root's. A
// scoped boot's sparse-checkout set writes info/sparse-checkout as the
// runtime.
func TestPlantedSymlink_Info_SparseCheckoutWritesNothingOutside(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))
	runPlantedCase(t, b, plantedCase{
		name: "info",
		plant: func(t *testing.T, _ twoUIDBoot, workTree, outside string) string {
			target := filepath.Join(outside, "info")
			moveAndLink(t, filepath.Join(workTree, ".git", "info"), target)
			return target
		},
		control:       [][]string{{"sparse-checkout", "set", "--no-cone", "--", "/a.txt"}},
		controlWrites: true,
		pathScope:     []string{"/a.txt"},
	})
}

// TestPlantedSymlink_RefsHeads_CheckoutWritesNothingOutside: the
// runtime's .git/refs/heads planted as a symlink to a directory of root's.
// The boot's `checkout -b` of the session branch writes it as the runtime.
// The control row is git's own exception: a symlinked leaf ref is not
// followed even by root, so neither writes its target.
func TestPlantedSymlink_RefsHeads_CheckoutWritesNothingOutside(t *testing.T) {
	id := gitdirtest.Require(t)
	tests := []plantedCase{
		{
			name: "refs-heads",
			plant: func(t *testing.T, _ twoUIDBoot, workTree, outside string) string {
				target := filepath.Join(outside, "heads")
				moveAndLink(t, filepath.Join(workTree, ".git", "refs", "heads"), target)
				return target
			},
			control:       [][]string{{"checkout", "-q", "-b", "t6"}},
			controlWrites: true,
		},
		{
			name: "a-leaf-ref",
			prepare: func(t *testing.T, b twoUIDBoot, workTree string) {
				t.Helper()
				b.l.Git(t, workTree, "checkout", "-q", "-b", "side")
				twoUIDCommit(t, b.l, workTree, "side.txt", "side\n")
				b.l.Git(t, workTree, "checkout", "-q", "main")
			},
			plant: func(t *testing.T, _ twoUIDBoot, workTree, outside string) string {
				target := filepath.Join(outside, "main")
				copyAndLink(t, filepath.Join(workTree, ".git", "refs", "heads", "main"), target)
				return target
			},
			control:       [][]string{{"update-ref", "refs/heads/main", "refs/heads/side"}, {"commit", "-q", "--allow-empty", "-m", "control"}},
			controlWrites: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runPlantedCase(t, newTwoUIDBoot(t, id), tc)
		})
	}
}

// TestPlantedSymlink_LogsFile_CheckoutAppendsNothingOutside: the
// runtime's .git/logs/HEAD planted as a symlink to a file of root's. The
// boot's checkout appends its reflog line as the runtime.
func TestPlantedSymlink_LogsFile_CheckoutAppendsNothingOutside(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))
	runPlantedCase(t, b, plantedCase{
		name: "logs-head",
		plant: func(t *testing.T, _ twoUIDBoot, workTree, outside string) string {
			target := filepath.Join(outside, "HEAD")
			copyAndLink(t, filepath.Join(workTree, ".git", "logs", "HEAD"), target)
			return target
		},
		control:       [][]string{{"checkout", "-q", "-b", "t3"}},
		controlWrites: true,
	})
}

// TestPlantedSymlink_PackedRefs_StashPopWritesNothingOutside: the
// runtime's .git/packed-refs planted as a symlink to a file of root's that
// packs a refs/stash with no reflog. The boot stashes a dirty tree and
// pops it; the pop drops the stash's only entry and deletes refs/stash,
// which rewrites packed-refs -- as the runtime.
func TestPlantedSymlink_PackedRefs_StashPopWritesNothingOutside(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))
	runPlantedCase(t, b, plantedCase{
		name:    "packed-refs",
		prepare: dirtyA,
		plant: func(t *testing.T, b twoUIDBoot, workTree, outside string) string {
			target := filepath.Join(outside, "packed-refs")
			head := b.l.Git(t, workTree, "rev-parse", "HEAD")
			twoUIDWrite(t, target, head+" refs/stash\n")
			linkTo(t, filepath.Join(workTree, ".git", "packed-refs"), target)
			return target
		},
		control:       [][]string{{"stash", "push", "--include-untracked"}, {"stash", "pop", "--index"}},
		controlWrites: true,
	})
}

// commandClassRecords arms, in a repo of b's workspace, the three command
// classes a runtime's own config can name -- a smudge filter, a merge
// driver and core.fsmonitor -- each appending the uid it runs as to a file
// of its own, then runs a warm boot that reaches each one: status
// (core.fsmonitor), the checkout of a branch whose victim.txt differs (the
// filter), and the pop of a stash onto it, a three-way merge of f.txt
// (the merge driver). It returns each class's recorded uids.
func commandClassRecords(t *testing.T, b twoUIDBoot) map[string][]string {
	t.Helper()
	workTree := b.tree(t, "classes")
	records := filepath.Join(b.l.Workspace, "records")
	if err := os.Mkdir(records, 0o755); err != nil {
		t.Fatalf("mkdir records: %v", err)
	}
	record := func(class string) string { return filepath.Join(records, class) }

	twoUIDWrite(t, filepath.Join(workTree, ".gitattributes"), "victim.txt filter=evil\nf.txt merge=evil\n")
	twoUIDWrite(t, filepath.Join(workTree, "victim.txt"), "v1\n")
	twoUIDCommit(t, b.l, workTree, "f.txt", "base\n")
	b.l.Git(t, workTree, "checkout", "-q", "-b", "other")
	twoUIDWrite(t, filepath.Join(workTree, "victim.txt"), "v2\n")
	twoUIDCommit(t, b.l, workTree, "f.txt", "other\n")
	b.l.Git(t, workTree, "checkout", "-q", "main")

	fsmonitor := filepath.Join(b.l.Root, "fsmonitor.sh")
	if err := os.WriteFile(fsmonitor, []byte("#!/bin/sh\nid -u >> '"+record("fsmonitor")+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write fsmonitor hook: %v", err)
	}
	if err := os.Chmod(fsmonitor, 0o755); err != nil {
		t.Fatalf("chmod fsmonitor hook: %v", err)
	}
	b.l.Git(t, workTree, "config", "filter.evil.smudge", "id -u >> '"+record("filter")+"'; cat")
	b.l.Git(t, workTree, "config", "merge.evil.driver", "id -u >> '"+record("merge")+"'; exit 0")
	b.l.Git(t, workTree, "config", "core.fsmonitor", fsmonitor)
	twoUIDWrite(t, filepath.Join(workTree, "f.txt"), "stashed\n")
	gitdirtest.Chown(t, workTree, b.id)
	gitdirtest.Chown(t, records, b.id)

	other := "other"
	result := b.sync(t, "classes", unreachableOrigin, &other, nil)
	if result.Err != nil || result.State != gitstate.StateReady {
		t.Fatalf("the boot = state %q, error %v, want ready", result.State, result.Err)
	}

	recorded := map[string][]string{}
	for _, class := range []string{"filter", "merge", "fsmonitor"} {
		data, err := os.ReadFile(record(class))
		if err != nil {
			t.Fatalf("the %s never ran in the boot (%v), so this test proves nothing about it", class, err)
		}
		recorded[class] = strings.Fields(string(data))
	}
	return recorded
}

// TestLocalGit_RepositoryCommandClassesRunAsTheRuntime: a filter, a merge
// driver and core.fsmonitor the runtime's config names run inside a warm
// boot's steps -- those steps are the runtime's own git now (technical
// plan §30.5) -- and each runs as the runtime's uid, here this process's
// own. The two-uid run of the same boot proves it is never root's.
func TestLocalGit_RepositoryCommandClassesRunAsTheRuntime(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Self())
	want := strconv.FormatUint(uint64(b.id.UID), 10)
	for class, uids := range commandClassRecords(t, b) {
		for _, uid := range uids {
			if uid != want {
				t.Errorf("the %s ran as uid %s, want the runtime's %s", class, uid, want)
			}
		}
	}
}

// TestTwoUID_RuntimeCommandsRunOnlyAsTheRuntime: the same boot with root
// as sandbox-agent and another uid as the runtime -- every filter, merge
// driver and core.fsmonitor run records the runtime's uid, never root's.
func TestTwoUID_RuntimeCommandsRunOnlyAsTheRuntime(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))
	want := strconv.FormatUint(uint64(b.id.UID), 10)
	for class, uids := range commandClassRecords(t, b) {
		for _, uid := range uids {
			if uid != want {
				t.Errorf("the %s ran as uid %s, want only the runtime's %s", class, uid, want)
			}
		}
	}
}

// TestTwoUID_StashResolvesAnIdentityWithAnEmptyHome: the runtime's home
// holds no git config and the repository names no identity; a warm boot of
// a dirty tree still stashes and pops it as the runtime, with git's own
// identity for the runtime's uid, and the edit survives byte for byte.
func TestTwoUID_StashResolvesAnIdentityWithAnEmptyHome(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))
	workTree := b.tree(t, "stash")
	if entries, err := os.ReadDir(b.l.Home); err != nil || len(entries) != 0 {
		t.Fatalf("the runtime's home holds %v (%v), want it empty", entries, err)
	}
	if out, err := b.l.TryGit(workTree, "config", "--local", "--get-regexp", "^user\\."); err == nil {
		t.Fatalf("the repository names an identity (%s), want none", out)
	}
	twoUIDWrite(t, filepath.Join(workTree, "a.txt"), "a turn's edit\n")
	gitdirtest.Chown(t, workTree, b.id)

	result := b.sync(t, "stash", unreachableOrigin, nil, nil)

	if result.Err != nil || result.State != gitstate.StateReady {
		t.Fatalf("the boot = state %q, error %v, want ready: the stash and its pop ran", result.State, result.Err)
	}
	if data, err := os.ReadFile(filepath.Join(workTree, "a.txt")); err != nil || string(data) != "a turn's edit\n" {
		t.Errorf("a.txt = %q (%v), want the turn's edit", data, err)
	}
}

// TestTwoUID_CleanForImageBuild_RemovesRootHookOutput: an image build's
// setup hook ran as root and left a directory of its own, with a file in
// it, in the repo. The image-build clean re-owns the repo first, so the
// runtime's `clean -fdx` removes both, and the image is clean.
func TestTwoUID_CleanForImageBuild_RemovesRootHookOutput(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))
	workTree := b.tree(t, "built")
	gitdirtest.Chown(t, workTree, b.id)
	// The hook's output, as root, after the repo became the runtime's.
	twoUIDWrite(t, filepath.Join(workTree, "node_modules", "pkg", "index.js"), "built\n")

	err := gitclone.CleanForImageBuild(context.Background(), supervisor.New(), b.rt, b.chown, []string{"built"}, filepath.Join(b.l.Root, "credentials"), testSyncStepTimeout, testStopGrace)

	if err != nil {
		t.Fatalf("CleanForImageBuild() = %v, want the hook's output cleaned", err)
	}
	if _, statErr := os.Lstat(filepath.Join(workTree, "node_modules")); statErr == nil {
		t.Errorf("node_modules survived the image-build clean")
	}
}

// TestTwoUID_SyncAll_LeavesNothingRootOwnedAfterTheBootFetch: a warm
// boot's fetch, still root's through the shared agent git-dir, writes the
// objects and refs it brings into the runtime's tree; the boot re-owns the
// tree right after it, so the runtime's own steps write into a tree that
// is wholly theirs (a loose object stashed into a fan-out directory root
// created would fail), and root owns nothing in it when the boot ends.
func TestTwoUID_SyncAll_LeavesNothingRootOwnedAfterTheBootFetch(t *testing.T) {
	b := newTwoUIDBoot(t, gitdirtest.Require(t))

	originParent := filepath.Join(b.l.Root, "origins")
	if err := os.Mkdir(originParent, 0o755); err != nil {
		t.Fatalf("mkdir origins: %v", err)
	}
	seedTree := filepath.Join(b.l.Root, "seed")
	b.l.Git(t, b.l.Root, "init", "-q", "-b", "main", seedTree)
	first := twoUIDCommit(t, b.l, seedTree, "a.txt", "one\n")
	second := twoUIDCommit(t, b.l, seedTree, "b.txt", "two\n")
	origin := filepath.Join(originParent, "fetched.git")
	b.l.Git(t, b.l.Root, "clone", "-q", "--bare", seedTree, origin)
	url := startGitHTTPSServer(t, originParent).URL + "/fetched.git"

	workTree := filepath.Join(b.l.Workspace, "fetched")
	b.l.Git(t, b.l.Root, "clone", "-q", seedTree, workTree)
	b.l.Git(t, workTree, "reset", "-q", "--hard", first)
	b.l.Git(t, workTree, "update-ref", "refs/remotes/origin/main", first)
	b.l.Git(t, workTree, "remote", "set-url", "origin", url)
	twoUIDWrite(t, filepath.Join(workTree, "a.txt"), "a turn's edit\n")
	gitdirtest.Chown(t, workTree, b.id)

	result := b.sync(t, "fetched", url, nil, nil)

	if result.Err != nil || result.State != gitstate.StateReady {
		t.Fatalf("the boot = state %q, error %v, want ready", result.State, result.Err)
	}
	if got := b.l.Git(t, workTree, "rev-parse", "refs/remotes/origin/main"); got != second {
		t.Fatalf("origin/main = %s after the boot, want %s: the fetch brought nothing, so this test proves nothing", got, second)
	}
	if owned := gitdirtest.RootOwned(t, workTree); len(owned) != 0 {
		t.Errorf("root owns %v under the runtime's tree after the boot", owned)
	}
}
