package gitclone_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/domain/gitstate"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// The TestTwoUID_ and TestPlantedSymlink_ tests in this file need two
// uids (gitdirtest.Require): sandbox-agent is root and the runtime another
// uid, so a write can be told apart by who made it (technical plan
// §30.5). CI runs them as root (make test-two-uids); elsewhere they skip.
// Every one drives a cold boot (CloneAll), a warm boot (SyncAll), the
// checkout command (CheckoutPullRef) or the image-build clean the way
// production does: the runtime's tree handed to it (or, for a cold boot,
// built by it), and an origin no fetch reaches unless the case needs one,
// so a warm boot proceeds on the tree it has (§19.3's degrade).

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
	results, err := gitclone.SyncAll(context.Background(), supervisor.New(), gitdir.Layout{Root: b.l.GitDirRoot, WorkspaceDir: b.l.Workspace}, b.rt, repos, pathScope, "twouid",
		testCloneTimeout, testFetchStepTimeout, testSyncStepTimeout, testStopGrace, func(string, string, string) {}, noopGitFetchTiming, noopGitCheckoutTiming)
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
	// cold makes the same plant in a repository a cold boot is building
	// (runColdBootPlants), where the entry may not exist yet; pathScope
	// applies to that boot too.
	cold func(t *testing.T, r fetchRig, workTree, outside string) string
}

// runPlantedCase proves the case: the control, root through the shared
// agent git-dir, does to the target what controlWrites says on this
// machine's git; then a warm boot over the same plant, every local step
// as the runtime, leaves the target byte for byte as it was, and root owns
// nothing in the runtime's tree; and so does a cold boot the runtime
// plants the same way while it runs (tc.cold, runColdBootPlants).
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

	if tc.cold != nil {
		runColdBootPlants(t, newFetchRig(t), fetchPlant{name: tc.name, plant: tc.cold}, tc.pathScope)
	}
}

// plantFile replaces the file at path with a symlink to target, a file of
// root's holding path's content, or content when nothing has written path
// yet.
func plantFile(t *testing.T, path, target, content string) string {
	t.Helper()
	if data, err := os.ReadFile(path); err == nil {
		content = string(data)
	}
	twoUIDWrite(t, target, content)
	twoUIDMkdir(t, filepath.Dir(path))
	linkTo(t, path, target)
	return target
}

// plantDir replaces the directory at path with a symlink to target: the
// directory itself, moved there, or an empty one when nothing has made
// path yet.
func plantDir(t *testing.T, path, target string) string {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		moveAndLink(t, path, target)
		return target
	}
	twoUIDMkdir(t, target)
	twoUIDMkdir(t, filepath.Dir(path))
	linkTo(t, path, target)
	return target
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
		cold: func(t *testing.T, _ fetchRig, workTree, outside string) string {
			return plantFile(t, filepath.Join(workTree, ".git", "index"), filepath.Join(outside, "index"), "root's own\n")
		},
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
		cold: func(t *testing.T, _ fetchRig, workTree, outside string) string {
			return plantDir(t, filepath.Join(workTree, ".git", "info"), filepath.Join(outside, "info"))
		},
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
			cold: func(t *testing.T, _ fetchRig, workTree, outside string) string {
				return plantDir(t, filepath.Join(workTree, ".git", "refs", "heads"), filepath.Join(outside, "heads"))
			},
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
			cold: func(t *testing.T, r fetchRig, workTree, outside string) string {
				return plantFile(t, filepath.Join(workTree, ".git", "refs", "heads", "main"), filepath.Join(outside, "main"), r.second+"\n")
			},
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
		cold: func(t *testing.T, _ fetchRig, workTree, outside string) string {
			return plantFile(t, filepath.Join(workTree, ".git", "logs", "HEAD"), filepath.Join(outside, "HEAD"), "root's own\n")
		},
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
		// The cold boot's own pack-refs rewrites packed-refs.
		cold: func(t *testing.T, r fetchRig, workTree, outside string) string {
			return plantFile(t, filepath.Join(workTree, ".git", "packed-refs"), filepath.Join(outside, "packed-refs"), r.first+" refs/stash\n")
		},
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

// TestTwoUID_SyncAll_LeavesNothingRootOwnedAfterTheBootFetch: a warm
// boot's fetch runs on the private store and its publish writes the
// runtime's tree as the runtime, so the runtime's own steps write into a
// tree that is wholly theirs (a loose object stashed into a fan-out
// directory root created would fail), and root owns nothing in it when
// the boot ends, with no re-own.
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

// fetchRig is a runtime's tree one commit behind an origin served over
// https, whose pull request ref is origin's tip: a warm boot's fetch and
// the checkout command's both bring that tip into the tree. coldURL serves
// the origin a cold boot clones: every branch at the first commit, the
// pull request ref alone at the second, so the pull request's fetch, after
// the clone, still brings objects into the tree.
type fetchRig struct {
	b       twoUIDBoot
	origin  string // the bare origin, a path root's control fetches by
	url     string
	coldURL string
	first   string
	second  string
}

func newFetchRig(t *testing.T) fetchRig {
	t.Helper()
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
	b.l.Git(t, origin, "update-ref", testPullRef, second)
	b.l.Git(t, origin, "update-ref", "refs/heads/behind", first)
	cold := filepath.Join(originParent, "cold.git")
	b.l.Git(t, b.l.Root, "clone", "-q", "--bare", origin, cold)
	b.l.Git(t, cold, "update-ref", "refs/heads/main", first)
	b.l.Git(t, cold, "update-ref", testPullRef, second)
	server := startGitHTTPSServer(t, originParent)
	return fetchRig{b: b, origin: origin, url: server.URL + "/fetched.git", coldURL: server.URL + "/cold.git", first: first, second: second}
}

// tree makes the runtime's tree name: origin's first commit alone, on
// main, its origin/main there too as a loose ref, origin's url as its
// remote, so a fetch of origin has a commit, a tree and a blob to bring
// and a ref to move; still root's, for the caller to plant in and hand to
// the runtime.
func (r fetchRig) tree(t *testing.T, name string) string {
	t.Helper()
	workTree := filepath.Join(r.b.l.Workspace, name)
	r.b.l.Git(t, r.b.l.Root, "clone", "-q", "--no-local", "--single-branch", "--branch", "behind", r.origin, workTree)
	r.b.l.Git(t, workTree, "branch", "-q", "-m", "behind", "main")
	r.b.l.Git(t, workTree, "update-ref", "-d", "refs/remotes/origin/behind")
	r.b.l.Git(t, workTree, "update-ref", "refs/remotes/origin/main", r.first)
	r.b.l.Git(t, workTree, "remote", "set-url", "origin", r.url)
	if _, err := r.b.l.TryGit(workTree, "cat-file", "-e", r.second); err == nil {
		t.Fatalf("the runtime's tree already holds %s", r.second)
	}
	return workTree
}

// fetchPaths are the two production paths that fetch into the runtime's
// tree: a warm boot (SyncAll) and the checkout command (CheckoutPullRef),
// each over the tree name.
func (r fetchRig) fetchPaths() []struct {
	name string
	run  func(t *testing.T, name string)
} {
	layout := gitdir.Layout{Root: r.b.l.GitDirRoot, WorkspaceDir: r.b.l.Workspace}
	return []struct {
		name string
		run  func(t *testing.T, name string)
	}{
		{name: "a warm boot", run: func(t *testing.T, name string) {
			result := r.b.sync(t, name, r.url, nil, nil)
			t.Logf("the boot: state %q, error %v", result.State, result.Err)
		}},
		{name: "the checkout command", run: func(t *testing.T, name string) {
			repo := sessionconfig.SessionConfigReposElem{Name: name, Url: r.url}
			got := gitclone.CheckoutPullRef(context.Background(), supervisor.New(), layout, r.b.rt, repo, testPullRef, "", nil,
				testFetchStepTimeout, testSyncStepTimeout, testStopGrace)
			t.Logf("the checkout: %+v", got)
		}},
	}
}

// fetchPlant is one symlink the runtime plants under its own .git, aimed at
// a target of root's the runtime can read but not write, which a fetch
// into the tree writes through.
type fetchPlant struct {
	name string
	// plant puts the symlink in workTree's .git aimed at a target under
	// outside, and returns the target.
	plant func(t *testing.T, r fetchRig, workTree, outside string) string
}

// runFetchPlant proves the plant: the control, root's fetch of origin
// through the shared agent git-dir (the shape the boot and checkout
// fetches used to run in), writes the target on this machine's git; then
// each production path over the same plant leaves the target byte for
// byte as it was, and root owns nothing in the runtime's tree: a warm
// boot, the checkout command, and a cold boot planted while it runs
// (runColdBootPlants).
func runFetchPlant(t *testing.T, p fetchPlant) {
	t.Helper()
	r := newFetchRig(t)

	controlTree := r.tree(t, "control")
	controlTarget := p.plant(t, r, controlTree, r.b.readableOutside(t, "control"))
	agentDir := filepath.Join(r.b.l.GitDirRoot, "agent-control")
	r.b.l.SharedShape(t, controlTree, agentDir)
	gitdirtest.Chown(t, controlTree, r.b.id)
	before := gitdirtest.Snapshot(t, controlTarget)
	if out, err := r.b.l.SharedGit(controlTree, agentDir, "fetch", "-q", r.origin, "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Logf("control fetch: %v (%s)", err, out)
	}
	if maps.Equal(before, gitdirtest.Snapshot(t, controlTarget)) {
		t.Fatalf("control: root's fetch through the shared agent git-dir did not write the target, so this plant proves nothing")
	}

	for _, path := range r.fetchPaths() {
		t.Run(path.name, func(t *testing.T) {
			name := strings.ReplaceAll(path.name, " ", "-")
			workTree := r.tree(t, name)
			target := p.plant(t, r, workTree, r.b.readableOutside(t, name))
			gitdirtest.Chown(t, workTree, r.b.id)
			before := gitdirtest.Snapshot(t, target)

			path.run(t, name)

			if after := gitdirtest.Snapshot(t, target); !maps.Equal(before, after) {
				t.Errorf("the fetch wrote the plant's target: %v -> %v", before, after)
			}
			if owned := gitdirtest.RootOwned(t, workTree); len(owned) != 0 {
				t.Errorf("root owns %v under the runtime's tree", owned)
			}
		})
	}
	runColdBootPlants(t, r, p, nil)
}

// coldBootPlantPoint is a moment of a cold boot at which the runtime,
// live during the boot, plants under the .git its own `git init` made.
type coldBootPlantPoint struct {
	name string
	// at says whether spec is the command the plant is made right before.
	at func(spec supervisor.Spec) bool
	// thenRuns lists, for each command the boot must still run after the
	// plant, the subcommands that count as it: the plant is proven
	// against those writes, not only against the ones before it.
	thenRuns [][]string
}

// coldBootPlantPoints are the two moments a cold boot on a pull request
// ref is planted at: right after the runtime's `git init`, before the
// publish of origin's branches and tags and the clone's checkout; and at
// the private store's fetch of the pull request ref, after the clone,
// before that ref's publish and its checkout (or, when the publish fails,
// the checkout of the head branch).
var coldBootPlantPoints = []coldBootPlantPoint{
	{
		name: "planted after the runtime's init",
		at: func(spec supervisor.Spec) bool {
			return spec.Credential != nil && gitSubcommand(spec.Args) == "remote"
		},
		thenRuns: [][]string{{"fetch"}},
	},
	{
		name: "planted at the pull request's fetch",
		at: func(spec supervisor.Spec) bool {
			return spec.Credential == nil && gitSubcommand(spec.Args) == "fetch" &&
				slices.ContainsFunc(spec.Args, func(arg string) bool { return strings.Contains(arg, testPullRef) })
		},
		thenRuns: [][]string{{"fetch"}, {"read-tree", "checkout"}},
	},
}

// runColdBootPlants runs, at each of coldBootPlantPoints, a cold boot of
// the rig's cold origin on a pull request ref, its head branch main, with
// pathScope, while the runtime plants p at that point. Every write into
// the tree -- the publish of origin's branches and tags, the checkout, the
// pull request's publish and checkout -- is the runtime's own, so the
// target is left byte for byte as it was and root owns nothing in the
// tree, whether or not the boot gets through; and the boot still runs, as
// the runtime, the commands the point names after the plant.
func runColdBootPlants(t *testing.T, r fetchRig, p fetchPlant, pathScope []string) {
	t.Helper()
	for i, point := range coldBootPlantPoints {
		t.Run("a cold boot on a pull request ref, "+point.name, func(t *testing.T) {
			name := "cold-boot-" + strconv.Itoa(i)
			workTree := filepath.Join(r.b.l.Workspace, name)
			outside := r.b.readableOutside(t, name)
			var mu sync.Mutex
			var target string
			var before map[string]string
			var after []string
			sup := supervisor.New()
			sup.Observe(func(spec supervisor.Spec) {
				mu.Lock()
				defer mu.Unlock()
				if target != "" {
					if spec.Credential != nil {
						after = append(after, gitSubcommand(spec.Args))
					}
					return
				}
				if !point.at(spec) {
					return
				}
				twoUIDMkdir(t, filepath.Join(workTree, ".git", "refs", "remotes"))
				target = p.plant(t, r, workTree, outside)
				// A plant that moves an entry the runtime's git made
				// (objects) moves a directory of the runtime's: the target
				// is handed to root, as every other path's target is root's.
				gitdirtest.Chown(t, target, gitdirtest.Self())
				gitdirtest.Chown(t, workTree, r.b.id)
				before = gitdirtest.Snapshot(t, target)
			})
			ref, branch := testPullRef, "main"
			layout := gitdir.Layout{Root: r.b.l.GitDirRoot, WorkspaceDir: r.b.l.Workspace}
			repos := []sessionconfig.SessionConfigReposElem{{Name: name, Url: r.coldURL, Ref: &ref, Branch: &branch}}
			results, err := gitclone.CloneAll(context.Background(), sup, layout, r.b.rt, repos, pathScope, testCloneTimeout, testStopGrace)
			t.Logf("the cold boot: %+v, %v; the runtime's commands after the plant: %v", results, err, after)

			mu.Lock()
			defer mu.Unlock()
			if target == "" {
				t.Fatalf("the cold boot never reached the point %q, so nothing was planted", point.name)
			}
			if got := gitdirtest.Snapshot(t, target); !maps.Equal(before, got) {
				t.Errorf("the cold boot wrote the plant's target: %v -> %v", before, got)
			}
			if owned := gitdirtest.RootOwned(t, workTree); len(owned) != 0 {
				t.Errorf("root owns %v under the runtime's tree", owned)
			}
			for _, oneOf := range point.thenRuns {
				if !slices.ContainsFunc(after, func(sub string) bool { return slices.Contains(oneOf, sub) }) {
					t.Errorf("after the plant the runtime ran %v, none of %v: the plant was not proven against that step", after, oneOf)
				}
			}
		})
	}
}

// TestPlantedSymlink_Objects_FetchWritesNothingOutside: the runtime's
// .git/objects planted as a symlink to a directory of root's. The fetch's
// objects reach the runtime's tree only through the publish, written by
// the runtime, which cannot write there.
func TestPlantedSymlink_Objects_FetchWritesNothingOutside(t *testing.T) {
	runFetchPlant(t, fetchPlant{name: "objects", plant: func(t *testing.T, _ fetchRig, workTree, outside string) string {
		target := filepath.Join(outside, "objects")
		moveAndLink(t, filepath.Join(workTree, ".git", "objects"), target)
		return target
	}})
}

// TestPlantedSymlink_ObjectsFanout_FetchWritesNothingOutside: the fan-out
// directory of origin's new commit planted as a symlink to a directory of
// root's, where the fetch would unpack that commit.
func TestPlantedSymlink_ObjectsFanout_FetchWritesNothingOutside(t *testing.T) {
	runFetchPlant(t, fetchPlant{name: "objects fan-out", plant: func(t *testing.T, r fetchRig, workTree, outside string) string {
		target := filepath.Join(outside, "fanout")
		twoUIDMkdir(t, target)
		linkTo(t, filepath.Join(workTree, ".git", "objects", r.second[:2]), target)
		return target
	}})
}

// TestPlantedSymlink_LogsDir_FetchWritesNothingOutside: the runtime's
// .git/logs planted as a symlink to a directory of root's, where a fetch
// writes the reflog of every ref it moves.
func TestPlantedSymlink_LogsDir_FetchWritesNothingOutside(t *testing.T) {
	runFetchPlant(t, fetchPlant{name: "logs", plant: func(t *testing.T, _ fetchRig, workTree, outside string) string {
		target := filepath.Join(outside, "logs")
		twoUIDMkdir(t, target)
		linkTo(t, filepath.Join(workTree, ".git", "logs"), target)
		return target
	}})
}

// TestPlantedSymlink_LogsFile_FetchAppendsNothingOutside: the reflog of
// origin/main planted as a symlink to a file of root's, to which a fetch
// moving origin/main appends.
func TestPlantedSymlink_LogsFile_FetchAppendsNothingOutside(t *testing.T) {
	runFetchPlant(t, fetchPlant{name: "a reflog", plant: func(t *testing.T, _ fetchRig, workTree, outside string) string {
		target := filepath.Join(outside, "reflog")
		twoUIDWrite(t, target, "root's own\n")
		reflog := filepath.Join(workTree, ".git", "logs", "refs", "remotes", "origin", "main")
		twoUIDMkdir(t, filepath.Dir(reflog))
		linkTo(t, reflog, target)
		return target
	}})
}

// TestPlantedSymlink_RefsRemotes_PublishWritesNothingOutside: the
// runtime's .git/refs/remotes planted as a symlink to a directory of
// root's, where a fetch writes origin's refs.
func TestPlantedSymlink_RefsRemotes_PublishWritesNothingOutside(t *testing.T) {
	runFetchPlant(t, fetchPlant{name: "refs/remotes", plant: func(t *testing.T, _ fetchRig, workTree, outside string) string {
		target := filepath.Join(outside, "remotes")
		moveAndLink(t, filepath.Join(workTree, ".git", "refs", "remotes"), target)
		return target
	}})
}

// TestPlantedSymlink_RootOnlyObject_FetchNeverReadsIt: the runtime's
// objects/info/alternates names a repository of root's the runtime cannot
// read, which holds origin's new commit. A control first checks the plant
// takes effect: after it, origin/main names that commit and the runtime
// cannot read it. Each production path fetches into the store and
// publishes as the runtime, so the runtime holds the commit itself.
func TestPlantedSymlink_RootOnlyObject_FetchNeverReadsIt(t *testing.T) {
	r := newFetchRig(t)
	rootOnly := filepath.Join(r.b.l.Outside, "root-only.git")
	r.b.l.Git(t, r.b.l.Root, "clone", "-q", "--bare", r.origin, rootOnly)
	plant := func(t *testing.T, workTree string) {
		t.Helper()
		twoUIDWrite(t, filepath.Join(workTree, ".git", "objects", "info", "alternates"), filepath.Join(rootOnly, "objects")+"\n")
	}
	runtimeHolds := func(t *testing.T, workTree, sha string) bool {
		t.Helper()
		result, err := r.b.rt.Run(context.Background(), supervisor.New(),
			gitdir.LocalGit{WorkTree: workTree, Args: []string{"cat-file", "-e", sha + "^{commit}"}}, testSyncStepTimeout, testStopGrace)
		return err == nil && result.Err == nil && result.ExitCode == 0
	}

	controlTree := r.tree(t, "control")
	plant(t, controlTree)
	agentDir := filepath.Join(r.b.l.GitDirRoot, "agent-control")
	r.b.l.SharedShape(t, controlTree, agentDir)
	gitdirtest.Chown(t, controlTree, r.b.id)
	if out, err := r.b.l.SharedGit(controlTree, agentDir, "fetch", "-q", r.origin, "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Fatalf("control fetch: %v (%s)", err, out)
	}
	if got := r.b.l.Git(t, controlTree, "rev-parse", "refs/remotes/origin/main"); got != r.second {
		t.Fatalf("control origin/main = %s, want %s", got, r.second)
	}
	if runtimeHolds(t, controlTree, r.second) {
		t.Fatalf("control: the runtime holds %s, so the plant did not take effect and this test proves nothing", r.second)
	}

	for _, path := range r.fetchPaths() {
		t.Run(path.name, func(t *testing.T) {
			name := strings.ReplaceAll(path.name, " ", "-")
			workTree := r.tree(t, name)
			plant(t, workTree)
			gitdirtest.Chown(t, workTree, r.b.id)

			path.run(t, name)

			if !runtimeHolds(t, workTree, r.second) {
				t.Errorf("the runtime cannot read %s after the fetch: it came from a directory the runtime's alternates named", r.second)
			}
		})
	}
}

// twoUIDMkdir makes dir and its parents, 0755.
func twoUIDMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

// TestPlantedSymlink_RepoDirectory_ColdBootRefuses: the runtime owns the
// workspace and, before a cold boot builds a repository there, plants the
// repository's name as a symlink to a directory of root's it can enter but
// not write. The control shows the plant is live on this machine's git:
// root's `git clone` into that name writes the repository into root's
// directory. The cold boot refuses the name: root's directory is left
// byte for byte as it was, still root's, and the symlink is left as it
// is.
func TestPlantedSymlink_RepoDirectory_ColdBootRefuses(t *testing.T) {
	r := newFetchRig(t)
	ws := r.b.l.Workspace
	plant := func(t *testing.T, name string) (link, target string) {
		t.Helper()
		target = filepath.Join(r.b.readableOutside(t, name), "repo")
		twoUIDMkdir(t, target)
		link = filepath.Join(ws, name)
		linkTo(t, link, target)
		gitdirtest.Chown(t, link, r.b.id)
		return link, target
	}

	controlLink, controlTarget := plant(t, "control")
	before := gitdirtest.Snapshot(t, controlTarget)
	if out, err := r.b.l.TryGit(r.b.l.Root, "clone", "-q", r.origin, controlLink); err != nil {
		t.Logf("control clone: %v (%s)", err, out)
	}
	if maps.Equal(before, gitdirtest.Snapshot(t, controlTarget)) {
		t.Fatalf("control: root's clone into the planted name did not write the directory it names, so this plant proves nothing")
	}

	link, target := plant(t, "widgets")
	before = gitdirtest.Snapshot(t, target)
	layout := gitdir.Layout{Root: r.b.l.GitDirRoot, WorkspaceDir: ws}
	repos := []sessionconfig.SessionConfigReposElem{{Name: "widgets", Url: r.url}}
	results, err := gitclone.CloneAll(context.Background(), supervisor.New(), layout, r.b.rt, repos, nil, testCloneTimeout, testStopGrace)
	if err == nil || len(results) != 1 || results[0].Err == nil {
		t.Errorf("CloneAll() over a planted repository name = %+v, %v, want it refused", results, err)
	}
	if after := gitdirtest.Snapshot(t, target); !maps.Equal(before, after) {
		t.Errorf("the cold boot wrote the directory the planted name points at: %v -> %v", before, after)
	}
	if info, err := os.Lstat(target); err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Errorf("the planted name's directory = %v, %v after the cold boot, want it still root's", info, err)
	}
	if got, err := os.Readlink(link); err != nil || got != target {
		t.Errorf("the planted name = %q, %v after the cold boot, want the runtime's symlink to %s left as it was", got, err, target)
	}
}

// TestTwoUID_CloneAll_LeavesNothingRootOwned: a cold boot builds each
// repository the runtime's own from its first byte -- the directory is
// handed to the runtime as it is made, and every write into it is the
// runtime's own git's -- so root owns nothing in it when the boot ends,
// with no re-own: for a named branch, origin's default branch, a pull
// request ref with a path scope, and an empty repository.
func TestTwoUID_CloneAll_LeavesNothingRootOwned(t *testing.T) {
	r := newFetchRig(t)
	emptyOrigin := filepath.Join(filepath.Dir(r.origin), "empty.git")
	r.b.l.Git(t, r.b.l.Root, "init", "-q", "--bare", "-b", "trunk", emptyOrigin)
	emptyURL := strings.TrimSuffix(r.url, "fetched.git") + "empty.git"
	branch, ref := "behind", testPullRef
	tests := []struct {
		name      string
		repo      sessionconfig.SessionConfigReposElem
		pathScope []string
		head      string
	}{
		{name: "named", repo: sessionconfig.SessionConfigReposElem{Url: r.url, Branch: &branch}, head: r.first},
		{name: "default", repo: sessionconfig.SessionConfigReposElem{Url: r.url}, head: r.second},
		{name: "pull-ref-scoped", repo: sessionconfig.SessionConfigReposElem{Url: r.url, Ref: &ref}, pathScope: []string{"/b.txt"}, head: r.second},
		{name: "empty", repo: sessionconfig.SessionConfigReposElem{Url: emptyURL}},
	}
	layout := gitdir.Layout{Root: r.b.l.GitDirRoot, WorkspaceDir: r.b.l.Workspace}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := tc.repo
			repo.Name = tc.name
			results, err := gitclone.CloneAll(context.Background(), supervisor.New(), layout, r.b.rt, []sessionconfig.SessionConfigReposElem{repo}, tc.pathScope, testCloneTimeout, testStopGrace)
			if err != nil || len(results) != 1 || results[0].Err != nil {
				t.Fatalf("CloneAll() = %+v, %v, want one cloned repo", results, err)
			}
			workTree := filepath.Join(r.b.l.Workspace, tc.name)
			if tc.head != "" {
				if got := r.b.l.Git(t, workTree, "rev-parse", "HEAD"); got != tc.head {
					t.Errorf("HEAD = %s after the cold boot, want %s", got, tc.head)
				}
			}
			if owned := gitdirtest.RootOwned(t, workTree); len(owned) != 0 {
				t.Errorf("root owns %v under the runtime's tree after the cold boot", owned)
			}
		})
	}
}
