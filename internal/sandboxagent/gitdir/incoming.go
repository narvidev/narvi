package gitdir

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// incomingPrefix starts the name of every incoming directory, directly
// under the store's own.
const incomingPrefix = "incoming-"

// incomingRefs is where a receive writes its refs: git keeps refs/worktree/
// in the git directory a command names, not in the common one, so they
// never appear in the store.
const incomingRefs = "refs/worktree/"

// incoming is where a receive into a store lands before the store takes
// it: a git directory of its own, inside the store's, whose objects and
// refs are its own and which reads the store's config, refs and objects
// (commondir, as a linked work tree does, and objects/info/alternates). The
// receive negotiates and checks its history against what the store holds,
// and writes nothing there. admit then moves the objects into the store
// and, once they are there, the refs; discard removes the directory. So a
// receive that is refused, cut at its deadline, out of disk, or that brings
// no ref leaves nothing in the store, and a ref of the store never names an
// object it lacks.
type incoming struct {
	store githarden.Store
	dir   string
}

// receive runs one fetch in a fresh incoming directory of store, then has
// the store take what it brought (admit), all of it bounded by timeout.
// fetch is given the directory and what is left of timeout. mirrored, when
// it is not empty, is the ref prefix of the store the fetch brings whole: a
// ref the store has under it and the fetch did not bring is deleted.
func receive(ctx context.Context, sup *supervisor.Supervisor, store githarden.Store, mirrored string, timeout, stopGrace time.Duration, fetch func(in incoming, timeout time.Duration) error) error {
	deadline := time.Now().Add(timeout)
	in, err := openIncoming(store)
	if err != nil {
		return err
	}
	defer in.discard()
	if err := fetch(in, time.Until(deadline)); err != nil {
		return err
	}
	return in.admit(ctx, sup, mirrored, deadline, stopGrace)
}

// openIncoming makes an empty incoming directory of store.
func openIncoming(store githarden.Store) (incoming, error) {
	dir, err := os.MkdirTemp(store.GitDir, incomingPrefix)
	if err != nil {
		return incoming{}, fmt.Errorf("gitdir: receive: %w", err)
	}
	in := incoming{store: store, dir: dir}
	for _, sub := range []string{"objects/info", "objects/pack", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			in.discard()
			return incoming{}, fmt.Errorf("gitdir: receive: %w", err)
		}
	}
	for _, file := range [][2]string{
		// HEAD makes it a git directory; no fetch reads what it names.
		{"HEAD", "ref: refs/heads/main\n"},
		{"commondir", "..\n"},
		// Relative to the objects directory it stands in.
		{"objects/info/alternates", "../../objects\n"},
	} {
		if err := os.WriteFile(filepath.Join(dir, file[0]), []byte(file[1]), 0o600); err != nil {
			in.discard()
			return incoming{}, fmt.Errorf("gitdir: receive: %w", err)
		}
	}
	return in, nil
}

// fetchSpec is the fetch of refspecs from remote into the incoming
// directory, with gitArgs ahead of the subcommand and env as its
// environment. What it brings stays a pack, however small
// (fetch.unpackLimit), so admit has one kind of file to move; its refs are
// the refspecs' own destinations, moved under incomingRefs, and no
// tracking ref the store's config names besides (--refmap).
func (in incoming) fetchSpec(remote string, refspecs, gitArgs, env []string) supervisor.Spec {
	args := append(slices.Clone(gitArgs), "-c", "fetch.unpackLimit=1", "fetch", "--refmap=")
	args = append(append(args, fetchFlags...), remote, "--")
	for _, refspec := range refspecs {
		src, dst, _ := strings.Cut(refspec, ":")
		args = append(args, src+":"+incomingRefs+strings.TrimPrefix(dst, "refs/"))
	}
	return supervisor.Spec{Path: "git", Args: in.git().Args(args...), Dir: in.dir, Env: in.env(env)}
}

// git names the incoming directory as the repository of a command.
func (in incoming) git() githarden.Store {
	return githarden.Store{GitDir: in.dir}
}

// env is base with the incoming directory's own objects as the ones git
// writes: with a commondir, they would be the store's.
func (in incoming) env(base []string) []string {
	return append(slices.Clone(base), "GIT_OBJECT_DIRECTORY="+filepath.Join(in.dir, "objects"))
}

// admitMu makes the store take one receive at a time: two of them can have
// brought the same pack, and the one whose refs then fail must not remove
// it from under the other's. It holds receives alone: a fetch that runs in
// the store itself, as the checkout command's does, could take an object
// moved there just before it is removed again. No session does both: only
// a review session is sent a checkout, and it is never sent a push.
var admitMu sync.Mutex

// admit moves what the receive brought into the store: its objects, then,
// in one transaction, the refs the store lacks or has elsewhere. A receive
// that brought none of those moves nothing. Under mirrored, what the
// receive did not bring is deleted first, since a ref "a" is in the way of
// a ref "a/b". Where the refs cannot be written, the objects moved are
// removed again, unless the store has one of those refs after all.
func (in incoming) admit(ctx context.Context, sup *supervisor.Supervisor, mirrored string, deadline time.Time, stopGrace time.Duration) error {
	env := localEnv()
	// refs maps each ref of repo under prefix to its object.
	refs := func(repo githarden.Store, env []string, prefix string, timeout time.Duration) (map[string]string, error) {
		out, err := runGit(ctx, sup, supervisor.Spec{Args: repo.Args("for-each-ref", "--format=%(refname) %(objectname)", prefix), Dir: repo.GitDir, Env: env}, timeout, stopGrace)
		found := map[string]string{}
		for line := range strings.Lines(out) {
			name, object, _ := strings.Cut(strings.TrimSpace(line), " ")
			found[name] = object
		}
		return found, err
	}
	// change runs commands, one update-ref transaction, on the store.
	change := func(commands []string) error {
		_, err := runGit(ctx, sup, supervisor.Spec{Args: in.store.Args("update-ref", "--no-deref", "--stdin"), Dir: in.store.GitDir, Env: env,
			Stdin: strings.NewReader(strings.Join(commands, "\n") + "\n")}, time.Until(deadline), stopGrace)
		return err
	}

	landed, err := refs(in.git(), in.env(env), incomingRefs, time.Until(deadline))
	if err != nil {
		return fmt.Errorf("gitdir: receive: %w", err)
	}
	brought := map[string]string{}
	for name, object := range landed {
		brought["refs/"+strings.TrimPrefix(name, incomingRefs)] = object
	}

	admitMu.Lock()
	defer admitMu.Unlock()
	if mirrored != "" {
		had, err := refs(in.store, env, mirrored, time.Until(deadline))
		if err != nil {
			return fmt.Errorf("gitdir: receive: %w", err)
		}
		var gone []string
		for name, object := range had {
			switch brought[name] {
			case "":
				gone = append(gone, "delete "+name)
			case object:
				delete(brought, name)
			}
		}
		if len(gone) > 0 {
			if err := change(gone); err != nil {
				return fmt.Errorf("gitdir: receive: delete what origin no longer has: %w", err)
			}
		}
	}
	if len(brought) == 0 {
		return nil
	}

	moved, err := in.moveObjects()
	if err != nil {
		removeAll(moved)
		return fmt.Errorf("gitdir: receive: %w", err)
	}
	var updates []string
	for name, object := range brought {
		updates = append(updates, "update "+name+" "+object)
	}
	if err := change(updates); err != nil {
		// Killed at the deadline, or failed half way, it can have written
		// some: a ref whose objects are gone would break every later fetch.
		has, listErr := refs(in.store, env, "refs/", stopGrace)
		taken := listErr != nil
		for name, object := range brought {
			taken = taken || has[name] == object
		}
		if !taken {
			removeAll(moved)
		}
		return fmt.Errorf("gitdir: receive: %w", err)
	}
	return nil
}

// moveObjects renames the packs of the incoming directory into the store,
// each one's index last, since git reads a pack once its index is there,
// and returns the paths it created, also when it fails. A pack the store
// already has is left where it is.
func (in incoming) moveObjects() ([]string, error) {
	from, to := filepath.Join(in.dir, "objects", "pack"), filepath.Join(in.store.GitDir, "objects", "pack")
	entries, err := os.ReadDir(from)
	if err != nil {
		return nil, err
	}
	var files, indexes []string
	for _, entry := range entries {
		switch filepath.Ext(entry.Name()) {
		case ".pack", ".rev":
			files = append(files, entry.Name())
		case ".idx":
			indexes = append(indexes, entry.Name())
		}
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return nil, err
	}
	var moved []string
	for _, name := range append(files, indexes...) {
		dst := filepath.Join(to, name)
		if _, err := os.Lstat(dst); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return moved, err
		}
		if err := os.Rename(filepath.Join(from, name), dst); err != nil {
			return moved, err
		}
		moved = append(moved, dst)
	}
	return moved, nil
}

// removeAll removes files, the last first: a pack's index before the pack.
func removeAll(files []string) {
	for _, file := range slices.Backward(files) {
		if err := os.Remove(file); err != nil {
			slog.Warn("gitdir: an object file no ref needs stays in the private repository", "file", file, "error", err)
		}
	}
}

// discard removes the incoming directory, whatever became of its receive.
func (in incoming) discard() {
	if err := os.RemoveAll(in.dir); err != nil {
		slog.Warn("gitdir: a receive's directory stays until the next boot", "dir", in.dir, "error", err)
	}
}

// removeCutReceives removes what a receive the sandbox stopped in the
// middle left in store: an incoming directory, and the tmp_* files git
// writes an object, a pack or an index into before it names it, which it
// leaves behind when it is killed or runs out of disk. It writes nothing,
// so it works on a full disk and gives the space back.
func removeCutReceives(store githarden.Store) error {
	entries, err := os.ReadDir(store.GitDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), incomingPrefix) {
			if err := os.RemoveAll(filepath.Join(store.GitDir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return filepath.WalkDir(filepath.Join(store.GitDir, "objects"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !strings.HasPrefix(entry.Name(), "tmp_") {
			return err
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
		if entry.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
}
