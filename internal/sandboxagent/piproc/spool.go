package piproc

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"syscall"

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

	mu sync.Mutex
	// open is set while the directory is this process's to read; stopped
	// once the process has, after which the slot may be another's.
	open, stopped bool
}

// OpenSpool makes the process's spool directory, the runtime user's and
// private, empty.
func (p *Process) OpenSpool() error { return p.spool.start() }

// CloseSpool removes the spool directory with everything in it. Stop does
// too.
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
	if err := resetPiTmp(s.dir, s.own); err != nil {
		return err
	}
	s.open = true
	return nil
}

// close takes the directory from the runtime's user before it removes it,
// so one that cannot be removed whole is still one the extension no longer
// writes in. The slot is root's: nobody can put another directory in its
// place.
func (s *spool) close(stopped bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = s.stopped || stopped
	if !s.open {
		return nil
	}
	s.open = false
	d, err := openDirNoFollow(s.dir)
	if err != nil {
		return fmt.Errorf("piproc: close the spool: %w", err)
	}
	err = d.Chown(s.own.RootUID, -1)
	_ = d.Close()
	if err := errors.Join(err, os.RemoveAll(s.dir)); err != nil {
		return fmt.Errorf("piproc: close the spool: %w", err)
	}
	return nil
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
