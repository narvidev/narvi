package evalbench

import (
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// ReviewMentionText is the base text a case's review starts from: the
// mention a person writes to ask for a review, a mention's base text
// being the comment itself (reviewcontext's base texts). TestPromptHashes
// hashes the instruction rendered from it (instruction-light,
// instruction-deep) and a live run sends that same instruction, so the
// stamp's prompts hash names what the reviewer read.
const ReviewMentionText = "Please review this pull request."

// CaseReviewContext is the context a live run reviews c with: the diff of
// c.Base...c.Head made as `make eval-triage` makes it, the case's commits,
// its title as the pull request's title, no description (a case is a
// commit pair, not a pull request, and has none to quote), no stack, and
// the changed paths its triage holds. Nothing this system injects beyond
// the case's own values: no already-answered facts, prior decisions or
// advisory. The read is complete, as the case's depth assumes
// (Case.ExpectedDepth). BaseRef stays empty: a case names no branch, and
// the prompt never renders one.
func CaseReviewContext(c Case, diff string) review.PreFetchedContext {
	return review.PreFetchedContext{
		Diff:         diff,
		HeadSHA:      c.Head,
		BaseSHA:      c.Base,
		Title:        c.Title,
		ChangedPaths: append([]string(nil), c.Triage.ChangedPaths...),
		InputRead:    review.InputReadComplete,
	}
}

// ReviewPrompt is a review turn's prompt for ctx at depth, composed as
// every review lane composes one (reviewcontext.ComposeReviewTurnPrompt
// after reviewcontext.ApplyReviewDepth under reviewtriage.DefaultConfig,
// what a repository with no settings of its own gets), with no block and
// ReviewMentionText as its base text. Its verdict-tool and cost-budget
// placeholders are left for the caller to substitute, as sandbox-agent
// substitutes them.
func ReviewPrompt(ctx review.PreFetchedContext, depth reviewtriage.ReviewDepth) string {
	return reviewcontext.ComposeReviewTurnPrompt(reviewcontext.ReviewPromptBlocks{}, ReviewMentionText,
		reviewcontext.ApplyReviewDepth(ctx, reviewtriage.DefaultConfig(), depth))
}
