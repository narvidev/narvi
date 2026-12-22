package gitclone

import (
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

// swapRepoDirInTheWindow makes afterRepoDirMkdir play the runtime between
// makeRuntimeRepoDir's mkdirat and its open: the directory just made is
// moved away and its name becomes a symlink to target. It restores the
// hook when t ends, and reports whether the swap ran.
func swapRepoDirInTheWindow(t *testing.T, target string) *bool {
	t.Helper()
	swapped := new(bool)
	afterRepoDirMkdir = func(path string) {
		if err := os.Rename(path, path+".moved"); err != nil {
			t.Errorf("move %s away: %v", path, err)
			return
		}
		if err := os.Symlink(target, path); err != nil {
			t.Errorf("symlink %s -> %s: %v", path, target, err)
			return
		}
		*swapped = true
	}
	t.Cleanup(func() { afterRepoDirMkdir = func(string) {} })
	return swapped
}

// TestMakeRuntimeRepoDir_ADirectorySwappedForASymlinkIsRefused: the runtime
// replaces the repository's directory with a symlink to a directory
// elsewhere right after it is made and before it is opened. The open does
// not follow the link, so the directory is never handed over through it:
// makeRuntimeRepoDir fails and the directory the link names is left as it
// was.
func TestMakeRuntimeRepoDir_ADirectorySwappedForASymlinkIsRefused(t *testing.T) {
	workspace, target := t.TempDir(), t.TempDir()
	before := gitdirtest.Snapshot(t, target)
	swapped := swapRepoDirInTheWindow(t, target)

	err := makeRuntimeRepoDir(workspace, "widgets", gitdirtest.Self().Credential())
	if !*swapped {
		t.Fatal("the swap never ran, so this test proves nothing")
	}
	if err == nil {
		t.Error("makeRuntimeRepoDir() = nil after its directory was swapped for a symlink, want it refused")
	}
	if after := gitdirtest.Snapshot(t, target); !maps.Equal(before, after) {
		t.Errorf("the directory the symlink names changed: %v -> %v", before, after)
	}
}

// TestPlantedSymlink_RepoDirectoryWindow_ColdBootRefuses: the two-uid half.
// The runtime swaps the directory just made for a symlink to a directory
// of root's; were the open to follow it, root would give that directory to
// the runtime. It stays root's, and makeRuntimeRepoDir fails.
func TestPlantedSymlink_RepoDirectoryWindow_ColdBootRefuses(t *testing.T) {
	id := gitdirtest.Require(t)
	workspace, target := t.TempDir(), filepath.Join(t.TempDir(), "root-only")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", target, err)
	}
	swapped := swapRepoDirInTheWindow(t, target)

	err := makeRuntimeRepoDir(workspace, "widgets", id.Credential())
	if !*swapped {
		t.Fatal("the swap never ran, so this test proves nothing")
	}
	if err == nil {
		t.Error("makeRuntimeRepoDir() = nil after its directory was swapped for a symlink, want it refused")
	}
	info, statErr := os.Lstat(target)
	if statErr != nil {
		t.Fatalf("lstat %s: %v", target, statErr)
	}
	if st := info.Sys().(*syscall.Stat_t); st.Uid != 0 || st.Gid != 0 {
		t.Errorf("root's directory is owned by %d:%d after the swap, want 0:0", st.Uid, st.Gid)
	}
}
