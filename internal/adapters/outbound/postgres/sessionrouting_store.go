package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// SessionRoutingStore is a thin, pass-through wrapper around the
// session_routing queries (technical plan §50.3 to §50.6,
// migrations/000214): what the model router decided for a session. Only
// the session's actor writes the decision
// (internal/app/sessionactor/modelrouter.go), in its own transactions
// (WithTx); an administrator's calibration label (migrations/000220) is
// the label route's alone, and the readout only reads.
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

// LockForLabel returns the session's stated distribution and label, its
// row locked until the transaction ends. pgx.ErrNoRows when the router
// never considered the session.
func (s *SessionRoutingStore) LockForLabel(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.LockSessionRoutingForLabelRow, error) {
	return s.q.LockSessionRoutingForLabel(ctx, sessionID)
}

// Label sets an administrator's calibration label on the session
// (migrations/000220). It changes no decision and no turn.
func (s *SessionRoutingStore) Label(ctx context.Context, arg sqlcgen.LabelSessionRoutingParams) error {
	return s.q.LabelSessionRouting(ctx, arg)
}

// Readout returns the newest sessions considered under the version since
// since, at most limit of them, newest first, as the readout counts them:
// no prompt, no answer's text, no session id.
func (s *SessionRoutingStore) Readout(ctx context.Context, parametersID pgtype.UUID, since time.Time, limit int32) ([]sqlcgen.ListSessionRoutingReadoutRow, error) {
	return s.q.ListSessionRoutingReadout(ctx, sqlcgen.ListSessionRoutingReadoutParams{
		ParametersID: parametersID, Since: pgtype.Timestamptz{Time: since, Valid: true}, RowLimit: limit,
	})
}

// LabelledRatings returns the newest labelled sessions considered since
// since, at most limit of them, newest first, each with its version's
// rater.
func (s *SessionRoutingStore) LabelledRatings(ctx context.Context, since time.Time, limit int32) ([]sqlcgen.ListLabelledSessionRatingsRow, error) {
	return s.q.ListLabelledSessionRatings(ctx, sqlcgen.ListLabelledSessionRatingsParams{
		Since: pgtype.Timestamptz{Time: since, Valid: true}, RowLimit: limit,
	})
}

// TurnPicks counts, of the turns of the sessions Readout reads with the
// same arguments, those that recorded the session's pick, and those that
// ran it.
func (s *SessionRoutingStore) TurnPicks(ctx context.Context, parametersID pgtype.UUID, since time.Time, limit int32) (sqlcgen.CountSessionRoutingTurnPicksRow, error) {
	return s.q.CountSessionRoutingTurnPicks(ctx, sqlcgen.CountSessionRoutingTurnPicksParams{
		ParametersID: parametersID, Since: pgtype.Timestamptz{Time: since, Valid: true}, RowLimit: limit,
	})
}
