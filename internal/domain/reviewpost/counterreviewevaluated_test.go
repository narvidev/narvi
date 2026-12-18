package reviewpost_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// TestCounterReviewEvaluated pins when the counter-review floor is given
// the reviewer's own value (technical plan §33.6): on the deep path, and
// wherever the reviewer reported skipped; never on a light or unresolved
// path otherwise, where BuildVerdict substitutes done.
func TestCounterReviewEvaluated(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		depth   reviewtriage.ReviewDepth
		counter review.CounterReviewStatus
		want    bool
	}{
		{reviewtriage.DepthDeep, review.CounterReviewDone, true},
		{reviewtriage.DepthDeep, review.CounterReviewSkipped, true},
		{reviewtriage.DepthDeep, "", true},
		{reviewtriage.DepthLight, review.CounterReviewDone, false},
		{reviewtriage.DepthLight, review.CounterReviewSkipped, true},
		{reviewtriage.DepthLight, "", false},
		{"", review.CounterReviewDone, false},
		{"", review.CounterReviewSkipped, true},
		{"", "garbled", false},
	} {
		in := validInput()
		in.ReviewDepth, in.CounterReview = tc.depth, tc.counter
		if got := reviewpost.CounterReviewEvaluated(in); got != tc.want {
			t.Errorf("CounterReviewEvaluated(depth %q, counter review %q) = %v, want %v", tc.depth, tc.counter, got, tc.want)
		}
	}
}

// TestBuildVerdict_CounterReviewExtractionDecidesNothing pins the
// extraction of CounterReviewEvaluated as a pure refactor: over every
// depth, counter-review value and corroboration, BuildVerdict's class and
// blockers equal what ComputeShippable gives for the counter-review value
// the condition it replaced, frozen here, would have passed.
func TestBuildVerdict_CounterReviewExtractionDecidesNothing(t *testing.T) {
	t.Parallel()
	frozen := func(in reviewpost.VerdictInput) review.CounterReviewStatus {
		v := in.CounterReview
		if in.ReviewDepth != reviewtriage.DepthDeep && in.CounterReview != review.CounterReviewSkipped {
			v = review.CounterReviewDone
		}
		if in.ReviewDepth == reviewtriage.DepthDeep && in.CounterReview == review.CounterReviewDone && !in.CounterReviewCorroborated {
			v = review.CounterReviewUncorroborated
		}
		return v
	}
	for _, depth := range []reviewtriage.ReviewDepth{reviewtriage.DepthDeep, reviewtriage.DepthLight, ""} {
		for _, counter := range []review.CounterReviewStatus{review.CounterReviewDone, review.CounterReviewSkipped, review.CounterReviewUncorroborated, "", "garbled"} {
			for _, corroborated := range []bool{true, false} {
				in := validInput()
				in.RiskLevel = review.RiskLevelLow
				in.Premise = review.PremiseStateOK
				in.TestsCoverage = review.TestsCoverageStateAdequate
				in.Digest.DescriptionAdequacy = review.DescriptionAdequacyOK
				in.ReviewDepth, in.CounterReview, in.CounterReviewCorroborated = depth, counter, corroborated
				contested := review.ContestedPointsNone
				if reviewpost.HasContestedPoints(in.Digest) {
					contested = review.ContestedPointsPresent
				}
				want := review.ComputeShippable(in.RiskLevel, in.TestsCoverage, in.Premise, in.Digest.DescriptionAdequacy, frozen(in), in.OpenFindings, contested)
				verdict, got := reviewpost.BuildVerdict(in)
				if verdict.Shippable != want.Class() || len(got.Blockers()) != len(want.Blockers()) {
					t.Errorf("depth %q counter review %q corroborated %v: class %q blockers %+v, the frozen condition gives %q %+v",
						depth, counter, corroborated, verdict.Shippable, got.Blockers(), want.Class(), want.Blockers())
					continue
				}
				for i, b := range got.Blockers() {
					if b != want.Blockers()[i] {
						t.Errorf("depth %q counter review %q corroborated %v: blocker %d = %+v, want %+v", depth, counter, corroborated, i, b, want.Blockers()[i])
					}
				}
			}
		}
	}
}
