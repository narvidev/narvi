package boot

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// PrepareRuntimeCacheDirs gives the runtime the package-manager cache
// directories an image build mounts under its home (technical plan
// §19.1: internal/domain/imagebuild.WellKnownCachePaths, which lie under
// the default workspace's runtime home), so a repository's setup.sh,
// which runs as the runtime, can read and write them.
//
// For each of paths that lies under home, it walks from home down to the
// path one directory at a time, creating each missing one (0755) and
// re-owning each to uid:gid. It never re-owns anything inside the last
// directory: there the build's mount holds a published cache version,
// whose files a build of the same lineage wrote as the runtime already,
// and re-owning a whole mounted cache would copy every file of it up
// into the build's writable layer.
//
// Every directory is opened relative to its parent with O_NOFOLLOW and
// re-owned through the fd that opened it, so a link anywhere along a
// path is refused, never followed. A path outside home (the runtime's
// home is not the default one) is skipped: the build mounts its caches
// where this process's runtime never looks, which costs that build its
// cache and nothing else. The first failure is returned, wrapped, after
// trying every path.
func PrepareRuntimeCacheDirs(home string, paths []string, uid, gid uint32) error {
	var errs []error
	for _, p := range paths {
		rel, err := filepath.Rel(home, p)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if err := prepareRuntimeCacheDir(home, rel, int(uid), int(gid)); err != nil {
			errs = append(errs, fmt.Errorf("boot: prepare cache directory %s for the runtime: %w", p, err))
		}
	}
	return errors.Join(errs...)
}

// prepareRuntimeCacheDir creates and re-owns, one fd-relative step at a
// time, every directory from home (exclusive) down to home/rel
// (inclusive).
func prepareRuntimeCacheDir(home, rel string, uid, gid int) error {
	dir, err := openDirNoFollow(unix.AT_FDCWD, home, home)
	if err != nil {
		return err
	}
	path := home
	for _, name := range strings.Split(rel, string(filepath.Separator)) {
		path = filepath.Join(path, name)
		next, err := openOrMakeDirNoFollow(int(dir.Fd()), name, path)
		_ = dir.Close()
		if err != nil {
			return err
		}
		dir = next
		if err := fchown(int(dir.Fd()), uid, gid); err != nil {
			_ = dir.Close()
			return fmt.Errorf("re-own %s: %w", path, err)
		}
	}
	return dir.Close()
}

// openOrMakeDirNoFollow opens name in the directory open as dirfd as a
// directory, never following a link, creating it first when it does not
// exist.
func openOrMakeDirNoFollow(dirfd int, name, path string) (*os.File, error) {
	f, err := openDirNoFollow(dirfd, name, path)
	if !errors.Is(err, unix.ENOENT) {
		return f, err
	}
	if err := unix.Mkdirat(dirfd, name, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, fmt.Errorf("create %s: %w", path, err)
	}
	return openDirNoFollow(dirfd, name, path)
}
