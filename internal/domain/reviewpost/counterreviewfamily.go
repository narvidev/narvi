package reviewpost

import (
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// CounterReviewFamily is what RenderVerdictComment reads to say whether a
// deep review's counter-review was cross-family (technical plan §45.2,
// §26.4): the posting turn's review path, the counter-review status the
// reviewer reported, the posting gen's recorded pin outcome
// (reviewverdict.CounterReviewRecord.Pin, "" when not recorded), and the
// session's runtime as the session records it (sessions.agent_runtime).
// The zero value says nothing.
type CounterReviewFamily struct {
	Path     reviewtriage.ReviewDepth
	Reported review.CounterReviewStatus
	Pin      review.CounterReviewPin
	Runtime  string
}

// NotCrossFamily reports whether the posted comment says the
// counter-review was not cross-family: a deep review whose reviewer
// reported the counter-review done, on a gen recorded as same_family. A
// skipped counter-review (the Shippable blocker already says so), the
// light path (no counter-review runs), an opposed pin, and a pin not
// recorded say nothing: the comment claims only what was recorded.
func (f CounterReviewFamily) NotCrossFamily() bool {
	return f.Path == reviewtriage.DepthDeep &&
		f.Reported == review.CounterReviewDone &&
		f.Pin == review.CounterReviewPinSameFamily
}

// renderNotCrossFamily is the comment's one line for a counter-review that
// was not cross-family (NotCrossFamily), naming the session's runtime; ""
// otherwise. A runtime name that is not known (the session row could not
// be read) leaves the name out rather than guessing it.
func renderNotCrossFamily(f CounterReviewFamily) string {
	if !f.NotCrossFamily() {
		return ""
	}
	runtime := "this session's runtime"
	if f.Runtime != "" {
		runtime += " `" + escapeFilePathForCodeSpan(f.Runtime) + "`"
	}
	return "_The counter-review was not cross-family: " + runtime + " runs no model of another family with the credentials it resolves._\n\n"
}
