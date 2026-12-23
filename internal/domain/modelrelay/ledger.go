package modelrelay

import (
	"slices"
	"time"
)

// The bounds on one attempt's calls, whatever they cost.
const (
	// MaxCallsInFlight is how many calls an attempt may have open at once.
	MaxCallsInFlight = 4
	// MaxCalls is how many calls an attempt may make in all.
	MaxCalls = 2_000
)

// The refusals of the ledger: a request admitted for what it asks, and not
// made for who asks it or for what the attempt has already used.
const (
	// ReasonTokenUnknown is a token the relay never issued.
	ReasonTokenUnknown Reason = "token_unknown"
	// ReasonTokenRevoked is a token of an attempt that has ended.
	ReasonTokenRevoked Reason = "token_revoked"
	// ReasonTokenReplaced is a token of an earlier issuance: the attempt's
	// tokens were issued again since, to another run of it.
	ReasonTokenReplaced Reason = "token_replaced"
	// ReasonTokenExpired is a token past its deadline.
	ReasonTokenExpired Reason = "token_expired"
	// ReasonCallsInFlight is a call past MaxCallsInFlight. It alone passes
	// with time: a call that ends makes room.
	ReasonCallsInFlight Reason = "calls_in_flight"
	// ReasonCallLimit is a call past MaxCalls.
	ReasonCallLimit Reason = "call_limit"
	// ReasonCeiling is a call whose reservation would take the attempt past
	// its ceiling.
	ReasonCeiling Reason = "ceiling"
)

// EndsAttempt reports whether r is a bound that ends the attempt with no
// verdict: the ledger keeps the first one an attempt met. The ceiling counts
// the reservations of the calls in flight, so it can refuse a call that what
// they really cost would have left room for.
func (r Reason) EndsAttempt() bool {
	return r == ReasonCeiling || r == ReasonCallLimit
}

// Attempt is what the ledger knows of an attempt when a call is asked for
// under one of its tokens. Read under the attempt's lock, it holds until the
// call is recorded.
type Attempt struct {
	// Issuance is the attempt's current issuance of tokens, TokenIssuance
	// the one the presented token belongs to.
	Issuance, TokenIssuance int32
	ExpiresAt               time.Time
	Revoked                 bool
	// Models are the models the attempt may call, each "provider/model".
	Models []string
	// Charged is what the attempt's calls have cost under every issuance,
	// a call still open counting its reservation.
	Ceiling, Charged MicroUSD
	// Calls counts every call the attempt has made, InFlight those that can
	// still be running.
	Calls, InFlight int64
}

// CheckToken is why the presented token opens no call at now, "" when it
// does.
func (a Attempt) CheckToken(now time.Time) Reason {
	switch {
	case a.Revoked:
		return ReasonTokenRevoked
	case a.TokenIssuance != a.Issuance:
		return ReasonTokenReplaced
	case !now.Before(a.ExpiresAt):
		return ReasonTokenExpired
	}
	return ""
}

// CheckCall is why a call of model, reserved at reservation, is not made at
// now, "" when it is. Too many calls in flight is said before the ceiling:
// once they end, what they really cost can leave room.
func (a Attempt) CheckCall(now time.Time, model string, reservation MicroUSD) Reason {
	if r := a.CheckToken(now); r != "" {
		return r
	}
	switch {
	case !slices.Contains(a.Models, model):
		return ReasonModelNotAllowed
	case a.Calls >= MaxCalls:
		return ReasonCallLimit
	case a.InFlight >= MaxCallsInFlight:
		return ReasonCallsInFlight
	case reservation > a.Ceiling-a.Charged:
		return ReasonCeiling
	}
	return ""
}

// CallState is where a call stands in the ledger.
type CallState string

const (
	// CallOpen is a call reserved and not ended: running, or cut off by a
	// crash, in which case its reservation stays charged.
	CallOpen CallState = "open"
	// CallAnswered is a call whose message the provider finished, its usage
	// given. It alone counts for its pass.
	CallAnswered CallState = "answered"
	// CallFailed is a call that ended any other way.
	CallFailed CallState = "failed"
)

// callTransitions is the call's transition table: a call ends once.
var callTransitions = map[CallState][]CallState{
	CallOpen: {CallAnswered, CallFailed},
}

// CanBecome reports whether a call in state s may move to next.
func (s CallState) CanBecome(next CallState) bool {
	return slices.Contains(callTransitions[s], next)
}

// Ending is how a call ended, as its provider's reading tells it. The zero
// value is a call of which nothing is known: cut, timed out, never answered.
type Ending struct {
	// Usage is the usage of the message the provider finished, nil when it
	// finished none.
	Usage *Usage
	// Unbilled is set for an error answer the provider bills nothing for.
	Unbilled bool
	// HTTPStatus is the answer's status, 0 when none was read.
	HTTPStatus int
}

// Settle is the state a call of m reserved at reservation ends in, and what
// it cost: its usage's price, nothing for an error the provider leaves
// unbilled, and its reservation for everything else, a finished message
// whose usage m's prices do not describe included.
func (m Model) Settle(reservation MicroUSD, e Ending) (CallState, MicroUSD) {
	switch {
	case e.Usage != nil:
		if cost, ok := m.Cost(*e.Usage); ok {
			return CallAnswered, cost
		}
		return CallAnswered, reservation
	case e.Unbilled:
		return CallFailed, 0
	default:
		return CallFailed, reservation
	}
}
