package turn

// ReviewMode is what a turn's review covers (technical plan §21.1b),
// recorded once, when the turn is inserted (turns.review_mode,
// migrations/000230). The verdict endpoint reads it for the kind of a
// verdict attributed to the turn (reviewverdict.KindOf). "" is a turn no
// review was asked of, or one inserted before the column.
type ReviewMode string

const (
	// ReviewModeWhole is a review of the whole pull request: every review
	// attempt (turns.is_review_attempt), and nothing else.
	ReviewModeWhole ReviewMode = "whole"
	// ReviewModeNarrowed is a question about the pull request, or part of
	// it. Its turn owes its requester an answer, and its verdict never
	// stands for the pull request.
	ReviewModeNarrowed ReviewMode = "narrowed"
	// ReviewModeDelta is a stack layer's delta re-review (§24.8), never a
	// review attempt. Nothing writes it yet.
	ReviewModeDelta ReviewMode = "delta"
)

// ReviewModeOf is the mode of a turn about to be inserted. isReviewAttempt
// is what it stores as turns.is_review_attempt, which the database holds
// the mode to; asked is whether the turn carries what somebody asked about a
// pull request, composed for a review. One that does and is no attempt is
// narrowed.
func ReviewModeOf(isReviewAttempt, asked bool) ReviewMode {
	switch {
	case isReviewAttempt:
		return ReviewModeWhole
	case asked:
		return ReviewModeNarrowed
	default:
		return ""
	}
}
