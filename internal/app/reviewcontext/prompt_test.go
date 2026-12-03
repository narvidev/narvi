package reviewcontext_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// TestPrependReviewBlocks pins the one order every review lane uses.
func TestPrependReviewBlocks(t *testing.T) {
	all := reviewcontext.ReviewPromptBlocks{AlreadyAnswered: "A|", PriorDecisions: "P|", Advisory: "F|"}
	tests := []struct {
		name   string
		blocks reviewcontext.ReviewPromptBlocks
		want   string
	}{
		{"no block", reviewcontext.ReviewPromptBlocks{}, "base"},
		{"every block", all, "A|P|F|base"},
		{"advisory only", reviewcontext.ReviewPromptBlocks{Advisory: "F|"}, "F|base"},
		{"already answered and prior decisions", reviewcontext.ReviewPromptBlocks{AlreadyAnswered: "A|", PriorDecisions: "P|"}, "A|P|base"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := reviewcontext.PrependReviewBlocks(tc.blocks, "base"); got != tc.want {
				t.Errorf("PrependReviewBlocks = %q, want %q", got, tc.want)
			}
		})
	}
	ctx := review.PreFetchedContext{Title: "t"}
	if got, want := reviewcontext.ComposeReviewTurnPrompt(all, "base", ctx), review.RenderTurnPrompt("A|P|F|base", ctx); got != want {
		t.Errorf("ComposeReviewTurnPrompt is not RenderTurnPrompt over the prepended blocks")
	}
	if !strings.HasPrefix(reviewcontext.ComposeReviewTurnPrompt(all, "base", ctx), "A|P|F|base") {
		t.Error("ComposeReviewTurnPrompt does not start with the blocks and the base text")
	}
}

// TestApplyReviewDepth pins the three fields every lane derives from its
// depth, with the default budgets written out: deep path off and $0.50 on
// the light path, on and $5 on the deep path, a repository's own budget
// when its configuration sets one, and the safety margin as a whole,
// non-zero percentage of reviewtriage.CostBudgetSafetyMargin.
func TestApplyReviewDepth(t *testing.T) {
	custom := reviewtriage.DefaultConfig()
	custom.CostBudget.Light = 1.25
	margin := int(reviewtriage.CostBudgetSafetyMargin * 100)
	if margin == 0 {
		t.Fatal("the safety margin rounds to 0%")
	}
	tests := []struct {
		name       string
		cfg        reviewtriage.Config
		depth      reviewtriage.ReviewDepth
		wantDeep   bool
		wantBudget float64
	}{
		{"light, default budget", reviewtriage.DefaultConfig(), reviewtriage.DepthLight, false, 0.5},
		{"deep, default budget", reviewtriage.DefaultConfig(), reviewtriage.DepthDeep, true, 5},
		{"light, the repository's budget", custom, reviewtriage.DepthLight, false, 1.25},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := reviewcontext.ApplyReviewDepth(review.PreFetchedContext{Title: "kept"}, tc.cfg, tc.depth)
			if got.DeepPath != tc.wantDeep || got.ReviewCostBudgetUSD != tc.wantBudget || got.CostBudgetSafetyMarginPercent != margin || got.Title != "kept" {
				t.Errorf("ApplyReviewDepth = deep %v, budget %v, margin %d, title %q; want %v, %v, %d, %q",
					got.DeepPath, got.ReviewCostBudgetUSD, got.CostBudgetSafetyMarginPercent, got.Title, tc.wantDeep, tc.wantBudget, margin, "kept")
			}
		})
	}
}
