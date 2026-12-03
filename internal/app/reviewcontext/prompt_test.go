package reviewcontext_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/review"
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
