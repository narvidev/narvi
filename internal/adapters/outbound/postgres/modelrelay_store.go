package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// ModelRelayStore holds the model relay's ledger (technical plan §45.5): an
// attempt's scope, its tokens' hashes and its calls. A thin pass-through:
// what is admitted, what a call costs and the order the writes run in are
// internal/app/modelrelay's.
type ModelRelayStore struct {
	q *sqlcgen.Queries
}

// NewModelRelayStore builds a ModelRelayStore backed by pool.
func NewModelRelayStore(pool *pgxpool.Pool) *ModelRelayStore {
	return &ModelRelayStore{q: sqlcgen.New(pool)}
}

// WithTx returns a ModelRelayStore whose queries run on tx.
func (s *ModelRelayStore) WithTx(tx pgx.Tx) *ModelRelayStore {
	return &ModelRelayStore{q: s.q.WithTx(tx)}
}

// TurnStatus reads turnID's status, without a lock; pgx.ErrNoRows when there
// is no such turn.
func (s *ModelRelayStore) TurnStatus(ctx context.Context, turnID pgtype.UUID) (sqlcgen.TurnStatus, error) {
	return s.q.GetModelRelayTurnStatus(ctx, turnID)
}

// IssueScope creates an attempt's scope or moves it to its next issuance;
// pgx.ErrNoRows for a revoked one.
func (s *ModelRelayStore) IssueScope(ctx context.Context, arg sqlcgen.IssueModelRelayScopeParams) (sqlcgen.IssueModelRelayScopeRow, error) {
	return s.q.IssueModelRelayScope(ctx, arg)
}

// InsertToken records the hash of one pass's token.
func (s *ModelRelayStore) InsertToken(ctx context.Context, arg sqlcgen.InsertModelRelayTokenParams) error {
	return s.q.InsertModelRelayToken(ctx, arg)
}

// RevokeScope ends turnID's calls for good. Returns rows updated.
func (s *ModelRelayStore) RevokeScope(ctx context.Context, turnID pgtype.UUID, at pgtype.Timestamptz) (int64, error) {
	return s.q.RevokeModelRelayScope(ctx, sqlcgen.RevokeModelRelayScopeParams{TurnID: turnID, RevokedAt: at})
}

// GetToken reads a token's pass and attempt, without a lock.
func (s *ModelRelayStore) GetToken(ctx context.Context, tokenHash string) (sqlcgen.GetModelRelayTokenRow, error) {
	return s.q.GetModelRelayToken(ctx, tokenHash)
}

// ListUsage reads a token's attempt with every call it made, oldest first;
// one row with no call when it made none, and none for an unknown token.
func (s *ModelRelayStore) ListUsage(ctx context.Context, tokenHash string) ([]sqlcgen.ListModelRelayUsageRow, error) {
	return s.q.ListModelRelayUsage(ctx, tokenHash)
}

// LockToken reads a token's pass and attempt under the attempt's row lock,
// held to the end of the transaction.
func (s *ModelRelayStore) LockToken(ctx context.Context, tokenHash string) (sqlcgen.LockModelRelayTokenRow, error) {
	return s.q.LockModelRelayToken(ctx, tokenHash)
}

// CountCalls counts an attempt's calls, those of issuance open since
// runningSince, and what every call open since then holds.
func (s *ModelRelayStore) CountCalls(ctx context.Context, scopeID pgtype.UUID, issuance int32, runningSince pgtype.Timestamptz) (sqlcgen.CountModelRelayCallsRow, error) {
	return s.q.CountModelRelayCalls(ctx, sqlcgen.CountModelRelayCallsParams{ScopeID: scopeID, Issuance: issuance, RunningSince: runningSince})
}

// RecordRefusal keeps the first bound that refused a call of the attempt's
// current issuance.
func (s *ModelRelayStore) RecordRefusal(ctx context.Context, scopeID pgtype.UUID, refusal string) error {
	return s.q.RecordModelRelayRefusal(ctx, sqlcgen.RecordModelRelayRefusalParams{ScopeID: scopeID, Refusal: refusal})
}

// Charge moves what an attempt is charged by delta micro-dollars.
func (s *ModelRelayStore) Charge(ctx context.Context, scopeID pgtype.UUID, delta int64) error {
	return s.q.ChargeModelRelayScope(ctx, sqlcgen.ChargeModelRelayScopeParams{ScopeID: scopeID, Delta: delta})
}

// InsertCall records an open call with its reservation and returns its id.
func (s *ModelRelayStore) InsertCall(ctx context.Context, arg sqlcgen.InsertModelRelayCallParams) (pgtype.UUID, error) {
	return s.q.InsertModelRelayCall(ctx, arg)
}

// LockScope takes an attempt's row lock to the end of the transaction.
func (s *ModelRelayStore) LockScope(ctx context.Context, scopeID pgtype.UUID) error {
	return s.q.LockModelRelayScope(ctx, scopeID)
}

// GetCall reads a call's state and reservation.
func (s *ModelRelayStore) GetCall(ctx context.Context, scopeID, callID pgtype.UUID) (sqlcgen.GetModelRelayCallRow, error) {
	return s.q.GetModelRelayCall(ctx, sqlcgen.GetModelRelayCallParams{ID: callID, ScopeID: scopeID})
}

// EndCall records how a call ended and what it cost.
func (s *ModelRelayStore) EndCall(ctx context.Context, arg sqlcgen.EndModelRelayCallParams) error {
	return s.q.EndModelRelayCall(ctx, arg)
}

// ReadAttempt reads turnID's charge and refusal with its answered calls by
// pass; no row for a turn no token was issued for.
func (s *ModelRelayStore) ReadAttempt(ctx context.Context, turnID pgtype.UUID) ([]sqlcgen.ReadModelRelayAttemptRow, error) {
	return s.q.ReadModelRelayAttempt(ctx, turnID)
}
