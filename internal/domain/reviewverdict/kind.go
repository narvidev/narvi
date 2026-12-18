package reviewverdict

// Kind is a verdict's kind (§21.1b, §21.5): what the review it answers was
// asked to cover. It is decided once, by the verdict endpoint, from the
// turn the verdict is attributed to (the reminded turn for a reminder,
// §36.2), and recorded on the verdict's row (review_verdicts.kind,
// migrations/000207); every reader reads the recorded kind and never
// re-derives it.
type Kind string

// The four Kind values.
const (
	// KindWhole is a verdict on the whole pull request: its turn was a
	// review attempt (the mention that opens the review session, a label
	// or REST re-trigger, the automatic re-review of a push).
	KindWhole Kind = "whole"
	// KindNarrowed is a verdict on part of the pull request, once a turn
	// records that its review was narrowed (§21.1b's narrowed request).
	KindNarrowed Kind = "narrowed"
	// KindDelta is a delta re-review's verdict, once a turn records that
	// mode (§24.8's delta re-review).
	KindDelta Kind = "delta"
	// KindUnknown is a verdict whose turn says neither: today every
	// follow-up mention's, which is never a review attempt whether it asks
	// for the whole pull request ("review") or a part. It never stands for
	// a whole verdict: a reader that needs one (a fix confirmed, two
	// adjacent whole verdicts compared) leaves it out.
	KindUnknown Kind = "unknown"
)

// KindOf is §21.1b's one rule for a verdict's kind, applied to the turn the
// verdict is attributed to: mode is the review mode that turn recorded (""
// while no turn records one) and isReviewAttempt its
// turns.is_review_attempt. A recorded mode gives its kind; without one, a
// review attempt is whole and any other turn unknown, never narrowed: a
// follow-up mention may ask for the whole pull request, so narrowed would
// be a guess. A mode this function does not know reads unknown.
func KindOf(mode string, isReviewAttempt bool) Kind {
	switch Kind(mode) {
	case KindWhole, KindNarrowed, KindDelta:
		return Kind(mode)
	case "":
		if isReviewAttempt {
			return KindWhole
		}
		return KindUnknown
	default:
		return KindUnknown
	}
}
