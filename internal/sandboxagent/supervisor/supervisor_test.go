package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// spawnShell spawns `/bin/sh -c script` under sup, failing the test
// immediately on a Spawn error. /bin/sh is always present on both macOS
// and Linux CI runners.
func spawnShell(t *testing.T, sup *Supervisor, script string) *Process {
	t.Helper()

	proc, err := sup.Spawn(Spec{Path: "/bin/sh", Args: []string{"-c", script}})
	if err != nil {
		t.Fatalf("Spawn() error = %v", err)
	}
	return proc
}

// spawnTrapped spawns a shell that runs setup, which ends by setting its
// TERM trap, then loops until a signal ends it. It returns only once the
// shell has written a file after setup, so the trap is in place: a SIGTERM
// that arrives earlier kills the shell at once, and Stop returns without
// ever meeting the leader the test describes.
func spawnTrapped(t *testing.T, sup *Supervisor, setup string) *Process {
	t.Helper()

	readyFile := filepath.Join(t.TempDir(), "ready")
	proc := spawnShell(t, sup, fmt.Sprintf(`%s; echo $$ > '%s'; while true; do :; done`, setup, readyFile))
	waitForChildPID(t, readyFile)
	return proc
}

// processAlive reports whether pid currently identifies a live process,
// using the POSIX convention of signal 0 (no actual signal sent, only
// existence/permission checked).
func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// waitGone reports whether pid, a descendant Stop has signaled, is gone
// within 5s. It polls because Stop waits for the leader alone: when Stop
// returns, a killed descendant can still be a zombie that init, its parent
// now, has yet to reap, and signal 0 succeeds on a zombie. A descendant
// the signal never reached outlives the 5s, so the assertion stays as
// strong.
func waitGone(pid int) bool {
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

func TestSpawn_NaturalExit(t *testing.T) {
	t.Parallel()

	sup := New()
	proc := spawnShell(t, sup, "exit 7")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	result, err := proc.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait() error = %v", err)
	}
	if result.Err != nil {
		t.Errorf("result.Err = %v, want nil", result.Err)
	}
	if result.ExitCode != 7 {
		t.Errorf("ExitCode = %d, want 7", result.ExitCode)
	}
}

func TestSpawn_NonexistentPath(t *testing.T) {
	t.Parallel()

	sup := New()
	_, err := sup.Spawn(Spec{Path: "/nonexistent/narvi-test-binary-xyz"})
	if err == nil {
		t.Fatal("Spawn() error = nil, want an error for a nonexistent/non-executable path")
	}
}

// TestSupervisor_SpawnCount proves SpawnCount counts every Spawn call, one
// whose process never started included, and nothing else -- stopping the
// processes leaves it as it was. A test asserting that a code path spawned
// nothing (cmd/sandbox-agent's push rejection test) relies on both halves:
// a count that missed a call would let a spawn through unseen.
func TestSupervisor_SpawnCount(t *testing.T) {
	t.Parallel()

	const (
		starts = "/bin/sh"
		fails  = "/nonexistent/narvi-test-binary-xyz"
	)

	tests := []struct {
		name  string
		paths []string
		want  int
	}{
		{name: "nothing spawned", paths: nil, want: 0},
		{name: "one process that starts", paths: []string{starts}, want: 1},
		{name: "one spawn that fails to start", paths: []string{fails}, want: 1},
		{name: "starts and failures together", paths: []string{starts, fails, starts}, want: 3},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sup := New()
			for _, path := range tc.paths {
				_, _ = sup.Spawn(Spec{Path: path, Args: []string{"-c", "exit 0"}})
			}
			if got := sup.SpawnCount(); got != tc.want {
				t.Errorf("SpawnCount() after spawning %v = %d, want %d", tc.paths, got, tc.want)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := sup.StopAll(ctx, time.Second); err != nil {
				t.Fatalf("StopAll() error = %v", err)
			}
			if got := sup.SpawnCount(); got != tc.want {
				t.Errorf("SpawnCount() after StopAll = %d, want %d unchanged", got, tc.want)
			}
		})
	}
}

func TestWait_ContextDeadlineExceeded(t *testing.T) {
	t.Parallel()

	sup := New()
	proc := spawnShell(t, sup, `trap "exit 0" TERM; while true; do :; done`)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = proc.Stop(ctx, time.Second)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := proc.Wait(ctx)
	if err == nil {
		t.Fatal("Wait() error = nil, want context.DeadlineExceeded for a still-running process")
	}
}

func TestStop_Graceful(t *testing.T) {
	t.Parallel()

	sup := New()
	proc := spawnTrapped(t, sup, `trap "exit 0" TERM`)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const grace = 5 * time.Second // generous; the process should exit long before this elapses

	start := time.Now()
	if err := proc.Stop(ctx, grace); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	elapsed := time.Since(start)

	// Well under the grace period proves the SIGTERM was handled directly
	// and Stop() never needed to escalate to SIGKILL.
	if elapsed >= grace/2 {
		t.Errorf("Stop() took %v, want well under grace period %v (no SIGKILL escalation expected)", elapsed, grace)
	}
	// Exit code 0 is the trap's own: a shell the signal killed has none.
	if result, exited := proc.Exited(); !exited || result.ExitCode != 0 {
		t.Errorf("Exited() = (%+v, %v), want exit code 0 from the TERM trap", result, exited)
	}
}

func TestStop_ForcefulEscalation(t *testing.T) {
	t.Parallel()

	sup := New()
	proc := spawnTrapped(t, sup, `trap '' TERM`)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const shortGrace = 200 * time.Millisecond // _test.go is exempt from notimeliteral

	start := time.Now()
	if err := proc.Stop(ctx, shortGrace); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	elapsed := time.Since(start)

	// The leader ignores SIGTERM, so Stop() returning at all, and not
	// before the grace period ends, proves the SIGKILL escalation fired and
	// unblocked it; the upper bound is a generous sanity check, well above
	// the actual OS signal delivery latency.
	if elapsed < shortGrace {
		t.Errorf("Stop() took %v, under the grace period %v: the leader died from SIGTERM, not from the escalation", elapsed, shortGrace)
	}
	if elapsed >= 5*time.Second {
		t.Errorf("Stop() took %v, want well under 5s", elapsed)
	}
}

// TestStop_ProcessGroupKill is the single most important test in this
// Step: it proves killpg-style group signaling actually reaches a
// grandchild process the supervised script itself backgrounds, not just
// the direct child -- the concrete bug class group-based signaling exists
// to prevent (an orphaned process left behind after Stop()).
func TestStop_ProcessGroupKill(t *testing.T) {
	t.Parallel()

	sup := New()
	childPidFile := filepath.Join(t.TempDir(), "childpid")

	// The parent shell backgrounds a `sleep`, records its pid, then
	// ignores SIGTERM itself (only then: a child inherits an ignored
	// signal) and busy-loops -- so it survives the initial
	// SIGTERM and requires SIGKILL escalation, while its backgrounded
	// child does NOT ignore SIGTERM (default disposition) and dies
	// straight from the group signal, proving the signal reaches the
	// grandchild independently of whatever the direct child does with
	// its own signal handling.
	proc := spawnTrapped(t, sup, fmt.Sprintf(`sleep 30 & echo $! > '%s'; trap '' TERM`, childPidFile))

	childPID := waitForChildPID(t, childPidFile)
	if !processAlive(childPID) {
		t.Fatalf("child pid %d not alive before Stop()", childPID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const grace = 2 * time.Second // _test.go is exempt from notimeliteral

	start := time.Now()
	if err := proc.Stop(ctx, grace); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if elapsed := time.Since(start); elapsed < grace {
		t.Errorf("Stop() took %v, under the grace period %v: the leader died from SIGTERM, not from the escalation", elapsed, grace)
	}

	if !waitGone(childPID) {
		t.Errorf("child pid %d still alive after Stop() -- process-group signal did not reach it, orphan left behind", childPID)
	}
}

// TestStop_ProcessGroupKill_AfterLeaderAlreadyExited proves Stop() still
// signals the process group even when the tracked leader has already
// exited (and been reaped) before Stop is ever called -- the exact bug an
// adversarial review caught and reproduced: a leader that backgrounds a
// descendant and then exits immediately on its own used to leave that
// descendant permanently orphaned, because Stop() returned early ("already
// exited, nothing to do") without ever signaling the group at all. POSIX
// guarantees a process group's ID is not reused for an unrelated process
// while any member remains alive, so signaling -pgid here is always safe
// even though the original leader pid it equals is long gone.
func TestStop_ProcessGroupKill_AfterLeaderAlreadyExited(t *testing.T) {
	t.Parallel()

	sup := New()
	childPidFile := filepath.Join(t.TempDir(), "childpid")

	// The parent backgrounds a `sleep`, records its pid, then exits
	// immediately itself -- unlike TestStop_ProcessGroupKill, the LEADER
	// is gone (and reaped by the background goroutine) long before Stop()
	// is ever called below.
	script := fmt.Sprintf(`sleep 30 & echo $! > '%s'; exit 0`, childPidFile)
	proc := spawnShell(t, sup, script)

	childPID := waitForChildPID(t, childPidFile)
	if !processAlive(childPID) {
		t.Fatalf("child pid %d not alive before leader exit", childPID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Wait for the LEADER itself to be reaped, so doneCh is confirmed
	// already closed before Stop() is called at all -- reproducing the
	// exact ordering the bug depended on.
	if _, err := proc.Wait(ctx); err != nil {
		t.Fatalf("Wait() error = %v", err)
	}

	if err := proc.Stop(ctx, 2*time.Second); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}

	if !waitGone(childPID) {
		t.Errorf("child pid %d still alive after Stop() on an already-exited leader -- orphan left behind", childPID)
	}
}

// TestStop_ProcessGroupKill_LeaderExitsDuringGrace is the regression test
// for the identical hole TestStop_ProcessGroupKill_AfterLeaderAlreadyExited
// covers for the OTHER ordering: this one exercises a COOPERATIVE leader
// (exits promptly on the initial SIGTERM) that has backgrounded a STUBBORN
// descendant (ignores SIGTERM) into the same process group before doing
// so. The leader's own doneCh therefore closes well before grace elapses,
// taking Stop's `case <-p.doneCh:` branch. An earlier version of that
// branch returned immediately there, without ever sweeping the group with
// SIGKILL -- silently orphaning the stubborn descendant forever, since
// nothing else in Stop would ever signal it again. Re-introducing that
// early `return nil` must make this test fail.
//
// The descendant writes its OWN pid file, from inside itself, AFTER its
// own `trap` statement has already run (via its own $$) -- not the leader
// capturing `$!` right after backgrounding it -- so that the file's mere
// existence is proof the TERM-ignoring trap is already installed, exactly
// TestStopProcessGroup_KillsCooperativeAndStubbornDescendants's own
// precedent in cmd/sandbox-agent/processgroup_test.go.
func TestStop_ProcessGroupKill_LeaderExitsDuringGrace(t *testing.T) {
	t.Parallel()

	sup := New()
	stubbornPIDFile := filepath.Join(t.TempDir(), "stubbornpid")

	// sleep 0.05 instead of a tight `while true; do :; done` busy-loop:
	// keeps this test's own CPU footprint low without weakening what it
	// proves -- SIGKILL is unblockable and kills the descendant regardless
	// of what its loop body does between iterations, and the shell's TERM
	// trap (or lack thereof) is checked between commands either way.
	script := fmt.Sprintf(
		`sh -c 'trap "" TERM; echo $$ > %s; while true; do sleep 0.05; done' &
trap "exit 0" TERM
while true; do sleep 0.05; done`,
		stubbornPIDFile,
	)
	proc := spawnShell(t, sup, script)

	stubbornPID := waitForChildPID(t, stubbornPIDFile)
	if !processAlive(stubbornPID) {
		t.Fatalf("stubborn descendant pid %d not alive before Stop()", stubbornPID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Grace is generous and NOT raced against: the point isn't proving
	// Stop() is fast, it's proving the descendant is dead once Stop()
	// returns, regardless of which select branch got there.
	start := time.Now()
	if err := proc.Stop(ctx, 2*time.Second); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	t.Logf("Stop() took %v", time.Since(start))

	// This is the path where Stop() returns soonest after the SIGKILL: it
	// sends it as soon as the leader has exited. Without that sweep the
	// descendant is never signaled again, and outlives waitGone.
	if !waitGone(stubbornPID) {
		t.Errorf("stubborn descendant pid %d still alive after Stop() -- leader's own exit short-circuited the SIGKILL sweep, orphan left behind", stubbornPID)
	}
}

// waitForChildPID polls childPidFile until it contains a non-empty pid,
// failing the test if it never appears.
func waitForChildPID(t *testing.T, childPidFile string) int {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(childPidFile)
		if err == nil {
			trimmed := strings.TrimSpace(string(raw))
			if trimmed != "" {
				pid, convErr := strconv.Atoi(trimmed)
				if convErr == nil {
					return pid
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("child pid file %s never populated", childPidFile)
	return 0
}

// TestProcess_Exited covers both of Exited's outcomes: false (with a zero
// ExitResult) while the process is still running, and true (with the
// correct ExitResult) once it has exited and been reaped -- proving Exited
// itself never blocks either way.
func TestProcess_Exited(t *testing.T) {
	t.Parallel()

	sup := New()
	proc := spawnShell(t, sup, `trap "exit 0" TERM; while true; do :; done`)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = proc.Stop(ctx, time.Second)
	})

	result, exited := proc.Exited()
	if exited {
		t.Fatalf("Exited() = (%v, true), want (_, false) for a still-running process", result)
	}
	if result != (ExitResult{}) {
		t.Errorf("Exited() result = %+v, want zero ExitResult while not yet exited", result)
	}

	exitedProc := spawnShell(t, sup, "exit 9")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := exitedProc.Wait(ctx); err != nil {
		t.Fatalf("Wait() error = %v", err)
	}

	result, exited = exitedProc.Exited()
	if !exited {
		t.Fatal("Exited() = (_, false), want (_, true) for an already-exited process")
	}
	if result.ExitCode != 9 {
		t.Errorf("Exited() ExitCode = %d, want 9", result.ExitCode)
	}
}

func TestSupervisor_StopAll(t *testing.T) {
	t.Parallel()

	sup := New()

	cooperativeA := spawnTrapped(t, sup, `trap "exit 0" TERM`)
	cooperativeB := spawnTrapped(t, sup, `trap "exit 0" TERM`)
	stubborn := spawnTrapped(t, sup, `trap '' TERM`)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const shortGrace = 300 * time.Millisecond // _test.go is exempt from notimeliteral

	start := time.Now()
	if err := sup.StopAll(ctx, shortGrace); err != nil {
		t.Fatalf("StopAll() error = %v", err)
	}
	elapsed := time.Since(start)

	if elapsed < shortGrace {
		t.Errorf("StopAll() took %v, under the grace period %v: the stubborn process died from SIGTERM, not from the escalation", elapsed, shortGrace)
	}
	if elapsed >= 5*time.Second {
		t.Errorf("StopAll() took %v, want bounded well under 5s", elapsed)
	}

	procs := map[string]*Process{
		"cooperativeA": cooperativeA,
		"cooperativeB": cooperativeB,
		"stubborn":     stubborn,
	}
	for name, proc := range procs {
		if processAlive(proc.pgid) {
			t.Errorf("%s (pgid %d) still alive after StopAll()", name, proc.pgid)
		}
	}
}

// TestUnconditionalReaping proves a process that exits naturally is
// reaped by the background goroutine launched at Spawn time, WITHOUT
// anyone ever calling Wait or Stop on it in the meantime.
//
// It polls Exited until it reports the exit. Exited never reaps and never
// blocks: it only reads whether the reap goroutine has already collected
// the exit. Nothing else touches the process before the poll ends, so only
// that goroutine can make it true. Wait must then hand back the result the
// reap already recorded.
//
// Both deadlines only detect a hang. The poll ends as soon as the reap
// lands, however long a loaded runner takes to start the shell or to
// schedule the reap goroutine under -race, and Wait has nothing left to
// wait for. A reap that only a Wait call sets off never makes the poll
// true, and fails here.
//
// An earlier form of this test slept 200 ms, then required Wait to return
// in under 50 ms inside a 100 ms context. That bounded the shell's start-up
// and the reap goroutine's scheduling by wall-clock, and a loaded machine
// broke it with the code correct ("Wait() error = context deadline
// exceeded, want the already-reaped result"). It did not even catch a reap
// deferred to the first Wait call: that Wait reaps a process that has
// already exited within its 50 ms.
func TestUnconditionalReaping(t *testing.T) {
	t.Parallel()

	const hangDeadline = 30 * time.Second

	sup := New()
	proc := spawnShell(t, sup, "exit 3")

	deadline := time.Now().Add(hangDeadline)
	var reaped ExitResult
	for {
		result, exited := proc.Exited()
		if exited {
			reaped = result
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Exited() still reports (_, false) %v after spawning `exit 3`, want the background goroutine to have reaped it with no Wait or Stop call", hangDeadline)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if reaped != (ExitResult{ExitCode: 3}) {
		t.Errorf("Exited() result = %+v, want the reaped exit {ExitCode:3 Err:<nil>}", reaped)
	}

	ctx, cancel := context.WithTimeout(context.Background(), hangDeadline)
	defer cancel()
	result, err := proc.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait() error = %v, want the already-reaped result", err)
	}
	if result != reaped {
		t.Errorf("Wait() result = %+v, want the result the reap recorded, %+v", result, reaped)
	}
}

// TestProcess_Pid: Pid is the spawned process's own pid, the one it reads
// for itself.
func TestProcess_Pid(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	sup := New()
	proc := spawnShell(t, sup, "echo $$ > "+pidFile)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := proc.Wait(ctx); err != nil {
		t.Fatalf("Wait() error = %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); got != strconv.Itoa(proc.Pid()) {
		t.Errorf("Pid() = %d, the process read its own pid as %s", proc.Pid(), got)
	}
}
