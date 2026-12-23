package modelrouter_test

import (
	"slices"
	"testing"

	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// TestOutcomeOf: every reason of a routed session's decision has an
// outcome, a declared one, and no other reason has any, so a reason added
// later is counted or left out on purpose.
func TestOutcomeOf(t *testing.T) {
	t.Parallel()

	want := map[modelrouter.Reason]modelrouter.RatingOutcome{
		modelrouter.ReasonRated:         modelrouter.OutcomeOK,
		modelrouter.ReasonUncalibrated:  modelrouter.OutcomeOK,
		modelrouter.ReasonRatingLate:    modelrouter.OutcomeLate,
		modelrouter.ReasonRatingFailed:  modelrouter.OutcomeFailed,
		modelrouter.ReasonRatingInvalid: modelrouter.OutcomeInvalid,
	}
	for _, r := range modelrouter.Reasons() {
		got, rated := modelrouter.OutcomeOf(r)
		if rated != modelrouter.IsRouted(r) || got != want[r] {
			t.Errorf("OutcomeOf(%s) = %q, %v; want %q, %v", r, got, rated, want[r], modelrouter.IsRouted(r))
		}
		if rated && !slices.Contains(modelrouter.RatingOutcomes(), got) {
			t.Errorf("OutcomeOf(%s) = %q, which RatingOutcomes does not list", r, got)
		}
	}
}
