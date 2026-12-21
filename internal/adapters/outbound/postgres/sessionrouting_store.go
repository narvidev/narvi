package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// SessionRoutingStore is a thin, pass-through wrapper around the
// session_routing queries (technical plan §50.3 to §50.6,
// migrations/000214): what the model router decided for a session. Only
// the session's actor writes it (internal/app/sessionactor/modelrouter.go),
// in its own transactions (WithTx).
type SessionRoutingStore struct {
	q *sqlcgen.Queries
}

// NewSessionRoutingStore builds a SessionRoutingStore backed by pool.
func NewSessionRoutingStore(pool *pgxpool.Pool) *SessionRoutingStore {
	return &SessionRoutingStore{q: sqlcgen.New(pool)}
}

// WithTx returns a SessionRoutingStore whose queries run on tx.
func (s *SessionRoutingStore) WithTx(tx pgx.Tx) *SessionRoutingStore {
	return &SessionRoutingStore{q: s.q.WithTx(tx)}
}

// Get returns the session's record, whether it is overdue (undecided,
// unanswered, its rating started more than overdueSeconds ago) and the
// microseconds until it would be, and whether the decision's deadline
// (graceSeconds after ready_at) has passed and the microseconds until it
// does. pgx.ErrNoRows when the router never considered the session.
func (s *SessionRoutingStore) Get(ctx context.Context, sessionID pgtype.UUID, overdueSeconds, graceSeconds float64) (sqlcgen.GetSessionRoutingRow, error) {
	return s.q.GetSessionRouting(ctx, sqlcgen.GetSessionRoutingParams{SessionID: sessionID, OverdueSeconds: overdueSeconds, GraceSeconds: graceSeconds})
}

// Insert considers a session: decided at once when arg.Reason is set, or
// a rating started now. pgx.ErrNoRows when the session was considered
// already.
func (s *SessionRoutingStore) Insert(ctx context.Context, arg sqlcgen.InsertSessionRoutingParams) (sqlcgen.SessionRouting, error) {
	return s.q.InsertSessionRouting(ctx, arg)
}

// RecordReady records the instant the session's first turn could be
// sent, once.
func (s *SessionRoutingStore) RecordReady(ctx context.Context, sessionID pgtype.UUID) error {
	return s.q.RecordSessionRoutingReady(ctx, sessionID)
}

// RecordAnswer records how the rating call ended, once, and whether it
// came after the decision's deadline. pgx.ErrNoRows when it was recorded
// already.
func (s *SessionRoutingStore) RecordAnswer(ctx context.Context, arg sqlcgen.RecordSessionRoutingAnswerParams) (sqlcgen.SessionRouting, error) {
	return s.q.RecordSessionRoutingAnswer(ctx, arg)
}

// Decide records the decision, once. pgx.ErrNoRows when the session was
// decided already.
func (s *SessionRoutingStore) Decide(ctx context.Context, arg sqlcgen.DecideSessionRoutingParams) (sqlcgen.SessionRouting, error) {
	return s.q.DecideSessionRouting(ctx, arg)
}
