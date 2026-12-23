package reviewverdict

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// InsertVerdictFindings writes one verdict's finding history (§21.5,
// review_verdict_findings, migrations/000207): one row per element of rows,
// reviewpost.VerdictFindings' result, under verdictID, the id Insert just
// returned. The verdict endpoint calls it on a store bound to the verdict's
// own transaction, right after Insert, so the history commits with the
// verdict row or not at all. The first store error is returned as is; the
// caller fails the request on it, as it does on the verdict insert.
func InsertVerdictFindings(ctx context.Context, store *postgres.ReviewVerdictStore, verdictID string, rows []reviewpost.VerdictFinding) error {
	if len(rows) == 0 {
		return nil
	}
	var id pgtype.UUID
	if err := id.Scan(verdictID); err != nil {
		return fmt.Errorf("reviewverdict: insert finding history: verdict id %q: %w", verdictID, err)
	}
	for _, r := range rows {
		var status, standing *string
		if r.Status != nil {
			v := string(*r.Status)
			status = &v
		}
		if r.Standing != nil {
			v := string(*r.Standing)
			standing = &v
		}
		if err := store.InsertFinding(ctx, sqlcgen.InsertReviewVerdictFindingParams{
			VerdictID:        id,
			IdentityHash:     r.IdentityHash,
			Presence:         string(r.Presence),
			Severity:         string(r.Severity),
			Status:           status,
			Standing:         standing,
			Source:           nonEmptyStringPtr(string(r.Source)),
			AdditionCheck:    nonEmptyStringPtr(string(r.AdditionCheck)),
			FirstPublication: r.FirstPublication,
			// §22.1.2's amendment: what the verdict stated about the
			// finding, NULL when it stated none.
			Outcome: nonEmptyStringPtr(string(r.Outcome)),
			// §26.1: what fails, its list version and the repair scope,
			// NULL when none was named.
			DefectClass:        nonEmptyStringPtr(string(r.DefectClass)),
			DefectClassVersion: positiveInt32Ptr(r.DefectClassVersion),
			RepairScope:        nonEmptyStringPtr(string(r.RepairScope)),
			// §26.1: whether this verdict asked for a rethink, NULL on a
			// row the rule did not judge.
			RethinkEscalated: r.RethinkEscalated,
		}); err != nil {
			return fmt.Errorf("reviewverdict: insert finding history: %w", err)
		}
	}
	return nil
}

// positiveInt32Ptr is v as a nullable integer column, NULL for 0: a class
// list version is at least 1 whenever a class is recorded.
func positiveInt32Ptr(v int) *int32 {
	if v <= 0 {
		return nil
	}
	n := int32(v)
	return &n
}
