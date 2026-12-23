package modelrelay

import (
	"math"

	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// Ceilings is the most one review attempt's model calls may cost, by review
// depth: the hard stop above the repository's own cost budget, which only
// skips optional passes (technical plan §26.7).
type Ceilings struct {
	Light, Deep MicroUSD
}

// DefaultCeilings is 10 USD for a light review and 30 USD for a deep one.
func DefaultCeilings() Ceilings {
	return Ceilings{Light: 10_000_000, Deep: 30_000_000}
}

const (
	// budgetFactor is how many times a repository's own budget its
	// attempts' ceiling is at least: a budget an administrator raised must
	// not end past the stop above it.
	budgetFactor = 3
	// maxCeiling bounds a ceiling, far over any budget a repository's
	// settings hold (eight digits of dollars).
	maxCeiling MicroUSD = 1e15
)

// For is the ceiling of an attempt at depth in a repository whose budget is
// budget. A depth other than deep reads as light, as the budget's own does.
func (c Ceilings) For(depth reviewtriage.ReviewDepth, budget reviewtriage.CostBudget) MicroUSD {
	ceiling := c.Light
	if depth == reviewtriage.DepthDeep {
		ceiling = c.Deep
	}
	// A budget that is no number, or no budget, compares false.
	if least := math.Ceil(budget.ForDepth(depth) * budgetFactor * 1e6); least > float64(ceiling) {
		ceiling = MicroUSD(min(least, float64(maxCeiling)))
	}
	return ceiling
}
