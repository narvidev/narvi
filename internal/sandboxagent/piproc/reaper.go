package piproc

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
)

// Every pi process starts under a reaper of its own (technical plan
// §45.3, docs/DECISIONS.md): this binary again, re-executed with reaperArg as
// its first argument, which RunReaperIfRequested answers. The reaper runs
// as the sandbox agent's user (root in the image), with exactly pi's
// environment, so no SESSION_CONFIG and no bearer:
//
//   - It makes itself a child subreaper (PR_SET_CHILD_SUBREAPER), so every
//     process pi starts that outlives its parent is reparented to it,
//     never to the sandbox agent or to init. Once pi is forked, and only
//     then, it sets its own oom_score_adj to -1000, so the kernel's OOM
//     killer takes pi or one of its commands, never the reaper: a fork
//     copies oom_score_adj, so pi, forked first, keeps the score it
//     inherited, and so does everything pi starts.
//   - It starts pi in a process group of its own under the runtime's
//     credential, with SIGKILL as pi's parent-death signal, and reaps
//     every child it is handed while pi runs.
//   - On SIGTERM it forwards SIGTERM to pi's process group, starting pi's
//     orderly shutdown, and SIGKILLs the group after the stop grace.
//   - Once pi's exit is seen it sweeps: it kills its direct children,
//     reaps them, and repeats until none is left or the sweep bound has
//     passed. It never kills by uid or by process group: the runtime's uid
//     is shared with every sibling pi's commands. A child it has not
//     reaped keeps its pid, so no pid it lists can be reused before it
//     kills it.
//   - It reports on its status pipe (fd 3, which pi never receives) the
//     pid of pi and whether it is a subreaper, then pi's exit and how many
//     leftovers it killed; it writes the same count to stderr in one fixed
//     line, and exits with pi's status, 128 plus the signal for a pi that
//     a signal ended.
//
// Where the kernel refuses PR_SET_CHILD_SUBREAPER (any system but Linux)
// it runs pi plainly and says so: pi's leftovers are then not swept, the
// residual docs/DECISIONS.md records staying open on that substrate.

// reaperArg, as a binary's first argument, makes RunReaperIfRequested run
// the reaper instead of returning.
const reaperArg = "pi-reaper"

// reaperStatusFD is the reaper's status pipe: the first fd after stdin,
// stdout and stderr, handed to it as the supervisor's only extra file.
const reaperStatusFD = 3

// The reaper's exit statuses of its own, for a run that never started pi:
// pi's own statuses are its exit code, or 128 plus a signal.
const (
	reaperExitUsage = 125
	reaperExitStart = 126
)

// reaperAnswered records that this binary's entry point called
// RunReaperIfRequested, so that re-executing it with reaperArg reaches the
// reaper. Spawn refuses to start pi through a binary that never did: a
// test binary of another package would run its whole suite instead.
var reaperAnswered atomic.Bool

// RunReaperIfRequested must be the first thing done by every binary that
// spawns pi: cmd/sandbox-agent's main, and the TestMain of every package
// whose tests spawn it through this package. When args is a reaper's
// command line it runs the reaper and exits the process with pi's status;
// otherwise it returns, having recorded that this binary can run one.
func RunReaperIfRequested(args []string) {
	reaperAnswered.Store(true)
	if len(args) < 2 || args[1] != reaperArg {
		return
	}
	os.Exit(runReaper(args[2:], os.Stderr))
}

// reaperConfig is what a reaper is started with.
type reaperConfig struct {
	// uid and gid are pi's credential; -1 for both runs pi as the
	// reaper's own user, as only a test does.
	uid, gid int
	// grace is how long pi has between SIGTERM and SIGKILL.
	grace time.Duration
	// sweep bounds the sweep of pi's leftovers.
	sweep time.Duration
	// reapInterval is how often the orphans that exit while pi runs are
	// reaped; sweepPause is the pause between sweep rounds that reaped
	// nothing.
	reapInterval, sweepPause time.Duration
	// argv is pi's: the node binary, absolute, then its arguments.
	argv []string
}

// reaperArgs is the reaper's command line after reaperArg.
func reaperArgs(cfg reaperConfig) []string {
	args := []string{
		"--uid", strconv.Itoa(cfg.uid),
		"--gid", strconv.Itoa(cfg.gid),
		"--grace", cfg.grace.String(),
		"--sweep", cfg.sweep.String(),
		"--reap-interval", cfg.reapInterval.String(),
		"--sweep-pause", cfg.sweepPause.String(),
		"--",
	}
	return append(args, cfg.argv...)
}

// parseReaperArgs reads the reaper's command line after reaperArg.
func parseReaperArgs(args []string) (reaperConfig, error) {
	fs := flag.NewFlagSet(reaperArg, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfg := reaperConfig{}
	fs.IntVar(&cfg.uid, "uid", -2, "")
	fs.IntVar(&cfg.gid, "gid", -2, "")
	fs.DurationVar(&cfg.grace, "grace", 0, "")
	fs.DurationVar(&cfg.sweep, "sweep", 0, "")
	fs.DurationVar(&cfg.reapInterval, "reap-interval", 0, "")
	fs.DurationVar(&cfg.sweepPause, "sweep-pause", 0, "")
	if err := fs.Parse(args); err != nil {
		return reaperConfig{}, err
	}
	cfg.argv = fs.Args()
	switch {
	case (cfg.uid == -1) != (cfg.gid == -1), cfg.uid < -1, cfg.gid < -1:
		return reaperConfig{}, fmt.Errorf("uid %d and gid %d must both be ids, or both -1", cfg.uid, cfg.gid)
	case cfg.grace <= 0 || cfg.sweep <= 0 || cfg.reapInterval <= 0 || cfg.sweepPause <= 0:
		return reaperConfig{}, fmt.Errorf("grace %s, sweep %s, reap interval %s and sweep pause %s must be positive", cfg.grace, cfg.sweep, cfg.reapInterval, cfg.sweepPause)
	case len(cfg.argv) == 0 || !strings.HasPrefix(cfg.argv[0], "/"):
		return reaperConfig{}, fmt.Errorf("pi's argv %q does not start with an absolute path", cfg.argv)
	}
	return cfg, nil
}

// credential is pi's credential: nil to run as the reaper's own user;
// setgroups is skipped only when the ids are the reaper's own, which needs
// no privilege, and otherwise clears every supplementary group.
func (c reaperConfig) credential() *syscall.Credential {
	if c.uid == -1 {
		return nil
	}
	return &syscall.Credential{
		Uid:         uint32(c.uid),
		Gid:         uint32(c.gid),
		NoSetGroups: c.uid == os.Geteuid() && c.gid == os.Getegid(),
	}
}

// reaperStartLine and reaperExitLine are the status pipe's two records.
const (
	reaperStartLine = "start"
	reaperExitLine  = "exit"
)

// reaperStderrPrefix starts the one line the reaper writes to stderr.
const reaperStderrPrefix = "narvi-pi-reaper: "

// runReaper is the reaper's whole run. It returns its exit status.
func runReaper(args []string, stderr io.Writer) int {
	cfg, err := parseReaperArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%susage: %v\n", reaperStderrPrefix, err)
		return reaperExitUsage
	}
	// The status pipe is never pi's: Go opens nothing pi inherits, but an
	// fd the reaper itself inherited stays open across exec unless marked.
	syscall.CloseOnExec(reaperStatusFD)
	status := os.NewFile(reaperStatusFD, "status")
	report := func(format string, a ...any) {
		if status != nil {
			_, _ = fmt.Fprintf(status, format+"\n", a...)
		}
	}

	// SIGHUP and SIGINT are caught and dropped, never ignored: an ignored
	// signal stays ignored across exec, and pi must keep its own handlers.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	defer signal.Stop(signals)

	// A subreaper's children do not inherit the setting, so it can be set
	// before pi is forked.
	subreaperErr := becomeSubreaper()

	pid, oomErr, err := startThenProtect(func() (int, error) {
		proc, err := os.StartProcess(cfg.argv[0], cfg.argv, &os.ProcAttr{
			Env:   os.Environ(),
			Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
			Sys:   piSysProcAttr(cfg.credential()),
		})
		if err != nil {
			return 0, err
		}
		return proc.Pid, nil
	}, protectFromOOM)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%scould not start pi: %v\n", reaperStderrPrefix, err)
		report("%s pi=0 subreaper=%s oom=%s", reaperStartLine, outcomeWord(subreaperErr), outcomeWord(oomErr))
		return reaperExitStart
	}
	report("%s pi=%d subreaper=%s oom=%s", reaperStartLine, pid, outcomeWord(subreaperErr), outcomeWord(oomErr))
	if subreaperErr != nil {
		_, _ = fmt.Fprintf(stderr, "%snot a child subreaper (%v): pi's leftovers will not be swept\n", reaperStderrPrefix, subreaperErr)
	}

	// The signal side: SIGTERM forwarded to pi's group, then SIGKILL after
	// the grace. It signals the group only while pi has not exited:
	// waitForPi marks the exit before pi's pid can be reused.
	var (
		mu     sync.Mutex
		exited bool
	)
	signalPi := func(sig syscall.Signal) {
		mu.Lock()
		defer mu.Unlock()
		if !exited {
			_ = syscall.Kill(-pid, sig)
		}
	}
	done := make(chan struct{})
	var group errgroup.Group
	group.Go(func() error {
		var kill <-chan time.Time
		for {
			select {
			case sig := <-signals:
				if sig == syscall.SIGTERM && kill == nil {
					signalPi(syscall.SIGTERM)
					timer := time.NewTimer(cfg.grace)
					defer timer.Stop()
					kill = timer.C
				}
			case <-kill:
				signalPi(syscall.SIGKILL)
				kill = nil
			case <-done:
				return nil
			}
		}
	})

	ws, waitErr := waitForPi(pid, cfg.reapInterval, func() {
		mu.Lock()
		exited = true
		mu.Unlock()
	})
	close(done)
	_ = group.Wait()

	killed, left := 0, 0
	if subreaperErr == nil {
		killed, left = sweepChildren(cfg.sweep, cfg.sweepPause)
	}
	code := exitCode(ws, waitErr)
	report("%s code=%d swept=%d left=%d", reaperExitLine, code, killed, left)
	_, _ = fmt.Fprintf(stderr, "%spi exited with status %d; killed %d leftover process(es), %d left\n", reaperStderrPrefix, code, killed, left)
	return code
}

// errNotStarted is the OOM protection's outcome when pi never started.
var errNotStarted = errors.New("pi did not start")

// startThenProtect starts pi with start, then lowers the reaper's own OOM
// score with protect: after the fork, never before. A fork copies
// oom_score_adj (and the floor a privileged lowering sets), so lowering it
// first would leave pi and every command it runs unkillable by the OOM
// killer, which would then take the sandbox agent instead. When pi does
// not start, protect is not called and the OOM outcome is errNotStarted.
// It returns pi's pid, protect's outcome and start's error.
func startThenProtect(start func() (int, error), protect func() error) (pid int, oomErr, err error) {
	pid, err = start()
	if err != nil {
		return 0, errNotStarted, err
	}
	return pid, protect(), nil
}

// outcomeWord is "ok" for a nil error, "unavailable" otherwise.
func outcomeWord(err error) string {
	if err == nil {
		return "ok"
	}
	return "unavailable"
}

// exitCode is pi's exit status as a shell would report it.
func exitCode(ws syscall.WaitStatus, err error) int {
	switch {
	case err != nil:
		return reaperExitStart
	case ws.Signaled():
		return 128 + int(ws.Signal())
	default:
		return ws.ExitStatus()
	}
}

// reaperReport is what a reaper's status pipe said.
type reaperReport struct {
	// piPid is pi's pid, 0 until the start record.
	piPid int
	// subreaper is false when the reaper is not a child subreaper;
	// oomProtected is true once the reaper lowered its own oom_score_adj.
	subreaper, oomProtected bool
	// started is true once the start record is read.
	started bool
	// exited is true once the exit record is read; code, swept and left
	// are its fields.
	exited            bool
	code, swept, left int
}

// errReaperReport is a status record the reader does not understand.
var errReaperReport = errors.New("piproc: malformed reaper status record")

// parse reads one status record into r.
func (r *reaperReport) parse(line string) error {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return errReaperReport
	}
	values := map[string]string{}
	for _, f := range fields[1:] {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return errReaperReport
		}
		values[k] = v
	}
	atoi := func(k string) int {
		n, _ := strconv.Atoi(values[k])
		return n
	}
	switch fields[0] {
	case reaperStartLine:
		r.started = true
		r.piPid = atoi("pi")
		r.subreaper = values["subreaper"] == "ok"
		r.oomProtected = values["oom"] == "ok"
	case reaperExitLine:
		r.exited = true
		r.code, r.swept, r.left = atoi("code"), atoi("swept"), atoi("left")
	default:
		return errReaperReport
	}
	return nil
}
