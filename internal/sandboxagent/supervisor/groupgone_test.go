package supervisor

import (
	"fmt"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// TestGroupGone: a kill(2) on a process group that holds no process
// left to stop -- no process at all, or, on macOS, only members that
// exited and wait to be reaped -- means the group is stopped; any other
// failure is still one, EPERM on Linux included, where it means a member
// this process may not signal is still there.
func TestGroupGone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		goos string
		err  error
		want bool
	}{
		{name: "no such process", goos: "linux", err: syscall.ESRCH, want: true},
		{name: "no such process on macOS", goos: "darwin", err: syscall.ESRCH, want: true},
		{name: "not permitted on macOS", goos: "darwin", err: syscall.EPERM, want: true},
		{name: "wrapped, on macOS", goos: "darwin", err: fmt.Errorf("kill: %w", syscall.EPERM), want: true},
		{name: "not permitted on Linux", goos: "linux", err: syscall.EPERM, want: false},
		{name: "an invalid signal", goos: "darwin", err: syscall.EINVAL, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := groupGone(tc.goos, tc.err); got != tc.want {
				t.Errorf("groupGone(%q, %v) = %v, want %v", tc.goos, tc.err, got, tc.want)
			}
		})
	}
}

// TestSignalGroup_AGroupWhoseOnlyMemberExitedIsStopped: signalling a group
// whose leader has exited but is not yet reaped is no error. On macOS that
// kill(2) fails with EPERM (StopAll once failed with "operation not
// permitted" under a parallel run this way); on Linux it succeeds. A
// leader still running when the signal goes out makes the call succeed
// too, so a slow machine weakens this test, never fails it.
func TestSignalGroup_AGroupWhoseOnlyMemberExitedIsStopped(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	time.Sleep(200 * time.Millisecond) // the shell exits at once; nothing reaps it yet

	if err := (&Process{pgid: cmd.Process.Pid, kill: syscall.Kill}).signalGroup(syscall.SIGTERM); err != nil {
		t.Errorf("signalGroup on a group whose only member exited = %v, want nil: the group is stopped", err)
	}
}

// TestSupervisor_Observe: an observer sees every Spec Spawn is handed,
// one whose process never starts included, and nothing once removed.
func TestSupervisor_Observe(t *testing.T) {
	t.Parallel()

	sup := New()
	var seen []string
	sup.Observe(func(spec Spec) { seen = append(seen, spec.Path) })
	if _, err := sup.Spawn(Spec{Path: "/bin/sh", Args: []string{"-c", "exit 0"}}); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if _, err := sup.Spawn(Spec{Path: "/nonexistent/narvi-test-binary-xyz"}); err == nil {
		t.Fatalf("Spawn of a missing binary succeeded")
	}
	sup.Observe(nil)
	if _, err := sup.Spawn(Spec{Path: "/bin/sh", Args: []string{"-c", "exit 0"}}); err != nil {
		t.Fatalf("Spawn: %v", err)
	}

	want := []string{"/bin/sh", "/nonexistent/narvi-test-binary-xyz"}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Errorf("observed %v, want %v", seen, want)
	}
}
