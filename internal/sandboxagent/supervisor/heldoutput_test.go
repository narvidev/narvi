package supervisor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// heldOutputScript is a perl program that starts a descendant in a
// session of its own, out of the process group's reach, which keeps
// stderr open for 30s and writes its pid to the file named by its first
// argument. With leaderStays, the process itself then runs sleep 30;
// without, it exits at once.
func heldOutputScript(leaderStays bool) string {
	leader := `exit 0`
	if leaderStays {
		leader = `exec "sleep", "30"`
	}
	return `use POSIX; my $pidfile = shift; if (fork) { ` + leader + ` } POSIX::setsid(); ` +
		`open(my $f, ">", $pidfile) or die; print $f "$$\n"; close $f; ` +
		`open(STDOUT, ">", "/dev/null"); sleep 30;`
}

// killHeldOutputDescendant kills, when the test ends, the descendant whose
// pid heldOutputScript wrote to pidFile.
func killHeldOutputDescendant(t *testing.T, pidFile string) {
	t.Helper()
	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			data, err := os.ReadFile(pidFile)
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && convErr == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Errorf("the descendant never wrote %s; it may still run", pidFile)
	})
}

func requirePerl(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("perl is not on PATH")
	}
}

// TestSpawn_OutputWaitIsBoundedUnderACredential: a process run under a
// Credential, which runs another uid's code, is reaped within its
// WaitDelay of its exit even when a descendant outside its group holds its
// stderr, the default being platform's ProcessOutputWaitDelay; the result
// carries exec.ErrWaitDelay. A process with neither keeps today's
// unbounded wait.
func TestSpawn_OutputWaitIsBoundedUnderACredential(t *testing.T) {
	requirePerl(t)
	self := &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true}
	tests := []struct {
		name       string
		credential *syscall.Credential
		waitDelay  time.Duration
		// bounded is false when the wait must still be running at the
		// deadline.
		bounded bool
		within  time.Duration
	}{
		{name: "its own WaitDelay", credential: self, waitDelay: 300 * time.Millisecond, bounded: true, within: 3 * time.Second},
		{name: "the default", credential: self, bounded: true, within: credentialedWaitDelay + 3*time.Second},
		{name: "no credential, no WaitDelay", bounded: false, within: credentialedWaitDelay + 3*time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "descendant.pid")
			killHeldOutputDescendant(t, pidFile)
			var stderr bytes.Buffer
			proc, err := New().Spawn(Spec{
				Path:       "perl",
				Args:       []string{"-e", heldOutputScript(false), pidFile},
				Stderr:     &stderr,
				Credential: tt.credential,
				WaitDelay:  tt.waitDelay,
			})
			if err != nil {
				t.Fatalf("Spawn: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), tt.within)
			defer cancel()
			start := time.Now()
			result, waitErr := proc.Wait(ctx)
			elapsed := time.Since(start)

			if !tt.bounded {
				if waitErr == nil {
					t.Fatalf("Wait returned %+v after %s, want it still waiting at the deadline", result, elapsed)
				}
				return
			}
			if waitErr != nil {
				t.Fatalf("Wait did not return within %s: %v", tt.within, waitErr)
			}
			if !errors.Is(result.Err, exec.ErrWaitDelay) {
				t.Errorf("result = %+v, want exec.ErrWaitDelay", result)
			}
		})
	}
}

// TestStop_ReturnsWhenADescendantHoldsTheOutput: Stop on a process whose
// descendant, out of the group's reach, holds its stderr returns within
// twice its grace with an error, instead of waiting for the descendant.
func TestStop_ReturnsWhenADescendantHoldsTheOutput(t *testing.T) {
	requirePerl(t)
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	killHeldOutputDescendant(t, pidFile)
	var stderr bytes.Buffer
	proc, err := New().Spawn(Spec{Path: "perl", Args: []string{"-e", heldOutputScript(true), pidFile}, Stderr: &stderr})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, statErr := os.Stat(pidFile); statErr != nil && time.Now().Before(deadline); _, statErr = os.Stat(pidFile) {
		time.Sleep(20 * time.Millisecond)
	}

	const grace = 300 * time.Millisecond
	start := time.Now()
	stopErr := proc.Stop(context.Background(), grace)
	elapsed := time.Since(start)

	if stopErr == nil {
		t.Errorf("Stop = nil, want an error naming the unreaped group")
	}
	if limit := 2*grace + 2*time.Second; elapsed > limit {
		t.Errorf("Stop returned after %s, want under %s", elapsed, limit)
	}
}
