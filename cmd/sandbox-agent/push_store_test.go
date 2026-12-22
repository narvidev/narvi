package main

import (
	"context"
	"encoding/hex"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// These tests drive pushOneRepo over a session as its cold boot leaves it
// (gitclone.CloneAll, against a real https git server): the runtime's tree,
// the private repository beside it, and a remote that takes pushes
// (technical plan §30.5). Here one uid plays both sandbox-agent and the
// runtime, which proves what a push does; push_twouid_test.go runs the
// same rig with two, which proves what it cannot do.

// pushRig is a session of one repo, "widgets", booted cold on its remote's
// main.
type pushRig struct {
	l      gitdirtest.Layout
	id     gitdirtest.Identity
	h      *commandHandler
	remote string // the bare repository the server serves
	url    string
	wt     string // the runtime's work tree
}

func newPushRig(t *testing.T, id gitdirtest.Identity) pushRig {
	t.Helper()
	t.Setenv("GIT_SSL_NO_VERIFY", "true")
	l := gitdirtest.NewLayout(t, id)
	remotes := l.Dir(t, "remotes")
	r := pushRig{l: l, id: id, remote: filepath.Join(remotes, "widgets.git"), wt: filepath.Join(l.Workspace, "widgets")}
	l.Git(t, l.Root, "init", "-q", "--bare", r.remote)
	l.Git(t, r.remote, "config", "http.receivepack", "true")
	seed := filepath.Join(l.Root, "seed")
	l.Git(t, l.Root, "init", "-q", seed)
	r.commitIn(t, seed, "README.md")
	l.Git(t, seed, "push", "-q", r.remote, "main")
	r.url = startPushTestGitHTTPSServer(t, remotes).URL + "/widgets.git"

	if _, err := boot.EnsureRuntimeHome(l.Workspace, id.UID, id.GID); err != nil {
		t.Fatalf("boot.EnsureRuntimeHome: %v", err)
	}
	cfg := boot.Config{WorkspaceDir: l.Workspace, RuntimeUID: id.UID, RuntimeGID: id.GID}
	r.h = &commandHandler{
		runCtx:   context.Background(),
		cfg:      cfg,
		timeouts: platform.DefaultTimeouts(),
		sup:      supervisor.New(),
		layout:   gitdir.Layout{Root: l.GitDirRoot, WorkspaceDir: l.Workspace},
		cred:     runtimeCredentialFor(cfg),
	}
	results, err := gitclone.CloneAll(context.Background(), r.h.sup, r.h.layout, gitRuntimeFor(cfg, r.h.cred), []sessionconfig.SessionConfigReposElem{r.repo()}, nil,
		r.h.timeouts.RepoCloneTimeout, r.h.timeouts.ProcessStopGracePeriod)
	if err != nil || len(results) != 1 || results[0].Err != nil {
		t.Fatalf("the cold boot = %+v, %v, want widgets cloned", results, err)
	}
	return r
}

func (r pushRig) repo() sessionconfig.SessionConfigReposElem {
	return sessionconfig.SessionConfigReposElem{Name: "widgets", Url: r.url}
}

// commitIn commits a new file in dir and returns the commit.
func (r pushRig) commitIn(t *testing.T, dir, file string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
	r.l.Git(t, dir, "add", "-A")
	r.l.Git(t, dir, "commit", "-q", "-m", "add "+file)
	return r.l.Git(t, dir, "rev-parse", "HEAD")
}

// runtimeCommit is commitIn in the runtime's tree, everything in which is
// the runtime's afterwards.
func (r pushRig) runtimeCommit(t *testing.T, file string) string {
	t.Helper()
	sha := r.commitIn(t, r.wt, file)
	gitdirtest.Chown(t, r.wt, r.id)
	return sha
}

// push pushes branch to origin and returns what it reports, the processes
// it spawned, and its error.
func (r pushRig) push(branch string) (string, []supervisor.Spec, error) {
	var specs []supervisor.Spec
	r.h.sup.Observe(func(spec supervisor.Spec) { specs = append(specs, spec) })
	defer r.h.sup.Observe(nil)
	sha, err := r.h.pushOneRepo(sandboxws.PushReposElem{Name: "widgets", Branch: branch}, false)
	return sha, specs, err
}

// remoteRef is what ref is on the remote, "" when it has none.
func (r pushRig) remoteRef(ref string) string {
	sha, _ := r.l.TryGit(r.remote, "rev-parse", "--verify", "--quiet", ref)
	return sha
}

// pushSpawns names, in order, who ran which git subcommand among specs,
// and fails the test for a process that is neither of a push's two kinds:
// the runtime's, `git -C <repoDir>` with its credential, or
// sandbox-agent's, on repoDir's private repository, from inside it, with
// no argument naming a path of the workspace.
func pushSpawns(t *testing.T, h *commandHandler, repoDir string, specs []supervisor.Spec) []string {
	t.Helper()
	store := h.layout.Store(filepath.Base(repoDir)).GitDir
	var ran []string
	for _, spec := range specs {
		sub := ""
		for i := 0; i < len(spec.Args) && sub == ""; i++ {
			switch arg := spec.Args[i]; {
			case arg == "-C" || arg == "-c":
				i++
			case !strings.HasPrefix(arg, "-"):
				sub = arg
			}
		}
		namesWorkspace := slices.ContainsFunc(spec.Args, func(arg string) bool { return strings.Contains(arg, h.cfg.WorkspaceDir) })
		switch {
		case spec.Path == "git" && spec.Credential == h.cred && len(spec.Args) > 1 && spec.Args[0] == "-C" && spec.Args[1] == repoDir:
			ran = append(ran, "runtime "+sub)
		case spec.Path == "git" && spec.Credential == nil && spec.Args[0] == "--git-dir="+store && spec.Dir == store && !namesWorkspace:
			ran = append(ran, "sandbox-agent "+sub)
		default:
			t.Errorf("unexpected spawn: %s %v in %s, credential %p", spec.Path, spec.Args, spec.Dir, spec.Credential)
		}
	}
	return ran
}

// TestPush_ReadsThroughTheBridgeAndPushesFromTheStore: a push to origin
// reads the runtime's branch through the runtime's own upload-pack, pushes
// it from the private repository, publishes the tracking ref through the
// runtime's own fetch, and reads the reported head as the runtime. The
// remote then holds the runtime's commit.
func TestPush_ReadsThroughTheBridgeAndPushesFromTheStore(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	tip := r.runtimeCommit(t, "work.txt")

	sha, specs, err := r.push("main")

	if err != nil || sha != tip {
		t.Fatalf("push = %q, %v, want %s", sha, err, tip)
	}
	if got := r.remoteRef("refs/heads/main"); got != tip {
		t.Errorf("the remote's main = %q, want the runtime's %s", got, tip)
	}
	want := []string{
		"runtime upload-pack", "sandbox-agent fetch", "sandbox-agent rev-parse",
		"sandbox-agent push",
		"sandbox-agent upload-pack", "runtime fetch",
		"runtime rev-parse",
	}
	if ran := pushSpawns(t, r.h, r.wt, specs); !slices.Equal(ran, want) {
		t.Errorf("the push ran %q, want %q", ran, want)
	}
}

// TestPush_RuntimeTrackingRefUpToDate: once a push to origin is accepted,
// the runtime's `git status` reads its branch up to date with origin's.
func TestPush_RuntimeTrackingRefUpToDate(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	tip := r.runtimeCommit(t, "work.txt")
	if got := r.l.Git(t, r.wt, "status", "-sb"); got != "## main...origin/main [ahead 1]" {
		t.Fatalf("status before the push = %q, want main ahead of origin/main by 1", got)
	}

	if _, _, err := r.push("main"); err != nil {
		t.Fatalf("push: %v", err)
	}

	if got := r.l.Git(t, r.wt, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Errorf("the runtime's origin/main = %s, want the pushed %s", got, tip)
	}
	if got := r.l.Git(t, r.wt, "status", "-sb"); got != "## main...origin/main" {
		t.Errorf("status after the push = %q, want main up to date with origin/main", got)
	}
}

// TestPush_TheRuntimesProxyNeverCarriesAPush: a proxy the runtime sets in
// its own configuration, for origin or for origin's exact url, routes its
// own git -- the control, which fails at a proxy nothing listens on -- and
// never a push, whose configuration is the private repository's.
func TestPush_TheRuntimesProxyNeverCarriesAPush(t *testing.T) {
	for _, tt := range []struct {
		name string
		key  func(r pushRig) string
	}{
		{"for the remote", func(pushRig) string { return "remote.origin.proxy" }},
		{"for the exact url", func(r pushRig) string { return "http." + r.url + ".proxy" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPushRig(t, gitdirtest.Self())
			tip := r.runtimeCommit(t, "work.txt")
			ownGit := func() error {
				cmd := exec.Command("git", "-C", r.wt, "ls-remote", "origin")
				cmd.Env = append(os.Environ(), "GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0")
				return cmd.Run()
			}
			if err := ownGit(); err != nil {
				t.Fatalf("control: the runtime's own git cannot reach origin before the proxy is set: %v", err)
			}
			r.l.Git(t, r.wt, "config", tt.key(r), "http://127.0.0.1:1")
			if err := ownGit(); err == nil {
				t.Fatalf("control: the runtime's own git reached origin past the proxy, so this case proves nothing")
			}

			if _, _, err := r.push("main"); err != nil {
				t.Errorf("push = %v, want it past the runtime's proxy", err)
			}
			if got := r.remoteRef("refs/heads/main"); got != tip {
				t.Errorf("the remote's main = %q, want %s", got, tip)
			}
		})
	}
}

// TestPush_ToAUrlOverridesItsOwnProxyKey: a push that names its url (a
// remote only the runtime configured) overrides http.<url>.proxy on its
// command line, so it goes direct even with that key in the private
// repository's own configuration. Nothing but sandbox-agent writes there:
// this is the second barrier, and the control shows the key works.
func TestPush_ToAUrlOverridesItsOwnProxyKey(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	tip := r.runtimeCommit(t, "work.txt")
	r.l.Git(t, r.wt, "remote", "add", "fork", r.url)
	store := r.h.layout.Store("widgets").GitDir
	r.l.Git(t, store, "config", "http."+r.url+".proxy", "http://127.0.0.1:1")
	control := exec.Command("git", "--git-dir="+store, "ls-remote", r.url)
	control.Env = append(os.Environ(), "GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0")
	if err := control.Run(); err == nil {
		t.Fatalf("control: git on the private repository reached %s past the proxy, so this test proves nothing", r.url)
	}

	fork := "fork"
	if _, err := r.h.pushOneRepo(sandboxws.PushReposElem{Name: "widgets", Branch: "main", Remote: &fork}, false); err != nil {
		t.Errorf("push to fork = %v, want it past the proxy", err)
	}
	if got := r.remoteRef("refs/heads/main"); got != tip {
		t.Errorf("the remote's main = %q, want %s", got, tip)
	}
}

// TestPush_NonFastForwardStillRefused: a runtime that rewrote a commit it
// had pushed is refused by git, never forced, although the read into the
// private repository takes the rewritten branch; the error names the
// branch, not the private repository's ref for it.
func TestPush_NonFastForwardStillRefused(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	pushed := r.runtimeCommit(t, "work.txt")
	if _, _, err := r.push("main"); err != nil {
		t.Fatalf("the first push: %v", err)
	}
	r.l.Git(t, r.wt, "commit", "-q", "--amend", "-m", "rewritten")
	gitdirtest.Chown(t, r.wt, r.id)

	_, _, err := r.push("main")

	if err == nil || !strings.Contains(err.Error(), "[rejected]") || !strings.Contains(err.Error(), "main -> main (non-fast-forward)") {
		t.Errorf("push = %v, want git's refusal of main -> main (non-fast-forward)", err)
	}
	if err != nil && strings.Contains(err.Error(), "refs/narvi/") {
		t.Errorf("push = %v: it names a ref of the private repository's", err)
	}
	if got := r.remoteRef("refs/heads/main"); got != pushed {
		t.Errorf("the remote's main = %s, want it left at %s", got, pushed)
	}
}

// TestPush_PublishBackFailureDoesNotFailThePush: the remote has taken the
// push when its tracking ref is published into the runtime's tree, so a
// publish that fails (here, the ref is locked there) is logged and the push
// succeeds.
func TestPush_PublishBackFailureDoesNotFailThePush(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	tip := r.runtimeCommit(t, "work.txt")
	lock := filepath.Join(r.wt, ".git", "refs", "remotes", "origin", "main.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatalf("mkdir for the lock: %v", err)
	}
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatalf("write the lock: %v", err)
	}
	logged, _ := installDefaultTestLogger(t, slog.LevelWarn)

	sha, _, err := r.push("main")

	if err != nil || sha != tip {
		t.Errorf("push = %q, %v, want %s: the remote accepted it", sha, err, tip)
	}
	if got := r.remoteRef("refs/heads/main"); got != tip {
		t.Errorf("the remote's main = %q, want %s", got, tip)
	}
	if !strings.Contains(logged.String(), "tracking ref could not be published") {
		t.Errorf("log = %q, want a warning that the publish failed", logged.String())
	}
}

// TestPush_ReportsRuntimeHEAD: a push reports the runtime's HEAD, also
// when it is not on the branch pushed.
func TestPush_ReportsRuntimeHEAD(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	pushed := r.runtimeCommit(t, "work.txt")
	r.l.Git(t, r.wt, "checkout", "-q", "-b", "elsewhere")
	head := r.runtimeCommit(t, "elsewhere.txt")

	sha, _, err := r.push("main")

	if err != nil || sha != head {
		t.Errorf("push = %q, %v, want the runtime's HEAD %s", sha, err, head)
	}
	if got := r.remoteRef("refs/heads/main"); got != pushed {
		t.Errorf("the remote's main = %q, want main's own %s", got, pushed)
	}
}

// TestPush_ABranchUnderAnEarlierBranchsName: a branch "topic/two" is
// pushed after a branch "topic", deleted on both sides since: the private
// repository's ref for the first is not in the second's way.
func TestPush_ABranchUnderAnEarlierBranchsName(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	r.l.Git(t, r.wt, "checkout", "-q", "-b", "topic")
	r.runtimeCommit(t, "one.txt")
	if _, _, err := r.push("topic"); err != nil {
		t.Fatalf("push topic: %v", err)
	}
	r.l.Git(t, r.remote, "update-ref", "-d", "refs/heads/topic")
	r.l.Git(t, r.wt, "checkout", "-q", "main")
	r.l.Git(t, r.wt, "branch", "-q", "-D", "topic")
	r.l.Git(t, r.wt, "checkout", "-q", "-b", "topic/two")
	tip := r.runtimeCommit(t, "two.txt")

	if _, _, err := r.push("topic/two"); err != nil {
		t.Fatalf("push topic/two: %v", err)
	}
	if got := r.remoteRef("refs/heads/topic/two"); got != tip {
		t.Errorf("the remote's topic/two = %q, want %s", got, tip)
	}
}

// TestPush_ABranchBuiltOnAShallowFetch: the runtime fetches origin's moved
// main without its history, as an agent does to save time, and rebases its
// branch onto it or merges it. The push completes that history from origin
// and goes through, and the private repository stays a complete one.
func TestPush_ABranchBuiltOnAShallowFetch(t *testing.T) {
	for _, onto := range [][]string{
		{"rebase", "-q", "refs/remotes/origin/main"},
		{"merge", "-q", "--allow-unrelated-histories", "-m", "merge main", "refs/remotes/origin/main"},
	} {
		t.Run(onto[0], func(t *testing.T) {
			r := newPushRig(t, gitdirtest.Self())
			r.l.Git(t, r.wt, "checkout", "-q", "-b", "work")
			r.runtimeCommit(t, "work.txt")
			seed := filepath.Join(r.l.Root, "seed")
			for _, file := range []string{"a.txt", "b.txt", "c.txt"} {
				r.commitIn(t, seed, file)
			}
			r.l.Git(t, seed, "push", "-q", r.remote, "main")
			r.l.Git(t, r.wt, "fetch", "-q", "--depth=1", "file://"+r.remote, "+refs/heads/main:refs/remotes/origin/main")
			if _, err := os.Stat(filepath.Join(r.wt, ".git", "shallow")); err != nil {
				t.Fatalf("the runtime's repository is not shallow (%v), so this case proves nothing", err)
			}
			r.l.Git(t, r.wt, onto...)
			tip := r.l.Git(t, r.wt, "rev-parse", "HEAD")

			_, _, err := r.push("work")

			if err != nil {
				t.Errorf("push = %v, want the branch pushed", err)
			}
			if got := r.remoteRef("refs/heads/work"); got != tip {
				t.Errorf("the remote's work = %q, want %s", got, tip)
			}
			if got := r.l.Git(t, r.h.layout.Store("widgets").GitDir, "rev-parse", "--is-shallow-repository"); got != "false" {
				t.Errorf("the private repository's is-shallow-repository = %s, want false", got)
			}
		})
	}
}

// TestPush_AHistoryNothingCompletesIsRefused: the runtime builds its
// branch on a pull request's head it fetched without its history, which is
// on none of origin's branches. The push is refused and says why, and the
// remote keeps what it had: neither the branch, nor what an earlier push
// of the same name read.
func TestPush_AHistoryNothingCompletesIsRefused(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	first := r.runtimeCommit(t, "one.txt")
	if _, _, err := r.push("main"); err != nil {
		t.Fatalf("the first push: %v", err)
	}
	r.l.Git(t, r.remote, "update-ref", "refs/heads/main", first+"~1")
	base := r.remoteRef("refs/heads/main")
	seed := filepath.Join(r.l.Root, "seed")
	for _, file := range []string{"a.txt", "b.txt", "c.txt"} {
		r.commitIn(t, seed, file)
	}
	r.l.Git(t, seed, "push", "-q", r.remote, "main:refs/pull/1/head")
	r.l.Git(t, r.wt, "fetch", "-q", "--depth=1", "file://"+r.remote, "refs/pull/1/head")
	r.l.Git(t, r.wt, "checkout", "-q", "-B", "main", "FETCH_HEAD")
	r.runtimeCommit(t, "two.txt")

	_, _, err := r.push("main")

	if err == nil || !strings.Contains(err.Error(), "the history of branch main is shallow") {
		t.Errorf("push = %v, want a refusal saying the history of main is shallow", err)
	}
	if got := r.remoteRef("refs/heads/main"); got != base {
		t.Errorf("the remote's main = %s, want it left at %s", got, base)
	}
}

// TestPush_ALegacyObjectIsTheRemotesToJudge: a branch holding an object an
// early git or another tool wrote (a tree mode padded with a zero, as a
// merged project's old history can carry) is pushed; the remote decides.
func TestPush_ALegacyObjectIsTheRemotesToJudge(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	object := func(kind, body string) string {
		t.Helper()
		file := filepath.Join(r.l.Root, "object")
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
		return r.l.Git(t, r.wt, "hash-object", "-t", kind, "--literally", "-w", file)
	}
	raw, err := hex.DecodeString(object("tree", ""))
	if err != nil {
		t.Fatalf("decode a tree's name: %v", err)
	}
	tree := object("tree", "040000 dir\x00"+string(raw))
	legacy := object("commit", "tree "+tree+"\nparent "+r.l.Git(t, r.wt, "rev-parse", "HEAD")+
		"\nauthor A U Thor <author@example.invalid> 0 +0000\ncommitter A U Thor <author@example.invalid> 0 +0000\n\nan old commit\n")
	r.l.Git(t, r.wt, "update-ref", "refs/heads/legacy", legacy)
	gitdirtest.Chown(t, r.wt, r.id)

	if _, _, err := r.push("legacy"); err != nil {
		t.Fatalf("push: %v", err)
	}
	if got := r.remoteRef("refs/heads/legacy"); got != legacy {
		t.Errorf("the remote's legacy = %q, want %s", got, legacy)
	}
}

// TestPush_WithoutAPrivateRepositoryFails: a repo whose boot left no
// private repository cannot be pushed; the push says so and runs nothing,
// not even when the shared git-dir an earlier sandbox-agent kept is at its
// path.
func TestPush_WithoutAPrivateRepositoryFails(t *testing.T) {
	tests := []struct {
		name  string
		plant func(t *testing.T, r pushRig, path string)
	}{
		{name: "nothing at its path", plant: func(*testing.T, pushRig, string) {}},
		{name: "the shared git-dir at its path", plant: func(t *testing.T, r pushRig, path string) { r.l.SharedShape(t, r.wt, path) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushRig(t, gitdirtest.Self())
			base := r.remoteRef("refs/heads/main")
			r.runtimeCommit(t, "work.txt")
			store := r.h.layout.Store("widgets").GitDir
			if err := os.RemoveAll(store); err != nil {
				t.Fatalf("remove the private repository: %v", err)
			}
			tc.plant(t, r, store)

			_, specs, err := r.push("main")

			if err == nil || !strings.Contains(err.Error(), "no private repository") {
				t.Errorf("push = %v, want an error saying there is no private repository", err)
			}
			if len(specs) != 0 {
				t.Errorf("the push spawned %d processes, want none", len(specs))
			}
			if got := r.remoteRef("refs/heads/main"); got != base {
				t.Errorf("the remote's main = %s, want it left at %s", got, base)
			}
		})
	}
}
