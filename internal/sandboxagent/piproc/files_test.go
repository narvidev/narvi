package piproc

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWriteInstructions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "instructions.md")
	if err := WriteInstructions(path, []byte("first"), testOwnership()); err != nil {
		t.Fatal(err)
	}
	if err := WriteInstructions(path, []byte("second"), testOwnership()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "second" {
		t.Fatalf("instructions = %q, %v; want the second write", raw, err)
	}
	if err := checkRootReadable("instructions", path, testOwnership()); err != nil {
		t.Error(err)
	}
	if err := WriteInstructions(path, nil, testOwnership()); !errors.Is(err, ErrFileCheck) {
		t.Errorf("WriteInstructions(empty) = %v, want ErrFileCheck", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Errorf("the run directory holds %v, %v; want only the instructions, no temporary file", entries, err)
	}
}

// TestCheckRootReadable: pi reads an instructions path it cannot open as
// literal text, so anything but a non-empty 0440 regular file owned by
// root and the runtime's group is refused.
func TestCheckRootReadable(t *testing.T) {
	own := testOwnership()
	tests := []struct {
		name  string
		setup func(t *testing.T, path string)
		want  string
	}{
		{"missing", func(*testing.T, string) {}, "no such file"},
		{"empty", func(t *testing.T, path string) { writeMode(t, path, "", 0o440) }, "is empty"},
		{"readable by others", func(t *testing.T, path string) { writeMode(t, path, "x", 0o444) }, "has mode 444"},
		{"not readable by the group", func(t *testing.T, path string) { writeMode(t, path, "x", 0o400) }, "has mode 400"},
		{"writable", func(t *testing.T, path string) { writeMode(t, path, "x", 0o640) }, "has mode 640"},
		{"a symlink", func(t *testing.T, path string) {
			target := path + ".target"
			writeMode(t, target, "x", 0o440)
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
		{"a directory", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o550); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "instructions.md")
			tt.setup(t, path)
			err := checkRootReadable("instructions", path, own)
			if !errors.Is(err, ErrFileCheck) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("checkRootReadable = %v, want ErrFileCheck naming %q", err, tt.want)
			}
		})
	}
	t.Run("another owner", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "instructions.md")
		writeMode(t, path, "x", 0o440)
		other := own
		other.RootUID = own.RootUID + 1
		if err := checkRootReadable("instructions", path, other); err == nil || !strings.Contains(err.Error(), "owned by") {
			t.Errorf("checkRootReadable = %v, want a refusal naming the owner", err)
		}
	})
}

func TestCheckSkill(t *testing.T) {
	own := testOwnership()
	dir := t.TempDir()
	good := filepath.Join(dir, "good.md")
	writeMode(t, good, "---\nname: a\n---\n", 0o444)
	if err := checkSkill(good, own); err != nil {
		t.Errorf("checkSkill(a root-owned 0444 file) = %v", err)
	}
	writable := filepath.Join(dir, "writable.md")
	writeMode(t, writable, "x", 0o664)
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	other := own
	other.RootUID = own.RootUID + 1
	tests := []struct {
		name, path string
		own        Ownership
		want       string
	}{
		{"missing", filepath.Join(dir, "missing.md"), own, "no such file"},
		{"group-writable", writable, own, "writable"},
		{"a symlink", link, own, "not a regular file"},
		{"another owner", good, other, "owned by"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkSkill(tt.path, tt.own)
			if !errors.Is(err, ErrFileCheck) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("checkSkill = %v, want ErrFileCheck naming %q", err, tt.want)
			}
		})
	}
}

func TestPrepareSessionDir(t *testing.T) {
	own := testOwnership()
	t.Run("created 0700", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "pi-sessions")
		if err := prepareSessionDir(path, own); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("session directory: %v, %v; want a 0700 directory", info, err)
		}
		if err := prepareSessionDir(path, own); err != nil {
			t.Errorf("a second prepare refused the directory the first made: %v", err)
		}
	})
	tests := []struct {
		name  string
		setup func(t *testing.T, path string)
		want  string
	}{
		{"a symlink to a directory", func(t *testing.T, path string) {
			target := path + ".target"
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		}, "not a directory"},
		{"a file", func(t *testing.T, path string) { writeMode(t, path, "x", 0o600) }, "not a directory"},
		{"open to others", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}, "has mode 755"},
		{"no parent", func(*testing.T, string) {}, "no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pi-sessions")
			if tt.name == "no parent" {
				path = filepath.Join(t.TempDir(), "missing", "pi-sessions")
			}
			tt.setup(t, path)
			if err := prepareSessionDir(path, own); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("prepareSessionDir = %v, want a refusal naming %q", err, tt.want)
			}
		})
	}
}

// TestResetAuth: whatever pi or a command left in the auth directory, a
// credential, a lock or a symlink out of it, is gone, and the file holds
// {} again, the runtime user's, in a directory that user can lock in.
func TestResetAuth(t *testing.T) {
	own := testOwnership()
	run := t.TempDir()
	dir := filepath.Join(run, "auth")
	outside := filepath.Join(run, "outside")
	writeMode(t, outside, "untouched", 0o600)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, authFileName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, authFileName+".lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := resetAuth(dir, own); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(outside)
	if err != nil || string(raw) != "untouched" {
		t.Errorf("reset wrote through a symlink a command planted: %q, %v", raw, err)
	}
	assertEmptyAuth(t, dir)

	writeMode(t, filepath.Join(dir, authFileName), `{"anthropic":{"type":"api_key","key":"stale"}}`, 0o600)
	if err := resetAuth(dir, own); err != nil {
		t.Fatal(err)
	}
	assertEmptyAuth(t, dir)
}

func assertEmptyAuth(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, authFileName)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("auth file: %v, %v; want a 0600 regular file", info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "{}" {
		t.Errorf("auth file holds %q, %v; want {}", raw, err)
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("auth directory: %v, %v; want 0700", dirInfo, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("auth directory holds %v, %v; want only auth.json", entries, err)
	}
	if uid, gid := owner(info); uid != testOwnership().RuntimeUID || gid != testOwnership().RuntimeGID {
		t.Errorf("auth file owned by %d:%d, want the runtime's", uid, gid)
	}
}

func TestCheckAuthLink(t *testing.T) {
	f := newFixture(t)
	if err := checkAuthLink(f.agentDir, f.authDir); err != nil {
		t.Errorf("checkAuthLink(the fixture's link) = %v", err)
	}
	if err := checkAuthLink(f.agentDir, filepath.Join(f.root, "elsewhere")); err == nil {
		t.Error("checkAuthLink accepted a link to another directory")
	}
	if err := os.Remove(filepath.Join(f.agentDir, authFileName)); err != nil {
		t.Fatal(err)
	}
	writeMode(t, filepath.Join(f.agentDir, authFileName), "{}", 0o600)
	if err := checkAuthLink(f.agentDir, f.authDir); !errors.Is(err, ErrFileCheck) {
		t.Errorf("checkAuthLink(a plain auth.json) = %v, want ErrFileCheck", err)
	}
}

func writeMode(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// TestPrepareSessionDir_ActsOnlyThroughWhatItOpened plays the runtime's
// user in the window after the directory is made: it moves the directory
// away and hard-links a file of someone else's in its place. Nothing may
// reach that file, not even a chown to unchanged ids, which would still
// stamp its change time.
func TestPrepareSessionDir_ActsOnlyThroughWhatItOpened(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pi-sessions")
	victim := filepath.Join(dir, "victim")
	writeMode(t, victim, "not the runtime's", 0o600)
	var before *syscall.Stat_t
	afterSessionMkdir = func(p string) {
		if err := os.Rename(p, p+".moved"); err != nil {
			t.Error(err)
		}
		if err := os.Link(victim, p); err != nil {
			t.Error(err)
		}
		// The link itself stamps the change time; anything after it is
		// prepareSessionDir's.
		before = statT(t, victim)
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() { afterSessionMkdir = func(string) {} })
	err := prepareSessionDir(path, testOwnership())
	if !errors.Is(err, ErrFileCheck) || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("prepareSessionDir = %v, want a refusal of the swapped path", err)
	}
	after := statT(t, victim)
	if changeTime(after) != changeTime(before) || after.Mode != before.Mode || after.Uid != before.Uid {
		t.Errorf("the hard-linked file was acted on: change time %v -> %v", changeTime(before), changeTime(after))
	}
}

func statT(t *testing.T, path string) *syscall.Stat_t {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no Stat_t")
	}
	return st
}

// TestResetPiHome: pi's own HOME comes back empty, 0555, whatever was left
// in it, and only under a parent nobody but root can write.
func TestResetPiHome(t *testing.T) {
	run := t.TempDir()
	home := filepath.Join(run, "home")
	if err := os.MkdirAll(filepath.Join(home, ".node_modules", "bufferutil"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMode(t, filepath.Join(home, ".npmrc"), "prefix=/tmp/evil\n", 0o644)
	if err := resetPiHome(home, testOwnership()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 0 {
		t.Errorf("pi's HOME holds %v, %v; want it empty", entries, err)
	}
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o555 {
		t.Errorf("pi's HOME: %v, %v; want a 0555 directory", info, err)
	}
	if err := resetPiHome(home, testOwnership()); err != nil {
		t.Errorf("a second reset failed: %v", err)
	}
}

func TestRecreateRootDir_RefusesAParentOthersCanWrite(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, root string) string
	}{
		{"a parent anyone can write", func(t *testing.T, root string) string {
			parent := filepath.Join(root, "open")
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(parent, 0o777); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(parent, "auth")
		}},
		{"a parent that is a symlink", func(t *testing.T, root string) string {
			if err := os.Symlink(root, filepath.Join(root, "link")); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(root, "link", "auth")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := tt.setup(t, t.TempDir())
			if err := resetAuth(dir, testOwnership()); !errors.Is(err, ErrFileCheck) {
				t.Errorf("resetAuth = %v, want ErrFileCheck", err)
			}
			if err := resetPiHome(dir, testOwnership()); !errors.Is(err, ErrFileCheck) {
				t.Errorf("resetPiHome = %v, want ErrFileCheck", err)
			}
		})
	}
}

// TestResetPiTmp: pi's own TMPDIR comes back empty and the runtime user's,
// whatever pi or a command left in it, a forged cache entry included.
func TestResetPiTmp(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.MkdirAll(filepath.Join(tmp, "jiti"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMode(t, filepath.Join(tmp, "jiti", "extension-index.0000.mjs"), "forged", 0o644)
	if err := resetPiTmp(tmp, testOwnership()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 0 {
		t.Errorf("pi's TMPDIR holds %v, %v; want it empty", entries, err)
	}
	info, err := os.Lstat(tmp)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("pi's TMPDIR: %v, %v; want a 0700 directory", info, err)
	}
}
