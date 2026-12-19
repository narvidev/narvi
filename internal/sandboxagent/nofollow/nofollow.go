// Package nofollow reads, writes and removes one file below a directory
// the caller trusts, without following a symbolic link at any component
// below that directory. Every directory on the way is opened relative to
// the one before it with O_NOFOLLOW, and so is the file itself; a write
// goes to a new file beside the target that is then renamed over its
// name, which replaces whatever entry was there, a link included, rather
// than writing through it.
//
// base itself is opened by its path, as the caller names it: a fixed
// directory whose name and parents only root can change (a workspace, the
// runtime's home), never one a path below it chose.
package nofollow

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrNotRegular is what ReadFile reports for an entry that is not a
// regular file: a FIFO, a socket, a device or a directory.
var ErrNotRegular = errors.New("not a regular file")

// dirMode is the mode WriteFile makes a missing directory with, before
// the process's umask.
const dirMode = 0o755

// ReadFile returns the contents of base/rel. A link anywhere below base,
// the file's own name included, is an error; so is an entry that is not
// a regular file (ErrNotRegular), which is never opened for reading, a
// FIFO included. A component that does not exist is an *fs.PathError
// satisfying errors.Is(err, fs.ErrNotExist), as os.ReadFile's is.
func ReadFile(base, rel string) ([]byte, error) {
	dirs, name, err := split(rel)
	if err != nil {
		return nil, err
	}
	dirfd, dirPath, err := walk(base, dirs, false)
	if err != nil {
		return nil, err
	}
	defer closeFD(dirfd)

	path := filepath.Join(dirPath, name)
	fd, err := openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: path, Err: ErrNotRegular}
	}
	return io.ReadAll(f)
}

// WriteFile writes data to base/rel with perm (before the umask), making
// each missing directory below base (0755 before the umask) on the way. A
// link at any directory below base is an error. The data goes to a new
// file in rel's directory, which is then renamed to rel's name: whatever
// entry had that name, a link included, is replaced, never written
// through. On any failure the new file is removed.
func WriteFile(base, rel string, data []byte, perm fs.FileMode) error {
	dirs, name, err := split(rel)
	if err != nil {
		return err
	}
	dirfd, dirPath, err := walk(base, dirs, true)
	if err != nil {
		return err
	}
	defer closeFD(dirfd)

	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Errorf("nofollow: name a new file for %s: %w", filepath.Join(dirPath, name), err)
	}
	tmp := "." + name + ".tmp-" + hex.EncodeToString(suffix)
	tmpPath := filepath.Join(dirPath, tmp)
	fd, err := openat(dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm.Perm()))
	if err != nil {
		return &fs.PathError{Op: "create", Path: tmpPath, Err: err}
	}
	f := os.NewFile(uintptr(fd), tmpPath)
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return err
	}
	if err := ignoringEINTR(func() error { return unix.Renameat(dirfd, tmp, dirfd, name) }); err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return &os.LinkError{Op: "rename", Old: tmpPath, New: filepath.Join(dirPath, name), Err: err}
	}
	return nil
}

// Remove removes the entry base/rel names, itself: a link there is
// removed, never what it points at. A link at any directory below base
// is an error. A component that does not exist is an *fs.PathError
// satisfying errors.Is(err, fs.ErrNotExist), as os.Remove's is.
func Remove(base, rel string) error {
	dirs, name, err := split(rel)
	if err != nil {
		return err
	}
	dirfd, dirPath, err := walk(base, dirs, false)
	if err != nil {
		return err
	}
	defer closeFD(dirfd)
	if err := ignoringEINTR(func() error { return unix.Unlinkat(dirfd, name, 0) }); err != nil {
		return &fs.PathError{Op: "remove", Path: filepath.Join(dirPath, name), Err: err}
	}
	return nil
}

// split checks rel names an entry below base, by a relative path that
// never leaves it, and returns its directories and its own name.
func split(rel string) ([]string, string, error) {
	clean := filepath.Clean(rel)
	if rel == "" || filepath.IsAbs(rel) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, "", fmt.Errorf("nofollow: %q is not a path below the base directory", rel)
	}
	parts := strings.Split(clean, string(filepath.Separator))
	return parts[:len(parts)-1], parts[len(parts)-1], nil
}

// walk opens base, then each of dirs below it relative to the one before,
// never following a link, and returns the last one's fd and path. With
// create, a missing directory is made first. The caller closes the fd.
func walk(base string, dirs []string, create bool) (int, string, error) {
	fd, err := openat(unix.AT_FDCWD, base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", &fs.PathError{Op: "open", Path: base, Err: err}
	}
	path := base
	for _, name := range dirs {
		path = filepath.Join(path, name)
		next, err := openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if create && errors.Is(err, unix.ENOENT) {
			if mkErr := ignoringEINTR(func() error { return unix.Mkdirat(fd, name, dirMode) }); mkErr != nil && !errors.Is(mkErr, unix.EEXIST) {
				closeFD(fd)
				return -1, "", &fs.PathError{Op: "mkdir", Path: path, Err: mkErr}
			}
			next, err = openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		}
		closeFD(fd)
		if err != nil {
			return -1, "", &fs.PathError{Op: "open", Path: path, Err: err}
		}
		fd = next
	}
	return fd, path, nil
}

func openat(dirfd int, name string, flags int, perm uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, flags, perm)
		if err != unix.EINTR {
			return fd, err
		}
	}
}

func ignoringEINTR(call func() error) error {
	for {
		if err := call(); err != unix.EINTR {
			return err
		}
	}
}

func closeFD(fd int) {
	_ = unix.Close(fd)
}
