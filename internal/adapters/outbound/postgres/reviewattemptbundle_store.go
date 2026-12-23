package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// ReviewAttemptBundleStore holds the review engine's bundle of each review
// attempt (review_attempt_bundles, migrations/000229, technical plan
// §26.4). It is bound to a transaction from the start: a bundle commits
// with its turn, and is read by the dispatch that sends it.
type ReviewAttemptBundleStore struct {
	q *sqlcgen.Queries
}

// NewReviewAttemptBundleStore is the store on tx.
func NewReviewAttemptBundleStore(tx pgx.Tx) *ReviewAttemptBundleStore {
	return &ReviewAttemptBundleStore{q: sqlcgen.New(tx)}
}

// Insert writes an attempt's row beside its turn.
func (s *ReviewAttemptBundleStore) Insert(ctx context.Context, arg sqlcgen.InsertReviewAttemptBundleParams) error {
	return s.q.InsertReviewAttemptBundle(ctx, arg)
}

// Get reads turnID's row, pgx.ErrNoRows when it has none.
func (s *ReviewAttemptBundleStore) Get(ctx context.Context, turnID pgtype.UUID) (sqlcgen.ReviewAttemptBundle, error) {
	return s.q.GetReviewAttemptBundle(ctx, turnID)
}
