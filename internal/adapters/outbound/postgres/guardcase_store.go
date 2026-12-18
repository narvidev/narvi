package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// GuardCase is one host evaluation to record in guard_cases (technical plan
// §33.6, migrations/000208): the host, the case, and one write per guard
// the host evaluated in it.
type GuardCase struct {
	Host        string
	SubjectKind string
	SubjectRef  string
	SubjectRev  string
	Writes      []GuardCaseWrite
}

// GuardCaseWrite is one guard evaluated in the case: Guard is the
// registry key, or "*" for the host's own row; RefusedReason is the
// refusal's reason, empty when the guard did not refuse.
type GuardCaseWrite struct {
	Guard         string
	RefusedReason string
}

// GuardCaseChange is one row the record changed: Inserted when the guard
// (or the host) was evaluated in this case for the first time;
// RefusedReason set when this record gave the case its first refusal.
type GuardCaseChange struct {
	Guard         string
	RefusedReason string
	Inserted      bool
}

// GuardCaseStore records guard cases.
type GuardCaseStore struct {
	// db is the pool, or the caller's transaction WithTx was given.
	db txBeginner
}

// NewGuardCaseStore builds a GuardCaseStore on pool.
func NewGuardCaseStore(pool *pgxpool.Pool) *GuardCaseStore {
	return &GuardCaseStore{db: pool}
}

// WithTx returns a GuardCaseStore whose Record writes in a savepoint of tx:
// what it writes commits or rolls back with tx, and a statement of its own
// that fails rolls back to the savepoint and leaves tx usable, so a host
// that records in its own transaction is never failed by the record.
func (s *GuardCaseStore) WithTx(tx pgx.Tx) *GuardCaseStore {
	return &GuardCaseStore{db: tx}
}

// Record writes every one of c's writes in one transaction of its own (a
// savepoint, on a store bound by WithTx), and returns the rows it changed:
// none for a case already recorded as it is, so counting the changes counts
// each case once. An error records nothing.
func (s *GuardCaseStore) Record(ctx context.Context, c GuardCase) ([]GuardCaseChange, error) {
	var changes []GuardCaseChange
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		for _, w := range c.Writes {
			var reason *string
			if w.RefusedReason != "" {
				r := w.RefusedReason
				reason = &r
			}
			rows, err := q.RecordGuardCase(ctx, sqlcgen.RecordGuardCaseParams{
				Host:          c.Host,
				SubjectKind:   c.SubjectKind,
				SubjectRef:    c.SubjectRef,
				SubjectRev:    c.SubjectRev,
				Guard:         w.Guard,
				RefusedReason: reason,
			})
			if err != nil {
				return fmt.Errorf("postgres: record guard case %s: %w", w.Guard, err)
			}
			for _, row := range rows {
				change := GuardCaseChange{Guard: row.Guard, Inserted: row.Inserted}
				if row.RefusedReason != nil {
					change.RefusedReason = *row.RefusedReason
				}
				changes = append(changes, change)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changes, nil
}
