package reviewverdict_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// TestKindOf pins §21.1b's one rule for a verdict's kind: a recorded mode
// gives its kind; without one, a review attempt is whole and any other turn
// narrowed; a mode the rule does not know is unknown.
func TestKindOf(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mode            string
		isReviewAttempt bool
		want            reviewverdict.Kind
	}{
		{"a review attempt with no mode recorded", "", true, reviewverdict.KindWhole},
		{"any other turn with no mode recorded", "", false, reviewverdict.KindNarrowed},
		{"a recorded whole mode", string(turn.ReviewModeWhole), true, reviewverdict.KindWhole},
		{"a recorded narrowed mode", string(turn.ReviewModeNarrowed), false, reviewverdict.KindNarrowed},
		{"a recorded delta mode", string(turn.ReviewModeDelta), false, reviewverdict.KindDelta},
		{"a recorded mode wins over the attempt flag", "narrowed", true, reviewverdict.KindNarrowed},
		{"a mode the rule does not know", "partial", true, reviewverdict.KindUnknown},
		{"the unknown kind recorded as a mode", "unknown", true, reviewverdict.KindUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reviewverdict.KindOf(tc.mode, tc.isReviewAttempt); got != tc.want {
				t.Errorf("KindOf(%q, %v) = %q, want %q", tc.mode, tc.isReviewAttempt, got, tc.want)
			}
		})
	}
}
