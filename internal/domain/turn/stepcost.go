package turn

// StepPricing is what a step_finish's cost means for the record (technical
// plan §25.15): a figure to add to its turn's cost, a step that spent
// tokens no price here covers, or nothing at all.
type StepPricing int

const (
	// StepNothing means no tokens and no usable figure: nothing is recorded.
	StepNothing StepPricing = iota
	// StepPriced means the figure is recorded and added to the turn's
	// cost. A step with no tokens and a cost of zero is a true $0: nothing
	// was spent.
	StepPriced
	// StepUnpriced means the step counted tokens and its cost is zero or
	// none, which is what a model with no price here reports (OpenCode
	// reports zero, pi reports none). It is recorded as unpriced, never as
	// $0, and adds nothing to the turn's cost.
	StepUnpriced
)

// String names p for logs.
func (p StepPricing) String() string {
	switch p {
	case StepPriced:
		return "priced"
	case StepUnpriced:
		return "unpriced"
	default:
		return "nothing"
	}
}

// ClassifyStepCost is the one rule for a step_finish's cost, for every
// runtime: each adapter puts on the wire what its runtime reported, and
// this decides what it means.
//
//   - usd above zero: priced.
//   - input or output tokens above zero, and usd null, zero or negative:
//     unpriced. Cached tokens alone do not count: a priced model whose
//     cache reads cost nothing would read as unpriced.
//   - no tokens and usd zero: priced, a true $0.
//   - no tokens and usd null or negative: nothing. A negative figure is
//     never added to a turn: the wire's usd has no minimum, and adding one
//     would take money off the turn.
func ClassifyStepCost(input, output int, usd *float64) StepPricing {
	switch {
	case usd != nil && *usd > 0:
		return StepPriced
	case input > 0 || output > 0:
		return StepUnpriced
	case usd != nil && *usd == 0:
		return StepPriced
	default:
		return StepNothing
	}
}
