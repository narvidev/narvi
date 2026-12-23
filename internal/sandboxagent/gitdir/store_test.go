package gitdir_test

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

const (
	testRepoURL      = "https://example.invalid/narvi/repo.git"
	testOtherRepoURL = "https://example.invalid/narvi/other.git"
	storeTimeout     = 30 * time.Second
	stopGrace        = 2 * time.Second
)

// wantStoreConfig is the whole config EnsureStore writes, as `git config
// --list` prints it.
func wantStoreConfig(repoURL string) []string {
	return []string{
		"core.repositoryformatversion=0",
		"core.filemode=true",
		"core.bare=true",
		"core.sharedrepository=0600",
		"core.logallrefupdates=false",
		"core.hookspath=/dev/null",
		"gc.auto=0",
		"maintenance.auto=false",
		"remote.origin.url=" + repoURL,
		"remote.origin.fetch=+refs/heads/*:refs/remotes/origin/*",
		"remote.origin.followremotehead=never",
	}
}

func storeIn(l gitdirtest.Layout) githarden.Store {
	return githarden.Store{GitDir: filepath.Join(l.GitDirRoot, "repo")}
}

// TestSessionConfigEnvVar_MatchesBoot: the name this package takes out of
// the store's own git environment, a copy (importing boot would cycle), is
// boot's.
func TestSessionConfigEnvVar_MatchesBoot(t *testing.T) {
	if got := gitdir.SessionConfigEnvVarForTest(); got != boot.SessionConfigEnvVar {
		t.Errorf("gitdir strips %q from the store's git, want boot's %q", got, boot.SessionConfigEnvVar)
	}
}

func ensureStore(t *testing.T, sup *supervisor.Supervisor, store githarden.Store, repoURL string) bool {
	t.Helper()
	hasRefs, err := gitdir.EnsureStore(context.Background(), sup, store, repoURL, storeTimeout, stopGrace)
	if err != nil {
		t.Fatalf("EnsureStore(%s): %v", store.GitDir, err)
	}
	return hasRefs
}

// newOrigin makes a repository with one commit on main under l.Root, the
// stand-in for the session repo's remote, and returns its path.
func newOrigin(t *testing.T, l gitdirtest.Layout) string {
	t.Helper()
	origin := filepath.Join(l.Root, "origin")
	l.Git(t, l.Root, "init", "-q", "-b", "main", origin)
	commitFile(t, l, origin, "a.txt", "one\n")
	return origin
}

// commitFile writes name in the work tree dir and commits it.
func commitFile(t *testing.T, l gitdirtest.Layout, dir, name, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	l.Git(t, dir, "add", "--", name)
	l.Git(t, dir, "commit", "-q", "-m", "commit "+name)
	return l.Git(t, dir, "rev-parse", "HEAD")
}

func assertStoreConfig(t *testing.T, l gitdirtest.Layout, store githarden.Store, repoURL string) {
	t.Helper()
	got := strings.Split(l.Git(t, l.Root, "config", "--file", filepath.Join(store.GitDir, "config"), "--list"), "\n")
	if want := wantStoreConfig(repoURL); !slices.Equal(got, want) {
		t.Errorf("store config =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestEnsureStore_CreatesAPrivateBareRepository pins what a new store is:
// a bare repository, a 0700 directory of this process's, nothing in it
// any other uid could write, and exactly storeConfig's keys.
func TestEnsureStore_CreatesAPrivateBareRepository(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	store := storeIn(l)

	if hasRefs := ensureStore(t, supervisor.New(), store, testRepoURL); hasRefs {
		t.Errorf("a new store reports refs")
	}

	info, err := os.Lstat(store.GitDir)
	if err != nil {
		t.Fatalf("Lstat store: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("store mode = %v, want a 0700 directory", info.Mode())
	}
	if stat := info.Sys().(*syscall.Stat_t); stat.Uid != uint32(os.Getuid()) {
		t.Errorf("store owner = %d, want this process's %d", stat.Uid, os.Getuid())
	}
	err = filepath.WalkDir(store.GitDir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v, want no link and no group or other permission", p, info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk store: %v", err)
	}
	if got := l.Git(t, l.Root, "--git-dir="+store.GitDir, "rev-parse", "--is-bare-repository"); got != "true" {
		t.Errorf("is-bare-repository = %q, want true", got)
	}
	assertStoreConfig(t, l, store, testRepoURL)
}

// TestEnsureStore_RewritesConfigEveryBoot: the config is the session
// config's at every call, so a stale URL or a key from an image, a
// snapshot or an earlier binary never survives.
func TestEnsureStore_RewritesConfigEveryBoot(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	store := storeIn(l)
	sup := supervisor.New()
	ensureStore(t, sup, store, testRepoURL)
	config := filepath.Join(store.GitDir, "config")
	l.Git(t, l.Root, "config", "--file", config, "credential.helper", "!echo planted")
	l.Git(t, l.Root, "config", "--file", config, "core.hooksPath", "/tmp/hooks")

	ensureStore(t, sup, store, testOtherRepoURL)

	assertStoreConfig(t, l, store, testOtherRepoURL)
}

// TestEnsureStore_KeepsAPersistedStore: a store an image or snapshot
// carried keeps its refs and objects, and reports them, so a warm boot
// fetches into it incrementally.
func TestEnsureStore_KeepsAPersistedStore(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	store := storeIn(l)
	sup := supervisor.New()
	origin := newOrigin(t, l)
	ensureStore(t, sup, store, testRepoURL)
	l.Git(t, l.Root, "--git-dir="+store.GitDir, "fetch", "-q", origin, "+refs/heads/*:refs/remotes/origin/*")
	want := l.Git(t, l.Root, "--git-dir="+store.GitDir, "rev-parse", "refs/remotes/origin/main")

	if hasRefs := ensureStore(t, sup, store, testRepoURL); !hasRefs {
		t.Errorf("a store holding a ref reports none")
	}
	if got := l.Git(t, l.Root, "--git-dir="+store.GitDir, "rev-parse", "refs/remotes/origin/main"); got != want {
		t.Errorf("refs/remotes/origin/main = %s after EnsureStore, want %s", got, want)
	}
}

// TestEnsureStore_RemovesWhatACutReceiveLeft: the directory of a receive
// the sandbox stopped in the middle, and git's own temporary files, are
// gone before anything is written to the store, so that a store that filled
// the disk can be booted; what the store holds stays.
func TestEnsureStore_RemovesWhatACutReceiveLeft(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	origin, store := newOrigin(t, l), storeIn(l)
	ensureStore(t, supervisor.New(), store, testRepoURL)
	l.Git(t, l.Root, "--git-dir="+store.GitDir, "fetch", "-q", origin, "+refs/heads/*:refs/remotes/origin/*")
	want := gitdirtest.Snapshot(t, store.GitDir)
	left := []string{"incoming-1/objects/pack/tmp_pack_a", "incoming-1/HEAD", "objects/pack/tmp_pack_b", "objects/pack/tmp_idx_c", "objects/ff/tmp_obj_d", "objects/tmp_objdir-e/pack/pack-f.pack"}
	for _, name := range left {
		path := filepath.Join(store.GitDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte("cut"), 0o400); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	sup := supervisor.New()
	written := false
	sup.Observe(func(spec supervisor.Spec) {
		if written = written || slices.Contains(spec.Args, "config"); !written {
			return
		}
		for _, name := range left {
			if _, err := os.Lstat(filepath.Join(store.GitDir, name)); err == nil {
				t.Errorf("%s is still there when git %v runs", name, spec.Args)
			}
		}
	})

	ensureStore(t, sup, store, testRepoURL)

	if !written {
		t.Fatalf("the config was not written, so this test proves nothing")
	}
	got := gitdirtest.Snapshot(t, store.GitDir)
	delete(got, "objects/ff") // the directory a loose object would be in
	delete(want, "objects/ff")
	if !maps.Equal(got, want) {
		t.Errorf("the store after the boot = %v, want it as it was before the cut receive, %v", got, want)
	}
}

// TestEnsureStore_RebuildsWhatIsNotAStore: whatever else sits at the
// store's path is removed without following any link in it, and a store
// is built in its place; above all a shared agent git-dir, whose
// entries are symlinks into the runtime's .git, which no git command may
// read through.
func TestEnsureStore_RebuildsWhatIsNotAStore(t *testing.T) {
	tests := []struct {
		name string
		// plant puts something at path and returns the directory it must
		// leave untouched.
		plant func(t *testing.T, l gitdirtest.Layout, path string) string
	}{
		{
			name: "a shared agent git-dir",
			plant: func(t *testing.T, l gitdirtest.Layout, path string) string {
				workTree := filepath.Join(l.Workspace, "repo")
				l.Git(t, l.Root, "init", "-q", "-b", "main", workTree)
				commitFile(t, l, workTree, "a.txt", "runtime\n")
				l.SharedShape(t, workTree, path)
				return filepath.Join(workTree, ".git")
			},
		},
		{
			name: "a symlink to another directory",
			plant: func(t *testing.T, l gitdirtest.Layout, path string) string {
				target := filepath.Join(l.Outside, "target")
				mkdirWithFile(t, target)
				if err := os.Symlink(target, path); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				return target
			},
		},
		{
			name: "a directory whose objects is a symlink",
			plant: func(t *testing.T, l gitdirtest.Layout, path string) string {
				target := filepath.Join(l.Outside, "objects")
				mkdirWithFile(t, target)
				if err := os.MkdirAll(filepath.Join(path, "refs"), 0o700); err != nil {
					t.Fatalf("mkdir refs: %v", err)
				}
				if err := os.Symlink(target, filepath.Join(path, "objects")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				return target
			},
		},
		{
			name: "a bare repository whose packed-refs is a symlink",
			plant: func(t *testing.T, l gitdirtest.Layout, path string) string {
				target := filepath.Join(l.Outside, "packed-refs")
				if err := os.WriteFile(target, []byte("# pack-refs with: peeled fully-peeled sorted \n"), 0o600); err != nil {
					t.Fatalf("write: %v", err)
				}
				l.Git(t, l.Root, "init", "-q", "--bare", path)
				if err := os.Symlink(target, filepath.Join(path, "packed-refs")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				return l.Outside
			},
		},
		{
			name: "a directory with no refs",
			plant: func(t *testing.T, l gitdirtest.Layout, path string) string {
				mkdirWithFile(t, filepath.Join(path, "objects"))
				return l.Outside
			},
		},
		{
			name: "a regular file",
			plant: func(t *testing.T, l gitdirtest.Layout, path string) string {
				if err := os.WriteFile(path, []byte("not a store\n"), 0o600); err != nil {
					t.Fatalf("write: %v", err)
				}
				return l.Outside
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := gitdirtest.NewLayout(t, gitdirtest.Self())
			store := storeIn(l)
			untouched := tt.plant(t, l, store.GitDir)
			before := gitdirtest.Snapshot(t, untouched)

			if hasRefs := ensureStore(t, supervisor.New(), store, testRepoURL); hasRefs {
				t.Errorf("a rebuilt store reports refs")
			}

			if after := gitdirtest.Snapshot(t, untouched); !maps.Equal(before, after) {
				t.Errorf("EnsureStore changed %s, which it must never reach:\nbefore %v\nafter  %v", untouched, before, after)
			}
			entries, err := os.ReadDir(store.GitDir)
			if err != nil {
				t.Fatalf("read store: %v", err)
			}
			for _, entry := range entries {
				if entry.Type()&fs.ModeSymlink != 0 {
					t.Errorf("rebuilt store still holds the link %s", entry.Name())
				}
			}
			if got := l.Git(t, l.Root, "--git-dir="+store.GitDir, "rev-parse", "--is-bare-repository"); got != "true" {
				t.Errorf("is-bare-repository = %q, want true", got)
			}
			assertStoreConfig(t, l, store, testRepoURL)
		})
	}
}

// TestEnsureStore_Refuses: a URL the session config could not carry, a
// relative path, or a git-dir root another uid could write is refused
// before anything is built.
func TestEnsureStore_Refuses(t *testing.T) {
	tests := []struct {
		name    string
		repoURL string
		store   func(l gitdirtest.Layout) githarden.Store
		prepare func(t *testing.T, l gitdirtest.Layout)
	}{
		{name: "an ssh URL", repoURL: "ssh://example.invalid/narvi/repo.git", store: storeIn},
		{name: "a relative path", repoURL: testRepoURL, store: func(gitdirtest.Layout) githarden.Store { return githarden.Store{GitDir: "gitdirs/repo"} }},
		{
			name: "a root others can write", repoURL: testRepoURL, store: storeIn,
			prepare: func(t *testing.T, l gitdirtest.Layout) {
				if err := os.Chmod(l.GitDirRoot, 0o777); err != nil {
					t.Fatalf("chmod: %v", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := gitdirtest.NewLayout(t, gitdirtest.Self())
			if tt.prepare != nil {
				tt.prepare(t, l)
			}
			sup := supervisor.New()
			store := tt.store(l)
			if _, err := gitdir.EnsureStore(context.Background(), sup, store, tt.repoURL, storeTimeout, stopGrace); err == nil {
				t.Fatalf("EnsureStore succeeded, want a refusal")
			}
			if n := sup.SpawnCount(); n != 0 {
				t.Errorf("EnsureStore spawned %d processes before refusing, want 0", n)
			}
			if _, err := os.Lstat(filepath.Join(l.GitDirRoot, "repo")); err == nil {
				t.Errorf("a refused EnsureStore left a store behind")
			}
		})
	}
}

func mkdirWithFile(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("keep\n"), 0o600); err != nil {
		t.Fatalf("write keep: %v", err)
	}
}

// TestStoreBuilt: a store's shape is read without running git: a built
// store has it; nothing at the path, a file, and a shared agent git-dir,
// whose objects and refs are symlinks, do not.
func TestStoreBuilt(t *testing.T) {
	tests := []struct {
		name  string
		build func(t *testing.T, l gitdirtest.Layout, store githarden.Store)
		want  bool
	}{
		{name: "nothing there", build: func(*testing.T, gitdirtest.Layout, githarden.Store) {}},
		{name: "a built store", want: true, build: func(t *testing.T, _ gitdirtest.Layout, store githarden.Store) {
			ensureStore(t, supervisor.New(), store, testRepoURL)
		}},
		{name: "a file", build: func(t *testing.T, _ gitdirtest.Layout, store githarden.Store) {
			if err := os.WriteFile(store.GitDir, []byte("not a store\n"), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
		}},
		{name: "a shared agent git-dir", build: func(t *testing.T, l gitdirtest.Layout, store githarden.Store) {
			workTree := filepath.Join(l.Workspace, "repo")
			l.Git(t, l.Root, "init", "-q", "-b", "main", workTree)
			commitFile(t, l, workTree, "a.txt", "runtime\n")
			l.SharedShape(t, workTree, store.GitDir)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := gitdirtest.NewLayout(t, gitdirtest.Self())
			store := storeIn(l)
			tt.build(t, l, store)
			if got := gitdir.StoreBuilt(store); got != tt.want {
				t.Errorf("StoreBuilt() = %v, want %v", got, tt.want)
			}
		})
	}
}
