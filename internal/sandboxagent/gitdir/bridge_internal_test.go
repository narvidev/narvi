package gitdir

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// runtimeReceiver is the fetch a publish runs in a fresh runtime
// repository of l, as this process.
func runtimeReceiver(t *testing.T, l gitdirtest.Layout) supervisor.Spec {
	t.Helper()
	workTree := filepath.Join(l.Workspace, "repo")
	l.Git(t, l.Root, "init", "-q", "-b", "main", workTree)
	rt := Runtime{Credential: gitdirtest.Self().Credential(), Home: l.Home, WorkspaceDir: l.Workspace}
	spec, err := RuntimeSide(rt, workTree).runtimeReceiverSpec([]string{"+refs/remotes/origin/*:refs/remotes/origin/*"})
	if err != nil {
		t.Fatalf("runtimeReceiverSpec: %v", err)
	}
	return spec
}

// TestTransfer_StopsBothProcessesOnTimeout: a sender that never answers
// leaves the receiver waiting; at the deadline both are stopped and
// Transfer returns, rather than hanging the boot step it serves.
func TestTransfer_StopsBothProcessesOnTimeout(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	pidFile := filepath.Join(l.Root, "sender.pid")
	sender := supervisor.Spec{Path: "/bin/sh", Args: []string{"-c", `echo $$ > "$0"; exec sleep 60`, pidFile}}
	receiver := runtimeReceiver(t, l)

	const timeout, grace = 500 * time.Millisecond, 500 * time.Millisecond
	start := time.Now()
	err := transfer(context.Background(), supervisor.New(), sender, receiver, timeout, grace)
	elapsed := time.Since(start)

	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("transfer = %v, want a deadline error", err)
	}
	if limit := timeout + 2*grace + 5*time.Second; elapsed > limit {
		t.Errorf("transfer returned after %s, want under %s", elapsed, limit)
	}
	data, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("read sender pid: %v", readErr)
	}
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if convErr != nil {
		t.Fatalf("sender pid %q: %v", data, convErr)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the sender (pid %d) still runs after transfer returned (kill 0: %v)", pid, err)
	}
}

// TestTransfer_FailsWithoutTheFdTransport pins the trap the measurement
// named: the bridge's transport is git's fd helper, which an
// https-only GIT_ALLOW_PROTOCOL refuses, so githarden.EnvBridge must name
// it on the receiving end.
func TestTransfer_FailsWithoutTheFdTransport(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	store := githarden.Store{GitDir: filepath.Join(l.GitDirRoot, "repo")}
	if _, err := EnsureStore(context.Background(), supervisor.New(), store, "https://example.invalid/narvi/repo.git", 30*time.Second, time.Second); err != nil {
		t.Fatalf("EnsureStore: %v", err)
	}
	sender, err := StoreSide(store).senderSpec()
	if err != nil {
		t.Fatalf("senderSpec: %v", err)
	}
	receiver := runtimeReceiver(t, l)
	receiver.Env = append(receiver.Env, "GIT_ALLOW_PROTOCOL="+githarden.AllowedProtocol)

	err = transfer(context.Background(), supervisor.New(), sender, receiver, 30*time.Second, time.Second)

	if err == nil || !strings.Contains(err.Error(), "transport 'fd' not allowed") {
		t.Fatalf("transfer with GIT_ALLOW_PROTOCOL=%s = %v, want git's refusal of the fd transport", githarden.AllowedProtocol, err)
	}
}
