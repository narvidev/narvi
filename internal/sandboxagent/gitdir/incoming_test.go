package gitdir

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

const (
	incomingTimeout = 30 * time.Second
	incomingGrace   = time.Second
)

// readRig is a store and a runtime's work tree on a branch "work" of one
// commit the store lacks.
type readRig struct {
	l        gitdirtest.Layout
	rt       Runtime
	workTree string
	store    githarden.Store
	tip      string
}

func newReadRig(t *testing.T) readRig {
	t.Helper()
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	r := readRig{
		l:        l,
		rt:       Runtime{Credential: gitdirtest.Self().Credential(), Home: l.Home, WorkspaceDir: l.Workspace},
		workTree: filepath.Join(l.Workspace, "repo"),
		store:    githarden.Store{GitDir: filepath.Join(l.GitDirRoot, "repo")},
	}
	if _, err := EnsureStore(context.Background(), supervisor.New(), r.store, "https://example.invalid/narvi/repo.git", incomingTimeout, incomingGrace); err != nil {
		t.Fatalf("EnsureStore: %v", err)
	}
	l.Git(t, l.Root, "init", "-q", "-b", "work", r.workTree)
	r.tip = r.commit(t, "work.txt")
	return r
}

// commit commits a new file on the runtime's branch.
func (r readRig) commit(t *testing.T, file string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.workTree, file), []byte(file+"\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
	r.l.Git(t, r.workTree, "add", "-A")
	r.l.Git(t, r.workTree, "commit", "-q", "-m", file)
	return r.l.Git(t, r.workTree, "rev-parse", "HEAD")
}

// read reads the runtime's branch into the store as each of refs.
func (r readRig) read(sup *supervisor.Supervisor, refs ...string) error {
	var refspecs []string
	for _, ref := range refs {
		refspecs = append(refspecs, "+refs/heads/work:"+ref)
	}
	return Transfer(context.Background(), sup, RuntimeSide(r.rt, r.workTree), StoreSide(r.store), refspecs, incomingTimeout, incomingGrace)
}

// packs are the store's packs.
func (r readRig) packs(t *testing.T) []string {
	t.Helper()
	packs, err := filepath.Glob(filepath.Join(r.store.GitDir, "objects", "pack", "pack-*.pack"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	return packs
}

// assertWhole fails t when a ref of the store lacks an object, or a
// receive's directory or a temporary file is still in it.
func (r readRig) assertWhole(t *testing.T) {
	t.Helper()
	if _, err := r.l.TryGit(r.l.Root, "--git-dir="+r.store.GitDir, "rev-list", "--objects", "--all"); err != nil {
		t.Errorf("the store is broken: %v", err)
	}
	for path := range gitdirtest.Snapshot(t, r.store.GitDir) {
		if strings.HasPrefix(path, incomingPrefix) || strings.HasPrefix(filepath.Base(path), "tmp_") {
			t.Errorf("the store still has %s", path)
		}
	}
}

// lock takes ref's lock in the store, as a git another process runs would.
func (r readRig) lock(t *testing.T, ref string) {
	t.Helper()
	path := filepath.Join(r.store.GitDir, ref+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir for the lock: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write the lock: %v", err)
	}
}

// TestReceive_TheStoreTakesObjectsThenRefs: the store has a receive's
// objects, one pack, and none of its refs, when it is about to write them,
// and no other receive can move or remove one meanwhile; it then has both,
// and nothing else is left.
func TestReceive_TheStoreTakesObjectsThenRefs(t *testing.T) {
	r := newReadRig(t)
	sup := supervisor.New()
	updates := 0
	sup.Observe(func(spec supervisor.Spec) {
		has := func(args ...string) bool {
			_, err := r.l.TryGit(r.l.Root, append([]string{"--git-dir=" + r.store.GitDir}, args...)...)
			return err == nil
		}
		object, ref := has("cat-file", "-e", r.tip), has("rev-parse", "--verify", "--quiet", "refs/narvi/push/1/work")
		update := gitCommandName(spec.Args) == "update-ref"
		if update {
			updates++
			if admitMu.TryLock() {
				admitMu.Unlock()
				t.Errorf("another receive could enter the store while this one's refs are written")
			}
		}
		if object != update || ref {
			t.Errorf("before git %s: the store has the commit %t, its ref %t, want the commit just before the ref is written, and no ref", gitCommandName(spec.Args), object, ref)
		}
	})

	if err := r.read(sup, "refs/narvi/push/1/work"); err != nil {
		t.Fatalf("read: %v", err)
	}

	if updates != 1 {
		t.Errorf("the refs were written %d times, want 1", updates)
	}
	if got, err := StoreRef(context.Background(), supervisor.New(), r.store, "refs/narvi/push/1/work", incomingTimeout, incomingGrace); err != nil || got != r.tip {
		t.Errorf("StoreRef = %q, %v, want %s", got, err, r.tip)
	}
	if packs := r.packs(t); len(packs) != 1 {
		t.Errorf("the store has packs %v, want one", packs)
	}
	r.assertWhole(t)
}

// TestReceive_APacksIndexMovesLast: git reads a pack once its index is in
// the store, so every index is moved after every pack.
func TestReceive_APacksIndexMovesLast(t *testing.T) {
	r := newReadRig(t)
	in, err := openIncoming(r.store)
	if err != nil {
		t.Fatalf("openIncoming: %v", err)
	}
	defer in.discard()
	for _, name := range []string{"pack-a.idx", "pack-a.pack", "pack-a.rev", "pack-b.idx", "pack-b.pack", "tmp_pack_c"} {
		if err := os.WriteFile(filepath.Join(in.dir, "objects", "pack", name), nil, 0o400); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	moved, err := in.moveObjects()
	if err != nil {
		t.Fatalf("moveObjects: %v", err)
	}

	var names []string
	for _, path := range moved {
		names = append(names, filepath.Base(path))
	}
	if want := []string{"pack-a.pack", "pack-a.rev", "pack-b.pack", "pack-a.idx", "pack-b.idx"}; !slices.Equal(names, want) {
		t.Errorf("moved %v, want %v", names, want)
	}
}

// TestReceive_AFailureLeavesTheStoreAsItWas: a receive that fails at any
// step, or brings no ref, changes nothing in the store.
func TestReceive_AFailureLeavesTheStoreAsItWas(t *testing.T) {
	tests := []struct {
		name  string
		setUp func(t *testing.T, r readRig)
		want  string // in the error; "" when the receive exits cleanly
	}{
		{name: "the branch does not exist", want: "couldn't find remote ref", setUp: func(t *testing.T, r readRig) {
			r.l.Git(t, r.workTree, "branch", "-q", "-m", "work", "other")
		}},
		{name: "its history is shallow", setUp: func(t *testing.T, r readRig) {
			r.commit(t, "two.txt")
			r.l.Git(t, r.l.Root, "clone", "-q", "--depth=1", "file://"+r.workTree, r.workTree+".shallow")
			if err := os.RemoveAll(r.workTree); err != nil {
				t.Fatalf("remove: %v", err)
			}
			if err := os.Rename(r.workTree+".shallow", r.workTree); err != nil {
				t.Fatalf("rename: %v", err)
			}
		}},
		{name: "its ref is locked in the store", want: "refs/narvi/push/2/work", setUp: func(t *testing.T, r readRig) {
			r.lock(t, "refs/narvi/push/2/work")
		}},
		{name: "a ref of the store is in the way of its own", want: "refs/narvi/push/2/work", setUp: func(t *testing.T, r readRig) {
			r.l.Git(t, r.store.GitDir, "update-ref", "refs/narvi/push/2", r.tip+"^{commit}")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newReadRig(t)
			if err := r.read(supervisor.New(), "refs/narvi/push/1/work"); err != nil {
				t.Fatalf("the first read: %v", err)
			}
			r.commit(t, "more.txt")
			tc.setUp(t, r)
			before := gitdirtest.Snapshot(t, r.store.GitDir)

			err := r.read(supervisor.New(), "refs/narvi/push/2/work")

			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("read = %v, want an error saying %q", err, tc.want)
			}
			if after := gitdirtest.Snapshot(t, r.store.GitDir); !maps.Equal(before, after) {
				maps.DeleteFunc(after, func(path, entry string) bool { return before[path] == entry })
				t.Errorf("the store changed: %v", after)
			}
		})
	}
}

// TestReceive_ItsFailureTakesNothingFromAnother: a receive whose refs
// cannot be written removes the objects it moved into the store, never a
// pack another receive put there first, nor one a ref already written
// needs.
func TestReceive_ItsFailureTakesNothingFromAnother(t *testing.T) {
	t.Run("a pack another receive brought", func(t *testing.T) {
		r := newReadRig(t)
		r.lock(t, "refs/narvi/push/2/work")
		sup := supervisor.New()
		read := false
		var own []string
		sup.Observe(func(spec supervisor.Spec) {
			// The second receive has its pack, and moves it next.
			if gitCommandName(spec.Args) != "for-each-ref" || read {
				return
			}
			read = true
			own, _ = filepath.Glob(filepath.Join(spec.Dir, "objects", "pack", "pack-*.pack"))
			if err := r.read(supervisor.New(), "refs/narvi/push/1/work"); err != nil {
				t.Errorf("the other receive: %v", err)
			}
		})

		if err := r.read(sup, "refs/narvi/push/2/work"); err == nil {
			t.Fatalf("read = nil, want its ref's lock to fail it")
		}

		packs := r.packs(t)
		if len(own) != 1 || len(packs) != 1 || filepath.Base(own[0]) != filepath.Base(packs[0]) {
			t.Fatalf("the two receives brought %v and %v, want one same pack, or this case proves nothing", own, packs)
		}
		r.assertWhole(t)
	})
	t.Run("a pack a ref it wrote needs", func(t *testing.T) {
		r := newReadRig(t)
		sup := supervisor.New()
		sup.Observe(func(spec supervisor.Spec) {
			// As if git were killed with one ref written and one to go.
			if gitCommandName(spec.Args) == "update-ref" {
				r.l.Git(t, r.store.GitDir, "update-ref", "refs/narvi/push/1/work", r.tip)
				r.lock(t, "refs/narvi/push/2/work")
			}
		})

		if err := r.read(sup, "refs/narvi/push/1/work", "refs/narvi/push/2/work"); err == nil {
			t.Fatalf("read = nil, want the second ref's lock to fail it")
		}

		if got := r.l.Git(t, r.store.GitDir, "rev-parse", "refs/narvi/push/1/work"); got != r.tip {
			t.Errorf("the ref written = %s, want %s", got, r.tip)
		}
		r.assertWhole(t)
	})
}

// TestReceive_NegotiatesFromTheStore: a second read of a branch brings only
// what the store lacks: its receive starts empty, and tells the sender what
// the store holds.
func TestReceive_NegotiatesFromTheStore(t *testing.T) {
	r := newReadRig(t)
	if err := r.read(supervisor.New(), "refs/narvi/push/1/work"); err != nil {
		t.Fatalf("the first read: %v", err)
	}
	first := r.packs(t)
	r.commit(t, "two.txt")

	if err := r.read(supervisor.New(), "refs/narvi/push/2/work"); err != nil {
		t.Fatalf("the second read: %v", err)
	}

	second := slices.DeleteFunc(r.packs(t), func(pack string) bool { return slices.Contains(first, pack) })
	if len(second) != 1 {
		t.Fatalf("the second read brought packs %v, want one", second)
	}
	out := r.l.Git(t, r.store.GitDir, "verify-pack", "-v", strings.TrimSuffix(second[0], ".pack")+".idx")
	objects := 0
	for line := range strings.Lines(out) {
		if fields := strings.Fields(line); len(fields) >= 5 && len(fields[0]) == 40 {
			objects++
		}
	}
	// One commit, its tree and its new blob.
	if objects != 3 {
		t.Errorf("the second read brought %d objects, want 3", objects)
	}
}
