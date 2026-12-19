package nofollow_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/nofollow"
)

// layout is a base directory and a directory outside it, each with one
// file whose bytes a test checks never change.
type layout struct {
	base, outside, outsideFile string
}

const outsideBytes = "outside, never to be read or written through a link\n"

// escapeToOutside stands for the path from the base to the outside file
// through "..", which only the layout knows.
const escapeToOutside = "<escape>"

func newLayout(t *testing.T) layout {
	t.Helper()
	l := layout{base: t.TempDir(), outside: t.TempDir()}
	l.outsideFile = filepath.Join(l.outside, "target")
	if err := os.WriteFile(l.outsideFile, []byte(outsideBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	return l
}

// outsideUnchanged fails t if anything in l.outside changed: its file's
// bytes, or a new entry.
func (l layout) outsideUnchanged(t *testing.T) {
	t.Helper()
	got, err := os.ReadFile(l.outsideFile)
	if err != nil || string(got) != outsideBytes {
		t.Errorf("the file outside the base is %q (%v), want it unchanged", got, err)
	}
	entries, err := os.ReadDir(l.outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("the directory outside the base holds %d entries, want only its own file", len(entries))
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// TestReadFile: a regular file below the base is read; a missing one is
// not-exist; a link at the file or at a directory on the way, a FIFO, and
// a path leaving the base are errors, and nothing outside is read.
func TestReadFile(t *testing.T) {
	cases := []struct {
		name         string
		rel          string
		prepare      func(t *testing.T, l layout)
		want         string
		wantNotExist bool
		wantErr      error
		wantAnyErr   bool
	}{
		{name: "a regular file", rel: "a/b/file", prepare: func(t *testing.T, l layout) { mustWrite(t, filepath.Join(l.base, "a/b/file"), "inside") }, want: "inside"},
		{name: "a missing file", rel: "a/file", prepare: func(t *testing.T, l layout) { mustWrite(t, filepath.Join(l.base, "a/other"), "x") }, wantNotExist: true},
		{name: "a missing directory", rel: "missing/file", prepare: func(*testing.T, layout) {}, wantNotExist: true},
		{name: "the file is a link", rel: "a/file", prepare: func(t *testing.T, l layout) { mustLink(t, l.outsideFile, filepath.Join(l.base, "a/file")) }, wantAnyErr: true},
		{name: "a directory on the way is a link", rel: "a/target", prepare: func(t *testing.T, l layout) { mustLink(t, l.outside, filepath.Join(l.base, "a")) }, wantAnyErr: true},
		{name: "a FIFO", rel: "fifo", prepare: func(t *testing.T, l layout) {
			if err := syscall.Mkfifo(filepath.Join(l.base, "fifo"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, wantErr: nofollow.ErrNotRegular},
		{name: "a directory", rel: "dir", prepare: func(t *testing.T, l layout) {
			if err := os.Mkdir(filepath.Join(l.base, "dir"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, wantErr: nofollow.ErrNotRegular},
		{name: "a path leaving the base", rel: escapeToOutside, prepare: func(*testing.T, layout) {}, wantAnyErr: true},
		{name: "an absolute path", rel: "/etc/hosts", prepare: func(*testing.T, layout) {}, wantAnyErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newLayout(t)
			tc.prepare(t, l)
			rel := tc.rel
			if rel == escapeToOutside {
				rel = filepath.Join("..", filepath.Base(l.outside), "target")
			}
			got, err := nofollow.ReadFile(l.base, rel)
			switch {
			case tc.wantNotExist:
				if !errors.Is(err, fs.ErrNotExist) || !os.IsNotExist(err) {
					t.Fatalf("ReadFile = %v, want a not-exist error", err)
				}
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ReadFile = %q, %v; want %v", got, err, tc.wantErr)
				}
			case tc.wantAnyErr:
				if err == nil {
					t.Fatalf("ReadFile = %q, nil; want an error", got)
				}
			default:
				if err != nil || string(got) != tc.want {
					t.Fatalf("ReadFile = %q, %v; want %q", got, err, tc.want)
				}
			}
			if strings.Contains(string(got), "outside") {
				t.Errorf("ReadFile returned the outside file's bytes")
			}
			l.outsideUnchanged(t)
		})
	}
}

// TestWriteFile: a write makes the missing directories, replaces an
// existing file or a link at the name with a regular file (the link's
// target untouched), refuses a link at a directory on the way, and
// leaves no temporary file behind, whether it succeeds or fails.
func TestWriteFile(t *testing.T) {
	cases := []struct {
		name    string
		rel     string
		prepare func(t *testing.T, l layout)
		wantErr bool
	}{
		{name: "missing directories are made", rel: "a/b/c/file", prepare: func(*testing.T, layout) {}},
		{name: "an existing file is replaced", rel: "file", prepare: func(t *testing.T, l layout) { mustWrite(t, filepath.Join(l.base, "file"), "old") }},
		{name: "a link at the name is replaced, not written through", rel: "a/file", prepare: func(t *testing.T, l layout) { mustLink(t, l.outsideFile, filepath.Join(l.base, "a/file")) }},
		{name: "a dangling link at the name is replaced", rel: "file", prepare: func(t *testing.T, l layout) {
			mustLink(t, filepath.Join(l.outside, "never-created"), filepath.Join(l.base, "file"))
		}},
		{name: "a directory on the way is a link", rel: "a/new", prepare: func(t *testing.T, l layout) { mustLink(t, l.outside, filepath.Join(l.base, "a")) }, wantErr: true},
		{name: "a dangling link on the way", rel: "a/new", prepare: func(t *testing.T, l layout) {
			mustLink(t, filepath.Join(l.outside, "never-created"), filepath.Join(l.base, "a"))
		}, wantErr: true},
		{name: "the name is a directory", rel: "dir", prepare: func(t *testing.T, l layout) {
			mustWrite(t, filepath.Join(l.base, "dir", "inside"), "x")
		}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newLayout(t)
			tc.prepare(t, l)
			err := nofollow.WriteFile(l.base, tc.rel, []byte("written"), 0o644)
			if (err != nil) != tc.wantErr {
				t.Fatalf("WriteFile = %v, want an error: %v", err, tc.wantErr)
			}
			if !tc.wantErr {
				path := filepath.Join(l.base, tc.rel)
				info, err := os.Lstat(path)
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("%s after the write: %v, %v; want a regular file", path, info, err)
				}
				if got, _ := os.ReadFile(path); string(got) != "written" {
					t.Errorf("%s = %q, want %q", path, got, "written")
				}
				if perm := info.Mode().Perm(); perm&0o044 != 0o044 || perm&0o022 != 0 {
					t.Errorf("%s has mode %v, want 0644 under a usual umask", path, perm)
				}
			}
			l.outsideUnchanged(t)
			if err := filepath.WalkDir(l.base, func(p string, d fs.DirEntry, err error) error {
				if err == nil && strings.Contains(d.Name(), ".tmp-") {
					t.Errorf("a temporary file was left behind: %s", p)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestRemove: a file below the base is removed; a link at the name is
// removed itself, its target untouched; a link at a directory on the way
// is an error, and nothing outside is removed; a missing entry is
// not-exist.
func TestRemove(t *testing.T) {
	cases := []struct {
		name         string
		rel          string
		prepare      func(t *testing.T, l layout)
		wantNotExist bool
		wantErr      bool
	}{
		{name: "a file", rel: "a/file", prepare: func(t *testing.T, l layout) { mustWrite(t, filepath.Join(l.base, "a/file"), "x") }},
		{name: "a link at the name is removed itself", rel: "a/file", prepare: func(t *testing.T, l layout) { mustLink(t, l.outsideFile, filepath.Join(l.base, "a/file")) }},
		{name: "a directory on the way is a link", rel: "a/target", prepare: func(t *testing.T, l layout) { mustLink(t, l.outside, filepath.Join(l.base, "a")) }, wantErr: true},
		{name: "a missing entry", rel: "a/file", prepare: func(*testing.T, layout) {}, wantNotExist: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newLayout(t)
			tc.prepare(t, l)
			err := nofollow.Remove(l.base, tc.rel)
			switch {
			case tc.wantNotExist:
				if !os.IsNotExist(err) {
					t.Fatalf("Remove = %v, want a not-exist error", err)
				}
			case tc.wantErr:
				if err == nil {
					t.Fatal("Remove = nil, want an error")
				}
			default:
				if err != nil {
					t.Fatalf("Remove = %v, want nil", err)
				}
				if _, err := os.Lstat(filepath.Join(l.base, tc.rel)); !os.IsNotExist(err) {
					t.Errorf("the entry is still there: %v", err)
				}
			}
			l.outsideUnchanged(t)
		})
	}
}
