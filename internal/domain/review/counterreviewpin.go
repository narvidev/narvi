package review

// CounterReviewPin is what the control plane recorded, when it configured
// a review sandbox's gen, about the model family of that gen's
// counter-reviewer (§26.4, §45.2): whether the model it pinned the
// counter-reviewer sub-task to is of a family other than the pull
// request's authoring model, or no other family was runnable there.
// internal/app/reviewtriage.ResolveCounterReviewerModel decides it, from
// the models the session's runtime runs with the credentials the session
// resolves; the session actor records it with the gen, in the transaction
// that spawns or restores that gen; the verdict that gen posts carries it
// (review_verdicts.counter_review_pin), and a deep review's posted comment
// says when it was not cross-family.
//
// The zero value is "not recorded": a review whose pull request has no
// known authoring model (nothing to oppose), a verdict posted by a gen
// whose record is not its own, or one a control plane before the record
// configured.
type CounterReviewPin string

const (
	// CounterReviewPinOpposed is a counter-reviewer pinned to a model
	// of a family other than the authoring model's.
	CounterReviewPinOpposed CounterReviewPin = "opposed"
	// CounterReviewPinSameFamily is an authoring model known, but the
	// session's runtime runs no model of another family with the
	// credentials the session resolves, so nothing was pinned and the
	// counter-reviewer ran on the review's own model.
	CounterReviewPinSameFamily CounterReviewPin = "same_family"
)
