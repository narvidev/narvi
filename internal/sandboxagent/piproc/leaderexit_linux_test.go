//go:build linux

package piproc

import (
	"os"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
)

// leaderExitEnv makes this test binary, started with it, play a process
// whose main thread exits while another thread keeps running (Linux): its
// /proc stat then reads 'Z' although it is alive, and it cannot be reaped
// until its last thread exits.
const leaderExitEnv = "NARVI_PI_TEST_LEADER_EXIT"

func init() {
	if os.Getenv(leaderExitEnv) == "1" {
		// The main goroutine stays on the main thread, the thread-group
		// leader, which runLeaderExitIfRequested then ends alone.
		runtime.LockOSThread()
	}
}

// runLeaderExitIfRequested, called first in TestMain, ends the main thread
// alone (SYS_exit, not exit_group) once another thread keeps the process
// alive, and never returns.
func runLeaderExitIfRequested() {
	if os.Getenv(leaderExitEnv) != "1" {
		return
	}
	var g errgroup.Group
	g.Go(func() error {
		for {
			time.Sleep(time.Hour)
		}
	})
	time.Sleep(50 * time.Millisecond)
	_, _, _ = syscall.RawSyscall(syscall.SYS_EXIT, 0, 0, 0)
}
