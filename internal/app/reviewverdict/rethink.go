package reviewverdict

import (
	"context"
	"fmt"
	"slices"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// ApplyRepairEscalations raises to rethink the repair scope of every finding
// a whole verdict reported whose defect class came back after a fix
// (technical plan §26.1, reviewpost.EscalateRepairScopes), and records why
// on its row. The verdict endpoint calls it in the verdict's transaction,
// after ApplyFindingStatuses, on stored, the pull request's findings as
// read after those changes, and before it builds the comment's view and the
// history. head is the verdict's, the one its publications recorded.
//
// It returns stored with each escalation set on its row, and the
// escalations written. It writes nothing else: no status, no severity, not
// the reviewer's own scope. A store error is returned as is: the caller
// fails the verdict, as it does on every store error in its transaction.
func ApplyRepairEscalations(ctx context.Context, findings *postgres.ReviewFindingStore, repoFullName string, prNumber int32, head string, whole bool, reported []reviewpost.Finding, stored []reviewpost.StoredFinding) ([]reviewpost.StoredFinding, []reviewpost.RepairEscalation, error) {
	var written []reviewpost.RepairEscalation
	out := stored
	for _, e := range reviewpost.EscalateRepairScopes(whole, reported, stored) {
		after := e.AfterIdentityHash
		moved, err := findings.SetRethink(ctx, sqlcgen.SetReviewFindingRethinkParams{
			RepoFullName:         repoFullName,
			PrNumber:             prNumber,
			IdentityHash:         e.IdentityHash,
			RethinkAfterIdentity: &after,
			RethinkAfterHeadSha:  nonEmptyStringPtr(e.AfterHeadSHA),
			LastSeenHeadSha:      nonEmptyStringPtr(head),
		})
		if err != nil {
			return nil, nil, fmt.Errorf("reviewverdict: record that finding %s asks for a rethink: %w", e.IdentityHash, err)
		}
		if !moved {
			continue
		}
		if len(written) == 0 {
			out = slices.Clone(stored)
		}
		written = append(written, e)
		for i := range out {
			if out[i].IdentityHash == e.IdentityHash {
				out[i].RethinkAfterIdentity, out[i].RethinkAfterHeadSHA = e.AfterIdentityHash, e.AfterHeadSHA
			}
		}
	}
	return out, written, nil
}
