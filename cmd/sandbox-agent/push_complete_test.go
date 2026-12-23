package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

// These tests cover a push whose first read of the runtime's branch does
// not give the private repository a commit (pushFromStore): what a fetch of
// origin completes, what it does not, what a refused or cut read leaves,
// and the one deadline all the steps share. They run on push_store_test.go's
// rig.

// moveOriginsMain commits each of files on origin's main.
func (r pushRig) moveOriginsMain(t *testing.T, files ...string) {
	t.Helper()
	seed := filepath.Join(r.l.Root, "seed")
	for _, file := range files {
		r.commitIn(t, seed, file)
	}
	r.l.Git(t, seed, "push", "-q", r.remote, "main")
}

// workOnAShallowMain leaves the runtime on a branch "work", holding a
// commit of its own merged with origin's moved main, which it fetched
// without its history. It returns the branch's commit.
func (r pushRig) workOnAShallowMain(t *testing.T, onto ...string) string {
	t.Helper()
	r.l.Git(t, r.wt, "checkout", "-q", "-b", "work")
	r.runtimeCommit(t, "work.txt")
	r.moveOriginsMain(t, "a.txt", "b.txt", "c.txt")
	r.l.Git(t, r.wt, "fetch", "-q", "--depth=1", "file://"+r.remote, "+refs/heads/main:refs/remotes/origin/main")
	if _, err := os.Stat(filepath.Join(r.wt, ".git", "shallow")); err != nil {
		t.Fatalf("the runtime's repository is not shallow (%v), so this case proves nothing", err)
	}
	if len(onto) == 0 {
		onto = []string{"merge", "-q", "--allow-unrelated-histories", "-m", "merge main", "refs/remotes/origin/main"}
	}
	r.l.Git(t, r.wt, onto...)
	gitdirtest.Chown(t, r.wt, r.id)
	return r.l.Git(t, r.wt, "rev-parse", "HEAD")
}

// refusedCommit writes, unchecked, a commit with no email, which every
// receive into the private repository refuses, and returns its name.
func (r pushRig) refusedCommit(t *testing.T) string {
	t.Helper()
	file := filepath.Join(r.l.Root, "object")
	body := "tree " + r.l.Git(t, r.wt, "rev-parse", "HEAD^{tree}") + "\nauthor Nobody 0 +0000\ncommitter Nobody 0 +0000\n\nno email\n"
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
	return r.l.Git(t, r.wt, "hash-object", "-t", "commit", "--literally", "-w", file)
}

// TestPush_CompletesTheBranchFromOrigin: the runtime builds its branch on
// commits of origin's that the first read cannot take: fetched without
// their history, as an agent does to save time, or without their files, or
// one that a receive refuses and origin has already. The push fetches
// origin's branches, reads again and goes through, and the private
// repository is a complete one.
func TestPush_CompletesTheBranchFromOrigin(t *testing.T) {
	partial := func(t *testing.T, r pushRig, onto ...string) string {
		r.l.Git(t, r.remote, "config", "uploadpack.allowFilter", "true")
		r.l.Git(t, r.wt, "checkout", "-q", "-b", "work")
		r.runtimeCommit(t, "work.txt")
		seed := filepath.Join(r.l.Root, "seed")
		for _, content := range []string{"1", "2", "3"} {
			if err := os.WriteFile(filepath.Join(seed, "moving.txt"), []byte(content), 0o644); err != nil {
				t.Fatalf("write moving.txt: %v", err)
			}
			r.moveOriginsMain(t, "other-"+content+".txt")
		}
		r.l.Git(t, r.wt, "remote", "set-url", "origin", "file://"+r.remote)
		r.l.Git(t, r.wt, "fetch", "-q", "--filter=blob:none", "origin", "main")
		r.l.Git(t, r.wt, onto...)
		missing := r.l.Git(t, r.wt, "rev-list", "--objects", "--missing=print", "HEAD")
		if !strings.Contains(missing, "\n?") {
			t.Fatalf("the runtime's repository misses no object, so this case proves nothing")
		}
		return r.l.Git(t, r.wt, "rev-parse", "HEAD")
	}
	tests := []struct {
		name  string
		build func(t *testing.T, r pushRig) string // leaves the branch "work" and returns its commit
	}{
		{name: "rebased onto a commit without its history", build: func(t *testing.T, r pushRig) string {
			return r.workOnAShallowMain(t, "rebase", "-q", "refs/remotes/origin/main")
		}},
		{name: "merged with a commit without its history", build: func(t *testing.T, r pushRig) string { return r.workOnAShallowMain(t) }},
		{name: "rebased onto commits without their files", build: func(t *testing.T, r pushRig) string {
			return partial(t, r, "rebase", "-q", "origin/main")
		}},
		{name: "merged with commits without their files", build: func(t *testing.T, r pushRig) string {
			return partial(t, r, "merge", "-q", "-m", "merge main", "origin/main")
		}},
		{name: "merged with a commit a receive refuses", build: func(t *testing.T, r pushRig) string {
			old := r.refusedCommit(t)
			r.l.Git(t, r.wt, "push", "-q", r.remote, old+":refs/heads/legacy")
			r.l.Git(t, r.wt, "checkout", "-q", "-b", "work")
			r.l.Git(t, r.wt, "merge", "-q", "--allow-unrelated-histories", "-m", "merge legacy", old)
			return r.l.Git(t, r.wt, "rev-parse", "HEAD")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushRig(t, gitdirtest.Self())
			tip := tc.build(t, r)

			sha, specs, err := r.push("work")

			if err != nil || sha != tip {
				t.Errorf("push = %q, %v, want %s", sha, err, tip)
			}
			if got := r.remoteRef("refs/heads/work"); got != tip {
				t.Errorf("the remote's work = %q, want %s", got, tip)
			}
			reads := 0
			for _, spec := range specs {
				if gitSubcommandOf(spec) == "upload-pack" && spec.Credential != nil {
					reads++
				}
			}
			if reads != 2 {
				t.Errorf("the push read the branch %d times, want 2: this case is not one a fetch of origin completes", reads)
			}
			if got := r.l.Git(t, r.store(), "rev-parse", "--is-shallow-repository"); got != "false" {
				t.Errorf("the private repository's is-shallow-repository = %s, want false", got)
			}
			r.l.Git(t, r.store(), "fsck", "--connectivity-only", "--no-dangling")
		})
	}
}

// TestPush_CompletesOverABranchOriginReplaced: origin deleted a branch
// "topic" the private repository tracks and has one "topic/two" since. The
// completion drops the first, which is in the second's way, and the push
// goes through at once.
func TestPush_CompletesOverABranchOriginReplaced(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	seed := filepath.Join(r.l.Root, "seed")
	r.l.Git(t, seed, "push", "-q", r.remote, "main:refs/heads/topic")
	if err := r.h.fetchOrigin(r.h.layout.Store("widgets"), time.Minute); err != nil {
		t.Fatalf("fetchOrigin: %v", err)
	}
	r.l.Git(t, r.store(), "rev-parse", "--verify", "refs/remotes/origin/topic")
	r.l.Git(t, r.remote, "update-ref", "-d", "refs/heads/topic")
	r.l.Git(t, seed, "push", "-q", r.remote, "main:refs/heads/topic/two")
	tip := r.workOnAShallowMain(t)

	if _, _, err := r.push("work"); err != nil {
		t.Fatalf("push: %v", err)
	}

	if got := r.remoteRef("refs/heads/work"); got != tip {
		t.Errorf("the remote's work = %q, want %s", got, tip)
	}
	want := "refs/remotes/origin/main\nrefs/remotes/origin/topic/two\nrefs/remotes/origin/work"
	if got := r.l.Git(t, r.store(), "for-each-ref", "--format=%(refname)", "refs/remotes/"); got != want {
		t.Errorf("the private repository tracks %q, want origin's branches %q", got, want)
	}
}

// TestPush_OnlyItsNetworkGitCarriesACredential: the fetch that completes a
// branch, and the push, carry the credential helper and the environment it
// reads the session config from: a private repository is neither completed
// nor pushed to without them. No other git sandbox-agent runs for the push
// carries either.
func TestPush_OnlyItsNetworkGitCarriesACredential(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	t.Setenv("NARVI_SESSION_CONFIG", "the session config")
	r.workOnAShallowMain(t)
	helper, err := gitclone.CredHelperGitArg()
	if err != nil {
		t.Fatalf("CredHelperGitArg: %v", err)
	}

	_, specs, err := r.push("work")
	if err != nil {
		t.Fatalf("push: %v", err)
	}

	var network []string
	for _, spec := range specs {
		sub := gitSubcommandOf(spec)
		reaches := spec.Credential == nil && (sub == "push" || sub == "fetch" && slices.Contains(spec.Args, "origin"))
		if reaches {
			network = append(network, sub)
		}
		hasHelper := slices.Contains(spec.Args, "credential.helper="+helper) && slices.Contains(spec.Args, "credential.useHttpPath=true")
		hasConfig := slices.Contains(spec.Env, "NARVI_SESSION_CONFIG=the session config")
		if hasHelper != reaches || hasConfig != reaches {
			t.Errorf("git %s %v: credential helper %t, session config %t, want both %t", sub, spec.Args, hasHelper, hasConfig, reaches)
		}
	}
	if want := []string{"fetch", "push"}; !slices.Equal(network, want) {
		t.Errorf("the push reached the network with %q, want %q", network, want)
	}
}

// TestPush_AFailedCompletionIsTheError: the fetch of origin a push to
// another remote needs to complete its branch fails: origin cannot be
// reached, or the private repository cannot take what it brings. The error
// is that fetch's, with the reason the branch was not taken where git gave
// one, not a statement about what origin's branches hold, and the private
// repository stays as it was.
func TestPush_AFailedCompletionIsTheError(t *testing.T) {
	tests := []struct {
		name  string
		build func(t *testing.T, r pushRig)
		fail  func(r pushRig) error
		want  []string
	}{
		{name: "a shallow history, origin away", build: func(t *testing.T, r pushRig) { r.workOnAShallowMain(t) },
			fail: takeOriginAway, want: []string{"git fetch: exited"}},
		{name: "a commit a receive refuses, origin away", build: func(t *testing.T, r pushRig) {
			r.l.Git(t, r.wt, "update-ref", "refs/heads/work", r.refusedCommit(t))
		}, fail: takeOriginAway, want: []string{"git fetch: exited", "missingEmail"}},
		{name: "a shallow history, a tracking ref locked beside one that does not move", build: func(t *testing.T, r pushRig) {
			r.l.Git(t, filepath.Join(r.l.Root, "seed"), "push", "-q", r.remote, "main:refs/heads/still")
			if err := r.h.fetchOrigin(r.h.layout.Store("widgets"), time.Minute); err != nil {
				t.Fatalf("fetchOrigin: %v", err)
			}
			r.workOnAShallowMain(t)
		},
			fail: func(r pushRig) error {
				dir := filepath.Join(r.store(), "refs", "remotes", "origin")
				return errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "main.lock"), nil, 0o600))
			}, want: []string{"git update-ref: exited", "refs/remotes/origin/main"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushRig(t, gitdirtest.Self())
			fork := r.addFork(t)
			tc.build(t, r)
			if err := tc.fail(r); err != nil {
				t.Fatalf("make the completion fail: %v", err)
			}
			before := gitdirtest.Snapshot(t, r.store())

			_, _, err := r.pushTo("fork", "work", nil)

			for _, want := range append([]string{"complete branch work from origin"}, tc.want...) {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("push = %v, want it to say %q", err, want)
				}
			}
			if got, _ := r.l.TryGit(fork, "rev-parse", "--verify", "--quiet", "refs/heads/work"); got != "" {
				t.Errorf("the fork's work = %s, want none", got)
			}
			if after := gitdirtest.Snapshot(t, r.store()); !maps.Equal(before, after) {
				t.Errorf("the failed push changed the private repository")
			}
		})
	}
}

// takeOriginAway makes origin's repository one the server no longer has.
func takeOriginAway(r pushRig) error { return os.Rename(r.remote, r.remote+".gone") }

// addFork adds, on the same server, a copy of the remote the runtime
// configures as "fork", and returns its path.
func (r pushRig) addFork(t *testing.T) string {
	t.Helper()
	fork := filepath.Join(filepath.Dir(r.remote), "fork.git")
	r.l.Git(t, r.l.Root, "clone", "-q", "--bare", r.remote, fork)
	r.l.Git(t, fork, "config", "http.receivepack", "true")
	r.l.Git(t, r.wt, "remote", "add", "fork", strings.Replace(r.url, "widgets.git", "fork.git", 1))
	return fork
}

// TestPush_AHistoryNothingCompletesIsRefused: the runtime builds its
// branch on a commit it fetched without its history and which is on none
// of origin's branches: a pull request's head, or a fork's main. The push
// is refused, the remote keeps what it had, and the error names the command
// that completes the branch, after which the push goes through.
func TestPush_AHistoryNothingCompletesIsRefused(t *testing.T) {
	tests := []struct {
		name, remote string
		advice       string
		setUp        func(t *testing.T, r pushRig) (remote, ref string) // where the commit is
	}{
		{name: "a pull request's head", advice: "`git fetch --unshallow origin`", setUp: func(t *testing.T, r pushRig) (string, string) {
			r.l.Git(t, filepath.Join(r.l.Root, "seed"), "push", "-q", r.remote, "main:refs/pull/1/head")
			return r.remote, "refs/pull/1/head"
		}},
		{name: "a fork's main, pushed to the fork", remote: "fork", advice: "`git fetch --unshallow fork`", setUp: func(t *testing.T, r pushRig) (string, string) {
			fork := r.addFork(t)
			r.l.Git(t, filepath.Join(r.l.Root, "seed"), "push", "-q", fork, "main")
			return fork, "refs/heads/main"
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushRig(t, gitdirtest.Self())
			seed := filepath.Join(r.l.Root, "seed")
			for _, file := range []string{"a.txt", "b.txt", "c.txt"} {
				r.commitIn(t, seed, file)
			}
			from, ref := tc.setUp(t, r)
			r.l.Git(t, r.wt, "fetch", "-q", "--depth=1", "file://"+from, ref)
			r.l.Git(t, r.wt, "checkout", "-q", "-b", "work", "FETCH_HEAD")
			tip := r.runtimeCommit(t, "two.txt")
			to := r.remote
			if tc.remote != "" {
				to = from
			}

			_, _, err := r.pushTo(tc.remote, "work", nil)

			for _, want := range []string{"the history of branch work is shallow", tc.advice} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("push = %v, want it to say %q", err, want)
				}
			}
			if got, _ := r.l.TryGit(to, "rev-parse", "--verify", "--quiet", "refs/heads/work"); got != "" {
				t.Errorf("the remote's work = %s, want none", got)
			}

			// The advice, over the transport this rig's own git may use.
			r.l.Git(t, r.wt, "fetch", "-q", "--unshallow", "file://"+from, ref)
			gitdirtest.Chown(t, r.wt, r.id)
			if _, _, err := r.pushTo(tc.remote, "work", nil); err != nil {
				t.Errorf("push after the advice = %v, want it through", err)
			}
			if got, _ := r.l.TryGit(to, "rev-parse", "--verify", "--quiet", "refs/heads/work"); got != tip {
				t.Errorf("the remote's work after the advice = %q, want %s", got, tip)
			}
		})
	}
}

// TestPush_ARefusedReadLeavesNothing: a branch whose read is refused, or is
// cut at the deadline in the middle of its objects, leaves the private
// repository exactly as it was, each time the agent tries again.
func TestPush_ARefusedReadLeavesNothing(t *testing.T) {
	tests := []struct {
		name   string
		pushes int
		setUp  func(t *testing.T, r pushRig)
		prefix string // of the error: the step that failed
		want   string // in it
	}{
		{name: "a shallow history nothing completes", pushes: 5, prefix: "git push widgets: the history of branch main is shallow", setUp: func(t *testing.T, r pushRig) {
			seed := filepath.Join(r.l.Root, "seed")
			r.commitIn(t, seed, "a.txt")
			r.commitIn(t, seed, "b.txt")
			r.l.Git(t, seed, "push", "-q", r.remote, "main:refs/pull/1/head")
			r.l.Git(t, r.wt, "fetch", "-q", "--depth=1", "file://"+r.remote, "refs/pull/1/head")
			r.l.Git(t, r.wt, "checkout", "-q", "-B", "main", "FETCH_HEAD")
		}},
		{name: "a commit a receive refuses", pushes: 5, prefix: "git push widgets: read branch main: ", want: "missingEmail", setUp: func(t *testing.T, r pushRig) {
			r.l.Git(t, r.wt, "update-ref", "refs/heads/main", r.refusedCommit(t))
			r.l.Git(t, r.wt, "reset", "-q")
		}},
		{name: "a read cut in the middle", pushes: 2, prefix: "git push widgets: read branch main: ", want: "did not complete within", setUp: func(t *testing.T, r pushRig) {
			r.slowPacks(t, "head -c 1500000; sleep 60")
			r.h.timeouts.RepoCloneTimeout, r.h.timeouts.ProcessStopGracePeriod = 2*time.Second, time.Second
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newPushRig(t, gitdirtest.Self())
			tc.setUp(t, r)
			before := gitdirtest.Snapshot(t, r.store())
			for i := range tc.pushes {
				// 2 MiB that no compression shrinks, new at each turn.
				if err := os.WriteFile(filepath.Join(r.wt, "big.bin"), incompressible(2<<20, i), 0o644); err != nil {
					t.Fatalf("write big.bin: %v", err)
				}
				r.runtimeCommit(t, "turn.txt")

				_, _, err := r.push("main")

				if err == nil || !strings.HasPrefix(err.Error(), tc.prefix) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("push %d = %v, want it refused, saying %q and %q", i, err, tc.prefix, tc.want)
				}
				after := gitdirtest.Snapshot(t, r.store())
				if !maps.Equal(before, after) {
					maps.DeleteFunc(after, func(path, entry string) bool { return before[path] == entry })
					t.Fatalf("push %d left in the private repository %v", i, after)
				}
			}
		})
	}
}

// incompressible is n bytes no compression shrinks, the same for one seed.
func incompressible(n, seed int) []byte {
	data := make([]byte, n)
	x := uint64(seed)*2654435761 + 88172645463325252
	for i := range data {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		data[i] = byte(x >> 24)
	}
	return data
}

// slowPacks makes the runtime's own upload-pack pass each pack it sends
// through filter, a shell command.
func (r pushRig) slowPacks(t *testing.T, filter string) {
	t.Helper()
	hook := filepath.Join(r.l.Root, "pack-hook")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n\"$@\" | { "+filter+"; }\n"), 0o755); err != nil {
		t.Fatalf("write %s: %v", hook, err)
	}
	config := filepath.Join(gitRuntimeFor(r.h.cfg, r.h.cred).Home, ".gitconfig")
	if err := os.WriteFile(config, []byte("[uploadpack]\n\tpackObjectsHook = "+hook+"\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", config, err)
	}
}

// TestPush_ItsStepsShareOneDeadline: what one step of a push takes is taken
// from the next: a push whose time went into its earlier steps is stopped
// at the deadline, wherever it is, although the step it is at has had only
// a fraction of it.
func TestPush_ItsStepsShareOneDeadline(t *testing.T) {
	const budget = 6 * time.Second
	t.Run("the push after a slow read", func(t *testing.T) {
		r := newPushRig(t, gitdirtest.Self())
		base := r.remoteRef("refs/heads/main")
		r.runtimeCommit(t, "work.txt")
		r.h.timeouts.RepoCloneTimeout = budget

		start := time.Now()
		_, _, err := r.pushTo("", "main", func(sub string) {
			if sub == "push" {
				time.Sleep(time.Until(start.Add(budget)))
				// Away, so a push stopped as it starts cannot have gone through.
				_ = os.Rename(r.remote, r.remote+".later")
			}
		})
		_ = os.Rename(r.remote+".later", r.remote)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("push = %v, want it stopped at the deadline", err)
		}
		if got := r.remoteRef("refs/heads/main"); got != base {
			t.Errorf("the remote's main = %s, want it left at %s", got, base)
		}
	})
	t.Run("the second read after a slow completion", func(t *testing.T) {
		r := newPushRig(t, gitdirtest.Self())
		r.workOnAShallowMain(t)
		r.h.timeouts.RepoCloneTimeout, r.h.timeouts.ProcessStopGracePeriod = budget, time.Second

		start, fetches := time.Now(), 0
		_, _, err := r.pushTo("", "work", func(sub string) {
			if sub != "fetch" {
				return
			}
			// The second fetch completes from origin, the third reads.
			if fetches++; fetches == 2 {
				r.slowPacks(t, "sleep 4; cat")
				time.Sleep(time.Until(start.Add(budget / 2)))
			}
		})

		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "read branch work: gitdir: transfer did not complete") {
			t.Errorf("push = %v, want its second read stopped at the deadline", err)
		}
	})
}

// TestPush_AtTheDeadlineItsGitIsStopped: a remote that never answers is
// left at the deadline: the push fails, and its git process is gone, which
// the server sees as its connection closed.
func TestPush_AtTheDeadlineItsGitIsStopped(t *testing.T) {
	r := newPushRig(t, gitdirtest.Self())
	r.runtimeCommit(t, "work.txt")
	gone := make(chan struct{}, 8)
	silent := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		<-req.Context().Done()
		gone <- struct{}{}
	}))
	t.Cleanup(func() {
		silent.CloseClientConnections()
		silent.Close()
	})
	r.l.Git(t, r.wt, "remote", "add", "silent", silent.URL+"/widgets.git")
	r.h.timeouts.RepoCloneTimeout, r.h.timeouts.ProcessStopGracePeriod = 2*time.Second, time.Second

	_, _, err := r.pushTo("silent", "main", nil)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("push = %v, want it stopped at the deadline", err)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Errorf("git still holds its connection to the remote after the push returned")
	}
}
