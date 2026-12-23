package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// StallStore reads how old the oldest processing turn and the oldest due
// timer are (technical plan §51.5).
type StallStore struct {
	q *sqlcgen.Queries
}

// NewStallStore builds a StallStore backed by pool.
func NewStallStore(pool *pgxpool.Pool) *StallStore {
	return &StallStore{q: sqlcgen.New(pool)}
}

// Ages reads both ages, in seconds, 0 for one with nothing to age.
func (s *StallStore) Ages(ctx context.Context) (sqlcgen.GetStallAgesRow, error) {
	return s.q.GetStallAges(ctx)
}
