package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"syscall"
	"time"

	"github.com/narvidev/narvi/internal/platform"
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
	// gone is whether the group held no process when the leader was reaped.
	// Such a process is stopped: it is neither waited for nor signalled
	// again, whoever its number is given to. Written before doneCh closes.
	gone bool
	// kill is syscall.Kill; a test counts signals through it.
	kill func(pid int, sig syscall.Signal) error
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

// groupPollInterval is how often Stop looks whether the members a leader
// left behind are gone.
var groupPollInterval = platform.DefaultTimeouts().ProcessGroupPollInterval

// Stop is graceful-then-forceful and bounded. A process whose group was
// empty when it was reaped is stopped already: Stop returns at once and
// signals nothing. Otherwise it signals the whole process group, even when
// the tracked leader has already exited: a leader that backgrounds a
// descendant before exiting on its own leaves that descendant as a live
// member of the SAME process group, and POSIX guarantees a process group's
// ID is never reused for an unrelated process while any member of it
// remains alive (SUSv4's kill()/setpgid() rationale). So for as long as one
// does, -pgid targets only this group's own members, whether or not the
// original leader is one of them anymore. An earlier version of this method
// returned immediately without signaling at all once the leader had exited,
// which silently orphaned any descendant the leader had backgrounded --
// exactly the bug process-group signaling exists to prevent.
//
// If the leader is still running: signals SIGTERM to the group, then
// waits up to grace (or until ctx is done, or until the leader itself
// exits, whichever comes first). Unless the leader left its group empty, it
// then escalates to SIGKILL on the whole group and waits, up to grace
// again, for the background reap goroutine to observe the leader's own
// exit. SIGKILL cannot be caught or ignored, but the reap also waits for
// the output the process's writers copy, and a descendant in a session of
// its own, out of the group's reach, can hold it open: that wait is bounded
// only by the spawn's WaitDelay (Spec.WaitDelay), and a process spawned
// with none could otherwise hold Stop for as long as the descendant lives.
// Past the second grace Stop returns an error naming the group; the reap
// goes on in the background.
//
// The sweep runs even when the leader exits before grace elapses: doneCh
// is closed by a single reap of the leader alone, and carries no
// information about descendants the leader backgrounded into the same
// process group before exiting. A well-behaved leader has already stopped
// them itself by the time it exits, in which case the group is empty and no
// signal is sent; but if the leader exits -- gracefully, by crash, or by
// dying to the initial SIGTERM itself -- while one of those descendants is
// still ignoring SIGTERM, only this sweep terminates it. An earlier version
// of this branch returned immediately without the sweep as soon as doneCh
// fired, which silently orphaned any descendant the leader had backgrounded
// -- exactly the bug process-group signaling exists to prevent.
//
// If the leader has ALREADY exited (doneCh already closed): there is no
// further doneCh-style event to wait on for a surviving descendant --
// Process only tracks the leader itself, and has no visibility into pids
// it never spawned directly. Stop still sends SIGTERM, then asks the kernel
// every groupPollInterval whether the group still exists: it returns once a
// well-behaved descendant has cleaned up and gone, and sends SIGKILL after
// grace -- a best-effort cleanup with no way to confirm a descendant is
// actually gone afterward. A descendant that has exited but that nobody
// reaps still counts on Linux, and waits out the grace: where the agent is
// pid 1, as in its image, that is every orphan. And a group that empties
// only after its leader's reap may have lost its number to another by the
// time StopAll signals it; that can only happen as the agent shuts down.
func (p *Process) Stop(ctx context.Context, grace time.Duration) error {
	_, leaderAlreadyExited := p.Exited()
	if leaderAlreadyExited && p.gone {
		return nil
	}

	if err := p.signalGroup(syscall.SIGTERM); err != nil {
		return err
	}

	timer := time.NewTimer(grace)
	defer timer.Stop()

	if leaderAlreadyExited {
		if p.waitGroupGone(ctx, timer.C) {
			return nil
		}
		return p.signalGroup(syscall.SIGKILL)
	}

	select {
	case <-p.doneCh:
		// The leader exiting does not mean the whole group is gone -- see
		// the doc comment above: fall through to the sweep below exactly
		// like the other two cases, unless the reap found it empty.
		if p.gone {
			return nil
		}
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
	_ = p.signalGroup(syscall.SIGKILL)

	reaped := time.NewTimer(grace)
	defer reaped.Stop()
	select {
	case <-p.doneCh:
		return nil
	case <-reaped.C:
		return fmt.Errorf("supervisor: process group %d killed but not reaped within %s: a process outside the group still holds its output", p.pgid, grace)
	}
}

// signalGroup sends sig to the entire process group (POSIX killpg
// semantics: the negative of the leader's pid). A group with no process
// left to signal is stopped, not an error (groupGone); any other failure is
// returned as-is.
func (p *Process) signalGroup(sig syscall.Signal) error {
	if err := p.kill(-p.pgid, sig); err != nil && !groupGone(runtime.GOOS, err) {
		return err
	}
	return nil
}

// groupIsGone reports whether the group holds no process left to stop. It
// signals nothing.
func (p *Process) groupIsGone() bool {
	return groupGone(runtime.GOOS, syscall.Kill(-p.pgid, 0))
}

// waitGroupGone waits until the group is gone, and reports false if ctx is
// done or expired fires first.
func (p *Process) waitGroupGone(ctx context.Context, expired <-chan time.Time) bool {
	poll := time.NewTicker(groupPollInterval)
	defer poll.Stop()
	for !p.groupIsGone() {
		select {
		case <-poll.C:
		case <-ctx.Done():
			return false
		case <-expired:
			return false
		}
	}
	return true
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
