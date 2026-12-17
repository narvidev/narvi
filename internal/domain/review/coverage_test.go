package review_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// TestCoverageFloor is exhaustive over every legal TestsCoverageState value
// plus the zero value and an arbitrary unrecognized string: every assessed
// state imposes no floor, insufficient included (§26.1, the owner's
// decision of 2026-12-17: a test gap alone never holds a pull request),
// while a state nobody assessed still forces needs_human (doc.go's
// fail-conservative policy).
func TestCoverageFloor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		state review.TestsCoverageState
		want  review.Shippable
	}{
		{"adequate imposes no floor", review.TestsCoverageStateAdequate, review.ShippableAuto},
		{"skipped (deliberate) imposes no floor", review.TestsCoverageStateSkipped, review.ShippableAuto},
		{"insufficient imposes no floor: a test gap alone never holds a pull request", review.TestsCoverageStateInsufficient, review.ShippableAuto},
		{"zero value fails conservative (needs_human)", review.TestsCoverageState(""), review.ShippableNeedsHuman},
		{"unrecognized value fails conservative (needs_human)", review.TestsCoverageState("bogus"), review.ShippableNeedsHuman},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := review.CoverageFloor(tc.state)
			if got != tc.want {
				t.Errorf("CoverageFloor(%q) = %s, want %s", tc.state, got, tc.want)
			}
		})
	}
}
