// Package modelrelay is the model relay (technical plan §45.5): the ledger
// of what a review attempt may call and what every call has cost (Service),
// and the call itself (Relay).
//
// A caller issues an attempt's tokens (Service.IssueAttempt) and hands them
// to the host. For a call, Relay.Do reads the presented token
// (Authenticate), holds the request to its provider's rules with the
// attempt's models (internal/domain/modelrelay), reserves its maximum cost
// (Reserve), calls the provider with the deployment's key, gives the answer
// back event by event, and records how the call ended (Settle) before the
// host sees it end. ReadAttempt gives what the ingest of a run record reads,
// and RevokeAttempt ends the attempt.
//
// It knows no HTTP: a request comes in as an Incoming and its answer goes to
// a Host. The relay's routes are internal/adapters/inbound/httpapi's
// (modelrelay.go). Nothing issues a token yet, so every call is refused.
package modelrelay

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

var (
	// ErrAttemptRevoked is returned when tokens are asked for an attempt
	// that was revoked: its calls ended for good.
	ErrAttemptRevoked = errors.New("modelrelay: the attempt is revoked")
	// ErrTurnEnded is returned when tokens are asked for a turn that has
	// ended: nothing of it is left to run.
	ErrTurnEnded = errors.New("modelrelay: the attempt's turn has ended")
	// ErrCallEnded is returned when a call is settled a second time. The
	// first settlement stands.
	ErrCallEnded = errors.New("modelrelay: the call has already ended")
)

// Denial is a call the relay refuses for what its attempt or this replica
// already holds, or a token that opens none.
type Denial struct {
	Reason modelrelay.Reason
	// Charged, Ceiling and Reservation are set for ReasonCeiling and
	// ReasonCeilingHeld: what the attempt is charged, its ceiling, and what
	// the call would have added.
	Charged, Ceiling, Reservation modelrelay.MicroUSD
}

func (d *Denial) Error() string {
	if d.Ceiling > 0 {
		return fmt.Sprintf("modelrelay: %s: %d charged and %d asked for, of %d micro-dollars", d.Reason, d.Charged, d.Reservation, d.Ceiling)
	}
	return "modelrelay: " + string(d.Reason)
}

// Service is the ledger. Each write runs in a short transaction of its own
// that takes the attempt's row lock first and no lock of a session or a
// turn but the one IssueAttempt's foreign key takes. No connection is held
// between a call's reservation and its settlement.
//
// IssueAttempt waits for a lock its caller holds on the turn's row, which
// the database cannot see as a deadlock: never call it inside a transaction
// that locked the turn FOR UPDATE.
type Service struct {
	pool        *pgxpool.Pool
	store       *postgres.ModelRelayStore
	now         func() time.Time
	turnTimeout time.Duration
	callTimeout time.Duration
}

// New builds the Service.
func New(pool *pgxpool.Pool, store *postgres.ModelRelayStore, timeouts platform.Timeouts, now func() time.Time) *Service {
	return &Service{pool: pool, store: store, now: now, turnTimeout: timeouts.TurnDeadline, callTimeout: timeouts.ModelRelayCallTimeout}
}

// Attempt is what an attempt's tokens are issued for.
type Attempt struct {
	TurnID pgtype.UUID
	// Models are the models its calls may name, each "provider/model".
	Models []string
	// Ceiling is the most its calls may cost, over every issuance.
	Ceiling modelrelay.MicroUSD
	// Deadline is when the turn must have ended, and its tokens with it: the
	// one its first dispatch armed (turn.ReenqueueBound), which a re-send to
	// another sandbox does not move.
	Deadline time.Time
}

// IssueAttempt issues one token per engine pass for a, and returns them,
// this once: only their hashes are kept. An attempt issued before is issued
// again: its earlier tokens stop, its earlier calls no longer count for a
// pass, and what they cost stays charged. ErrAttemptRevoked for a revoked
// one, ErrTurnEnded for one whose turn has ended. A turn that ends just
// after is the caller's to revoke, as it does whenever a turn ends.
func (s *Service) IssueAttempt(ctx context.Context, a Attempt) (map[reviewengine.Pass]string, error) {
	if len(a.Models) == 0 || a.Ceiling <= 0 {
		return nil, errors.New("modelrelay: an attempt needs a model and a ceiling")
	}
	for _, m := range a.Models {
		if provider, id, ok := strings.Cut(m, "/"); !ok || provider == "" || id == "" {
			return nil, errors.New("modelrelay: an attempt's model is not a provider/model name")
		}
	}
	now := s.now()
	if !a.Deadline.After(now) {
		return nil, errors.New("modelrelay: an attempt's deadline has passed")
	}
	// No turn has longer than TurnDeadline left, whatever clock its deadline
	// was read on.
	deadline := a.Deadline
	if most := now.Add(s.turnTimeout); deadline.After(most) {
		deadline = most
	}
	tokens := make(map[reviewengine.Pass]string)
	err := s.inTx(ctx, func(store *postgres.ModelRelayStore) error {
		status, err := store.TurnStatus(ctx, a.TurnID)
		if err != nil {
			return fmt.Errorf("modelrelay: read the attempt's turn: %w", err)
		}
		if turn.IsTerminal(turn.State(status)) {
			return ErrTurnEnded
		}
		scope, err := store.IssueScope(ctx, sqlcgen.IssueModelRelayScopeParams{
			TurnID: a.TurnID, Models: a.Models, CeilingMicros: int64(a.Ceiling), ExpiresAt: timestamp(deadline),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAttemptRevoked
		}
		if err != nil {
			return fmt.Errorf("modelrelay: issue the attempt: %w", err)
		}
		for _, pass := range reviewengine.Passes() {
			token, err := platform.GenerateToken()
			if err != nil {
				return fmt.Errorf("modelrelay: generate a token: %w", err)
			}
			if err := store.InsertToken(ctx, sqlcgen.InsertModelRelayTokenParams{
				TokenHash: platform.HashToken(token), ScopeID: scope.ID, Issuance: scope.Issuance, Pass: string(pass),
			}); err != nil {
				return fmt.Errorf("modelrelay: record a token: %w", err)
			}
			tokens[pass] = token
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tokens, nil
}

// RevokeAttempt ends the calls of turnID's attempt for good: its tokens open
// none from now on and none can be issued again. A call in flight still
// settles. A turn no token was issued for has nothing to end.
func (s *Service) RevokeAttempt(ctx context.Context, turnID pgtype.UUID) error {
	if _, err := s.store.RevokeScope(ctx, turnID, timestamp(s.now())); err != nil {
		return fmt.Errorf("modelrelay: revoke the attempt: %w", err)
	}
	return nil
}

// Grant is what a valid token opens.
type Grant struct {
	// SessionID is the session of the attempt's turn, whose credentials the
	// call runs on.
	SessionID pgtype.UUID
	Pass      reviewengine.Pass
	// Models are the models a call may name, each "provider/model".
	Models []string
	run    run
}

// Authenticate reads a presented token, a *Denial when it opens no call.
// Reserve reads it again under the attempt's lock: this one lets the relay
// refuse a request before it reads its body.
func (s *Service) Authenticate(ctx context.Context, token string) (Grant, error) {
	row, err := s.store.GetToken(ctx, platform.HashToken(token))
	if err != nil {
		return Grant{}, tokenError(err)
	}
	at := modelrelay.Attempt{Issuance: row.Issuance, TokenIssuance: row.TokenIssuance, ExpiresAt: row.ExpiresAt.Time, Revoked: row.RevokedAt.Valid}
	if r := at.CheckToken(s.now()); r != "" {
		return Grant{}, &Denial{Reason: r}
	}
	return Grant{SessionID: row.SessionID, Pass: reviewengine.Pass(row.Pass), Models: row.Models, run: run{row.ScopeID, row.Issuance}}, nil
}

// Call is a call the ledger let through, to settle once.
type Call struct {
	id, scopeID pgtype.UUID
	name        string // provider/model
	model       modelrelay.Model
}

// Reserve records a call of admitted, a request to provider, under token,
// and charges its attempt the reservation: from then on the call may be
// made. It is recorded for the token's pass. A *Denial refuses it and
// charges nothing; the first bound that refuses a call for good is kept on
// the attempt.
func (s *Service) Reserve(ctx context.Context, token, provider string, admitted modelrelay.Admitted) (Call, error) {
	if admitted.Reservation <= 0 {
		return Call{}, errors.New("modelrelay: a call needs a reservation")
	}
	name := provider + "/" + admitted.Model.ID
	var (
		call   Call
		denial *Denial
	)
	err := s.inTx(ctx, func(store *postgres.ModelRelayStore) error {
		row, err := store.LockToken(ctx, platform.HashToken(token))
		if err != nil {
			return tokenError(err)
		}
		now := s.now()
		calls, err := store.CountCalls(ctx, row.ScopeID, row.Issuance, timestamp(now.Add(-s.callTimeout)))
		if err != nil {
			return fmt.Errorf("modelrelay: count the attempt's calls: %w", err)
		}
		at := modelrelay.Attempt{
			Issuance: row.Issuance, TokenIssuance: row.TokenIssuance, ExpiresAt: row.ExpiresAt.Time, Revoked: row.RevokedAt.Valid,
			Models: row.Models, Ceiling: modelrelay.MicroUSD(row.CeilingMicros), Charged: modelrelay.MicroUSD(row.ChargedMicros),
			Running: modelrelay.MicroUSD(calls.RunningMicros), Calls: calls.Calls, InFlight: calls.InFlight,
		}
		if r := at.CheckCall(now, name, admitted.Reservation); r != "" {
			denial = &Denial{Reason: r}
			if r == modelrelay.ReasonCeiling || r == modelrelay.ReasonCeilingHeld {
				denial.Charged, denial.Ceiling, denial.Reservation = at.Charged, at.Ceiling, admitted.Reservation
			}
			if !r.EndsAttempt() {
				return nil
			}
			if err := store.RecordRefusal(ctx, row.ScopeID, string(r)); err != nil {
				return fmt.Errorf("modelrelay: record the refusal: %w", err)
			}
			return nil
		}
		if err := store.Charge(ctx, row.ScopeID, int64(admitted.Reservation)); err != nil {
			return fmt.Errorf("modelrelay: charge the reservation: %w", err)
		}
		id, err := store.InsertCall(ctx, sqlcgen.InsertModelRelayCallParams{
			ScopeID: row.ScopeID, Issuance: row.Issuance, Pass: row.Pass, Model: name,
			ReservedMicros: int64(admitted.Reservation), StartedAt: timestamp(now),
		})
		if err != nil {
			return fmt.Errorf("modelrelay: record the call: %w", err)
		}
		call = Call{id: id, scopeID: row.ScopeID, name: name, model: admitted.Model}
		return nil
	})
	if err != nil {
		return Call{}, err
	}
	if denial != nil {
		return Call{}, denial
	}
	return call, nil
}

// Settle records how call ended and corrects its attempt's charge from the
// reservation to what the call cost, which it returns. It holds whatever
// became of the attempt meanwhile. On an error the host must be told that the
// call failed: its reservation stays charged and it counts for no pass,
// unless the commit went through and its answer alone was lost.
func (s *Service) Settle(ctx context.Context, call Call, e modelrelay.Ending) (modelrelay.MicroUSD, error) {
	var cost modelrelay.MicroUSD
	err := s.inTx(ctx, func(store *postgres.ModelRelayStore) error {
		// The attempt's lock first, as Reserve takes it: every write of a
		// call is made under it.
		if err := store.LockScope(ctx, call.scopeID); err != nil {
			return fmt.Errorf("modelrelay: lock the attempt: %w", err)
		}
		row, err := store.GetCall(ctx, call.scopeID, call.id)
		if err != nil {
			return fmt.Errorf("modelrelay: read the call: %w", err)
		}
		reserved := modelrelay.MicroUSD(row.ReservedMicros)
		state, c := call.model.Settle(reserved, e)
		if !modelrelay.CallState(row.State).CanBecome(state) {
			return ErrCallEnded
		}
		cost = c
		end := sqlcgen.EndModelRelayCallParams{ID: call.id, State: string(state), CostMicros: int64(cost), EndedAt: timestamp(s.now())}
		if e.HTTPStatus != 0 {
			status := int32(e.HTTPStatus)
			end.HttpStatus = &status
		}
		if u := e.Usage; u != nil {
			model := platform.StorableText([]byte(u.Model))
			end.AnsweredModel = &model
			end.InputTokens, end.CacheReadTokens, end.CacheWriteTokens = &u.InputTokens, &u.CacheReadTokens, &u.CacheWriteTokens
			end.CacheWrite1hTokens, end.OutputTokens = &u.CacheWrite1hTokens, &u.OutputTokens
		}
		if err := store.EndCall(ctx, end); err != nil {
			return fmt.Errorf("modelrelay: record the call's end: %w", err)
		}
		if err := store.Charge(ctx, call.scopeID, int64(cost-reserved)); err != nil {
			return fmt.Errorf("modelrelay: charge the call's cost: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return cost, nil
}

// AttemptRecord is what the ledger holds of an attempt.
type AttemptRecord struct {
	// Ledger counts, by pass, the calls of the current issuance that the
	// provider answered; a call still open is not one of them. It is
	// unread when the ledger could not be read whole.
	Ledger reviewengine.RelayLedger
	// Charged is what the attempt's calls cost under every issuance, a call
	// still open counting its reservation.
	Charged, Ceiling modelrelay.MicroUSD
	// Refusal is the first bound that refused a call of the current
	// issuance for good, "" when none did: why an attempt with no verdict
	// has none, and nothing about one that has its verdict.
	Refusal modelrelay.Reason
}

// ReadAttempt reads turnID's record in one snapshot. On an error the
// record's ledger is unread. A turn no token was issued for reads whole,
// with no call: none could be made.
func (s *Service) ReadAttempt(ctx context.Context, turnID pgtype.UUID) (AttemptRecord, error) {
	rows, err := s.store.ReadAttempt(ctx, turnID)
	if err != nil {
		return AttemptRecord{}, fmt.Errorf("modelrelay: read the attempt: %w", err)
	}
	rec := AttemptRecord{Ledger: reviewengine.RelayLedger{Read: true, Calls: map[reviewengine.Pass]int{}}}
	for _, r := range rows {
		rec.Charged, rec.Ceiling = modelrelay.MicroUSD(r.ChargedMicros), modelrelay.MicroUSD(r.CeilingMicros)
		if r.Refusal != nil {
			rec.Refusal = modelrelay.Reason(*r.Refusal)
		}
		if r.Pass != nil {
			rec.Ledger.Calls[reviewengine.Pass(*r.Pass)] = int(r.Answered)
		}
	}
	return rec, nil
}

// Usage is what an attempt has spent, as its host reads it.
type Usage struct {
	// Charged is the sum of the calls' own.
	Charged, Ceiling modelrelay.MicroUSD
	Refusal          modelrelay.Reason
	Calls            []CallRecord
}

// CallRecord is one call of the ledger.
type CallRecord struct {
	ID   pgtype.UUID
	Pass reviewengine.Pass
	// Current is set for a call made under the attempt's current tokens.
	Current bool
	Model   string
	// AnsweredModel and the counts are the provider's, nil when it finished
	// no message.
	AnsweredModel                        *string
	Input, CacheRead, CacheWrite, Output *int64
	State                                modelrelay.CallState
	// Charged is the call's reservation while it is open, then its cost.
	Charged modelrelay.MicroUSD
	Started time.Time
	Ended   *time.Time
}

// Usage reads the attempt token belongs to, in one snapshot; a *Denial when
// the token is refused. An attempt past its ceiling can still read it.
func (s *Service) Usage(ctx context.Context, token string) (Usage, error) {
	rows, err := s.store.ListUsage(ctx, platform.HashToken(token))
	if err != nil {
		return Usage{}, fmt.Errorf("modelrelay: read the usage: %w", err)
	}
	if len(rows) == 0 {
		return Usage{}, &Denial{Reason: modelrelay.ReasonTokenUnknown}
	}
	first := rows[0]
	at := modelrelay.Attempt{Issuance: first.Issuance, TokenIssuance: first.TokenIssuance, ExpiresAt: first.ExpiresAt.Time, Revoked: first.RevokedAt.Valid}
	if r := at.CheckToken(s.now()); r != "" {
		return Usage{}, &Denial{Reason: r}
	}
	out := Usage{Ceiling: modelrelay.MicroUSD(first.CeilingMicros)}
	if first.Refusal != nil {
		out.Refusal = modelrelay.Reason(*first.Refusal)
	}
	for _, r := range rows {
		if !r.CallID.Valid {
			break // the one row of an attempt with no call
		}
		c := CallRecord{
			ID: r.CallID, Pass: reviewengine.Pass(*r.Pass), Current: *r.CallIssuance == r.Issuance, Model: *r.Model,
			AnsweredModel: r.AnsweredModel, Input: r.InputTokens, CacheRead: r.CacheReadTokens, CacheWrite: r.CacheWriteTokens, Output: r.OutputTokens,
			State: modelrelay.CallState(*r.State), Charged: modelrelay.MicroUSD(r.ChargedMicros), Started: r.StartedAt.Time,
		}
		if r.EndedAt.Valid {
			c.Ended = &r.EndedAt.Time
		}
		out.Charged += c.Charged
		out.Calls = append(out.Calls, c)
	}
	return out, nil
}

// inTx runs fn on the ledger in one transaction.
func (s *Service) inTx(ctx context.Context, fn func(*postgres.ModelRelayStore) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("modelrelay: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(s.store.WithTx(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("modelrelay: commit: %w", err)
	}
	return nil
}

// tokenError is a *Denial for a token the ledger does not hold.
func tokenError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return &Denial{Reason: modelrelay.ReasonTokenUnknown}
	}
	return fmt.Errorf("modelrelay: read the token: %w", err)
}

func timestamp(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}
