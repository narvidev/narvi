package reviewcontext

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
)

// This file implements §22's own §22.3 advisory-injection half:
// "injected into every review pass (first pass and re-review alike) as an
// explicitly-untrusted, advisory content block." FetchFalsePositivePatterns
// is this package's OWN impure fetch, mirroring FetchAlreadyAnswered's own
// established "impure fetch here, pure render in a sibling domain package"
// split exactly (falsepositive.RenderAdvisoryBlock is the pure render
// half, which the composer calls, internal/app/reviewattempt).

// FalsePositivePatternsFetcher is the narrow slice of
// *postgres.FalsePositivePatternStore this function needs -- a small,
// locally-defined interface (mirroring this package's own FindingsFetcher
// precedent, alreadyanswered.go) so a unit test can inject a fake with no
// real Postgres connection.
type FalsePositivePatternsFetcher interface {
	ListActive(ctx context.Context, repoFullName string) ([]sqlcgen.ReviewFalsePositivePattern, error)
	IncrementHitCount(ctx context.Context, ids []pgtype.UUID) error
}

// FetchFalsePositivePatterns lists repoFullName's currently-active (not
// retired) false-positive patterns, oldest first, for the advisory block
// (falsepositive.RenderAdvisoryBlock). Best-effort, like Fetch: a read that
// fails lists none, logged (§22.4: "a failed pattern read yields no
// injected block").
//
// Every pattern listed has its hit_count/last_hit_at bumped, best-effort,
// right after the read (§22.4's usage signal). A failure of that write is
// logged and changes nothing listed.
func FetchFalsePositivePatterns(ctx context.Context, logger *slog.Logger, fetcher FalsePositivePatternsFetcher, repoFullName string) []falsepositive.Pattern {
	if fetcher == nil {
		return nil
	}

	rows, err := fetcher.ListActive(ctx, repoFullName)
	if err != nil {
		logger.Warn("reviewcontext: fetch active false-positive patterns failed, review turn will carry no advisory block",
			"error", err, "repo_full_name", repoFullName)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}

	patterns := make([]falsepositive.Pattern, len(rows))
	ids := make([]pgtype.UUID, len(rows))
	for i, row := range rows {
		patterns[i] = falsepositive.Pattern{Reason: row.Reason}
		ids[i] = row.ID
	}

	if err := fetcher.IncrementHitCount(ctx, ids); err != nil {
		logger.Warn("reviewcontext: increment false-positive pattern hit count failed, the patterns are still shown",
			"error", err, "repo_full_name", repoFullName)
	}

	return patterns
}
