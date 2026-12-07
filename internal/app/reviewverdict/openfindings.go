package reviewverdict

import (
	"context"
	"time"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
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
// suggested fix, no source recorded, no addition check, no rebuttal, never
// sighted live -- and a NULL era, a repository in shadow now, is no fence.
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
		}
		if r.LiveSeenAt.Valid {
			s.LiveSeenAt = r.LiveSeenAt.Time
		}
		out = append(out, s)
	}
	return out, era
}

// AttemptEgress is whether a review attempt's verdict may act live (§30.8's
// epoch discipline: suppress if the stamp OR the current flag says shadow),
// and the live era its findings are counted in. Live requires all of: the
// deployment is not in NARVI_SHADOW_MODE (platformShadow); repoFullName,
// the pull request's own repository, is live now with a promotion on
// record; and the attempt was prepared in that live era
// (reviewverdict.PreparedInEra over the turn's review_verdict_context and
// creation time). A failed settings read is shadow. Anything not live is
// recorded and delivered as shadow -- the review_verdicts row, every
// outbox row, the review check -- and counts its findings with no fence,
// as a shadow review does; a live attempt counts them in the era, and only
// its publication sights a finding live. Decided from the pull request's
// repository, never from the session's repository list, so a session
// naming several repositories, or none, cannot deliver a shadow
// repository's review.
func AttemptEgress(ctx context.Context, repoSettings *postgres.RepoSettingsStore, platformShadow bool, repoFullName string, verdictContext reviewverdict.Context, turnCreatedAt time.Time) (bool, reviewpost.LiveEra) {
	if platformShadow {
		return false, reviewpost.LiveEra{}
	}
	settings, err := repoSettings.Get(ctx, repoFullName)
	if err != nil || !settings.LiveEgressEnabled || !settings.LiveEgressPromotedAt.Valid {
		return false, reviewpost.LiveEra{}
	}
	since := settings.LiveEgressPromotedAt.Time
	if !reviewverdict.PreparedInEra(verdictContext, turnCreatedAt, since) {
		return false, reviewpost.LiveEra{}
	}
	return true, reviewpost.LiveEra{Since: since}
}

// PreparedEraOf is the stamp a review turn records for the already-answered
// block it was given (reviewverdict.PreparedEra): the era the block's rows
// were read with, or nil when the block read no row or could not be read,
// in which case the turn's creation time stands in (PreparedInEra).
func PreparedEraOf(rowsRead bool, era reviewpost.LiveEra) *reviewverdict.PreparedEra {
	if !rowsRead {
		return nil
	}
	if era.Since.IsZero() {
		return &reviewverdict.PreparedEra{}
	}
	since := era.Since
	return &reviewverdict.PreparedEra{LiveSince: &since}
}
