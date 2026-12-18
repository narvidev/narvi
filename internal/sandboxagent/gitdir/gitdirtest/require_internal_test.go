package gitdirtest

import "testing"

// recorder is a testing.TB that records a Fatalf or a Skip instead of
// acting on it.
type recorder struct {
	testing.TB
	failed, skipped bool
}

func (r *recorder) Helper()                   {}
func (r *recorder) Fatalf(string, ...any)     { r.failed = true }
func (r *recorder) Skip(...any)               { r.skipped = true }
func (r *recorder) Errorf(f string, a ...any) { r.TB.Errorf(f, a...) }

// TestRequire_FailsInsteadOfSkippingWhenRequired pins what Require does
// with Decide's answer: a test that cannot get two uids fails, never
// skips, when RequireEnv requires it, so CI's two-uid step cannot pass on
// tests that did not run; it skips otherwise, and runs when it can.
func TestRequire_FailsInsteadOfSkippingWhenRequired(t *testing.T) {
	tests := []struct {
		name        string
		decision    Decision
		wantFailed  bool
		wantSkipped bool
	}{
		{name: "cannot run and required: fails", decision: Decision{Fail: true, Reason: "needs Linux"}, wantFailed: true},
		{name: "cannot run: skips", decision: Decision{Reason: "needs Linux"}, wantSkipped: true},
		{name: "can run: runs", decision: Decision{Run: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &recorder{TB: t}
			require(r, tt.decision)
			if r.failed != tt.wantFailed || r.skipped != tt.wantSkipped {
				t.Errorf("require(%+v): failed=%t skipped=%t, want failed=%t skipped=%t", tt.decision, r.failed, r.skipped, tt.wantFailed, tt.wantSkipped)
			}
		})
	}
}
