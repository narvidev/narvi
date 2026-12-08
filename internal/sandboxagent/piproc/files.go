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

// afterSessionMkdir runs between the session directory's creation and the
// opening that hands it over. A test replaces it to play the runtime's user
// rearranging its home in that window; it does nothing otherwise.
var afterSessionMkdir = func(string) {}

// prepareSessionDir creates the session directory, the runtime user's
// alone, or checks the one already there. Its parent is the runtime's
// home, which that user can rearrange at any moment, so nothing here acts
// on the path after creating it: the directory is opened without following
// a link, checked and handed over through that descriptor, and a directory
// this call made must still be root's when it is opened, or someone else
// put it there.
func prepareSessionDir(path string, own Ownership) error {
	created := false
	switch err := os.Mkdir(path, runtimeOnlyDir); {
	case err == nil:
		created = true
		afterSessionMkdir(path)
	case !errors.Is(err, fs.ErrExist):
		return fmt.Errorf("piproc: session directory %s: %w", path, err)
	}
	d, err := openDirNoFollow(path)
	if err != nil {
		return fmt.Errorf("%w: session directory %s is not a directory: %w", ErrFileCheck, path, err)
	}
	defer func() { _ = d.Close() }()
	info, err := d.Stat()
	if err != nil {
		return fmt.Errorf("%w: session directory: %w", ErrFileCheck, err)
	}
	uid, _ := owner(info)
	wantUID := own.RuntimeUID
	if created {
		wantUID = own.RootUID
	}
	switch {
	case !info.IsDir():
		return fmt.Errorf("%w: session directory %s is not a directory", ErrFileCheck, path)
	case uid != wantUID:
		return fmt.Errorf("%w: session directory %s is owned by uid %d, want %d", ErrFileCheck, path, uid, wantUID)
	case info.Mode().Perm() != runtimeOnlyDir:
		return fmt.Errorf("%w: session directory %s has mode %o, want %o", ErrFileCheck, path, info.Mode().Perm(), runtimeOnlyDir)
	}
	if created {
		if err := d.Chown(own.RuntimeUID, own.RuntimeGID); err != nil {
			return fmt.Errorf("piproc: session directory %s: %w", path, err)
		}
	}
	return nil
}

// resetAuth recreates dir holding an auth.json of {}: removed with
// whatever pi or a command left in it, recreated, the file written and
// given to the runtime's user first, the directory last, through its
// descriptor, so that user never holds the directory before the file is in
// place. pi takes its lock by creating auth.json.lock beside the file,
// which is why the directory is the runtime user's. dir's parent must be
// root's and writable by nobody else.
func resetAuth(dir string, own Ownership) error {
	d, err := recreateRootDir(dir, own)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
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
		err = d.Chown(own.RuntimeUID, own.RuntimeGID)
	}
	if err != nil {
		return fmt.Errorf("piproc: reset %s: %w", path, err)
	}
	return nil
}

// resetPiHome recreates pi's own HOME empty, root-owned and read-only
// (0555), so nothing anyone left there, and nothing the runtime's user
// writes under its own home, is read or loaded by pi or the commands it
// starts for itself. dir's parent must be root's and writable by nobody
// else.
func resetPiHome(dir string, own Ownership) error {
	d, err := recreateRootDir(dir, own)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	err = d.Chown(own.RootUID, own.RuntimeGID)
	if err == nil {
		err = d.Chmod(piHomeMode)
	}
	if err != nil {
		return fmt.Errorf("piproc: reset %s: %w", dir, err)
	}
	return nil
}

// resetPiTmp recreates pi's own TMPDIR empty and gives it to the runtime's
// user (0700): pi writes temporary files there, and since a command pi
// runs shares that user, nothing left there may outlive the process it was
// written for. dir's parent must be root's and writable by nobody else.
func resetPiTmp(dir string, own Ownership) error {
	d, err := recreateRootDir(dir, own)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.Chown(own.RuntimeUID, own.RuntimeGID); err != nil {
		return fmt.Errorf("piproc: reset %s: %w", dir, err)
	}
	return nil
}

// piHomeMode is pi's own HOME: anyone may enter it, nobody may write it.
const piHomeMode fs.FileMode = 0o555

// recreateRootDir removes dir with everything in it, without following a
// link, makes it again root's and private, and returns it opened without
// following a link, checked to be the directory just made. dir's parent
// must be a directory owned by root that nobody else can write, so no one
// can swap dir between these steps.
func recreateRootDir(dir string, own Ownership) (*os.File, error) {
	parent := filepath.Dir(dir)
	info, err := os.Lstat(parent)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrFileCheck, parent, err)
	}
	if uid, _ := owner(info); !info.IsDir() || uid != own.RootUID || info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%w: %s is not a directory only root can write (owner %d, mode %o)", ErrFileCheck, parent, uid, info.Mode().Perm())
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("piproc: reset %s: %w", dir, err)
	}
	if err := os.Mkdir(dir, runtimeOnlyDir); err != nil {
		return nil, fmt.Errorf("piproc: reset %s: %w", dir, err)
	}
	d, err := openDirNoFollow(dir)
	if err != nil {
		return nil, fmt.Errorf("piproc: reset %s: %w", dir, err)
	}
	info, err = d.Stat()
	if uid, _ := owner(info); err != nil || !info.IsDir() || uid != own.RootUID {
		_ = d.Close()
		return nil, fmt.Errorf("%w: %s is not the directory just made", ErrFileCheck, dir)
	}
	return d, nil
}

// openDirNoFollow opens path, which must be a directory and not a link.
func openDirNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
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
