//go:build linux

package piproc

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
)

// becomeSubreaper makes this process a child subreaper: every orphan among
// its descendants is reparented to it.
func becomeSubreaper() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

// protectFromOOM makes the kernel's OOM killer never pick this process,
// so a pi that runs out of memory dies alone and its reaper still sweeps.
// It must run after pi is forked: a fork copies the score. Lowering it
// takes privilege; an unprivileged run says so.
func protectFromOOM() error {
	return os.WriteFile("/proc/self/oom_score_adj", []byte("-1000"), 0)
}

// piSysProcAttr starts pi in a process group of its own, under cred, with
// SIGKILL as its parent-death signal: if the reaper itself is killed, pi
// goes with it rather than running unswept. Go sets the death signal after
// the credential change, which would otherwise clear it.
func piSysProcAttr(cred *syscall.Credential) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Credential: cred, Pdeathsig: syscall.SIGKILL}
}

// waitForPi waits for pi to exit and returns its status. It first observes
// the exit without reaping (waitid with WNOWAIT), calls onExit, and only
// then reaps pi, so pi's pid cannot be reused while anything may still
// signal its group. While pi runs, every other child that exits, an
// orphan reparented here, is reaped by its own pid, never pi's, every
// reapInterval (platform.Timeouts.PiZombieReapInterval).
func waitForPi(pid int, reapInterval time.Duration, onExit func()) (syscall.WaitStatus, error) {
	exited := make(chan error, 1)
	// The observer blocks until pi exits; this function returns only after
	// it has sent, so the Wait below never blocks.
	var observer errgroup.Group
	defer func() { _ = observer.Wait() }()
	observer.Go(func() error {
		var info unix.Siginfo
		var err error
		for {
			err = unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
			if !errors.Is(err, unix.EINTR) {
				break
			}
		}
		exited <- err
		return nil
	})
	ticker := time.NewTicker(reapInterval)
	defer ticker.Stop()
	for {
		select {
		case err := <-exited:
			onExit()
			if err != nil {
				return 0, err
			}
			var ws syscall.WaitStatus
			for {
				_, err = syscall.Wait4(pid, &ws, 0, nil)
				if !errors.Is(err, syscall.EINTR) {
					return ws, err
				}
			}
		case <-ticker.C:
			for _, child := range directChildren() {
				if child.pid != pid && child.state == 'Z' {
					var ws syscall.WaitStatus
					_, _ = syscall.Wait4(child.pid, &ws, syscall.WNOHANG, nil)
				}
			}
		}
	}
}

// sweepChildren kills every direct child of this process, reaps them, and
// repeats, since a killed child's own children are reparented here, until
// none is left or bound has passed, pausing pause between rounds that
// reaped nothing, for a killed child to die (platform.Timeouts'
// PiLeftoverSweepTimeout and PiSweepPause). It never signals a process
// group or a uid. It returns how many distinct processes it killed and
// how many live children were still there at the bound.
func sweepChildren(bound, pause time.Duration) (killed, left int) {
	deadline := time.Now().Add(bound)
	seen := map[int]bool{}
	for {
		reapAll()
		children := directChildren()
		if len(children) == 0 {
			return len(seen), 0
		}
		live := 0
		for _, c := range children {
			// A child whose /proc stat reads 'Z' is not always dead: a
			// process whose main thread exited while other threads run
			// reads 'Z' and cannot be reaped until its last thread exits.
			// SIGKILL to it ends every thread (a true zombie ignores it),
			// and only a child with a live thread counts as killed.
			if c.state == 'Z' && !hasLiveThread(c.pid) {
				continue
			}
			live++
			_ = syscall.Kill(c.pid, syscall.SIGKILL)
			seen[c.pid] = true
		}
		if time.Now().After(deadline) {
			return len(seen), live
		}
		if !reapAll() {
			time.Sleep(pause)
		}
	}
}

// reapAll reaps every child already waitable, reporting whether it reaped
// any.
func reapAll() bool {
	reaped := false
	for {
		var ws syscall.WaitStatus
		wpid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil || wpid <= 0 {
			return reaped
		}
		reaped = true
	}
}

// hasLiveThread reports whether any thread of pid is not a zombie, from
// /proc/<pid>/task/<tid>/stat.
func hasLiveThread(pid int) bool {
	dir := "/proc/" + strconv.Itoa(pid) + "/task"
	tasks, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, task := range tasks {
		raw, err := os.ReadFile(dir + "/" + task.Name() + "/stat")
		if err != nil {
			continue
		}
		if state, ok := statState(string(raw)); ok && state != 'Z' {
			return true
		}
	}
	return false
}

// statState is the state field of a /proc stat line: pid (comm) state
// ...; comm may hold spaces and parentheses, so the field comes past its
// last ')'.
func statState(stat string) (byte, bool) {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, false
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) == 0 || fields[0] == "" {
		return 0, false
	}
	return fields[0][0], true
}

// child is one direct child of this process, as /proc reports it.
type child struct {
	pid   int
	state byte
}

// directChildren lists this process's children from /proc/<pid>/stat,
// every process whose parent is this one, zombies included.
func directChildren() []child {
	self := os.Getpid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var children []child
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: comm may hold spaces and parentheses,
		// so the fields after it start past its last ')'.
		stat := string(raw)
		end := strings.LastIndexByte(stat, ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(stat[end+1:])
		if len(fields) < 2 {
			continue
		}
		if ppid, err := strconv.Atoi(fields[1]); err == nil && ppid == self && fields[0] != "" {
			children = append(children, child{pid: pid, state: fields[0][0]})
		}
	}
	return children
}
