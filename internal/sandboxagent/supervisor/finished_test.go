package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// longGrace is a grace no stop below waits out: one that did would take far
// longer than atOnce.
const (
	longGrace = 60 * time.Second
	atOnce    = 15 * time.Second
)

// countSignals counts the signals proc's group is sent from now on.
func countSignals(proc *Process) *atomic.Int32 {
	var sent atomic.Int32
	proc.kill = func(pid int, sig syscall.Signal) error {
		sent.Add(1)
		return syscall.Kill(pid, sig)
	}
	return &sent
}

func waitExit(t *testing.T, proc *Process) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), atOnce)
	defer cancel()
	if _, err := proc.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// stopAtOnce fails unless stop, given longGrace, returns with its last
// member.
func stopAtOnce(ctx context.Context, t *testing.T, stop func(context.Context, time.Duration) error) {
	t.Helper()
	start := time.Now()
	if err := stop(ctx, longGrace); err != nil {
		t.Errorf("stop: %v", err)
	}
	if took := time.Since(start); took > atOnce {
		t.Errorf("the stop took %s, want it to end with its last member, not with its grace", took)
	}
}

// TestSupervisor_ForgetsAFinishedProcess: a process that exits and leaves
// nothing behind is forgotten as it is reaped. Stopping it, or everything,
// returns at once and signals nothing, so a group given its number since is
// never signalled.
func TestSupervisor_ForgetsAFinishedProcess(t *testing.T) {
	t.Parallel()
	sup := New()
	proc := spawnShell(t, sup, "exit 0")
	waitExit(t, proc)
	if n := len(sup.processes); n != 0 {
		t.Errorf("%d processes tracked, want the finished one forgotten", n)
	}
	sent := countSignals(proc)
	stopAtOnce(context.Background(), t, proc.Stop)
	stopAtOnce(context.Background(), t, sup.StopAll)
	if n := sent.Load(); n != 0 {
		t.Errorf("%d signals sent to a group that is gone", n)
	}
}

// TestSupervisor_ForgetsOnlyTheFinishedProcess: one that still runs when
// another finishes stays tracked, and StopAll stops it.
func TestSupervisor_ForgetsOnlyTheFinishedProcess(t *testing.T) {
	t.Parallel()
	sup := New()
	running := spawnShell(t, sup, "exec sleep 30")
	waitExit(t, spawnShell(t, sup, "exit 0"))
	stopAtOnce(context.Background(), t, sup.StopAll)
	if _, exited := running.Exited(); !exited {
		t.Error("StopAll left the process that still ran")
	}
}

// TestStop_SignalsNothingOnceTheLeaderLeftAnEmptyGroup: a leader that ends
// on SIGTERM and leaves nothing gets no SIGKILL after it.
func TestStop_SignalsNothingOnceTheLeaderLeftAnEmptyGroup(t *testing.T) {
	t.Parallel()
	proc := spawnShell(t, New(), "exec sleep 30")
	sent := countSignals(proc)
	stopAtOnce(context.Background(), t, proc.Stop)
	if n := sent.Load(); n != 1 {
		t.Errorf("%d signals sent, want SIGTERM alone", n)
	}
}

// TestStop_EndsWithTheMembersLeft: a descendant its leader left running is
// still tracked. It gets SIGTERM and the time to end its work, and the stop
// returns once it has, not when the grace is over.
func TestStop_EndsWithTheMembersLeft(t *testing.T) {
	t.Parallel()
	sup := New()
	dir := t.TempDir()
	ready, cleaned := filepath.Join(dir, "ready"), filepath.Join(dir, "cleaned")
	proc := spawnShell(t, sup, fmt.Sprintf(
		`sh -c 'trap "sleep 0.3; echo done > %s; exit 0" TERM; echo $$ > %s; %s' & exit 0`, cleaned, ready, waitForSignal))
	waitForChildPID(t, ready)
	waitExit(t, proc)

	stopAtOnce(context.Background(), t, sup.StopAll)
	if _, err := os.Stat(cleaned); err != nil {
		t.Errorf("the descendant did not end its work before the stop returned: %v", err)
	}
}

// TestStop_KillsAMemberLeftThatIgnoresTERM: one that ignores SIGTERM is
// killed after the whole grace, or as soon as the context is done.
func TestStop_KillsAMemberLeftThatIgnoresTERM(t *testing.T) {
	t.Parallel()
	const grace = 500 * time.Millisecond
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for name, stop := range map[string]func(*testing.T, *Process){
		"after the grace": func(t *testing.T, proc *Process) {
			start := time.Now()
			if err := proc.Stop(context.Background(), grace); err != nil {
				t.Errorf("Stop: %v", err)
			}
			if took := time.Since(start); took < grace || took > atOnce {
				t.Errorf("Stop took %s, want its grace of %s and little more", took, grace)
			}
		},
		"with the context": func(t *testing.T, proc *Process) { stopAtOnce(done, t, proc.Stop) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pidFile := filepath.Join(t.TempDir(), "pid")
			proc := spawnShell(t, New(), fmt.Sprintf(`sh -c 'trap "" TERM; echo $$ > %s; %s' & exit 0`, pidFile, waitForSignal))
			stubborn := waitForChildPID(t, pidFile)
			waitExit(t, proc)
			stop(t, proc)
			if !waitGone(stubborn) {
				t.Errorf("the descendant %d still runs after Stop", stubborn)
			}
		})
	}
}
