package reviewcontext

import "github.com/narvidev/narvi/internal/domain/review"

// The fixed base texts a review turn starts from when no person wrote one
// (§8.2's re-trigger lanes; a mention's base is the comment itself). Each
// lane keeps its own name for its text; the text itself lives here, beside
// the one composition below, so the review bench (internal/evalbench,
// §21.5) hashes exactly what production sends.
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

// ComposeReviewTurnPrompt is a review turn's whole prompt: the blocks and
// base text (PrependReviewBlocks), rendered by review.RenderTurnPrompt,
// which appends the pre-fetched context and the verdict tool's
// instructions.
func ComposeReviewTurnPrompt(blocks ReviewPromptBlocks, base string, ctx review.PreFetchedContext) string {
	return review.RenderTurnPrompt(PrependReviewBlocks(blocks, base), ctx)
}
