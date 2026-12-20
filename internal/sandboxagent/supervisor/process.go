package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"syscall"
	"time"
)

// ExitResult is the outcome of a supervised process's natural exit.
// ExitCode is meaningful only when Err is nil; Err is non-nil only when
// the process could not even be waited on (a rare, genuine failure of the
// wait syscall itself, not a non-zero exit).
type ExitResult struct {
	ExitCode int
	Err      error
}

// Process is one supervised OS process, running as the leader of its own
// process group (see doc.go's "Mechanics"). Every Process is reaped
// automatically by a background goroutine launched at Spawn time --
// callers never need to call Wait for reaping to happen; Wait/Stop merely
// observe or hasten the outcome.
type Process struct {
	pgid   int
	doneCh chan struct{} // closed exactly once, after result is written
	result ExitResult
}

// Wait blocks until the process has exited (reaped by the background
// goroutine) or ctx is done, whichever comes first.
func (p *Process) Wait(ctx context.Context) (ExitResult, error) {
	select {
	case <-p.doneCh:
		return p.result, nil
	case <-ctx.Done():
		return ExitResult{}, ctx.Err()
	}
}

// Pid is the process's own pid, which is also its process group's id. A
// test reads /proc/<pid> with it; nothing signals by it but Stop.
func (p *Process) Pid() int {
	return p.pgid
}

// Exited reports whether the process has already exited (reaped by the
// background goroutine), returning its ExitResult if so. Unlike Wait, it
// NEVER blocks -- a single non-blocking channel check.
func (p *Process) Exited() (ExitResult, bool) {
	select {
	case <-p.doneCh:
		return p.result, true
	default:
		return ExitResult{}, false
	}
}

// Stop is graceful-then-forceful and bounded. It ALWAYS signals the whole
// process group -- even when the tracked leader has already exited -- a
// leader that backgrounds a descendant before exiting on its own leaves
// that descendant as a live member of the SAME process group, and POSIX
// guarantees a process group's ID is never reused for an unrelated
// process while any member of it remains alive (SUSv4's kill()/setpgid()
// rationale). So -pgid always still safely targets only this group's own
// members, whether or not the original leader is one of them anymore --
// there is never a risk of hitting a coincidentally-recycled, unrelated
// process. An earlier version of this method returned immediately without
// signaling at all once the leader had exited, which silently orphaned
// any descendant the leader had backgrounded -- exactly the bug
// process-group signaling exists to prevent.
//
// If the leader is still running: signals SIGTERM to the group, then
// waits up to grace (or until ctx is done, or until the leader itself
// exits, whichever comes first). It then UNCONDITIONALLY escalates to
// SIGKILL on the whole group and waits, up to grace again, for the
// background reap goroutine to observe the leader's own exit. SIGKILL
// cannot be caught or ignored, but the reap also waits for the output the
// process's writers copy, and a descendant in a session of its own, out of
// the group's reach, can hold it open: that wait is bounded only by the
// spawn's WaitDelay (Spec.WaitDelay), and a process spawned with none could
// otherwise hold Stop for as long as the descendant lives. Past the second
// grace Stop returns an error naming the group; the reap goes on in the
// background.
//
// The sweep runs even when the leader exits before grace elapses: doneCh
// is closed by a single reap of the leader alone, and carries no
// information about descendants the leader backgrounded into the same
// process group before exiting. A well-behaved leader has already stopped
// them itself by the time it exits, in which case the group is empty and
// this sweep is a harmless ESRCH no-op (see signalGroup); but if the
// leader exits -- gracefully, by crash, or by dying to the initial SIGTERM
// itself -- while one of those descendants is still ignoring SIGTERM, only
// this unconditional sweep terminates it. An earlier version of this
// branch returned immediately without the sweep as soon as doneCh fired,
// which silently orphaned any descendant the leader had backgrounded --
// exactly the bug process-group signaling exists to prevent.
//
// If the leader has ALREADY exited (doneCh already closed): there is no
// further doneCh-style event to wait on for a surviving descendant --
// Process only tracks the leader itself, and has no visibility into pids
// it never spawned directly. Stop still sends SIGTERM, waits up to grace
// for a well-behaved descendant to clean up on its own, then sends
// SIGKILL -- a best-effort cleanup with no way to confirm a descendant is
// actually gone afterward.
func (p *Process) Stop(ctx context.Context, grace time.Duration) error {
	leaderAlreadyExited := false
	select {
	case <-p.doneCh:
		leaderAlreadyExited = true
	default:
	}

	if err := signalGroup(p.pgid, syscall.SIGTERM); err != nil {
		return err
	}

	timer := time.NewTimer(grace)
	defer timer.Stop()

	if leaderAlreadyExited {
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		return signalGroup(p.pgid, syscall.SIGKILL)
	}

	select {
	case <-p.doneCh:
		// The leader exiting does not mean the whole group is gone -- see
		// the doc comment above. Deliberately no early return: fall
		// through to the unconditional sweep below exactly like the other
		// two cases.
	case <-ctx.Done():
		// Fall through to the forceful escalation below: a bounded
		// shutdown must not wait out the rest of grace once its own
		// outer deadline has already passed.
	case <-timer.C:
		// grace elapsed with no sign the process exited -- escalate.
	}

	// Any error from the SIGKILL syscall itself (besides ESRCH, already
	// treated as benign inside signalGroup) is intentionally not
	// propagated: whether or not the signal actually delivered, the
	// background reap goroutine launched at Spawn time will still observe
	// the process's eventual exit and close doneCh. The wait for it is
	// bounded all the same: see this method's doc comment.
	_ = signalGroup(p.pgid, syscall.SIGKILL)

	reaped := time.NewTimer(grace)
	defer reaped.Stop()
	select {
	case <-p.doneCh:
		return nil
	case <-reaped.C:
		return fmt.Errorf("supervisor: process group %d killed but not reaped within %s: a process outside the group still holds its output", p.pgid, grace)
	}
}

// signalGroup sends sig to the entire process group led by pgid (POSIX
// killpg semantics: the negative of the leader's pid). A group with no
// process left to signal is stopped, not an error (groupGone); any other
// failure is returned as-is.
func signalGroup(pgid int, sig syscall.Signal) error {
	if err := syscall.Kill(-pgid, sig); err != nil && !groupGone(runtime.GOOS, err) {
		return err
	}
	return nil
}

// groupGone reports whether err, from kill(2) on a process group on goos,
// means the group holds no process left to stop: ESRCH, no process at
// all, and, on macOS only, EPERM, which is how macOS answers for a group
// whose only members have exited and wait to be reaped (measured: about
// half of 2000 such signals, sent while the leader was a zombie, failed
// with EPERM; none once it was reaped, which fails with ESRCH). Linux
// signals a zombie without error, and answers EPERM only for a group
// that still has a member this process may not signal, which stays an
// error there.
func groupGone(goos string, err error) bool {
	return errors.Is(err, syscall.ESRCH) || (goos == "darwin" && errors.Is(err, syscall.EPERM))
}

// exitResultFromWaitErr converts the error cmd.Wait() returned (nil on a
// clean exit(0), *exec.ExitError on any other exit code, something else
// entirely if the process could not even be waited on) into an ExitResult.
func exitResultFromWaitErr(err error) ExitResult {
	if err == nil {
		return ExitResult{ExitCode: 0}
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return ExitResult{ExitCode: exitErr.ExitCode()}
	}

	return ExitResult{Err: err}
}
