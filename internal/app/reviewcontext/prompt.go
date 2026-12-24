package reviewcontext

import (
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// The fixed base texts a review turn starts from when no person wrote one
// (§8.2's re-trigger lanes; the base of a mention that asks for anything but
// a review of the whole pull request is the comment itself). Each
// lane keeps its own name for its text; the text itself lives here, beside
// the composition below, so the review bench's prompt hash (internal/
// evalbench, §21.5) renders the texts and the composition every lane
// uses. Each lane's own integration test pins that its prompt equals
// ComposeReviewTurnPrompt over the blocks its fetchers returned.
const (
	// AutoRetriggerPromptText is the automatic re-review's base text, on
	// new commits (internal/app/sessionactor).
	AutoRetriggerPromptText = "Automatic re-review triggered: new commits were pushed to this pull request."
	// ManualRetriggerPromptText is the web review button's base text
	// (internal/adapters/inbound/httpapi).
	ManualRetriggerPromptText = "Manual re-review requested via the web review button."
	// LabelRetriggerPromptText is the GitHub label's base text
	// (internal/adapters/inbound/github).
	LabelRetriggerPromptText = "Manual re-review requested via the configured GitHub label."
	// MentionReviewPromptText is the base text of a comment that asks for a
	// review of the whole pull request (internal/adapters/inbound/github).
	// What the comment says around the command never reaches the prompt,
	// where it could narrow a review that stands for the whole.
	MentionReviewPromptText = "Review of the whole pull request requested by a comment on it."
)

// ReviewPromptBlocks are the context blocks a review turn's prompt carries
// before its base text. Each is "" when absent.
type ReviewPromptBlocks struct {
	// AlreadyAnswered is FetchAlreadyAnswered's block
	// (reviewpost.RenderAlreadyAnsweredFacts, §22.1).
	AlreadyAnswered string
	// PriorDecisions is FetchPriorArchDecisions' block
	// (knowledge.RenderPriorDecisionsBlock, §31.6).
	PriorDecisions string
	// Advisory is FetchFalsePositivePatterns' block
	// (falsepositive.RenderAdvisoryBlock, §22.3).
	Advisory string
}

// PrependReviewBlocks puts the blocks before base in the one order every
// review lane uses: already-answered facts, prior architecture decisions,
// the learned false-positive advisory, then the base text.
func PrependReviewBlocks(blocks ReviewPromptBlocks, base string) string {
	return blocks.AlreadyAnswered + blocks.PriorDecisions + blocks.Advisory + base
}

// ApplyReviewDepth returns ctx with the three fields every review lane
// derives from the depth it resolved (§26.3, §26.7): whether the deep
// path's instructions apply, the cost budget cfg gives that depth, and
// reviewtriage.CostBudgetSafetyMargin as a whole percentage.
func ApplyReviewDepth(ctx review.PreFetchedContext, cfg reviewtriage.Config, depth reviewtriage.ReviewDepth) review.PreFetchedContext {
	ctx.DeepPath = depth == reviewtriage.DepthDeep
	ctx.ReviewCostBudgetUSD = cfg.CostBudget.ForDepth(depth)
	ctx.CostBudgetSafetyMarginPercent = int(reviewtriage.CostBudgetSafetyMargin * 100)
	return ctx
}

// ComposeReviewTurnPrompt is a review turn's whole prompt: the blocks and
// base text (PrependReviewBlocks), rendered by review.RenderTurnPrompt,
// which appends the pre-fetched context and the verdict tool's
// instructions.
func ComposeReviewTurnPrompt(blocks ReviewPromptBlocks, base string, ctx review.PreFetchedContext) string {
	return review.RenderTurnPrompt(PrependReviewBlocks(blocks, base), ctx)
}
