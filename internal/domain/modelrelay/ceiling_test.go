package modelrelay

import (
	"math"
	"testing"

	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

func TestCeilingsFor(t *testing.T) {
	defaults := DefaultCeilings()
	budget := func(light, deep float64) reviewtriage.CostBudget {
		return reviewtriage.CostBudget{Light: light, Deep: deep}
	}
	for _, tc := range []struct {
		name     string
		ceilings Ceilings
		depth    reviewtriage.ReviewDepth
		budget   reviewtriage.CostBudget
		want     MicroUSD
	}{
		{"light, the default budget", defaults, reviewtriage.DepthLight, reviewtriage.DefaultCostBudget(), 10_000_000},
		{"deep, the default budget", defaults, reviewtriage.DepthDeep, reviewtriage.DefaultCostBudget(), 30_000_000},
		{"an unknown depth reads as light", defaults, "", budget(0, 1_000), 10_000_000},
		{"no budget", defaults, reviewtriage.DepthDeep, budget(0, 0), 30_000_000},
		{"a third of the ceiling changes nothing", defaults, reviewtriage.DepthDeep, budget(0, 10), 30_000_000},
		{"a cent over a third raises it", defaults, reviewtriage.DepthDeep, budget(0, 10.01), 30_030_000},
		{"a raised light budget", defaults, reviewtriage.DepthLight, budget(25, 0), 75_000_000},
		{"the other depth's budget is not read", defaults, reviewtriage.DepthLight, budget(0.5, 1_000), 10_000_000},
		{"a deployment's own ceilings", Ceilings{Light: 1, Deep: 2}, reviewtriage.DepthDeep, budget(0, 0), 2},
		{"part of a micro-dollar rounds up", Ceilings{Light: 1}, reviewtriage.DepthLight, budget(0.0000011, 0), 4},
		{"a negative budget is none", defaults, reviewtriage.DepthLight, budget(-50, 0), 10_000_000},
		{"a budget that is no number is none", defaults, reviewtriage.DepthLight, budget(math.NaN(), 0), 10_000_000},
		{"an infinite budget is bounded", defaults, reviewtriage.DepthLight, budget(math.Inf(1), 0), maxCeiling},
		{"the highest budget a repository's settings hold", defaults, reviewtriage.DepthDeep, budget(0, 99_999_999.99), 299_999_999_970_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ceilings.For(tc.depth, tc.budget); got != tc.want {
				t.Errorf("For = %d, want %d", got, tc.want)
			}
		})
	}
}
