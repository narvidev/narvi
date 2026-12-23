package modelrouter

// RatingOutcome is how a routed session's rating came out, as
// model_router_ratings_total counts it (technical plan §51.6).
type RatingOutcome string

// Every RatingOutcome.
const (
	// OutcomeOK means the rater stated a distribution, in time. A version
	// with no calibration factors makes nothing of it (ReasonUncalibrated),
	// which is the version's doing, not the rater's.
	OutcomeOK RatingOutcome = "ok"
	// OutcomeLate means no answer by the decision's deadline, whether one
	// came later or never.
	OutcomeLate RatingOutcome = "late"
	// OutcomeFailed means the call failed, or that none could be made.
	OutcomeFailed RatingOutcome = "failed"
	// OutcomeInvalid means the answer was not a distribution.
	OutcomeInvalid RatingOutcome = "invalid"
)

// RatingOutcomes is every RatingOutcome.
func RatingOutcomes() []RatingOutcome {
	return []RatingOutcome{OutcomeOK, OutcomeLate, OutcomeFailed, OutcomeInvalid}
}

// OutcomeOf is the outcome of the rating behind a session's decision, false
// for the reason of a session that was not routed, and so never rated.
func OutcomeOf(r Reason) (RatingOutcome, bool) {
	switch r {
	case ReasonRated, ReasonUncalibrated:
		return OutcomeOK, true
	case ReasonRatingLate:
		return OutcomeLate, true
	case ReasonRatingFailed:
		return OutcomeFailed, true
	case ReasonRatingInvalid:
		return OutcomeInvalid, true
	}
	return "", false
}
