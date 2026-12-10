package piproc

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestParseReaperArgs(t *testing.T) {
	good := reaperConfig{uid: 1000, gid: 1000, grace: 10 * time.Second, sweep: 5 * time.Second, reapInterval: time.Second, sweepPause: 10 * time.Millisecond, argv: []string{"/usr/bin/node", "cli.js", "--mode", "rpc"}}
	got, err := parseReaperArgs(reaperArgs(good))
	if err != nil || got.uid != good.uid || got.gid != good.gid || got.grace != good.grace || got.sweep != good.sweep ||
		got.reapInterval != good.reapInterval || got.sweepPause != good.sweepPause || strings.Join(got.argv, " ") != strings.Join(good.argv, " ") {
		t.Fatalf("parseReaperArgs(reaperArgs(%+v)) = %+v, %v", good, got, err)
	}
	for name, edit := range map[string]func(*reaperConfig){
		"one id only":      func(c *reaperConfig) { c.uid = -1 },
		"a negative id":    func(c *reaperConfig) { c.uid, c.gid = -5, -5 },
		"no grace":         func(c *reaperConfig) { c.grace = 0 },
		"no sweep":         func(c *reaperConfig) { c.sweep = 0 },
		"no reap interval": func(c *reaperConfig) { c.reapInterval = 0 },
		"no sweep pause":   func(c *reaperConfig) { c.sweepPause = 0 },
		"no argv":          func(c *reaperConfig) { c.argv = nil },
		"a relative node":  func(c *reaperConfig) { c.argv = []string{"node"} },
		"a flag as binary": func(c *reaperConfig) { c.argv = []string{"--help"} },
	} {
		t.Run(name, func(t *testing.T) {
			c := good
			edit(&c)
			if got, err := parseReaperArgs(reaperArgs(c)); err == nil {
				t.Errorf("parseReaperArgs accepted %+v as %+v", c, got)
			}
		})
	}
	if c, err := parseReaperArgs(reaperArgs(reaperConfig{uid: -1, gid: -1, grace: time.Second, sweep: time.Second, reapInterval: time.Second, sweepPause: time.Millisecond, argv: []string{"/bin/true"}})); err != nil || c.credential() != nil {
		t.Errorf("uid and gid -1: %+v, %v; want no credential", c, err)
	}
}

func TestReaperReport_Parse(t *testing.T) {
	var r reaperReport
	for _, line := range []string{"start pi=4242 subreaper=ok oom=unavailable", "exit code=143 swept=3 left=1"} {
		if err := r.parse(line); err != nil {
			t.Fatalf("parse(%q) = %v", line, err)
		}
	}
	if !r.started || r.piPid != 4242 || !r.subreaper || !r.exited || r.code != 143 || r.swept != 3 || r.left != 1 {
		t.Errorf("report = %+v", r)
	}
	for _, line := range []string{"", "hello", "start pi"} {
		if err := (&reaperReport{}).parse(line); err == nil {
			t.Errorf("parse(%q) accepted a malformed record", line)
		}
	}
}

// runTestReaper runs this test binary as a reaper over the shell script
// script, and returns its exit status and status records.
func runTestReaper(t *testing.T, script string, sweep time.Duration) (int, reaperReport) {
	t.Helper()
	dir := t.TempDir()
	pi := filepath.Join(dir, "pi.sh")
	writeExecutable(t, pi, "#!/bin/sh\n"+script)
	statusR, statusW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], append([]string{reaperArg}, reaperArgs(reaperConfig{uid: -1, gid: -1, grace: 2 * time.Second, sweep: sweep, reapInterval: time.Second, sweepPause: 10 * time.Millisecond, argv: []string{"/bin/sh", pi}})...)...)
	cmd.ExtraFiles = []*os.File{statusW}
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = statusW.Close()
	var report reaperReport
	sc := bufio.NewScanner(statusR)
	for sc.Scan() {
		if err := report.parse(sc.Text()); err != nil {
			t.Errorf("status record %q: %v", sc.Text(), err)
		}
	}
	_ = statusR.Close()
	err = cmd.Wait()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, report
}

// TestReaper_ExitStatus: the reaper exits with pi's status, 128 plus the
// signal for a pi a signal ended, and reports pi's pid first.
func TestReaper_ExitStatus(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   int
	}{
		{"exit 0\n", 0},
		{"exit 7\n", 7},
		{"kill -9 $$\n", 128 + 9},
	} {
		code, report := runTestReaper(t, tc.script, time.Second)
		if code != tc.want || !report.started || report.piPid == 0 || !report.exited || report.code != tc.want {
			t.Errorf("script %q: exit %d, report %+v; want %d", tc.script, code, report, tc.want)
		}
		if wantSub := runtime.GOOS == "linux"; report.subreaper != wantSub {
			t.Errorf("script %q: subreaper %v, want %v on %s", tc.script, report.subreaper, wantSub, runtime.GOOS)
		}
	}
}

// TestReaper_SweepsOnlyDirectChildren: what pi left running, a session
// leader of its own and a background job, is killed once pi exits, and a
// process of the same user outside the reaper's tree is not: the sweep
// kills only what was reparented to the reaper, never by uid or group.
func TestReaper_SweepsOnlyDirectChildren(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has child subreapers; elsewhere pi's leftovers are not swept")
	}
	sibling := exec.Command("sleep", "300")
	sibling.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sibling.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sibling.Process.Kill(); _, _ = sibling.Process.Wait() })

	pidFile := filepath.Join(t.TempDir(), "pids")
	script := "setsid sleep 300 </dev/null >/dev/null 2>&1 &\necho $! >> " + pidFile + "\n" +
		"(sleep 300 </dev/null >/dev/null 2>&1 &\necho $! >> " + pidFile + ")\n" +
		"sleep 0.2\nexit 0\n"
	code, report := runTestReaper(t, script, 5*time.Second)
	if code != 0 || !report.exited {
		t.Fatalf("reaper exit %d, report %+v", code, report)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	var leftovers []int
	for _, f := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		leftovers = append(leftovers, pid)
	}
	if len(leftovers) != 2 || report.swept < len(leftovers) || report.left != 0 {
		t.Errorf("leftovers %v, report %+v; want both swept and none left", leftovers, report)
	}
	for _, pid := range leftovers {
		if err := syscall.Kill(pid, 0); err == nil {
			t.Errorf("leftover %d still runs after the reaper exited", pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	// The sibling is this test's child: killed, it would be a zombie until
	// reaped, which a signal 0 still reaches, so ask whether it exited.
	var ws syscall.WaitStatus
	if pid, err := syscall.Wait4(sibling.Process.Pid, &ws, syscall.WNOHANG, nil); err == nil && pid == sibling.Process.Pid {
		t.Errorf("a process of the same user outside the reaper's tree was killed (%v)", ws)
	}
}

// TestReaper_ForksPiBeforeProtectingItself: the reaper lowers its own OOM
// score only once pi is forked, so pi does not inherit the lowered score,
// and not at all when pi did not start. It holds the order on any host,
// unprivileged: TestReaper_PiKeepsItsOOMScore checks its effect on Linux,
// which only a reaper with CAP_SYS_RESOURCE, able to lower its score, can
// show.
func TestReaper_ForksPiBeforeProtectingItself(t *testing.T) {
	refused := errors.New("no such file")
	denied := errors.New("permission denied")
	tests := []struct {
		name               string
		startErr, protects error
		wantCalls          string
		wantPid            int
		wantOOM            error
	}{
		{"pi started, the score lowered", nil, nil, "start protect", 4242, nil},
		{"pi started, the score left (no privilege)", nil, denied, "start protect", 4242, denied},
		{"pi did not start", refused, nil, "start", 0, errNotStarted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			pid, oomErr, err := startThenProtect(func() (int, error) {
				calls = append(calls, "start")
				if tc.startErr != nil {
					return 0, tc.startErr
				}
				return 4242, nil
			}, func() error {
				calls = append(calls, "protect")
				return tc.protects
			})
			if got := strings.Join(calls, " "); got != tc.wantCalls {
				t.Errorf("calls %q, want %q: the score is lowered only once pi is forked", got, tc.wantCalls)
			}
			if pid != tc.wantPid || !errors.Is(oomErr, tc.wantOOM) || !errors.Is(err, tc.startErr) {
				t.Errorf("startThenProtect = %d, %v, %v; want %d, %v, %v", pid, oomErr, err, tc.wantPid, tc.wantOOM, tc.startErr)
			}
		})
	}
}
