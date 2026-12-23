package turn_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/turn"
)

// TestReviewModeOf: every review attempt is whole and nothing else is, what
// was asked and is no attempt is narrowed, and a turn nobody asked a review
// of records no mode.
func TestReviewModeOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		attempt, asked bool
		want           turn.ReviewMode
	}{
		{true, true, turn.ReviewModeWhole},
		{true, false, turn.ReviewModeWhole},
		{false, true, turn.ReviewModeNarrowed},
		{false, false, ""},
	} {
		if got := turn.ReviewModeOf(tc.attempt, tc.asked); got != tc.want {
			t.Errorf("ReviewModeOf(%v, %v) = %q, want %q", tc.attempt, tc.asked, got, tc.want)
		}
	}
}
