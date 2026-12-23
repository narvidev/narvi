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
	// ReasonCallsInFlight is a call past MaxCallsInFlight. It passes with
	// time: a call that ends makes room.
	ReasonCallsInFlight Reason = "calls_in_flight"
	// ReasonCeilingHeld is a call the ceiling has room for, once the calls
	// still running give back what they hold beyond their cost. It passes
	// with time too.
	ReasonCeilingHeld Reason = "ceiling_held"
	// ReasonCallLimit is a call past MaxCalls.
	ReasonCallLimit Reason = "call_limit"
	// ReasonCeiling is a call whose reservation would take the attempt past
	// its ceiling, whatever the calls still running end up costing.
	ReasonCeiling Reason = "ceiling"
)

// EndsAttempt reports whether r is a bound that waiting does not lift, and
// that ends the attempt when it has no verdict: the ledger keeps the first
// one an attempt met. A smaller call can still pass under a ceiling that
// refused a larger one, so an attempt that has its verdict keeps it, whatever
// the ledger kept.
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
	// a call still open counting its reservation. Running is the part of it
	// that calls still running hold, under any issuance: what each does not
	// cost in the end comes back.
	Ceiling, Charged, Running MicroUSD
	// Calls counts every call the attempt has made, InFlight those of its
	// current issuance that can still be running: the run an earlier one was
	// issued to is gone, and does not take the places of the one after it.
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
// now, "" when it is. The bounds that waiting does not lift are said first.
func (a Attempt) CheckCall(now time.Time, model string, reservation MicroUSD) Reason {
	if r := a.CheckToken(now); r != "" {
		return r
	}
	switch {
	case !slices.Contains(a.Models, model):
		return ReasonModelNotAllowed
	case a.Calls >= MaxCalls:
		return ReasonCallLimit
	case reservation > a.Ceiling-(a.Charged-a.Running):
		return ReasonCeiling
	case a.InFlight >= MaxCallsInFlight:
		return ReasonCallsInFlight
	case reservation > a.Ceiling-a.Charged:
		return ReasonCeilingHeld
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
