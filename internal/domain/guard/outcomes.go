package guard

import (
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// Outcome is one guard evaluated in one case: whether it refused, and why.
// A guard its host did not read has no Outcome at all, which is how "never
// evaluated" is told from "never refusing".
type Outcome struct {
	Guard   Key
	Refused bool
	// Reason is one of the guard's Reasons, or ReasonUnrecognized; empty
	// unless Refused.
	Reason Reason
}

// FloorOutcomes is every floor a verdict's assessment evaluated, in the
// registry's order: each refused when it ranks above the model's baseline
// (ShippableAssessment.AboveBaseline), its reason the floor's own value.
// counterReviewEvaluated is reviewpost.CounterReviewEvaluated for the
// verdict's input: false leaves the counter-review floor out, since
// BuildVerdict gave it done in place of the reviewer's value. The zero
// assessment evaluated nothing.
func FloorOutcomes(a review.ShippableAssessment, counterReviewEvaluated bool) []Outcome {
	if a.Class() == "" {
		return nil
	}
	above := map[review.ShippableInput]review.Blocker{}
	for _, b := range a.AboveBaseline() {
		above[b.Input] = b
	}
	var out []Outcome
	for _, g := range registry {
		if g.Family != FamilyFloor {
			continue
		}
		input := review.ShippableInput(g.Source)
		if input == review.ShippableInputCounterReview && !counterReviewEvaluated {
			continue
		}
		o := Outcome{Guard: g.Key}
		if b, refused := above[input]; refused {
			o.Refused, o.Reason = true, floorReason(g, b.Value)
		}
		out = append(out, o)
	}
	return out
}

// floorReason is a refusing floor's reason: for a count floor, present or
// unread; for any other, its value when the guard lists it.
func floorReason(g Guard, value string) Reason {
	switch review.ShippableInput(g.Source) {
	case review.ShippableInputOpenFindings, review.ShippableInputCouldNotRead:
		if Reason(value) == ReasonUnread {
			return ReasonUnread
		}
		return ReasonPresent
	}
	return listed(g, Reason(value))
}

// CriterionOutcomes is every criterion a merge assessment evaluated
// (MergeAssessment.Evaluated), in Criteria's order: each refused when an
// entry of it is listed unmet, not waived, and of a kind other than
// waiting, its reason the first such entry's kind.
func CriterionOutcomes(m autoapproval.MergeAssessment) []Outcome {
	var out []Outcome
	for _, c := range m.Evaluated() {
		g, ok := bySource(FamilyCriterion, string(c))
		if !ok {
			// internal/ops.ScanGuardRegistry fails the build first.
			continue
		}
		o := Outcome{Guard: g.Key}
		for _, u := range m.Unmet {
			if u.Criterion != c || u.Waived || u.Kind == autoapproval.CriterionKindWaiting {
				continue
			}
			o.Refused, o.Reason = true, listed(g, Reason(u.Kind))
			break
		}
		out = append(out, o)
	}
	return out
}

// SessionBoundOutcomes is every bound sessionguard.Decide evaluated for one
// turn, given the facts and the origin Decide was given and the refusal it
// returned (nil for an admission): the spend cap when the session has a
// cap; the no-progress bound when the cap did not refuse and the origin is
// bound by it (sessionguard.BoundByNoProgress).
func SessionBoundOutcomes(f sessionguard.Facts, origin sessionguard.Origin, r *sessionguard.Refusal) []Outcome {
	var out []Outcome
	if limit, _ := f.EffectiveCap(); limit != nil {
		out = append(out, boundOutcome(SessionSpendCap, sessionguard.ReasonSpendCap, r))
	}
	if (r == nil || r.Reason != sessionguard.ReasonSpendCap) && sessionguard.BoundByNoProgress(origin) {
		out = append(out, boundOutcome(SessionNoProgress, sessionguard.ReasonNoProgress, r))
	}
	return out
}

// RefusalOutcomes is SessionBoundOutcomes for a refusal recorded apart from
// the decision that made it, which knows the refusal and the session's
// facts but not the turn's origin (turnguard's refusal record): the bound
// that refused, and beside a no-progress refusal the spend cap, evaluated
// when f shows the session capped. The refusal stands for the origin:
// Decide refuses for the no-progress budget only an origin the budget
// binds, and evaluates nothing after a cap refusal. Nil for no refusal.
func RefusalOutcomes(f sessionguard.Facts, r *sessionguard.Refusal) []Outcome {
	if r == nil {
		return nil
	}
	var out []Outcome
	if limit, _ := f.EffectiveCap(); limit != nil || r.Reason == sessionguard.ReasonSpendCap {
		out = append(out, boundOutcome(SessionSpendCap, sessionguard.ReasonSpendCap, r))
	}
	if r.Reason == sessionguard.ReasonNoProgress {
		out = append(out, boundOutcome(SessionNoProgress, sessionguard.ReasonNoProgress, r))
	}
	return out
}

func boundOutcome(key Key, reason sessionguard.Reason, r *sessionguard.Refusal) Outcome {
	o := Outcome{Guard: key}
	if r != nil && r.Reason == reason {
		o.Refused, o.Reason = true, Reason(reason)
	}
	return o
}

// listed is r when g lists it, ReasonUnrecognized otherwise.
func listed(g Guard, r Reason) Reason {
	if g.HasReason(r) {
		return r
	}
	return ReasonUnrecognized
}
