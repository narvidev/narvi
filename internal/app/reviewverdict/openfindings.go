package reviewverdict

import (
	"context"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// FindingsReader is the one read the open-findings count makes: every
// review_findings row of one pull request, whatever its status, oldest
// first, each with its repository's live era (§30.8). *postgres.
// ReviewFindingStore satisfies it, pool-backed or bound to a transaction
// through WithTx.
type FindingsReader interface {
	ListWithLiveEra(ctx context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ListReviewFindingsForPRWithLiveEraRow, error)
}

// ReadStoredFindings reads every review_findings row of repoFullName#prNumber
// as the pure tally reads it (reviewpost.StoredFinding), with the
// repository's live era. The verdict endpoint calls it inside the verdict's
// own transaction, after the verdict's findings are upserted, and builds the
// comment's and the class's view from it (reviewpost.BuildFindingsView); the
// re-review prompt's already-answered block reads it too
// (internal/app/reviewcontext). A failed read is returned as is; every
// caller fails closed on it, or, for the prompt, renders no block.
func ReadStoredFindings(ctx context.Context, store FindingsReader, repoFullName string, prNumber int32) ([]reviewpost.StoredFinding, reviewpost.LiveEra, error) {
	rows, err := store.ListWithLiveEra(ctx, repoFullName, prNumber)
	if err != nil {
		return nil, reviewpost.LiveEra{}, err
	}
	stored, era := StoredFindingsFromRows(rows)
	return stored, era, nil
}

// CountOpenFindings is the live count of repoFullName#prNumber's open
// findings (§26.1): every row, through reviewpost.TallyOpenFindings in the
// repository's live era, the same tally a verdict's class read when it was
// posted. The decision inbox and the merge path -- a person's Merge click
// and the auto-merge worker -- read eligibility's open-findings criterion
// here, so the class and eligibility count with one predicate and one era
// fence. Between verdicts only a promotion moves that fence; the live count
// otherwise only falls (only a verdict post creates or reopens a finding),
// so the class is never laxer than it.
func CountOpenFindings(ctx context.Context, store FindingsReader, repoFullName string, prNumber int32) (reviewpost.OpenFindingTally, error) {
	stored, era, err := ReadStoredFindings(ctx, store, repoFullName, prNumber)
	if err != nil {
		return reviewpost.OpenFindingTally{}, err
	}
	return reviewpost.TallyOpenFindings(stored, era), nil
}

// StoredFindingsFromRows converts review_findings rows into the pure shape,
// in order, and returns their repository's live era (the same on every row:
// the statement reads it once per repository; no rows, no era needed). A
// NULL column reads as its zero value: no sentinel kind, no line, no
// suggested fix, no source recorded, no addition check, never rebutted --
// and a NULL era, a repository in shadow now, is no fence.
func StoredFindingsFromRows(rows []sqlcgen.ListReviewFindingsForPRWithLiveEraRow) ([]reviewpost.StoredFinding, reviewpost.LiveEra) {
	out := make([]reviewpost.StoredFinding, 0, len(rows))
	var era reviewpost.LiveEra
	for _, r := range rows {
		if r.LiveEraSince.Valid {
			era.Since = r.LiveEraSince.Time
		}
		f := reviewpost.Finding{
			IdentityHash: r.IdentityHash,
			Severity:     review.RiskLevel(r.Severity),
			FilePath:     r.FilePath,
			Description:  r.Description,
			SuggestedFix: r.SuggestedFix,
		}
		if r.SentinelKind != nil {
			kind := reviewpost.SentinelKind(*r.SentinelKind)
			f.SentinelKind = &kind
		}
		if r.Line != nil {
			line := int(*r.Line)
			f.Line = &line
		}
		if r.ReportedSource != nil {
			f.Source = reviewpost.FindingSource(*r.ReportedSource)
		}
		if r.AdditionCheck != nil {
			f.AdditionCheck = reviewpost.AdditionCheck(*r.AdditionCheck)
		}
		s := reviewpost.StoredFinding{
			Finding:      f,
			Status:       reviewpost.FindingStatus(r.Status),
			RebuttalText: r.RebuttalText,
			LastSeenAt:   r.LastSeenAt.Time,
		}
		if r.RebuttedAt.Valid {
			s.RebuttedAt = r.RebuttedAt.Time
		}
		out = append(out, s)
	}
	return out, era
}
