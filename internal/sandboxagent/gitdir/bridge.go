package gitdir

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// Side is one end of a Transfer: sandbox-agent's private store, used as
// sandbox-agent, or one of the runtime's work trees, used as the runtime.
// Build one with StoreSide or RuntimeSide.
type Side struct {
	store    *githarden.Store
	runtime  *Runtime
	workTree string
}

// StoreSide is the private store, every process on it run as
// sandbox-agent.
func StoreSide(store githarden.Store) Side {
	return Side{store: &store}
}

// legacyObjectChecks are the fsck checks transfer.fsckObjects makes fatal
// that objects written by an early git or another tool can fail without
// harm: a tree entry's mode padded with a zero, a tree entry naming the
// null object, a NUL in a commit, and an author's, committer's or tagger's
// date or time zone git would not write (no space before it, padded with a
// zero, out of range, not a number). A receive into the store reports them
// and takes the object: a repository's own history can hold one, and so
// can a history the runtime merged into the branch it pushes, which the
// remote judges. Every other check stays fatal on every receive into the
// store: every other error-level one, the .gitmodules and symlink checks
// among them, and each warning about a tree entry's name (empty, holding a
// '/', '.', '..', '.git', or too long), a path no checkout may write. An
// object the store holds is never checked again: a later receive finds it
// there and does not move it.
var legacyObjectChecks = []string{
	"zeroPaddedFilemode", "nullSha1", "nulInCommit",
	"missingSpaceBeforeDate", "zeroPaddedDate", "badDate", "badDateOverflow", "badTimezone",
}

// RuntimeSide is the runtime's work tree workTree, every process on it run
// as rt.
func RuntimeSide(rt Runtime, workTree string) Side {
	return Side{runtime: &rt, workTree: workTree}
}

// storeReceiveNamespace is where a transfer into the store may write: the
// runtime's refs land beside origin's, never among them, so the store's
// refs/remotes/origin/* only ever hold what a network fetch wrote.
const storeReceiveNamespace = "refs/narvi/"

// bridgeURL names the receiving fetch's remote: git's fd helper on fd 3,
// one end of transfer's socket pair, the first of the receiver's
// ExtraFiles.
const bridgeURL = "fd::3"

// stderrTailBytes bounds the stderr kept from each git process for an
// error message.
const stderrTailBytes = 4096

// fetchFlags keep a receiving fetch to the refs its refspecs name: no tag
// following, no FETCH_HEAD, no pruning, no submodules, no automatic gc or
// maintenance, whatever the receiving repository's configuration says.
var fetchFlags = []string{
	"--no-tags", "--no-write-fetch-head", "--no-prune", "--no-recurse-submodules", "--no-auto-maintenance",
}

// Transfer moves the objects refspecs need, and the refs they name, from
// one side to the other, through a socket between two git processes
// (technical plan §30.5): `git upload-pack` on the sending side, `git
// fetch fd::3` on the receiving one, joined by a Unix socket pair. Each
// process runs as the uid that owns the repository it opens, and opens no
// path of the other side: what crosses is git's own protocol, version 2.
//
// So sandbox-agent's processes open the store and nothing else, whatever
// the runtime planted in its tree. Publishing (store to runtime), the
// store's upload-pack reads the store and answers the runtime's fetch,
// whose want and have lines it matches against the store's own refs and
// objects; the runtime's fetch writes the runtime's tree, as the runtime,
// following its symlinks with the runtime's rights. Reading (runtime to
// store), the runtime's upload-pack resolves the runtime's tree, its
// objects/info/alternates included, as the runtime; sandbox-agent's fetch
// only receives bytes, checks every object (transfer.fsckObjects, less
// legacyObjectChecks; index-pack hashes each one), and writes the store
// under refs/narvi/ alone, once it has received everything: a read that
// fails or is cut leaves nothing there (incoming). A branch whose history
// is shallow and which the store cannot complete is not taken: git exits 0,
// and the store has no ref for it (StoreRef).
//
// Both ends allow the fd transport alone (githarden.EnvBridge). Both
// processes are bounded by timeout and stopped with stopGrace when they
// overrun. A non-zero exit of either is an error carrying the tail of its
// stderr.
func Transfer(ctx context.Context, sup *supervisor.Supervisor, from, to Side, refspecs []string, timeout, stopGrace time.Duration) error {
	if (from.store == nil) == (to.store == nil) {
		return errors.New("gitdir: transfer: one side must be the store and the other the runtime's tree")
	}
	if err := checkRefspecs(refspecs, to.store != nil); err != nil {
		return err
	}
	sender, err := from.senderSpec()
	if err != nil {
		return err
	}
	if to.store != nil {
		return receive(ctx, sup, *to.store, "", timeout, stopGrace, func(in incoming, timeout time.Duration) error {
			return transfer(ctx, sup, sender, in.bridgeSpec(refspecs), timeout, stopGrace)
		})
	}
	receiver, err := to.runtimeReceiverSpec(refspecs)
	if err != nil {
		return err
	}
	return transfer(ctx, sup, sender, receiver, timeout, stopGrace)
}

// checkRefspecs refuses a refspec git could read as an option or that
// carries anything but a source and a destination, and, into the store, a
// destination outside storeReceiveNamespace.
func checkRefspecs(refspecs []string, intoStore bool) error {
	if len(refspecs) == 0 {
		return errors.New("gitdir: transfer: no refspec")
	}
	for _, refspec := range refspecs {
		src, dst, ok := strings.Cut(strings.TrimPrefix(refspec, "+"), ":")
		switch {
		case !ok || src == "" || dst == "" || strings.Contains(dst, ":"):
			return fmt.Errorf("gitdir: transfer: refspec %q is not <src>:<dst>", refspec)
		case strings.HasPrefix(refspec, "-") || strings.HasPrefix(src, "-") || strings.HasPrefix(dst, "-"):
			return fmt.Errorf("gitdir: transfer: refspec %q starts with '-'", refspec)
		case strings.ContainsFunc(refspec, func(r rune) bool { return r <= ' ' || r == 0x7f }):
			return fmt.Errorf("gitdir: transfer: refspec %q holds a space or a control character", refspec)
		case intoStore && !strings.HasPrefix(dst, storeReceiveNamespace):
			return fmt.Errorf("gitdir: transfer: refspec %q writes the store outside %s", refspec, storeReceiveNamespace)
		}
	}
	return nil
}

// senderSpec is the upload-pack serving this side, its stdin and stdout
// left for transfer to set.
func (s Side) senderSpec() (supervisor.Spec, error) {
	if s.store != nil {
		return supervisor.Spec{
			Path: "git",
			Args: s.store.Args("upload-pack", "--strict", s.store.GitDir),
			Dir:  s.store.GitDir,
			Env:  append(githarden.Env(supervisor.EnvWithout(sessionConfigEnvVar)), "GIT_PROTOCOL=version=2"),
		}, nil
	}
	if err := s.runtime.check(s.workTree); err != nil {
		return supervisor.Spec{}, err
	}
	args := append([]string{"-C", s.workTree}, behaviourFlags...)
	return supervisor.Spec{
		Path:       "git",
		Args:       append(args, "upload-pack", "--strict", filepath.Join(s.workTree, ".git")),
		Dir:        s.workTree,
		Env:        s.runtime.env("GIT_PROTOCOL=version=2"),
		Credential: s.runtime.Credential,
	}, nil
}

// bridgeSpec is the fetch receiving the runtime's refs into an incoming
// directory of the store, its fd 3 left for transfer to set.
func (in incoming) bridgeSpec(refspecs []string) supervisor.Spec {
	args := []string{"-c", "protocol.version=2", "-c", "transfer.fsckObjects=true"}
	for _, check := range legacyObjectChecks {
		args = append(args, "-c", "fetch.fsck."+check+"=warn")
	}
	return in.fetchSpec(bridgeURL, refspecs, args, githarden.EnvBridge(supervisor.EnvWithout(sessionConfigEnvVar)))
}

// runtimeReceiverSpec is the fetch receiving into this side, the runtime's
// tree, its fd 3 left for transfer to set.
func (s Side) runtimeReceiverSpec(refspecs []string) (supervisor.Spec, error) {
	if err := s.runtime.check(s.workTree); err != nil {
		return supervisor.Spec{}, err
	}
	args := append([]string{"-C", s.workTree}, behaviourFlags...)
	args = append(args, "-c", "protocol.version=2", "fetch")
	args = append(append(args, fetchFlags...), bridgeURL, "--")
	return supervisor.Spec{
		Path:       "git",
		Args:       append(args, refspecs...),
		Dir:        s.workTree,
		Env:        githarden.EnvBridge(s.runtime.env()),
		Credential: s.runtime.Credential,
	}, nil
}

// transfer joins sender and receiver through a Unix socket pair and waits
// for both. The sender has one end as its stdin and stdout; the receiver
// has the other as fd 3, which bridgeURL names. A socket, not two pipes:
// with protocol v2, upload-pack serves commands until its input ends, and
// the receiving fetch keeps its own copy of whatever fd it was handed
// while it waits for its fd helper to finish, so a pipe's end of file
// never comes and both wait forever (measured). Given one fd, git's helper
// takes it for a socket and shuts its write side down when the fetch is
// done, which ends the sender's input whoever else holds a copy. The
// parent closes its copies once both processes have started. Both waits
// share one deadline; past it, whichever process still runs is stopped.
func transfer(ctx context.Context, sup *supervisor.Supervisor, sender, receiver supervisor.Spec, timeout, stopGrace time.Duration) error {
	senderEnd, receiverEnd, err := socketPair()
	if err != nil {
		return fmt.Errorf("gitdir: transfer: %w", err)
	}
	closeEnds := sync.OnceFunc(func() {
		_ = senderEnd.Close()
		_ = receiverEnd.Close()
	})
	defer closeEnds()

	senderErr, receiverErr := newTail(stderrTailBytes), newTail(stderrTailBytes)
	sender.Stdin, sender.Stdout, sender.Stderr = senderEnd, senderEnd, senderErr
	receiver.ExtraFiles, receiver.Stderr = []*os.File{receiverEnd}, receiverErr

	senderProc, err := sup.Spawn(sender)
	if err != nil {
		return fmt.Errorf("gitdir: transfer: spawn upload-pack: %w", err)
	}
	receiverProc, err := sup.Spawn(receiver)
	if err != nil {
		closeEnds()
		_ = senderProc.Stop(ctx, stopGrace)
		return fmt.Errorf("gitdir: transfer: spawn fetch: %w", err)
	}
	closeEnds()

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var results [2]supervisor.ExitResult
	var g errgroup.Group
	for i, proc := range []*supervisor.Process{senderProc, receiverProc} {
		g.Go(func() error {
			result, err := proc.Wait(runCtx)
			results[i] = result
			return err
		})
	}
	if waitErr := g.Wait(); waitErr != nil {
		// Both at once, so stopping them takes one grace, not two.
		var stops errgroup.Group
		for _, proc := range []*supervisor.Process{senderProc, receiverProc} {
			if _, exited := proc.Exited(); !exited {
				stops.Go(func() error { return proc.Stop(ctx, stopGrace) })
			}
		}
		_ = stops.Wait()
		return fmt.Errorf("gitdir: transfer did not complete within %s (fetch: %q, upload-pack: %q): %w", timeout, receiverErr.String(), senderErr.String(), waitErr)
	}

	// The receiver's failure first: when it stops early, the sender only
	// sees its end of file.
	return errors.Join(exitError("fetch", results[1], receiverErr), exitError("upload-pack", results[0], senderErr))
}

// socketPair returns the two ends of a connected Unix stream socket, each
// close-on-exec, so no other child of this process inherits either; a
// child gets one only as a file it is explicitly handed. ForkLock keeps a
// concurrent fork from catching the fds between their creation and the
// flag, as os.Pipe does where pipe2 does not exist.
func socketPair() (*os.File, *os.File, error) {
	syscall.ForkLock.RLock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fds[0])
		syscall.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, fmt.Errorf("socketpair: %w", err)
	}
	return os.NewFile(uintptr(fds[0]), "bridge-sender"), os.NewFile(uintptr(fds[1]), "bridge-receiver"), nil
}

// exitError is nil for a clean exit, else what went wrong with the named
// process, with the tail of its stderr.
func exitError(name string, result supervisor.ExitResult, stderr *tail) error {
	switch {
	case result.Err != nil:
		return fmt.Errorf("gitdir: transfer: %s: %w", name, result.Err)
	case result.ExitCode != 0:
		return fmt.Errorf("gitdir: transfer: %s exited %d: %s", name, result.ExitCode, stderr.String())
	}
	return nil
}

// tail keeps the last limit bytes written to it: a process's stderr, for
// an error message, without holding whatever a process chooses to write.
type tail struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func newTail(limit int) *tail {
	return &tail{limit: limit}
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.limit; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}
