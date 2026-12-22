package gitdirtest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

// TestLayout_GitStartsNoAutomaticMaintenance: a commit and a fetch, the
// commands a test's setup and controls run, start no `git maintenance
// run --auto`, whose detached process would come and go under a tree a
// test snapshots. It runs as any user: the layout's own git is the test
// process's.
func TestLayout_GitStartsNoAutomaticMaintenance(t *testing.T) {
	l := gitdirtest.NewLayout(t, gitdirtest.Self())
	origin := filepath.Join(l.Root, "origin")
	l.Git(t, l.Root, "init", "-q", "-b", "main", origin)
	repo := filepath.Join(l.Root, "repo")
	l.Git(t, l.Root, "init", "-q", "-b", "main", repo)
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE", trace)

	l.Git(t, origin, "commit", "-q", "--allow-empty", "-m", "one")
	l.Git(t, repo, "fetch", "-q", origin, "+refs/heads/*:refs/remotes/origin/*")

	got, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("read the trace: %v", err)
	}
	if !strings.Contains(string(got), "fetch") {
		t.Fatalf("the trace holds no fetch, so this test proves nothing:\n%s", got)
	}
	if strings.Contains(string(got), "maintenance run") {
		t.Errorf("the layout's git started an automatic maintenance:\n%s", got)
	}
}

// TestTwoUID_GuardFailsWhenRequired pins Require's rule: a test that
// needs two uids runs only on Linux as root, skips elsewhere, and fails
// instead of skipping when CI's two-uid step requires it, so that step can
// never pass on tests that did not run.
func TestTwoUID_GuardFailsWhenRequired(t *testing.T) {
	tests := []struct {
		name     string
		goos     string
		euid     int
		required bool
		want     gitdirtest.Decision
	}{
		{name: "linux root runs", goos: "linux", euid: 0, want: gitdirtest.Decision{Run: true}},
		{name: "linux root runs when required", goos: "linux", euid: 0, required: true, want: gitdirtest.Decision{Run: true}},
		{name: "linux non-root skips", goos: "linux", euid: 1001},
		{name: "linux non-root fails when required", goos: "linux", euid: 1001, required: true, want: gitdirtest.Decision{Fail: true}},
		{name: "darwin root skips", goos: "darwin", euid: 0},
		{name: "darwin fails when required", goos: "darwin", euid: 501, required: true, want: gitdirtest.Decision{Fail: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := gitdirtest.Decide(tt.goos, tt.euid, tt.required)
			if got.Run != tt.want.Run || got.Fail != tt.want.Fail {
				t.Errorf("Decide(%q, %d, %t) = %+v, want Run=%t Fail=%t", tt.goos, tt.euid, tt.required, got, tt.want.Run, tt.want.Fail)
			}
			if !got.Run && got.Reason == "" {
				t.Errorf("Decide(%q, %d, %t) gives no reason for not running", tt.goos, tt.euid, tt.required)
			}
		})
	}
}
