package reviewverdict

// Kind is a verdict's kind (§21.1b, §21.5): what the review it answers was
// asked to cover. It is decided once, by the verdict endpoint, from the
// turn the verdict is attributed to (the reminded turn for a reminder,
// §36.2), and recorded on the verdict's row (review_verdicts.kind,
// migrations/000207); every reader reads the recorded kind and never
// re-derives it.
type Kind string

// Every read of a pull request's or a repository's verdicts keeps the whole
// ones alone, and those recorded before the column
// (postgres/queries/reviewverdicts.sql).

// The four Kind values.
const (
	// KindWhole is a verdict on the whole pull request: its turn was a
	// review attempt (the mention that opens the review session, a label
	// or REST re-trigger, the automatic re-review of a push).
	KindWhole Kind = "whole"
	// KindNarrowed is a verdict that never stands for the pull request: its
	// turn answered a question about it, or part of it (§21.1b's narrowed
	// request), or was asked for no review at all.
	KindNarrowed Kind = "narrowed"
	// KindDelta is a delta re-review's verdict (§24.8's delta re-review).
	KindDelta Kind = "delta"
	// KindUnknown is a verdict whose turn records a mode this release does
	// not know, and every follow-up mention's before a turn recorded its
	// mode (migrations/000230). It never stands for a whole verdict: a
	// reader that needs one leaves it out.
	KindUnknown Kind = "unknown"
)

// KindOf is §21.1b's one rule for a verdict's kind, applied to the turn the
// verdict is attributed to: mode is the review mode that turn recorded
// (turns.review_mode, turn.ReviewMode, "" for none) and isReviewAttempt its
// turns.is_review_attempt. A recorded mode gives its kind, and one this
// function does not know reads unknown. Every lane that asks for a whole
// review records its mode, so without one a review attempt is whole (a
// turn an earlier binary inserted) and any other turn narrowed.
func KindOf(mode string, isReviewAttempt bool) Kind {
	switch Kind(mode) {
	case KindWhole, KindNarrowed, KindDelta:
		return Kind(mode)
	case "":
		if isReviewAttempt {
			return KindWhole
		}
		return KindNarrowed
	default:
		return KindUnknown
	}
}
