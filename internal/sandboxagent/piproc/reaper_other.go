//go:build !linux

package piproc

import (
	"errors"
	"runtime"
	"syscall"
	"time"
)

// errNoSubreaper is why a reaper off Linux is no subreaper.
var errNoSubreaper = errors.New("PR_SET_CHILD_SUBREAPER exists only on Linux, not " + runtime.GOOS)

// becomeSubreaper fails: only Linux has child subreapers, so pi's
// leftovers are not swept here.
func becomeSubreaper() error { return errNoSubreaper }

// protectFromOOM does nothing off Linux.
func protectFromOOM() error { return errNoSubreaper }

// piSysProcAttr starts pi in a process group of its own, under cred.
func piSysProcAttr(cred *syscall.Credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Credential: cred}
}

// waitForPi reaps pi and calls onExit. Off Linux the reaper is a
// development convenience: between the reap and onExit, pi's pid could in
// principle be reused before the signal side stops.
func waitForPi(pid int, _ time.Duration, onExit func()) (syscall.WaitStatus, error) {
	var ws syscall.WaitStatus
	for {
		_, err := syscall.Wait4(pid, &ws, 0, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		onExit()
		return ws, err
	}
}

// sweepChildren never runs off Linux, where the reaper is no subreaper.
func sweepChildren(_, _ time.Duration) (killed, left int) { return 0, 0 }
