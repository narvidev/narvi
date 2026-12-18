package gitdir_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir"
	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// heldStderrCommand writes, under l.Root, an executable the runtime's git
// configuration can name: it starts a descendant in a session of its own,
// which keeps the stderr git handed it open for 30s and writes its pid to
// a pid file, and exits at once with no output. The descendant is killed
// when the test ends. assertStarted fails the test unless the descendant
// did start: a command git never ran proves nothing.
func heldStderrCommand(t *testing.T, l gitdirtest.Layout, name string) (path string, assertStarted func()) {
	t.Helper()
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("perl is not on PATH")
	}
	pidFile := filepath.Join(l.Root, name+".pid")
	script := "#!/bin/sh\nexec perl -MPOSIX -e '" +
		`if (fork) { exit 0 } POSIX::setsid(); open(my $f, ">", $ARGV[0]) or die; print $f "$$\n"; close $f; open(STDOUT, ">", "/dev/null"); open(STDIN, "<", "/dev/null"); sleep 30;` +
		"' " + pidFile + "\n"
	path = filepath.Join(l.Root, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && convErr == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return path, func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(pidFile); err == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("git never ran %s, so this test proves nothing", path)
	}
}

// The grace lies above the supervisor's bound on a credentialed process's
// output (platform.Timeouts.ProcessOutputWaitDelay, 2s), as Validate
// requires of the production values.
const (
	heldTimeout = 5 * time.Second
	heldGrace   = 4 * time.Second
)

// TestRuntimeRun_ReturnsWhileADescendantHoldsStderr: the runtime's
// configuration runs inside a runtime-uid command (here core.fsmonitor),
// and can leave a descendant out of the command's process group holding
// its stderr. Run still returns within its timeout plus its grace, rather
// than for as long as the descendant lives.
func TestRuntimeRun_ReturnsWhileADescendantHoldsStderr(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	workTree := newWorkTree(t, l, "repo")
	command, assertStarted := heldStderrCommand(t, l, "fsmonitor")
	l.Git(t, workTree, "config", "core.fsmonitor", command)

	var stdout, stderr bytes.Buffer
	start := time.Now()
	_, err := runtimeFor(l, gitdirtest.Self()).Run(context.Background(), supervisor.New(),
		gitdir.LocalGit{WorkTree: workTree, Args: []string{"status", "--porcelain"}, Stdout: &stdout, Stderr: &stderr}, heldTimeout, heldGrace)
	elapsed := time.Since(start)

	t.Logf("Run: %v after %s", err, elapsed)
	assertStarted()
	if limit := heldTimeout + heldGrace; elapsed > limit {
		t.Errorf("Run returned after %s, want under its timeout plus grace (%s)", elapsed, limit)
	}
}

// TestTransfer_ReturnsWhileARuntimeDescendantHoldsStderr: the runtime's
// configuration runs inside the publish's receiving fetch (here
// core.alternateRefsCommand, for an alternate of its own), and can leave a
// descendant holding that fetch's stderr. Transfer still returns within
// its timeout plus its grace.
func TestTransfer_ReturnsWhileARuntimeDescendantHoldsStderr(t *testing.T) {
	r := newBridgeRig(t, gitdirtest.Self())
	alternate := newWorkTree(t, r.l, "alternate")
	alternates := filepath.Join(r.workTree, ".git", "objects", "info", "alternates")
	if err := os.WriteFile(alternates, []byte(filepath.Join(alternate, ".git", "objects")+"\n"), 0o644); err != nil {
		t.Fatalf("write alternates: %v", err)
	}
	command, assertStarted := heldStderrCommand(t, r.l, "alternate-refs")
	r.l.Git(t, r.workTree, "config", "core.alternateRefsCommand", command)

	start := time.Now()
	err := gitdir.Transfer(context.Background(), supervisor.New(), gitdir.StoreSide(r.store), gitdir.RuntimeSide(r.rt, r.workTree),
		[]string{"+refs/remotes/origin/*:refs/remotes/origin/*"}, heldTimeout, heldGrace)
	elapsed := time.Since(start)

	t.Logf("Transfer: %v after %s", err, elapsed)
	assertStarted()
	if limit := heldTimeout + heldGrace; elapsed > limit {
		t.Errorf("Transfer returned after %s, want under its timeout plus grace (%s)", elapsed, limit)
	}
}
