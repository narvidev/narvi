//go:build linux

package piproc

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestReaper_SweepsAProcessWhoseMainThreadExited: a leftover whose main
// thread exited while another thread runs reads 'Z' in /proc yet is alive;
// the sweep kills it like any other, counts it, and leaves nothing.
func TestReaper_SweepsAProcessWhoseMainThreadExited(t *testing.T) {
	self, err := filepath.Abs(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pidFile, statFile := filepath.Join(dir, "pid"), filepath.Join(dir, "stat")
	script := leaderExitEnv + "=1 '" + self + "' </dev/null >/dev/null 2>&1 &\n" +
		"echo $! > " + pidFile + "\nsleep 0.5\ncat /proc/$!/stat > " + statFile + "\nexit 0\n"
	code, report := runTestReaper(t, script, 5*time.Second)
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	stat, _ := os.ReadFile(statFile)
	if state, ok := statState(string(stat)); !ok || state != 'Z' {
		t.Fatalf("the leftover's stat read %q before the sweep, want 'Z' with its other thread alive", stat)
	}
	if code != 0 || report.swept < 1 || report.left != 0 {
		t.Errorf("reaper exit %d, report %+v; want the leftover counted as killed and none left", code, report)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the leftover %d whose main thread exited outlived the sweep (%v)", pid, err)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// TestReaper_PiKeepsItsOOMScore: pi is forked before the reaper lowers its
// own oom_score_adj, so pi, and every command it starts, keeps the score it
// inherited and stays killable by the OOM killer; the reaper alone is
// protected. The reaper can lower its score only with CAP_SYS_RESOURCE:
// without it, pi's score is the inherited one whatever the order, so this
// test pins the effect only on a privileged host, and
// TestReaper_ForksPiBeforeProtectingItself pins the order on every host.
func TestReaper_PiKeepsItsOOMScore(t *testing.T) {
	own, err := os.ReadFile("/proc/self/oom_score_adj")
	if err != nil {
		t.Fatal(err)
	}
	scoreFile := filepath.Join(t.TempDir(), "score")
	code, report := runTestReaper(t, "sleep 0.2\ncat /proc/self/oom_score_adj > "+scoreFile+"\nsh -c 'cat /proc/self/oom_score_adj' >> "+scoreFile+"\n", time.Second)
	if code != 0 {
		t.Fatalf("reaper exit %d", code)
	}
	raw, err := os.ReadFile(scoreFile)
	if err != nil {
		t.Fatal(err)
	}
	scores := strings.Fields(string(raw))
	want := strings.TrimSpace(string(own))
	if len(scores) != 2 || scores[0] != want || scores[1] != want {
		t.Errorf("pi's and its command's oom_score_adj = %q, want the inherited %s each", scores, want)
	}
	if report.oomProtected {
		t.Log("the reaper lowered its own score to -1000; pi kept the inherited one")
	} else {
		t.Log("without CAP_SYS_RESOURCE the reaper could not lower its own score")
	}
}
