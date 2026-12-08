package piproc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Ownership names who owns what the sandbox agent writes for pi. In the
// image RootUID is 0 and the runtime's ids are its credential's (§30.5); a
// test that runs unprivileged gives its own ids for all three.
type Ownership struct {
	// RootUID owns the instructions, the command environment file and the
	// skills.
	RootUID int
	// RuntimeUID and RuntimeGID are pi's user and group.
	RuntimeUID, RuntimeGID int
}

// The modes of what the sandbox agent writes for pi.
const (
	// readByRuntimeGroup is a root-owned file only the runtime's group may
	// read, and nobody may write.
	readByRuntimeGroup fs.FileMode = 0o440
	// runtimeOnlyDir is a directory only the runtime's user may enter.
	runtimeOnlyDir fs.FileMode = 0o700
	// runtimeOnlyFile is a file only the runtime's user may read or write.
	runtimeOnlyFile fs.FileMode = 0o600
	// runDirMode is the root-owned directory the files above live in.
	runDirMode fs.FileMode = 0o755
)

// authFileName is the file pi locks in its agent directory, there a
// symlink to AuthDir's copy.
const authFileName = "auth.json"

// emptyAuth is all the auth file ever holds when pi starts.
const emptyAuth = "{}"

// ErrFileCheck is wrapped by every refusal of a file pi depends on.
var ErrFileCheck = errors.New("piproc: a file pi depends on fails its check")

// WriteInstructions writes Narvi's instructions for pi at path, replacing
// any previous file in one rename: root-owned, readable by the runtime's
// group only.
func WriteInstructions(path string, text []byte, own Ownership) error {
	if len(text) == 0 {
		return fmt.Errorf("%w: the instructions are empty", ErrFileCheck)
	}
	return writeRootFile(path, text, own)
}

// writeRootFile writes data at path through a temporary file in the same
// directory, renamed over path once its owner and mode are set, so pi
// never reads a partial or wrongly owned file. The directory is created
// root-owned if missing.
func writeRootFile(path string, data []byte, own Ownership) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, runDirMode); err != nil {
		return fmt.Errorf("piproc: create %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".narvi-pi-*")
	if err != nil {
		return fmt.Errorf("piproc: write %s: %w", path, err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chown(own.RootUID, own.RuntimeGID)
	}
	if err == nil {
		err = f.Chmod(readByRuntimeGroup)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		return fmt.Errorf("piproc: write %s: %w", path, err)
	}
	return nil
}

// checkRootReadable checks a file pi or its commands must read: a regular
// file, not a symlink, non-empty, owned by root and the runtime's group,
// mode 0440.
func checkRootReadable(what, path string, own Ownership) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrFileCheck, what, err)
	}
	uid, gid := owner(info)
	switch {
	case !info.Mode().IsRegular():
		return fmt.Errorf("%w: %s %s is not a regular file", ErrFileCheck, what, path)
	case info.Size() == 0:
		return fmt.Errorf("%w: %s %s is empty", ErrFileCheck, what, path)
	case uid != own.RootUID || gid != own.RuntimeGID:
		return fmt.Errorf("%w: %s %s is owned by %d:%d, want %d:%d", ErrFileCheck, what, path, uid, gid, own.RootUID, own.RuntimeGID)
	case info.Mode().Perm() != readByRuntimeGroup:
		return fmt.Errorf("%w: %s %s has mode %o, want %o", ErrFileCheck, what, path, info.Mode().Perm(), readByRuntimeGroup)
	}
	return nil
}

// checkSkill checks a skill file pi is given: a regular file, not a
// symlink, owned by root and writable by nobody else.
func checkSkill(path string, own Ownership) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: skill: %w", ErrFileCheck, err)
	}
	uid, _ := owner(info)
	switch {
	case !info.Mode().IsRegular():
		return fmt.Errorf("%w: skill %s is not a regular file", ErrFileCheck, path)
	case uid != own.RootUID:
		return fmt.Errorf("%w: skill %s is owned by uid %d, want %d", ErrFileCheck, path, uid, own.RootUID)
	case info.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%w: skill %s has mode %o, writable by its group or others", ErrFileCheck, path, info.Mode().Perm())
	}
	return nil
}

// prepareSessionDir creates the session directory, the runtime user's
// alone, or checks the one already there. Its parent is the runtime's
// home, which that user can rearrange, so nothing here follows a link or
// changes the mode of a path it did not just create.
func prepareSessionDir(path string, own Ownership) error {
	err := os.Mkdir(path, runtimeOnlyDir)
	switch {
	case err == nil:
		if err := os.Lchown(path, own.RuntimeUID, own.RuntimeGID); err != nil {
			return fmt.Errorf("piproc: session directory %s: %w", path, err)
		}
	case !errors.Is(err, fs.ErrExist):
		return fmt.Errorf("piproc: session directory %s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: session directory: %w", ErrFileCheck, err)
	}
	uid, _ := owner(info)
	switch {
	case !info.IsDir():
		return fmt.Errorf("%w: session directory %s is not a directory", ErrFileCheck, path)
	case uid != own.RuntimeUID:
		return fmt.Errorf("%w: session directory %s is owned by uid %d, want %d", ErrFileCheck, path, uid, own.RuntimeUID)
	case info.Mode().Perm() != runtimeOnlyDir:
		return fmt.Errorf("%w: session directory %s has mode %o, want %o", ErrFileCheck, path, info.Mode().Perm(), runtimeOnlyDir)
	}
	return nil
}

// resetAuth recreates dir holding an auth.json of {}: removed with
// whatever pi or a command left in it, recreated, the file written and
// given to the runtime's user first, the directory last, so that user
// never holds the directory before the file is in place. pi takes its lock
// by creating auth.json.lock beside the file, which is why the directory
// is the runtime user's. dir's parent must be root's.
func resetAuth(dir string, own Ownership) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("piproc: reset %s: %w", dir, err)
	}
	if err := os.Mkdir(dir, runtimeOnlyDir); err != nil {
		return fmt.Errorf("piproc: reset %s: %w", dir, err)
	}
	path := filepath.Join(dir, authFileName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, runtimeOnlyFile)
	if err != nil {
		return fmt.Errorf("piproc: reset %s: %w", path, err)
	}
	_, err = f.WriteString(emptyAuth)
	if err == nil {
		err = f.Chown(own.RuntimeUID, own.RuntimeGID)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Lchown(dir, own.RuntimeUID, own.RuntimeGID)
	}
	if err != nil {
		return fmt.Errorf("piproc: reset %s: %w", path, err)
	}
	return nil
}

// owner returns a file's uid and gid, or -1 for both where the platform
// does not report them.
func owner(info fs.FileInfo) (uid, gid int) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, -1
	}
	return int(st.Uid), int(st.Gid)
}
