package gitdir_test

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// These tests put the stores on a small disk of their own, which takes
// Linux and root (gitdirtest.Require): only a real "no space left" shows
// what git leaves behind then.

// smallDisk mounts a tmpfs of 12 MiB at l's git-dir root, and returns how
// many bytes are free on it.
func smallDisk(t *testing.T, l gitdirtest.Layout) func() uint64 {
	t.Helper()
	if err := unix.Mount("tmpfs", l.GitDirRoot, "tmpfs", 0, "size=12m,mode=0700"); err != nil {
		t.Fatalf("mount a tmpfs at %s: %v", l.GitDirRoot, err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(l.GitDirRoot, unix.MNT_DETACH); err != nil {
			t.Errorf("unmount %s: %v", l.GitDirRoot, err)
		}
	})
	return func() uint64 {
		var st unix.Statfs_t
		if err := unix.Statfs(l.GitDirRoot, &st); err != nil {
			t.Fatalf("statfs %s: %v", l.GitDirRoot, err)
		}
		return st.Bavail * uint64(st.Bsize)
	}
}

// writeRandom writes n random bytes, which no compression shrinks, at path,
// and returns the write's error.
func writeRandom(path string, n int64) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = io.CopyN(f, rand.Reader, n)
	return errors.Join(err, f.Close())
}

// TestFullDisk_ARefusedReadGivesItsSpaceBack: a branch too large for the
// disk the store is on is refused, and takes none of it: a smaller one is
// read right after.
func TestFullDisk_ARefusedReadGivesItsSpaceBack(t *testing.T) {
	id := gitdirtest.Require(t)
	l := gitdirtest.NewLayout(t, id)
	free := smallDisk(t, l)
	store, rt, workTree := storeIn(l), runtimeFor(l, id), filepath.Join(l.Workspace, "repo")
	ensureStore(t, supervisor.New(), store, testRepoURL)
	l.Git(t, l.Root, "init", "-q", workTree)
	commit := func(size int64, args ...string) string {
		if err := writeRandom(filepath.Join(workTree, "big.bin"), size); err != nil {
			t.Fatalf("write big.bin: %v", err)
		}
		l.Git(t, workTree, "add", "-A")
		l.Git(t, workTree, append([]string{"commit", "-q", "-m", "big"}, args...)...)
		gitdirtest.Chown(t, workTree, id)
		return l.Git(t, workTree, "rev-parse", "HEAD")
	}
	read := func(ref string) error {
		return gitdir.Transfer(context.Background(), supervisor.New(), gitdir.RuntimeSide(rt, workTree), gitdir.StoreSide(store),
			[]string{"+refs/heads/main:" + ref}, storeTimeout, stopGrace)
	}
	commit(20 << 20)
	before := free()

	for range 3 {
		if err := read("refs/narvi/push/1/main"); err == nil || !strings.Contains(err.Error(), "No space left on device") {
			t.Fatalf("read = %v, want it out of space", err)
		}
		if after := free(); after != before {
			t.Errorf("%d bytes are free after the refused read, want the %d of before", after, before)
		}
	}

	tip := commit(4<<20, "--amend")
	if err := read("refs/narvi/push/2/main"); err != nil {
		t.Fatalf("the smaller branch's read: %v", err)
	}
	if got := l.Git(t, l.Root, "--git-dir="+store.GitDir, "rev-parse", "refs/narvi/push/2/main"); got != tip {
		t.Errorf("the store has %s, want %s", got, tip)
	}
}

// TestFullDisk_ABootAfterACutReceivePasses: a receive stopped with the disk
// full leaves git's temporary pack, which keeps it full. The next boot
// removes it before it writes, so the store is kept and ready.
func TestFullDisk_ABootAfterACutReceivePasses(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Require(t))
	free := smallDisk(t, l)
	origin, store := newOrigin(t, l), storeIn(l)
	ensureStore(t, supervisor.New(), store, testRepoURL)
	l.Git(t, l.Root, "--git-dir="+store.GitDir, "fetch", "-q", origin, "+refs/heads/*:refs/remotes/origin/*")
	tip := l.Git(t, l.Root, "--git-dir="+store.GitDir, "rev-parse", "refs/remotes/origin/main")
	before := free()
	if err := os.MkdirAll(filepath.Join(store.GitDir, "objects", "pack"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := writeRandom(filepath.Join(store.GitDir, "objects", "pack", "tmp_pack_cut"), 20<<20); !errors.Is(err, unix.ENOSPC) {
		t.Fatalf("filling the disk = %v, want no space left", err)
	}
	if err := writeRandom(filepath.Join(store.GitDir, "control"), 1); !errors.Is(err, unix.ENOSPC) {
		t.Fatalf("control: one more byte = %v, want no space left, or this test proves nothing", err)
	}
	if err := os.Remove(filepath.Join(store.GitDir, "control")); err != nil {
		t.Fatalf("remove the control: %v", err)
	}

	if hasRefs := ensureStore(t, supervisor.New(), store, testRepoURL); !hasRefs {
		t.Errorf("the store holds no ref after the boot, want it kept")
	}

	if got := l.Git(t, l.Root, "--git-dir="+store.GitDir, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Errorf("the store's origin/main = %s, want %s", got, tip)
	}
	if after := free(); after+(1<<20) < before {
		t.Errorf("%d bytes are free after the boot, want about the %d of before", after, before)
	}
}
