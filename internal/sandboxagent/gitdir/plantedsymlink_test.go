package gitdir_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// The tests in this file need two uids (gitdirtest.Require): sandbox-agent
// is root and the runtime another uid, so a write can be told apart by
// who made it. CI runs them as root (make test-two-uids); elsewhere they
// skip.

// twoUIDRig is an origin with two commits on main, a store that fetched
// both, and the runtime's identity.
type twoUIDRig struct {
	l      gitdirtest.Layout
	id     gitdirtest.Identity
	origin string
	first  string
	second string
	store  githarden.Store
	rt     gitdir.Runtime
}

func newTwoUIDRig(t *testing.T) twoUIDRig {
	t.Helper()
	id := gitdirtest.Require(t)
	l := gitdirtest.NewLayout(t, id)
	r := twoUIDRig{l: l, id: id, origin: newOrigin(t, l), store: storeIn(l), rt: runtimeFor(l, id)}
	r.first = l.Git(t, r.origin, "rev-parse", "HEAD")
	r.second = commitFile(t, l, r.origin, "b.txt", "two\n")
	ensureStore(t, supervisor.New(), r.store, testRepoURL)
	l.Git(t, l.Root, "--git-dir="+r.store.GitDir, "fetch", "-q", r.origin, "+refs/heads/*:refs/remotes/origin/*")
	return r
}

// runtimeTree makes a runtime repository named name in the workspace,
// holding origin's first commit as refs/remotes/origin/main (one behind
// the store), as root: the caller plants into it, then hands it to the
// runtime.
func (r twoUIDRig) runtimeTree(t *testing.T, name string) string {
	t.Helper()
	workTree := filepath.Join(r.l.Workspace, name)
	r.l.Git(t, r.l.Root, "init", "-q", "-b", "main", workTree)
	r.l.Git(t, workTree, "fetch", "-q", r.origin, r.first+":refs/remotes/origin/main")
	return workTree
}

func (r twoUIDRig) publish(workTree string) error {
	return gitdir.Transfer(context.Background(), supervisor.New(), gitdir.StoreSide(r.store), gitdir.RuntimeSide(r.rt, workTree),
		[]string{"+refs/remotes/origin/main:refs/remotes/origin/main"}, storeTimeout, stopGrace)
}

func assertNoRootOwned(t *testing.T, workTree string) {
	t.Helper()
	if owned := gitdirtest.RootOwned(t, workTree); len(owned) != 0 {
		t.Errorf("root owns %v under the runtime's tree", owned)
	}
}

// TestTwoUID_RuntimeCommandsRunAsTheRuntime: a command Runtime.Run starts
// runs as the runtime's uid, never as sandbox-agent's.
func TestTwoUID_RuntimeCommandsRunAsTheRuntime(t *testing.T) {
	r := newTwoUIDRig(t)
	workTree := r.runtimeTree(t, "repo")
	gitdirtest.Chown(t, workTree, r.id)

	out, result := runAsRuntime(t, r.rt, workTree, "-c", "alias.whoami=!id -u", "whoami")

	if result.ExitCode != 0 || out != strconv.FormatUint(uint64(r.id.UID), 10) {
		t.Errorf("a runtime command ran as uid %q (exit %d), want %d", out, result.ExitCode, r.id.UID)
	}
}

// TestTwoUID_PublishWritesTheRuntimesTreeAsTheRuntime: a publish gives
// the runtime the store's refs, and everything it writes in the runtime's
// tree is the runtime's.
func TestTwoUID_PublishWritesTheRuntimesTreeAsTheRuntime(t *testing.T) {
	r := newTwoUIDRig(t)
	workTree := r.runtimeTree(t, "repo")
	gitdirtest.Chown(t, workTree, r.id)

	if err := r.publish(workTree); err != nil {
		t.Fatalf("publish: %v", err)
	}

	if got := r.l.Git(t, workTree, "rev-parse", "refs/remotes/origin/main"); got != r.second {
		t.Errorf("runtime origin/main = %s, want the store's %s", got, r.second)
	}
	assertNoRootOwned(t, workTree)
}

// TestTwoUID_ReadWritesOnlyTheStore: reading the runtime's branch writes
// the store, as root, and nothing in the runtime's tree.
func TestTwoUID_ReadWritesOnlyTheStore(t *testing.T) {
	r := newTwoUIDRig(t)
	workTree := r.runtimeTree(t, "repo")
	r.l.Git(t, workTree, "checkout", "-q", "-b", "work", "refs/remotes/origin/main")
	tip := commitFile(t, r.l, workTree, "work.txt", "the runtime's work\n")
	gitdirtest.Chown(t, workTree, r.id)
	before := gitdirtest.Snapshot(t, workTree)

	err := gitdir.Transfer(context.Background(), supervisor.New(), gitdir.RuntimeSide(r.rt, workTree), gitdir.StoreSide(r.store),
		[]string{"+refs/heads/work:refs/narvi/push/work"}, storeTimeout, stopGrace)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if got := r.l.Git(t, r.l.Root, "--git-dir="+r.store.GitDir, "rev-parse", "refs/narvi/push/work"); got != tip {
		t.Errorf("store refs/narvi/push/work = %s, want the runtime's tip %s", got, tip)
	}
	if after := gitdirtest.Snapshot(t, workTree); !maps.Equal(before, after) {
		t.Errorf("reading the runtime's branch changed the runtime's tree")
	}
}

// plantCase is one symlink the runtime plants under its own .git, aimed
// at target, somewhere it cannot write.
type plantCase struct {
	name string
	// plant puts the symlink in workTree's .git, aimed at target, which it
	// creates; r is the rig, for the object names a case needs.
	plant func(t *testing.T, r twoUIDRig, workTree, target string)
	// control is the root git command that follows the plant when run
	// through the shared agent git-dir (gitdir.Seed's shape).
	control []string
}

func plantCases(store githarden.Store) []plantCase {
	fetch := []string{"fetch", "-q", store.GitDir, "+refs/remotes/origin/main:refs/remotes/origin/main"}
	return []plantCase{
		{
			name:    "objects",
			control: fetch,
			plant: func(t *testing.T, _ twoUIDRig, workTree, target string) {
				moveAndLink(t, filepath.Join(workTree, ".git", "objects"), target)
			},
		},
		{
			name:    "objects fan-out directory",
			control: fetch,
			plant: func(t *testing.T, r twoUIDRig, workTree, target string) {
				mkdir(t, target)
				replaceWithLink(t, filepath.Join(workTree, ".git", "objects", r.second[:2]), target)
			},
		},
		{
			name:    "logs",
			control: fetch,
			plant: func(t *testing.T, _ twoUIDRig, workTree, target string) {
				mkdir(t, target)
				replaceWithLink(t, filepath.Join(workTree, ".git", "logs"), target)
			},
		},
		{
			name:    "refs/remotes",
			control: fetch,
			plant: func(t *testing.T, _ twoUIDRig, workTree, target string) {
				moveAndLink(t, filepath.Join(workTree, ".git", "refs", "remotes"), target)
			},
		},
		{
			name:    "packed-refs",
			control: []string{"pack-refs", "--all"},
			plant: func(t *testing.T, _ twoUIDRig, workTree, target string) {
				if err := os.WriteFile(target, []byte("# pack-refs with: peeled fully-peeled sorted \n"), 0o600); err != nil {
					t.Fatalf("write %s: %v", target, err)
				}
				replaceWithLink(t, filepath.Join(workTree, ".git", "packed-refs"), target)
			},
		},
	}
}

// TestPlantedSymlink_PublishWritesOnlyAsTheRuntime: whatever the runtime
// planted under its .git, a publish writes it only as the runtime, so the
// plant's target, which the runtime cannot write, is untouched, and root
// owns nothing new in the runtime's tree. The control runs the same plant
// through the shared agent git-dir as root, and must write the target:
// the plant is a live attack on this machine's git.
func TestPlantedSymlink_PublishWritesOnlyAsTheRuntime(t *testing.T) {
	r := newTwoUIDRig(t)
	for _, tc := range plantCases(r.store) {
		t.Run(tc.name, func(t *testing.T) {
			name := filepath.Base(t.Name())

			controlTree := r.runtimeTree(t, "control-"+name)
			controlTarget := filepath.Join(r.l.Outside, "control-"+name)
			tc.plant(t, r, controlTree, controlTarget)
			agentDir := filepath.Join(r.l.GitDirRoot, "agent-"+name)
			r.l.SharedShape(t, controlTree, agentDir)
			gitdirtest.Chown(t, controlTree, r.id)
			controlBefore := gitdirtest.Snapshot(t, controlTarget)
			if _, err := r.l.SharedGit(controlTree, agentDir, tc.control...); err != nil {
				t.Logf("control %v: %v", tc.control, err)
			}
			if maps.Equal(controlBefore, gitdirtest.Snapshot(t, controlTarget)) {
				t.Fatalf("control: root's %v through the shared agent git-dir did not write the planted target, so this case proves nothing", tc.control)
			}

			workTree := r.runtimeTree(t, "runtime-"+name)
			target := filepath.Join(r.l.Outside, "runtime-"+name)
			tc.plant(t, r, workTree, target)
			gitdirtest.Chown(t, workTree, r.id)
			before := gitdirtest.Snapshot(t, target)
			assertNoRootOwned(t, workTree)

			if err := r.publish(workTree); err != nil {
				t.Logf("publish (expected to fail, the runtime cannot reach the target): %v", err)
			}

			if after := gitdirtest.Snapshot(t, target); !maps.Equal(before, after) {
				t.Errorf("the publish wrote the planted target:\nbefore %v\nafter  %v", before, after)
			}
			assertNoRootOwned(t, workTree)
		})
	}
}

// TestPlantedSymlink_RootOnlyObject_NeverReachesTheStore: the runtime's
// objects/info/alternates can name a directory only root can read; a
// read of the runtime's branch resolves it as the runtime, which cannot,
// so an object there never reaches the store. The control reads the same
// tree by path, as root, the way the measurement's form would have, and
// ingests it.
func TestPlantedSymlink_RootOnlyObject_NeverReachesTheStore(t *testing.T) {
	r := newTwoUIDRig(t)
	secretRepo := filepath.Join(r.l.Outside, "secret.git")
	r.l.Git(t, r.l.Root, "init", "-q", "--bare", secretRepo)
	blob := r.l.Git(t, r.l.Root, "--git-dir="+secretRepo, "hash-object", "-w", writeTemp(t, r.l, "a root-only secret\n"))
	commitSecret := func(workTree string) {
		alternates := filepath.Join(workTree, ".git", "objects", "info", "alternates")
		if err := os.WriteFile(alternates, []byte(filepath.Join(secretRepo, "objects")+"\n"), 0o644); err != nil {
			t.Fatalf("write alternates: %v", err)
		}
		r.l.Git(t, workTree, "update-index", "--add", "--cacheinfo", "100644,"+blob+",secret.txt")
		tree := r.l.Git(t, workTree, "write-tree")
		commit := r.l.Git(t, workTree, "commit-tree", tree, "-p", r.first, "-m", "names a root-only object")
		r.l.Git(t, workTree, "update-ref", "refs/heads/main", commit)
		gitdirtest.Chown(t, workTree, r.id)
	}

	controlTree := r.runtimeTree(t, "control")
	commitSecret(controlTree)
	controlStore := githarden.Store{GitDir: filepath.Join(r.l.GitDirRoot, "control")}
	ensureStore(t, supervisor.New(), controlStore, testRepoURL)
	r.l.Git(t, r.l.Root, "--git-dir="+controlStore.GitDir, "fetch", "-q", controlTree, "+refs/heads/main:refs/narvi/push/main")
	if _, err := r.l.TryGit(r.l.Root, "--git-dir="+controlStore.GitDir, "cat-file", "-e", blob); err != nil {
		t.Fatalf("control: root's fetch of the runtime's tree by path did not ingest the root-only object (%v), so this test proves nothing", err)
	}

	workTree := r.runtimeTree(t, "runtime")
	commitSecret(workTree)

	err := gitdir.Transfer(context.Background(), supervisor.New(), gitdir.RuntimeSide(r.rt, workTree), gitdir.StoreSide(r.store),
		[]string{"+refs/heads/main:refs/narvi/push/main"}, storeTimeout, stopGrace)
	t.Logf("read (expected to fail, the runtime cannot read the object): %v", err)

	if _, err := r.l.TryGit(r.l.Root, "--git-dir="+r.store.GitDir, "cat-file", "-e", blob); err == nil {
		t.Errorf("the root-only object reached the store through the runtime's alternates")
	}
	if got, _ := r.l.TryGit(r.l.Root, "--git-dir="+r.store.GitDir, "rev-parse", "--verify", "--quiet", "refs/narvi/push/main"); got != "" {
		t.Errorf("store refs/narvi/push/main = %s, want no ref", got)
	}
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

// moveAndLink moves path to target and leaves a symlink to it at path.
func moveAndLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, target); err != nil {
		t.Fatalf("move %s: %v", path, err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("symlink %s: %v", path, err)
	}
}

// replaceWithLink removes whatever is at path and leaves a symlink to
// target there.
func replaceWithLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("remove %s: %v", path, err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("symlink %s: %v", path, err)
	}
}
