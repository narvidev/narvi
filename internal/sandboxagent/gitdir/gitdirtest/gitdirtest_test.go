package gitdirtest_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/gitdir/gitdirtest"
)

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
