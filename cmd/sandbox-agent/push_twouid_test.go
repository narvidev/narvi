package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/sandboxagent/gitclone"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

// The TestTwoUID_ and TestPlantedSymlink_ tests in this file need two uids
// (gitdirtest.Require): sandbox-agent is root and the runtime another uid,
// so a write can be told apart by who made it (technical plan §30.5). CI
// runs them as root (make test-two-uids); elsewhere they skip.

// outsideDir is a directory of root's the runtime can read but not write,
// outside its tree: a plant's target there lets a command of the runtime's
// that reads through the plant get as far as the write.
func (r pushRig) outsideDir(t *testing.T, name string) string {
	t.Helper()
	return r.l.Dir(t, "outside-"+name)
}

// linkTo replaces whatever is at path with a symlink to target.
func linkTo(t *testing.T, path, target string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatalf("remove %s: %v", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("symlink %s: %v", path, err)
	}
}

// moveToOutside moves the directory at path to a new directory of root's
// under outside, readable by the runtime, and links path to it.
func moveToOutside(t *testing.T, path, outside string) string {
	t.Helper()
	target := filepath.Join(outside, filepath.Base(path))
	if err := os.Rename(path, target); err != nil {
		t.Fatalf("move %s: %v", path, err)
	}
	gitdirtest.Chown(t, target, gitdirtest.Self())
	linkTo(t, path, target)
	return target
}

// fileOutside writes a file of root's under outside holding content and
// links path to it.
func fileOutside(t *testing.T, path, outside, content string) string {
	t.Helper()
	target := filepath.Join(outside, "file")
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", target, err)
	}
	linkTo(t, path, target)
	return target
}

// readFile is what the file at path holds.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// plant is one symlink the runtime puts under its own .git, aimed at a
// target of root's it cannot write.
type plant struct {
	name string
	// put makes the symlink in gitDir aimed at a target under outside, and
	// returns the target.
	put func(t *testing.T, gitDir, outside string) string
}

var (
	plantRefsRemotes = plant{"refs/remotes", func(t *testing.T, gitDir, outside string) string {
		return moveToOutside(t, filepath.Join(gitDir, "refs", "remotes"), outside)
	}}
	plantLogs = plant{"logs", func(t *testing.T, gitDir, outside string) string {
		return moveToOutside(t, filepath.Join(gitDir, "logs"), outside)
	}}
	plantReflog = plant{"a tracking ref's reflog", func(t *testing.T, gitDir, outside string) string {
		return fileOutside(t, filepath.Join(gitDir, "logs", "refs", "remotes", "origin", "main"), outside, "root's own\n")
	}}
	plantObjects = plant{"objects", func(t *testing.T, gitDir, outside string) string {
		return moveToOutside(t, filepath.Join(gitDir, "objects"), outside)
	}}
	plantPackedRefs = plant{"packed-refs", func(t *testing.T, gitDir, outside string) string {
		return fileOutside(t, filepath.Join(gitDir, "packed-refs"), outside, readFile(t, filepath.Join(gitDir, "packed-refs")))
	}}
	plantIndex = plant{"index", func(t *testing.T, gitDir, outside string) string {
		return fileOutside(t, filepath.Join(gitDir, "index"), outside, readFile(t, filepath.Join(gitDir, "index")))
	}}
	plantInfo = plant{"info", func(t *testing.T, gitDir, outside string) string {
		if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o755); err != nil {
			t.Fatalf("mkdir info: %v", err)
		}
		return moveToOutside(t, filepath.Join(gitDir, "info"), outside)
	}}
)

// TestPlantedSymlink_PushWritesNothingOutside: whatever the runtime planted
// under its .git, a push writes nothing through it. The control runs the
// push as root through the shared git-dir (gitdirtest.Layout.SharedShape),
// the way pushes used to run: it writes the target of a planted
// refs/remotes, logs or reflog, moving its tracking ref, and of no other
// entry, which the control records too. The runtime's branch reaches the
// remote either way: a plant costs the runtime its own tracking ref at
// most.
func TestPlantedSymlink_PushWritesNothingOutside(t *testing.T) {
	id := gitdirtest.Require(t)
	tests := []struct {
		plant         plant
		controlWrites bool
	}{
		{plantRefsRemotes, true},
		{plantLogs, true},
		{plantReflog, true},
		{plantObjects, false},
		{plantPackedRefs, false},
		{plantIndex, false},
		{plantInfo, false},
	}
	for _, tc := range tests {
		t.Run(tc.plant.name, func(t *testing.T) {
			r := newPushRig(t, id)
			// The first push leaves refs/remotes/origin/main a loose ref,
			// and its reflog, for a plant to stand in for.
			r.runtimeCommit(t, "one.txt")
			if _, _, err := r.push("main"); err != nil {
				t.Fatalf("the push before the plant: %v", err)
			}
			tip := r.runtimeCommit(t, "two.txt")

			control := filepath.Join(r.l.Workspace, "control")
			r.l.Git(t, r.l.Root, "clone", "-q", "--no-local", r.wt, control)
			controlRemote := filepath.Join(r.l.Root, "control.git")
			r.l.Git(t, r.l.Root, "clone", "-q", "--bare", r.remote, controlRemote)
			// The clone's origin/main is the tip it was cloned at; one
			// commit back, the control's push has a tracking ref to move.
			r.l.Git(t, control, "update-ref", "refs/remotes/origin/main", tip+"~1")
			agentDir := filepath.Join(r.l.GitDirRoot, "control-shared")
			target := tc.plant.put(t, filepath.Join(control, ".git"), r.outsideDir(t, "control"))
			r.l.SharedShape(t, control, agentDir)
			r.l.Git(t, r.l.Root, "--git-dir="+agentDir, "config", "remote.origin.url", controlRemote)
			r.l.Git(t, r.l.Root, "--git-dir="+agentDir, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
			before := gitdirtest.Snapshot(t, target)
			if out, err := r.l.SharedGit(control, agentDir, "push", "-q", "--", "origin", "main"); err != nil {
				t.Logf("control push: %v (%s)", err, out)
			}
			if wrote := !maps.Equal(before, gitdirtest.Snapshot(t, target)); wrote != tc.controlWrites {
				t.Fatalf("control: root's push through the shared git-dir wrote the target = %v, want %v: the plant is not what this case claims on this git", wrote, tc.controlWrites)
			}

			target = tc.plant.put(t, filepath.Join(r.wt, ".git"), r.outsideDir(t, "runtime"))
			gitdirtest.Chown(t, r.wt, r.id)
			before = gitdirtest.Snapshot(t, target)

			_, _, err := r.push("main")

			if err != nil {
				t.Errorf("push = %v, want the runtime's branch pushed", err)
			}
			if got := r.remoteRef("refs/heads/main"); got != tip {
				t.Errorf("the remote's main = %q, want %s", got, tip)
			}
			if after := gitdirtest.Snapshot(t, target); !maps.Equal(before, after) {
				t.Errorf("the push wrote the plant's target: %v -> %v", before, after)
			}
			if owned := gitdirtest.RootOwned(t, r.wt); len(owned) != 0 {
				t.Errorf("root owns %v under the runtime's tree after the push", owned)
			}
		})
	}
}

// TestTwoUID_APushLeavesTheRuntimesTreeItsOwn: after a push to origin the
// runtime's tree holds the moved tracking ref, and root owns nothing in it.
func TestTwoUID_APushLeavesTheRuntimesTreeItsOwn(t *testing.T) {
	r := newPushRig(t, gitdirtest.Require(t))
	tip := r.runtimeCommit(t, "work.txt")

	sha, _, err := r.push("main")

	if err != nil || sha != tip {
		t.Fatalf("push = %q, %v, want %s", sha, err, tip)
	}
	if got := r.l.Git(t, r.wt, "rev-parse", "refs/remotes/origin/main"); got != tip {
		t.Errorf("the runtime's origin/main = %s, want the pushed %s", got, tip)
	}
	if owned := gitdirtest.RootOwned(t, r.wt); len(owned) != 0 {
		t.Errorf("root owns %v under the runtime's tree after the push", owned)
	}
}

// TestPlantedSymlink_RootOnlyObject_NeverPushed: the runtime commits a tree
// naming a blob it cannot read, held by a repository of root's its
// objects/info/alternates names. The control, root's push through the
// shared git-dir, sends that blob to the remote; a push reads the branch as
// the runtime, which cannot, so it fails and the remote gets neither.
func TestPlantedSymlink_RootOnlyObject_NeverPushed(t *testing.T) {
	r := newPushRig(t, gitdirtest.Require(t))
	base := r.remoteRef("refs/heads/main")
	rootOnly := filepath.Join(r.l.Outside, "root-only.git")
	r.l.Git(t, r.l.Root, "init", "-q", "--bare", rootOnly)
	content := filepath.Join(r.l.Outside, "content")
	if err := os.WriteFile(content, []byte("root's own\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", content, err)
	}
	blob := r.l.Git(t, rootOnly, "hash-object", "-w", content)
	commitNaming := func(workTree string) {
		t.Helper()
		alternates := filepath.Join(workTree, ".git", "objects", "info", "alternates")
		if err := os.WriteFile(alternates, []byte(filepath.Join(rootOnly, "objects")+"\n"), 0o644); err != nil {
			t.Fatalf("write alternates: %v", err)
		}
		r.l.Git(t, workTree, "update-index", "--add", "--cacheinfo", "100644,"+blob+",named.txt")
		commit := r.l.Git(t, workTree, "commit-tree", r.l.Git(t, workTree, "write-tree"), "-p", "HEAD", "-m", "names a blob of root's")
		r.l.Git(t, workTree, "update-ref", "refs/heads/main", commit)
	}

	control := filepath.Join(r.l.Workspace, "control")
	r.l.Git(t, r.l.Root, "clone", "-q", "--no-local", r.wt, control)
	controlRemote := filepath.Join(r.l.Root, "control.git")
	r.l.Git(t, r.l.Root, "clone", "-q", "--bare", r.remote, controlRemote)
	commitNaming(control)
	agentDir := filepath.Join(r.l.GitDirRoot, "control-shared")
	r.l.SharedShape(t, control, agentDir)
	if out, err := r.l.SharedGit(control, agentDir, "push", "-q", "--", controlRemote, "main"); err != nil {
		t.Fatalf("control push: %v (%s)", err, out)
	}
	if _, err := r.l.TryGit(controlRemote, "cat-file", "-e", blob); err != nil {
		t.Fatalf("control: root's push through the shared git-dir did not send the blob (%v), so this test proves nothing", err)
	}

	commitNaming(r.wt)
	gitdirtest.Chown(t, r.wt, r.id)

	_, _, err := r.push("main")

	if err == nil {
		t.Errorf("the push of a branch naming an object the runtime cannot read succeeded")
	}
	for name, repository := range map[string]string{"remote": r.remote, "private repository": r.h.layout.Store("widgets").GitDir} {
		if _, err := r.l.TryGit(repository, "cat-file", "-e", blob); err == nil {
			t.Errorf("the %s holds the blob only root can read", name)
		}
	}
	if got := r.remoteRef("refs/heads/main"); got != base {
		t.Errorf("the remote's main = %s, want it left at %s", got, base)
	}
}

// TestPlantedSymlink_ReviewReproduction_WritesNothingOutside keeps the
// three plants the exposure was first reproduced with -- an index aimed at
// a path that does not exist, objects at an outside directory, logs/HEAD
// at an existing file -- and runs every operation sandbox-agent has on a
// live repository over each: a warm boot, the checkout command and a push.
// The control, one git command as root through the shared git-dir, writes
// the target.
func TestPlantedSymlink_ReviewReproduction_WritesNothingOutside(t *testing.T) {
	id := gitdirtest.Require(t)
	const pullRef = "refs/pull/1/head"
	tests := []struct {
		plant plant
		// control writes the plant's target; origin is a repository
		// holding a commit the tree lacks.
		control func(origin string) []string
	}{
		{plant{"index at a path that does not exist", func(t *testing.T, gitDir, outside string) string {
			linkTo(t, filepath.Join(gitDir, "index"), filepath.Join(outside, "index"))
			return outside
		}}, func(string) []string { return []string{"reset", "-q"} }},
		{plantObjects, func(origin string) []string {
			return []string{"fetch", "-q", origin, "+" + pullRef + ":refs/narvi/pull-head"}
		}},
		{plant{"logs/HEAD at an existing file", func(t *testing.T, gitDir, outside string) string {
			return fileOutside(t, filepath.Join(gitDir, "logs", "HEAD"), outside, "root's own\n")
		}}, func(string) []string { return []string{"checkout", "-q", "-b", "control"} }},
	}
	for _, tc := range tests {
		t.Run(tc.plant.name, func(t *testing.T) {
			r := newPushRig(t, id)
			ahead := filepath.Join(r.l.Root, "ahead")
			r.l.Git(t, r.l.Root, "clone", "-q", r.remote, ahead)
			r.commitIn(t, ahead, "ahead.txt")
			r.l.Git(t, ahead, "push", "-q", r.remote, "main:"+pullRef)
			r.runtimeCommit(t, "work.txt")

			control := filepath.Join(r.l.Workspace, "control")
			r.l.Git(t, r.l.Root, "clone", "-q", "--no-local", r.wt, control)
			target := tc.plant.put(t, filepath.Join(control, ".git"), r.outsideDir(t, "control"))
			agentDir := filepath.Join(r.l.GitDirRoot, "control-shared")
			r.l.SharedShape(t, control, agentDir)
			before := gitdirtest.Snapshot(t, target)
			if out, err := r.l.SharedGit(control, agentDir, tc.control(r.remote)...); err != nil {
				t.Logf("control: %v (%s)", err, out)
			}
			if maps.Equal(before, gitdirtest.Snapshot(t, target)) {
				t.Fatalf("control: root's git %v through the shared git-dir did not write the target, so this plant proves nothing", tc.control(r.remote))
			}

			target = tc.plant.put(t, filepath.Join(r.wt, ".git"), r.outsideDir(t, "runtime"))
			gitdirtest.Chown(t, r.wt, r.id)
			before = gitdirtest.Snapshot(t, target)
			rt := gitRuntimeFor(r.h.cfg, r.h.cred)
			timeouts := r.h.timeouts
			operations := []struct {
				name string
				run  func() error
			}{
				{"a push", func() error { _, _, err := r.push("main"); return err }},
				{"the checkout command", func() error {
					return gitclone.CheckoutPullRef(context.Background(), r.h.sup, r.h.layout, rt, r.repo(), pullRef, "", nil,
						timeouts.GitFetchStepTimeout, timeouts.GitSyncStepTimeout, timeouts.ProcessStopGracePeriod).Err
				}},
				{"a warm boot", func() error {
					_, err := gitclone.SyncAll(context.Background(), r.h.sup, r.h.layout, rt, []sessionconfig.SessionConfigReposElem{r.repo()}, nil, "two-uid",
						timeouts.RepoCloneTimeout, timeouts.GitFetchStepTimeout, timeouts.GitSyncStepTimeout, timeouts.ProcessStopGracePeriod,
						func(string, string, string) {}, func(string, float64, bool) {}, func(string, float64, bool) {})
					return err
				}},
			}
			for _, op := range operations {
				t.Logf("%s over the plant: %v", op.name, op.run())
				if after := gitdirtest.Snapshot(t, target); !maps.Equal(before, after) {
					t.Errorf("%s wrote the plant's target: %v -> %v", op.name, before, after)
				}
				if owned := gitdirtest.RootOwned(t, r.wt); len(owned) != 0 {
					t.Errorf("root owns %v under the runtime's tree after %s", owned, op.name)
				}
			}
		})
	}
}
