package reviewverdict

import (
	"context"
	"fmt"
	"slices"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// RethinkResult is what ApplyRepairEscalations did.
type RethinkResult struct {
	// Stored is the pull request's findings with each reported one's
	// escalation as it now stands.
	Stored []reviewpost.StoredFinding
	// Escalations is those the verdict made or kept.
	Escalations []reviewpost.RepairEscalation
	// Judged is whether the verdict judged the findings it reported
	// (reviewpost.RethinkInput.Judges).
	Judged bool
}

// ApplyRepairEscalations decides which findings a verdict reported ask for
// a rethink because their defect class came back after a fix (technical plan
// §26.1, reviewpost.EscalateRepairScopes), and records on each row the
// finding it came back after, or nothing when it asks for none any more. The
// verdict endpoint calls it in the verdict's transaction, under its
// per-pull-request lock, after ApplyFindingStatuses, with in.Stored read
// after those changes, and before it builds the comment's view and the
// history. attempt is the turn that produced the verdict; in's Newest and
// AttemptCreatedAt are read from it here, and only for a whole verdict that
// reports something. A verdict that does not judge writes nothing.
//
// It writes nothing else: no status, no severity, not the reviewer's own
// scope. A store error is returned as is: the caller fails the verdict, as
// it does on every store error in its transaction.
func ApplyRepairEscalations(ctx context.Context, findings *postgres.ReviewFindingStore, verdicts *postgres.ReviewVerdictStore, repoFullName string, prNumber int32, attempt sqlcgen.Turn, in reviewpost.RethinkInput) (RethinkResult, error) {
	if !in.Whole || len(in.Reported) == 0 {
		return RethinkResult{Stored: in.Stored}, nil
	}
	newest, err := verdicts.IsNewestAttempt(ctx, repoFullName, prNumber, attempt.CreatedAt)
	if err != nil {
		return RethinkResult{}, fmt.Errorf("reviewverdict: read whether the verdict is the newest: %w", err)
	}
	in.Newest, in.AttemptCreatedAt = newest, attempt.CreatedAt.Time
	if !in.Judges() {
		return RethinkResult{Stored: in.Stored}, nil
	}
	escalations := reviewpost.EscalateRepairScopes(in)
	standing := make(map[string]reviewpost.RepairEscalation, len(in.Reported))
	for _, f := range in.Reported {
		standing[f.IdentityHash] = reviewpost.RepairEscalation{}
	}
	for _, e := range escalations {
		standing[e.IdentityHash] = e
	}
	out := slices.Clone(in.Stored)
	for i := range out {
		row := &out[i]
		e, reported := standing[row.IdentityHash]
		if !reported || (row.RethinkAfterIdentity == e.AfterIdentityHash && row.RethinkAfterHeadSHA == e.AfterHeadSHA) {
			continue
		}
		if err := findings.SetRethink(ctx, sqlcgen.SetReviewFindingRethinkParams{
			RepoFullName:         repoFullName,
			PrNumber:             prNumber,
			IdentityHash:         row.IdentityHash,
			RethinkAfterIdentity: nonEmptyStringPtr(e.AfterIdentityHash),
			RethinkAfterHeadSha:  nonEmptyStringPtr(e.AfterHeadSHA),
		}); err != nil {
			return RethinkResult{}, fmt.Errorf("reviewverdict: record whether finding %s asks for a rethink: %w", row.IdentityHash, err)
		}
		row.RethinkAfterIdentity, row.RethinkAfterHeadSHA = e.AfterIdentityHash, e.AfterHeadSHA
	}
	return RethinkResult{Stored: out, Escalations: escalations, Judged: true}, nil
}
