package reviewverdict

import "github.com/narvidev/narvi/internal/domain/review"

// CounterReviewRecord is what the gen that posted a verdict was told of
// its counter-reviewer when it was configured (technical plan §45.2,
// §26.4): the outcome of the pin and the model pinned, as the session
// actor recorded them with that gen. The verdict carries it
// (review_verdicts.counter_review_pin, counter_reviewer_model); it is never
// recomputed when the verdict is posted, since the credentials read then
// are not the ones the sandbox was configured with. The zero value is "not
// recorded".
type CounterReviewRecord struct {
	Pin   review.CounterReviewPin
	Model string
}
