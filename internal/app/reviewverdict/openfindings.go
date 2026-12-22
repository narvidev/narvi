package reviewverdict

import (
	"context"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// FindingsReader is the one read the open-findings count makes: every
// review_findings row of one pull request, whatever its status, oldest
// first. *postgres.ReviewFindingStore satisfies it, pool-backed or bound to
// a transaction through WithTx.
type FindingsReader interface {
	ListAllForPR(ctx context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ReviewFinding, error)
}

// ReadStoredFindings reads every review_findings row of repoFullName#prNumber
// as the pure tally reads it (reviewpost.StoredFinding). The verdict endpoint
// calls it inside the verdict's own transaction, after the verdict's
// findings are upserted, and builds the comment's and the class's view from
// it (reviewpost.BuildFindingsView). A failed read is returned as is; every
// caller fails closed on it.
func ReadStoredFindings(ctx context.Context, store FindingsReader, repoFullName string, prNumber int32) ([]reviewpost.StoredFinding, error) {
	rows, err := store.ListAllForPR(ctx, repoFullName, prNumber)
	if err != nil {
		return nil, err
	}
	return StoredFindingsFromRows(rows), nil
}

// CountOpenFindings is the live count of repoFullName#prNumber's open
// findings (§26.1): every row, through reviewpost.TallyOpenFindings, the
// same tally a verdict's class read when it was posted. The decision inbox
// and the merge path -- a person's Merge click and the auto-merge worker --
// read eligibility's open-findings criterion here, so the class and
// eligibility count with one predicate. After a verdict the live count can
// only fall (only a verdict post creates or reopens a finding), so the class
// is never laxer than it.
func CountOpenFindings(ctx context.Context, store FindingsReader, repoFullName string, prNumber int32) (reviewpost.OpenFindingTally, error) {
	stored, err := ReadStoredFindings(ctx, store, repoFullName, prNumber)
	if err != nil {
		return reviewpost.OpenFindingTally{}, err
	}
	return reviewpost.TallyOpenFindings(stored), nil
}

// StoredFindingsFromRows converts review_findings rows into the pure shape,
// in order. A NULL column reads as its zero value: no sentinel kind, no
// line, no suggested fix, no source recorded, no addition check, never
// reported by a live verdict (live_seen_at, display only) -- the same
// readings the verdict comment and the inbox already give those rows. The
// severity-rubric version and the sticky rubric_blocking flag (§26.1) are
// read as stored; a row written before migrations/000204 reads 0 and false,
// rated before the rubric. The could-not-read kind and reference (§26.1)
// read as a CouldNotRead when the kind is set, nil otherwise, as every row
// written before migrations/000205 reads. The rebuttal's time reads zero
// when none was recorded.
func StoredFindingsFromRows(rows []sqlcgen.ReviewFinding) []reviewpost.StoredFinding {
	out := make([]reviewpost.StoredFinding, 0, len(rows))
	for _, r := range rows {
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
		// §26.1: both columns set, or both NULL (migrations/000205's
		// CHECK); a row with no kind names nothing the reviewer could not
		// read.
		if r.CouldNotReadKind != nil {
			reference := ""
			if r.CouldNotReadReference != nil {
				reference = *r.CouldNotReadReference
			}
			f.CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadKind(*r.CouldNotReadKind), Reference: reference}
		}
		// §26.1: the latest publication's class, with the list version it
		// was named under (both set or both NULL, migrations/000219's
		// CHECK), its scope and a pattern's locator; "" and 0 for NULL.
		f.DefectClass = review.DefectClass(stringOrEmpty(r.DefectClass))
		if r.DefectClassVersion != nil {
			f.DefectClassVersion = int(*r.DefectClassVersion)
		}
		f.RepairScope = review.RepairScope(stringOrEmpty(r.RepairScope))
		f.RepairLocator = stringOrEmpty(r.RepairLocator)
		out = append(out, reviewpost.StoredFinding{
			Finding:        f,
			Status:         reviewpost.FindingStatus(r.Status),
			LiveReported:   r.LiveSeenAt.Valid,
			SeverityRubric: int(r.SeverityRubric),
			RubricBlocking: r.RubricBlocking,
			RebuttedAt:     r.RebuttedAt.Time,
			// §22.1.2's amendment: the confirmation's baselines
			// and its head, "" for NULL.
			LastSeenHeadSHA: stringOrEmpty(r.LastSeenHeadSha),
			RebuttedHeadSHA: stringOrEmpty(r.RebuttedHeadSha),
			FixedHeadSHA:    stringOrEmpty(r.FixedHeadSha),
			// §26.1: what the rethink rule reads and what it recorded.
			FirstSeenAt:          r.FirstSeenAt.Time,
			LastSeenAt:           r.LastSeenAt.Time,
			RethinkAfterIdentity: stringOrEmpty(r.RethinkAfterIdentity),
			RethinkAfterHeadSHA:  stringOrEmpty(r.RethinkAfterHeadSha),
		})
	}
	return out
}

// stringOrEmpty reads a nullable text column, "" for NULL.
func stringOrEmpty(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
