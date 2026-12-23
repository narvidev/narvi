package piproc

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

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
	return &spool{dir: filepath.Join(slot, "spool"), removal: 10 * time.Second, own: Ownership{RootUID: os.Getuid(), RuntimeUID: os.Getuid(), RuntimeGID: os.Getgid()}}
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
	// The process stops with its spool not removed, out of time: the slot's
	// next process finds it, and it is that process's from then on.
	write(t, filepath.Join(s.dir, "1.json"), "left")
	s.removal = 0
	if err := s.close(true); err == nil || !there() {
		t.Fatalf("close with no time = %v, directory there %v", err, there())
	}
	s.removal = 10 * time.Second
	if err := os.RemoveAll(s.dir); err != nil { // as PrepareSlot does
		t.Fatal(err)
	}
	next := &spool{dir: s.dir, own: s.own, removal: s.removal}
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

// TestSpool_RemovalIsBounded: a process that keeps writing in a directory of
// its own under the spool cannot hold its removal: closing gives up at the
// bound, and so does the next turn's start, which then has no spool; and once
// that process is gone, as the stopping process's commands are, what is left
// is removed.
func TestSpool_RemovalIsBounded(t *testing.T) {
	s := newSpool(t)
	s.removal = 200 * time.Millisecond
	if err := s.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	sub := filepath.Join(s.dir, "sub")
	stop := make(chan struct{})
	var writers errgroup.Group
	for w := range 4 {
		writers.Go(func() error {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return nil
				default:
					_ = os.MkdirAll(sub, 0o700)
					_ = os.WriteFile(filepath.Join(sub, strconv.Itoa(w)+"-"+strconv.Itoa(i)), nil, 0o600)
				}
			}
		})
	}
	for _, call := range []struct {
		name string
		do   func() error
	}{{"start", s.start}, {"close", func() error { return s.close(false) }}, {"start once closed", s.start}} {
		write(t, filepath.Join(s.dir, "1.json"), "x")
		at := time.Now()
		if err := call.do(); err == nil {
			t.Errorf("%s returned nil while the spool is written in", call.name)
		}
		if took := time.Since(at); took > 5*time.Second {
			t.Errorf("%s took %s, with a bound of %s", call.name, took, s.removal)
		}
		write(t, filepath.Join(s.dir, "1.json"), "x")
		if _, err := s.read(1, 1); !errors.Is(err, ErrSpool) {
			t.Errorf("read after %s failed = %v, want it closed", call.name, err)
		}
	}
	close(stop)
	_ = writers.Wait()
	s.removal = 10 * time.Second
	if err := s.close(true); err != nil {
		t.Fatalf("close as the process stops: %v", err)
	}
	if _, err := os.Lstat(s.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the spool is still there: %v", err)
	}
}

// TestSpool_RemovalStaysInside: what a link in the spool names is not
// removed with it.
func TestSpool_RemovalStaysInside(t *testing.T) {
	s := newSpool(t)
	if err := s.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	beside := filepath.Join(filepath.Dir(s.dir), "agent")
	if err := errors.Join(os.Mkdir(beside, 0o700), os.MkdirAll(filepath.Join(s.dir, "a", "b"), 0o700),
		os.Symlink(beside, filepath.Join(s.dir, "a", "out")), os.Symlink("../agent", filepath.Join(s.dir, "up"))); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(beside, "kept"), "x")
	if err := s.close(false); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(beside, "kept")); err != nil {
		t.Fatalf("a file outside the spool went with it: %v", err)
	}
}

// TestSpool_RemovesADeepTree: the removal takes the time of what is in the
// spool, however deep a command nested it: 5,000 directories one in the
// other, a file at each level, go well within a bound that opening each from
// the top would pass several times over.
func TestSpool_RemovesADeepTree(t *testing.T) {
	s := newSpool(t)
	if err := s.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	// From the deepest up: no path is as long as the tree is deep.
	top := filepath.Join(s.dir, "0")
	if err := os.Mkdir(top, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 5000 {
		above := filepath.Join(s.dir, strconv.Itoa(i+1))
		if err := errors.Join(os.Mkdir(above, 0o700), os.Rename(top, filepath.Join(above, "d"))); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(above, "f"), "x")
		top = above
	}
	if err := s.close(false); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Lstat(s.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the spool is still there: %v", err)
	}
}
