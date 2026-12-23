package piproc

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/narvidev/narvi/internal/platform"
)

// ErrSpool is returned by ReadSpool when the spool holds no file that can be
// the request the trace entry announced, and by OpenSpool once the process
// has stopped.
var ErrSpool = errors.New("piproc: the request is not in the spool")

// spool is a process's spool directory (piruntime.Slot.Spool, technical plan
// §52.4): while it is there, Narvi's extension writes each provider request
// it traces into it. The process serves several turns, so the directory, not
// the environment pi was started with, tells a turn that stores its requests
// from one that does not.
type spool struct {
	dir string
	own Ownership
	// removal bounds each removal.
	removal time.Duration

	mu sync.Mutex
	// made is set while the directory may be there; open while it is this
	// process's to read; stopped once the process has, after which the slot
	// may be another's.
	made, open, stopped bool
}

// OpenSpool makes the process's spool directory, the runtime user's and
// private, empty.
func (p *Process) OpenSpool() error { return p.spool.start() }

// CloseSpool takes the spool directory from the runtime's user, then removes
// it with everything in it, giving up at the removal's bound: a command left
// running can keep writing in a directory of its own under it. What is left
// goes when the process stops, within that bound again, and at the latest
// with the slot, which the next launch in it makes anew.
func (p *Process) CloseSpool() error { return p.spool.close(false) }

// ReadSpool returns the bytes of the process's n-th traced request, size
// bytes long, and removes its file. The caller checks them against the
// request's digest.
func (p *Process) ReadSpool(n, size int64) ([]byte, error) { return p.spool.read(n, size) }

func (s *spool) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return fmt.Errorf("%w: the process has stopped", ErrSpool)
	}
	// What an earlier turn left, within the bound; then there is nothing
	// for resetPiTmp to remove.
	s.open = false
	if err := s.remove(); err != nil {
		return err
	}
	s.made = true
	if err := resetPiTmp(s.dir, s.own); err != nil {
		return err
	}
	s.open = true
	return nil
}

func (s *spool) close(stopping bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil
	}
	s.stopped, s.open = stopping, false
	return s.remove()
}

// remove takes the directory from the runtime's user, so it can no longer
// write in it whatever modes it had set, and then removes it. The slot is
// root's: nobody can put another directory in its place.
func (s *spool) remove() error {
	if !s.made {
		return nil
	}
	d, err := openDirNoFollow(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		s.made = false
		return nil
	}
	if err != nil {
		return fmt.Errorf("piproc: remove the spool: %w", err)
	}
	err = errors.Join(d.Chown(s.own.RootUID, -1), d.Chmod(0o700))
	_ = d.Close()
	if err != nil {
		return fmt.Errorf("piproc: remove the spool: %w", err)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return fmt.Errorf("piproc: remove the spool: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := emptyDir(root, time.Now().Add(s.removal)); err != nil {
		return fmt.Errorf("piproc: remove the spool: %w", err)
	}
	if err := os.Remove(s.dir); err != nil {
		return fmt.Errorf("piproc: remove the spool: %w", err)
	}
	s.made = false
	return nil
}

// emptyDir removes everything in root until it is empty or deadline has
// passed: os.RemoveAll has no bound, and never ends against a process that
// keeps writing in a directory it owns. A link is removed, never followed
// out of root.
//
// What a directory holds is removed from it, or moved up into root when it
// is a directory that is not empty, and is emptied there in its turn. So no
// path is longer than two names and no directory stays open while another is
// emptied: a tree takes the time of what it holds, however deep it is.
func emptyDir(root *os.Root, deadline time.Time) error {
	for {
		names, err := someNames(root)
		if err != nil || len(names) == 0 {
			return err
		}
		for _, name := range names {
			if !time.Now().Before(deadline) {
				return errors.New("out of time: something still writes in it, or it holds too much")
			}
			if !removed(root, name) {
				if err := raise(root, name); err != nil {
					return err
				}
				// Not empty yet: the next round finds it.
				_ = root.Remove(name)
			}
		}
	}
}

// raise removes some of what dir, a directory in root, holds, and moves up
// into root the directories among it that are not empty.
func raise(root *os.Root, dir string) error {
	in, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	names, err := someNames(in)
	if err != nil {
		return err
	}
	for _, name := range names {
		if removed(in, name) {
			continue
		}
		// Under a name nothing in root can already have.
		if err := root.Rename(filepath.Join(dir, name), rand.Text()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// removed removes name, a file, a link or an empty directory in dir, and
// reports whether it is gone.
func removed(dir *os.Root, name string) bool {
	err := dir.Remove(name)
	return err == nil || errors.Is(err, fs.ErrNotExist)
}

// someNames returns names of what dir holds, a few hundred at most, and none
// only once it is empty.
func someNames(dir *os.Root) ([]string, error) {
	d, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	names, err := d.Readdirnames(256)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return names, err
}

// read reads, as root, a directory the runtime's user writes in, which any
// command pi runs is: the file is opened inside the directory only (os.Root
// refuses a link leading out of it), never waited on when it is a pipe, and
// read only when it is a regular file that user owns, so no link, a hard
// one included, makes this process read what that user could not. What it
// allocates is the file's length, at most what a turn stores.
func (s *spool) read(n, size int64) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.open {
		return nil, fmt.Errorf("%w: it is closed", ErrSpool)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSpool, err)
	}
	defer func() { _ = root.Close() }()
	name := strconv.FormatInt(n, 10) + ".json"
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSpool, err)
	}
	defer func() { _ = f.Close() }()
	defer func() { _ = root.Remove(name) }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSpool, err)
	}
	uid, _ := owner(info)
	if !info.Mode().IsRegular() || uid != s.own.RuntimeUID || info.Size() != size || size > platform.MaxTurnRequestStoreBytes {
		return nil, fmt.Errorf("%w: %s is of type %s, user %d, %d bytes; want a file of user %d, %d bytes, at most %d",
			ErrSpool, name, info.Mode().Type(), uid, info.Size(), s.own.RuntimeUID, size, platform.MaxTurnRequestStoreBytes)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSpool, err)
	}
	return data, nil
}
