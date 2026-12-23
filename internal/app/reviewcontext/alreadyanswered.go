package reviewcontext

import (
	"context"
	"log/slog"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// This file implements §8.2's own ("sentinels + suggestions", §22.1)
// re-review reconciliation half: "feeding re-review reconciliation as
// deterministic 'already answered' facts prepended to (not replacing) the
// prose fallback." FetchAlreadyAnswered is the impure half, a Postgres read;
// reviewpost.RenderAlreadyAnsweredFacts (reconcile.go) is the pure render,
// which internal/app/reviewattempt calls.

// FindingsFetcher is the narrow slice of *postgres.ReviewFindingStore this
// function needs -- a small, locally-defined interface (mirroring this
// package's own Fetcher precedent, fetch.go) so a unit test can inject a
// fake with no real Postgres connection.
type FindingsFetcher interface {
	ListOpenAndRebutted(ctx context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ReviewFinding, error)
}

// FetchAlreadyAnswered lists the pull request's findings a re-review is told
// about, the open, rebutted, fix_recorded and fixed ones, oldest first.
// Best-effort, like Fetch: a read that fails lists none, logged, and never
// fails the review turn's creation. Which of them left the diff is not
// decided here (reviewpost.MarkRetired).
func FetchAlreadyAnswered(ctx context.Context, logger *slog.Logger, fetcher FindingsFetcher, repoFullName string, prNumber int32) []reviewpost.ReconciledFinding {
	if fetcher == nil {
		return nil
	}

	rows, err := fetcher.ListOpenAndRebutted(ctx, repoFullName, prNumber)
	if err != nil {
		logger.Warn("reviewcontext: fetch already-answered findings failed, review turn will carry no reconciliation facts",
			"error", err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return nil
	}

	findings := make([]reviewpost.ReconciledFinding, len(rows))
	for i, row := range rows {
		var sentinelKind *reviewpost.SentinelKind
		if row.SentinelKind != nil {
			k := reviewpost.SentinelKind(*row.SentinelKind)
			sentinelKind = &k
		}
		findings[i] = reviewpost.ReconciledFinding{
			IdentityHash: row.IdentityHash,
			SentinelKind: sentinelKind,
			FilePath:     row.FilePath,
			Description:  row.Description,
			Status:       reviewpost.FindingStatus(row.Status),
			RebuttalText: row.RebuttalText,
		}
	}
	return findings
}
