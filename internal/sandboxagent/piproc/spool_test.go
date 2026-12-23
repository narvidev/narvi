package piproc

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/narvidev/narvi/internal/platform"
)

// newSpool is a spool in a slot directory of the test's own user, both of
// Ownership's roles.
func newSpool(t *testing.T) *spool {
	t.Helper()
	slot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &spool{dir: filepath.Join(slot, "spool"), own: Ownership{RootUID: os.Getuid(), RuntimeUID: os.Getuid(), RuntimeGID: os.Getgid()}}
}

// TestSpool_ReadsOnlyTheAnnouncedFile: a request is read once, whole, from a
// regular file of the runtime's user and of the announced length; anything
// else that user can put in its place is refused, without being followed,
// waited on or read, and is not there afterwards.
func TestSpool_ReadsOnlyTheAnnouncedFile(t *testing.T) {
	const body = "the request"
	size := int64(len(body))
	for _, tc := range []struct {
		name string
		size int64
		plan func(t *testing.T, s *spool, path string)
		want bool
	}{
		{"its file", size, func(t *testing.T, _ *spool, path string) { write(t, path, body) }, true},
		{"no file", size, func(*testing.T, *spool, string) {}, false},
		{"a longer file", size, func(t *testing.T, _ *spool, path string) { write(t, path, body+"!") }, false},
		{"a file cut short", size, func(t *testing.T, _ *spool, path string) { write(t, path, body[:4]) }, false},
		{"a link out of the spool", size, func(t *testing.T, s *spool, path string) {
			outside := filepath.Join(filepath.Dir(s.dir), "secret")
			write(t, outside, body)
			if err := os.Symlink(outside, path); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a pipe", 0, func(t *testing.T, _ *spool, path string) {
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a directory", 0, func(t *testing.T, _ *spool, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"another user's file", size, func(t *testing.T, s *spool, path string) {
			write(t, path, body)
			s.own.RuntimeUID++ // the file is not the runtime's
		}, false},
		{"more than a turn stores", platform.MaxTurnRequestStoreBytes + 1, func(t *testing.T, _ *spool, path string) {
			write(t, path, "")
			if err := os.Truncate(path, platform.MaxTurnRequestStoreBytes+1); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSpool(t)
			if err := s.start(); err != nil {
				t.Fatalf("start: %v", err)
			}
			path := filepath.Join(s.dir, "7.json")
			tc.plan(t, s, path)
			data, err := s.read(7, tc.size)
			if tc.want {
				if err != nil || string(data) != body {
					t.Fatalf("read = %q, %v; want the request", data, err)
				}
			} else if !errors.Is(err, ErrSpool) || data != nil {
				t.Fatalf("read = %q, %v; want ErrSpool", data, err)
			}
			if _, err := s.read(7, tc.size); !errors.Is(err, ErrSpool) {
				t.Fatalf("read again = %v, want the file gone", err)
			}
		})
	}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSpool_ExistsOnlyWhileOpen: the directory is there, private and empty,
// from start to close, whatever was left in it; nothing is read outside of
// that; and once the process has stopped it is neither made again nor
// removed, since the slot may be another process's.
func TestSpool_ExistsOnlyWhileOpen(t *testing.T) {
	s := newSpool(t)
	there := func() bool { _, err := os.Lstat(s.dir); return err == nil }
	if _, err := s.read(1, 1); !errors.Is(err, ErrSpool) || there() {
		t.Fatalf("read before start = %v, directory there %v", err, there())
	}
	if err := s.close(false); err != nil {
		t.Fatalf("close before start: %v", err)
	}
	for range 2 {
		if err := s.start(); err != nil {
			t.Fatalf("start: %v", err)
		}
		entries, err := os.ReadDir(s.dir)
		info, statErr := os.Lstat(s.dir)
		if err != nil || statErr != nil || len(entries) != 0 || info.Mode() != os.ModeDir|0o700 {
			t.Fatalf("the spool made is %v with %v (%v, %v), want an empty private directory", info.Mode(), entries, err, statErr)
		}
		write(t, filepath.Join(s.dir, "1.json"), "x")
		if err := os.MkdirAll(filepath.Join(s.dir, "a", "b"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.close(false); err != nil || there() {
		t.Fatalf("close = %v, directory there %v", err, there())
	}
	if _, err := s.read(1, 1); !errors.Is(err, ErrSpool) {
		t.Fatalf("read once closed = %v", err)
	}

	if err := s.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := s.close(true); err != nil || there() {
		t.Fatalf("close as the process stops = %v, directory there %v", err, there())
	}
	next := &spool{dir: s.dir, own: s.own}
	if err := next.start(); err != nil {
		t.Fatalf("the slot's next process: start: %v", err)
	}
	write(t, filepath.Join(s.dir, "1.json"), "next")
	if err := s.start(); !errors.Is(err, ErrSpool) {
		t.Fatalf("start once stopped = %v, want ErrSpool", err)
	}
	if err := s.close(false); err != nil {
		t.Fatalf("close once stopped: %v", err)
	}
	if data, err := s.read(1, 4); !errors.Is(err, ErrSpool) {
		t.Fatalf("read once stopped = %q, %v; want the next process's file left alone", data, err)
	}
	if data, err := next.read(1, 4); err != nil || string(data) != "next" {
		t.Fatalf("the slot's next process reads %q, %v", data, err)
	}
}
