package decisioninbox

import (
	"testing"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
)

// TestCIStateFrom pins the port-to-domain CI mapping: only success
// passes, so the engine's answer is the one CI == success gave before
// the state replaced the boolean; CI still running reads as pending,
// apart from a read with no result; and a value the port never produces
// fails closed as not read.
func TestCIStateFrom(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   ports.CIConclusion
		want autoapproval.CIState
	}{
		{ports.CIConclusionSuccess, autoapproval.CIPassed},
		{ports.CIConclusionFailure, autoapproval.CIFailed},
		{ports.CIConclusionPending, autoapproval.CIPending},
		{ports.CIConclusionUnknown, autoapproval.CINoResult},
		{"", autoapproval.CIUnread},
		{"a value this build does not know", autoapproval.CIUnread},
	}
	for _, tc := range tests {
		if got := ciStateFrom(tc.in); got != tc.want {
			t.Errorf("ciStateFrom(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
