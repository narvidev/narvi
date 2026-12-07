package reviewcontext

import (
	"context"
	"log/slog"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// This file implements §8.2's own ("sentinels + suggestions", §22.1)
// re-review reconciliation half: "feeding re-review reconciliation as
// deterministic 'already answered' facts prepended to (not replacing) the
// prose fallback." FetchAlreadyAnswered is this package's OWN impure
// fetch (a real Postgres read), mirroring Fetch's own established "impure
// fetch here, pure render in internal/domain/review/reviewpost" split
// exactly -- reviewpost.RenderAlreadyAnsweredFacts (reconcile.go) is the
// pure render half this function calls.

// FindingsFetcher is the narrow slice of *postgres.ReviewFindingStore this
// function needs -- a small, locally-defined interface (mirroring this
// package's own Fetcher precedent, fetch.go) so a unit test can inject a
// fake with no real Postgres connection. It is the same read the open-
// findings count makes (appreviewverdict.FindingsReader), rows with their
// repository's live era (§30.8).
type FindingsFetcher interface {
	ListWithLiveEra(ctx context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ListReviewFindingsForPRWithLiveEraRow, error)
}

// alreadyAnsweredStatuses are the statuses the already-answered block
// carries (§22.1), applied after the live era (oldest-first, the read's
// own stable order, which RenderAlreadyAnsweredFacts needs for a
// byte-for-byte-repeatable render). 'open' is included deliberately, not
// just 'rebutted': an already-reported-but-not-yet-rebutted finding should
// still read as "already told you about this" to a re-reviewing agent, not
// as brand new -- see reviewpost.ReconciledFinding's own doc comment.
// fix_pending/fix_open/fix_merged/fix_applied are deliberately left out:
// those already have their own separate, stronger signal (a referenced fix
// PR, or a merged one) that the verdict-update step (§17.3) posts directly
// onto the PR, and re-surfacing them in the same "already answered, do not
// re-report" block a plain rebuttal uses would blur two different kinds of
// resolution together. 'fix_recorded' (§30.7/§30.9 -- the manual
// apply-suggestion endpoint's own commit was shadow-suppressed) is included
// for the opposite reason: it claims no such stronger signal at all --
// nothing reached the real repository -- so a re-reviewing agent must keep
// treating it as still open, never as already resolved.
var alreadyAnsweredStatuses = map[reviewpost.FindingStatus]bool{
	reviewpost.FindingStatusOpen:        true,
	reviewpost.FindingStatusRebutted:    true,
	reviewpost.FindingStatusFixRecorded: true,
}

// FetchAlreadyAnswered fetches owner/repo#number's own currently open+
// rebutted review_findings rows and renders them via reviewpost.
// RenderAlreadyAnsweredFacts -- best-effort, exactly like Fetch above: a
// fetch failure degrades to an empty string (logged, never propagated as
// an error, never a reason to fail the review turn's own creation), so
// this function never returns an error of its own, mirroring Fetch's own
// "never returns an error of its own" doc comment precedent to the
// letter.
//
// # The live era (§30.8)
//
// The rows pass through reviewpost.InLiveEra, the same function the open-
// findings count reads them through: after a promotion, a finding no live
// verdict has published since is left out of the block. A turn prepared
// live is therefore never told not to re-report a defect only shadow saw:
// it reports again what it still sees, its live verdict brings that
// finding into the live era (clearing a shadow-era rebuttal in the store),
// and the count includes it. While the repository is in shadow the block
// lists every finding, as shadow evaluation needs -- and a turn prepared
// then may tell its reviewer not to re-report a finding the live era does
// not count. The second return value closes that path: it is the era the
// block was read with, which the caller stamps on the turn
// (reviewverdict.Context.PreparedEra), and a verdict whose turn was
// prepared outside the repository's current live era is recorded and
// delivered as shadow (appreviewverdict.AttemptEgress), so it never counts
// as the first live verdict. It is nil when the block read no row (nothing
// to tell the reviewer, so the turn's creation time stands in) or could
// not be read.
//
// The caller is responsible for PREPENDING this function's own return
// value to basePrompt BEFORE calling review.RenderTurnPrompt (§22.1's own
// "prepended to, never replacing, the prose fallback" requirement) --
// this function itself never touches basePrompt or calls RenderTurnPrompt,
// matching Fetch's own identical "assembles context, the CALLER decides
// how to fold it into the turn's own prompt" division of responsibility.
//
// changedPaths (§22.1.2's own "determinable fact" refinement) is the
// CURRENT diff's own changed-path list -- review.PreFetchedContext.
// ChangedPaths, §26.3's reviewtriage.ExtractChangedPaths -- forwarded
// verbatim to reviewpost.RenderAlreadyAnsweredFacts, this function's own
// pure render half, which uses it to mark (never drop, see that
// function's own doc comment for the full "why") a finding whose
// anchoring file has left the diff entirely. Every real caller of THIS
// function already has that value in hand from its own review.
// PreFetchedContext by the point it calls this function -- see each
// caller's own comment for why (internal/app/sessionactor/
// reviewretrigger.go's reviewCtx is fetched before composeAutoRetriggerPrompt
// calls this function; internal/adapters/inbound/httpapi/reviewretrigger.go
// and internal/adapters/inbound/github/handler.go both now call this
// function AFTER their own prCtx fetch, not before, exactly so
// prCtx.ChangedPaths is already resolved here -- a deliberate reordering
// of this Step, since neither the Postgres read this function performs
// nor the GitHub fetch that produces prCtx depends on the other, so
// reordering them changes nothing about correctness, only about when the
// retirement fact becomes available). A caller with no pre-fetched
// context at all (a nil diffFetcher, or a repo_full_name that fails to
// split) simply passes nil -- this function's own zero value -- and
// retirement is skipped exactly like a failed diff fetch would skip it
// (RenderAlreadyAnsweredFacts' own "nil means no reliable data" contract).
//
// diffTruncated (D1, adversarial review of PR #182, BLOCKING) is that
// SAME review.PreFetchedContext's own DiffTruncated -- forwarded verbatim
// alongside changedPaths, for the identical reason: a truncated diff's
// own changedPaths is a genuine but PARTIAL prefix of the real diff (git
// emits file sections in path-sorted order, so everything past the
// fetch's own byte-size cut is simply missing), and treating a partial
// list as if it were complete is exactly the "confidently gone from the
// diff" misreading RenderAlreadyAnsweredFacts' own doc comment now
// forbids (D1's own root cause: the changed-path list must be treated as
// authoritative-or-absent, never partial). Every real caller already has
// this value in hand at the SAME point it has changedPaths -- both come
// from the SAME review.PreFetchedContext.
func FetchAlreadyAnswered(ctx context.Context, logger *slog.Logger, fetcher FindingsFetcher, repoFullName string, prNumber int32, changedPaths []string, diffTruncated bool) (string, *reviewverdict.PreparedEra) {
	if fetcher == nil {
		return "", nil
	}

	stored, era, err := appreviewverdict.ReadStoredFindings(ctx, fetcher, repoFullName, prNumber)
	if err != nil {
		logger.Warn("reviewcontext: fetch already-answered findings failed, review turn will carry no reconciliation facts",
			"error", err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return "", nil
	}
	prepared := appreviewverdict.PreparedEraOf(len(stored) > 0, era)

	var findings []reviewpost.ReconciledFinding
	for _, row := range reviewpost.InLiveEra(stored, era) {
		if !alreadyAnsweredStatuses[row.Status] {
			continue
		}
		findings = append(findings, reviewpost.ReconciledFinding{
			IdentityHash: row.IdentityHash,
			SentinelKind: row.SentinelKind,
			FilePath:     row.FilePath,
			Description:  row.Description,
			Status:       row.Status,
			RebuttalText: row.RebuttalText,
		})
	}

	return reviewpost.RenderAlreadyAnsweredFacts(findings, changedPaths, diffTruncated), prepared
}
