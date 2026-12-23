package gitdir_test

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// bridgeRig is a store holding origin's main and a runtime work tree.
type bridgeRig struct {
	l        gitdirtest.Layout
	origin   string
	store    githarden.Store
	rt       gitdir.Runtime
	workTree string
}

// newBridgeRig builds, for the runtime id: an origin with one commit, a
// store that fetched it, and an empty runtime repository in the
// workspace, handed to id.
func newBridgeRig(t *testing.T, id gitdirtest.Identity) bridgeRig {
	t.Helper()
	l := gitdirtest.NewLayout(t, id)
	r := bridgeRig{l: l, origin: newOrigin(t, l), store: storeIn(l), rt: runtimeFor(l, id)}
	ensureStore(t, supervisor.New(), r.store, testRepoURL)
	r.fetchIntoStore(t)
	r.workTree = filepath.Join(l.Workspace, "repo")
	l.Git(t, l.Root, "init", "-q", "-b", "main", r.workTree)
	gitdirtest.Chown(t, r.workTree, id)
	return r
}

// fetchIntoStore stands for the network fetch a later PR runs: origin's
// branches into the store's remote-tracking refs.
func (r bridgeRig) fetchIntoStore(t *testing.T) {
	t.Helper()
	r.l.Git(t, r.l.Root, "--git-dir="+r.store.GitDir, "fetch", "-q", r.origin, "+refs/heads/*:refs/remotes/origin/*")
}

// storeRef is ref's object name in the store, or "" when it has none.
func (r bridgeRig) storeRef(t *testing.T, ref string) string {
	t.Helper()
	out, _ := r.l.TryGit(r.l.Root, "--git-dir="+r.store.GitDir, "rev-parse", "--verify", "--quiet", ref)
	return out
}

// runtimeRef is ref's object name in the runtime's repository, or "".
func (r bridgeRig) runtimeRef(t *testing.T, ref string) string {
	t.Helper()
	out, _ := r.l.TryGit(r.workTree, "rev-parse", "--verify", "--quiet", ref)
	return out
}

func (r bridgeRig) transfer(sup *supervisor.Supervisor, from, to gitdir.Side, refspecs ...string) error {
	return gitdir.Transfer(context.Background(), sup, from, to, refspecs, storeTimeout, stopGrace)
}

func (r bridgeRig) publish(t *testing.T, refspecs ...string) {
	t.Helper()
	if err := r.transfer(supervisor.New(), gitdir.StoreSide(r.store), gitdir.RuntimeSide(r.rt, r.workTree), refspecs...); err != nil {
		t.Fatalf("publish %v: %v", refspecs, err)
	}
}

// looseObjects is the runtime repository's count of loose objects.
func (r bridgeRig) looseObjects(t *testing.T) int {
	t.Helper()
	for _, line := range strings.Split(r.l.Git(t, r.workTree, "count-objects", "-v"), "\n") {
		if value, ok := strings.CutPrefix(line, "count: "); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("count-objects: %q", line)
			}
			return n
		}
	}
	t.Fatalf("count-objects printed no count")
	return 0
}

// TestTransfer_PublishMovesOnlyMissingObjects: publishing gives the
// runtime the store's refs, and a later publish moves only what the
// runtime lacks (the bridge negotiates, as a fetch does).
func TestTransfer_PublishMovesOnlyMissingObjects(t *testing.T) {
	r := newBridgeRig(t, gitdirtest.Self())

	r.publish(t, "+refs/remotes/origin/*:refs/remotes/origin/*")
	if got, want := r.runtimeRef(t, "refs/remotes/origin/main"), r.storeRef(t, "refs/remotes/origin/main"); got != want {
		t.Fatalf("runtime origin/main = %q, want the store's %q", got, want)
	}

	before := r.looseObjects(t)
	commitFile(t, r.l, r.origin, "b.txt", "two\n")
	r.fetchIntoStore(t)
	r.publish(t, "+refs/remotes/origin/main:refs/remotes/origin/main")

	if got, want := r.runtimeRef(t, "refs/remotes/origin/main"), r.storeRef(t, "refs/remotes/origin/main"); got != want {
		t.Errorf("runtime origin/main = %q after the second publish, want %q", got, want)
	}
	// One commit, its tree and its new blob.
	if moved := r.looseObjects(t) - before; moved != 3 {
		t.Errorf("the second publish moved %d objects, want 3 (only what the runtime lacked)", moved)
	}
}

// TestTransfer_ReadsTheRuntimesBranchIntoTheStore: the runtime's commits
// reach the store under refs/narvi/, through the bridge.
func TestTransfer_ReadsTheRuntimesBranchIntoTheStore(t *testing.T) {
	r := newBridgeRig(t, gitdirtest.Self())
	r.publish(t, "+refs/remotes/origin/*:refs/remotes/origin/*")
	r.l.Git(t, r.workTree, "checkout", "-q", "-b", "work", "origin/main")
	tip := commitFile(t, r.l, r.workTree, "work.txt", "the runtime's work\n")

	if err := r.transfer(supervisor.New(), gitdir.RuntimeSide(r.rt, r.workTree), gitdir.StoreSide(r.store), "+refs/heads/work:refs/narvi/push/work"); err != nil {
		t.Fatalf("read: %v", err)
	}

	if got := r.storeRef(t, "refs/narvi/push/work"); got != tip {
		t.Errorf("store refs/narvi/push/work = %q, want the runtime's tip %q", got, tip)
	}
	r.l.Git(t, r.l.Root, "--git-dir="+r.store.GitDir, "fsck", "--connectivity-only", "--no-dangling")
}

// TestTransfer_RootReceiveRefusesAMalformedObject: what the runtime sends
// the store is checked object by object; a malformed one fails the
// transfer and no ref moves.
func TestTransfer_RootReceiveRefusesAMalformedObject(t *testing.T) {
	r := newBridgeRig(t, gitdirtest.Self())
	emptyTree := r.l.Git(t, r.workTree, "hash-object", "-t", "tree", "-w", "/dev/null")
	commit := "tree " + emptyTree + "\ncommitter Nobody <nobody@example.invalid> 0 +0000\n\na commit with no author\n"
	bad := r.l.Git(t, r.workTree, "hash-object", "-t", "commit", "--literally", "-w", writeTemp(t, r.l, commit))
	r.l.Git(t, r.workTree, "update-ref", "refs/heads/bad", bad)

	err := r.transfer(supervisor.New(), gitdir.RuntimeSide(r.rt, r.workTree), gitdir.StoreSide(r.store), "+refs/heads/bad:refs/narvi/push/bad")

	if err == nil {
		t.Fatalf("a malformed commit reached the store")
	}
	if got := r.storeRef(t, "refs/narvi/push/bad"); got != "" {
		t.Errorf("store refs/narvi/push/bad = %q, want no ref", got)
	}
}

// TestTransfer_TheStoreTakesLegacyObjectsAndNoOther: the store takes a
// history holding an object an early git or another tool wrote -- a tree
// mode padded with a zero, a gitlink at the null object name, a NUL in a
// commit, a date or a time zone git would not write -- and refuses a tree
// entry whose name no checkout may write, a .gitmodules git would not
// follow, and an object fsck counts as another error.
func TestTransfer_TheStoreTakesLegacyObjectsAndNoOther(t *testing.T) {
	tests := []struct {
		name string
		// build writes, in the runtime's repository, a commit holding the
		// object, and returns the commit's name.
		build   func(t *testing.T, r bridgeRig) string
		refusal string // what the refusal names; "" when the store takes it
	}{
		{name: "a date with no space before it", build: datedCommit("<author@example.invalid>0 +0000")},
		{name: "a date padded with a zero", build: datedCommit("<author@example.invalid> 01313584730 +0000")},
		{name: "a date that is no number", build: datedCommit("<author@example.invalid> yesterday +0000")},
		{name: "a date out of range", build: datedCommit("<author@example.invalid> 99999999999999999999 +0000")},
		{name: "a time zone of six digits", build: datedCommit("<author@example.invalid> 1313584730 +051800")},
		{name: "a tree mode padded with a zero",
			build: func(t *testing.T, r bridgeRig) string {
				return r.literalCommit(t, r.literalTree(t, "040000 dir\x00"+r.rawName(t, r.emptyTree(t))), "a zero-padded mode\n")
			}},
		{name: "a gitlink at the null object name",
			build: func(t *testing.T, r bridgeRig) string {
				return r.literalCommit(t, r.literalTree(t, "160000 sub\x00"+strings.Repeat("\x00", 20)), "a null gitlink\n")
			}},
		{name: "a NUL in a commit",
			build: func(t *testing.T, r bridgeRig) string {
				return r.literalCommit(t, r.emptyTree(t), "a message with a NUL \x00 in it\n")
			}},
		{name: "a tree entry named .git", refusal: "hasDotgit",
			build: func(t *testing.T, r bridgeRig) string {
				return r.literalCommit(t, r.literalTree(t, "100644 .git\x00"+r.rawName(t, r.blob(t))), "a .git entry\n")
			}},
		{name: "a tree entry named ..", refusal: "hasDotdot",
			build: func(t *testing.T, r bridgeRig) string {
				return r.literalCommit(t, r.literalTree(t, "40000 ..\x00"+r.rawName(t, r.emptyTree(t))), "a .. entry\n")
			}},
		{name: "a tree entry holding a /", refusal: "fullPathname",
			build: func(t *testing.T, r bridgeRig) string {
				return r.literalCommit(t, r.literalTree(t, "100644 a/b\x00"+r.rawName(t, r.blob(t))), "a / in a name\n")
			}},
		{name: "a .gitmodules that is a symlink", refusal: "gitmodulesSymlink",
			build: func(t *testing.T, r bridgeRig) string {
				return r.literalCommit(t, r.literalTree(t, "120000 .gitmodules\x00"+r.rawName(t, r.blob(t))), "a linked .gitmodules\n")
			}},
		{name: "a submodule whose name leaves its directory", refusal: "gitmodulesName", build: submodule("../../x", "path = x", "url = https://example.invalid/x.git")},
		{name: "a submodule whose url is an option", refusal: "gitmodulesUrl", build: submodule("x", "path = x", "url = --upload-pack=x")},
		{name: "a submodule whose path is an option", refusal: "gitmodulesPath", build: submodule("x", "path = -x", "url = https://example.invalid/x.git")},
		{name: "a submodule whose update is a command", refusal: "gitmodulesUpdate", build: submodule("x", "path = x", "url = https://example.invalid/x.git", "update = !x")},
		{name: "an author with no email", refusal: "missingEmail", build: datedCommit("0 +0000")},
		{name: "a commit with no author", refusal: "missingAuthor",
			build: func(t *testing.T, r bridgeRig) string {
				commit := "tree " + r.emptyTree(t) + "\ncommitter Nobody <nobody@example.invalid> 0 +0000\n\na commit with no author\n"
				return r.l.Git(t, r.workTree, "hash-object", "-t", "commit", "--literally", "-w", writeTemp(t, r.l, commit))
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newBridgeRig(t, gitdirtest.Self())
			commit := tc.build(t, r)
			r.l.Git(t, r.workTree, "update-ref", "refs/heads/legacy", commit)

			err := r.transfer(supervisor.New(), gitdir.RuntimeSide(r.rt, r.workTree), gitdir.StoreSide(r.store), "+refs/heads/legacy:refs/narvi/push/legacy")
			got := r.storeRef(t, "refs/narvi/push/legacy")
			switch {
			case tc.refusal == "" && (err != nil || got != commit):
				t.Errorf("receive = %v, store ref %q, want the commit %s taken", err, got, commit)
			case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal) || got != ""):
				t.Errorf("receive = %v, store ref %q, want a refusal naming %s and no ref", err, got, tc.refusal)
			}
		})
	}
}

// datedCommit builds a commit whose author and committer lines end with
// tail after their name.
func datedCommit(tail string) func(t *testing.T, r bridgeRig) string {
	return func(t *testing.T, r bridgeRig) string {
		t.Helper()
		commit := "tree " + r.emptyTree(t) + "\nauthor A U Thor " + tail + "\ncommitter A U Thor " + tail + "\n\nan old commit\n"
		return r.l.Git(t, r.workTree, "hash-object", "-t", "commit", "--literally", "-w", writeTemp(t, r.l, commit))
	}
}

// submodule builds a commit whose .gitmodules configures one submodule,
// name, with lines.
func submodule(name string, lines ...string) func(t *testing.T, r bridgeRig) string {
	return func(t *testing.T, r bridgeRig) string {
		t.Helper()
		config := "[submodule \"" + name + "\"]\n\t" + strings.Join(lines, "\n\t") + "\n"
		modules := r.l.Git(t, r.workTree, "hash-object", "-w", writeTemp(t, r.l, config))
		return r.literalCommit(t, r.literalTree(t, "100644 .gitmodules\x00"+r.rawName(t, modules)), "a submodule\n")
	}
}

// emptyTree writes the empty tree into the runtime's repository and
// returns its name.
func (r bridgeRig) emptyTree(t *testing.T) string {
	t.Helper()
	return r.l.Git(t, r.workTree, "hash-object", "-t", "tree", "-w", "/dev/null")
}

// blob writes a one-line blob into the runtime's repository and returns
// its name.
func (r bridgeRig) blob(t *testing.T) string {
	t.Helper()
	return r.l.Git(t, r.workTree, "hash-object", "-w", writeTemp(t, r.l, "content\n"))
}

// rawName is an object name as a tree entry holds it: its bytes, not its
// hex.
func (r bridgeRig) rawName(t *testing.T, name string) string {
	t.Helper()
	raw, err := hex.DecodeString(name)
	if err != nil {
		t.Fatalf("decode %q: %v", name, err)
	}
	return string(raw)
}

// literalTree writes entries, a tree object's raw body, into the runtime's
// repository as git takes it, unchecked, and returns its name.
func (r bridgeRig) literalTree(t *testing.T, entries string) string {
	t.Helper()
	return r.l.Git(t, r.workTree, "hash-object", "-t", "tree", "--literally", "-w", writeTemp(t, r.l, entries))
}

// literalCommit writes, unchecked, a commit of tree with message, and
// returns its name.
func (r bridgeRig) literalCommit(t *testing.T, tree, message string) string {
	t.Helper()
	commit := "tree " + tree + "\nauthor A U Thor <author@example.invalid> 0 +0000\ncommitter A U Thor <author@example.invalid> 0 +0000\n\n" + message
	return r.l.Git(t, r.workTree, "hash-object", "-t", "commit", "--literally", "-w", writeTemp(t, r.l, commit))
}

// TestTransfer_RuntimeRedirectFailsClosed: the runtime's configuration
// can rewrite the fd:: URL (url.<x>.insteadOf); the receiving end allows
// the fd transport alone, so the rewrite fails instead of reaching
// anything else.
func TestTransfer_RuntimeRedirectFailsClosed(t *testing.T) {
	r := newBridgeRig(t, gitdirtest.Self())
	r.l.Git(t, r.workTree, "config", "url."+r.store.GitDir+".insteadOf", "fd::3")

	err := r.transfer(supervisor.New(), gitdir.StoreSide(r.store), gitdir.RuntimeSide(r.rt, r.workTree), "+refs/remotes/origin/*:refs/remotes/origin/*")

	if err == nil {
		t.Fatalf("a rewritten fd:: URL succeeded, want the receiving end to refuse the transport")
	}
	if got := r.runtimeRef(t, "refs/remotes/origin/main"); got != "" {
		t.Errorf("runtime origin/main = %q, want nothing published", got)
	}
}

// TestTransfer_RefusesBeforeSpawning: a transfer between two sides of one
// kind, into the store outside refs/narvi/, or with a refspec git could
// read as an option or as more than one refspec, spawns nothing.
func TestTransfer_RefusesBeforeSpawning(t *testing.T) {
	r := newBridgeRig(t, gitdirtest.Self())
	store, runtime := gitdir.StoreSide(r.store), gitdir.RuntimeSide(r.rt, r.workTree)
	tests := []struct {
		name     string
		from, to gitdir.Side
		refspecs []string
	}{
		{name: "store to store", from: store, to: store, refspecs: []string{"+refs/a:refs/narvi/a"}},
		{name: "runtime to runtime", from: runtime, to: runtime, refspecs: []string{"+refs/a:refs/a"}},
		{name: "no refspec", from: store, to: runtime},
		{name: "into the store's origin refs", from: runtime, to: store, refspecs: []string{"+refs/heads/main:refs/remotes/origin/main"}},
		{name: "into the store's heads", from: runtime, to: store, refspecs: []string{"refs/heads/main:refs/heads/main"}},
		{name: "an option", from: store, to: runtime, refspecs: []string{"--upload-pack=sh"}},
		{name: "no destination", from: store, to: runtime, refspecs: []string{"refs/remotes/origin/main"}},
		{name: "a space", from: store, to: runtime, refspecs: []string{"refs/a:refs/b refs/c"}},
		{name: "two colons", from: store, to: runtime, refspecs: []string{"refs/a:refs/b:refs/c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sup := supervisor.New()
			if err := r.transfer(sup, tt.from, tt.to, tt.refspecs...); err == nil {
				t.Fatalf("Transfer succeeded, want a refusal")
			}
			if n := sup.SpawnCount(); n != 0 {
				t.Errorf("Transfer spawned %d processes before refusing, want 0", n)
			}
		})
	}
}

// writeTemp writes content to a fresh file under l.Root and returns its
// path.
func writeTemp(t *testing.T, l gitdirtest.Layout, content string) string {
	t.Helper()
	f, err := os.CreateTemp(l.Root, "content")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return f.Name()
}
