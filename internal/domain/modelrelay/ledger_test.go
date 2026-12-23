package modelrelay

import (
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

func TestAttemptCheckCall(t *testing.T) {
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	const model = "anthropic/claude-sonnet-5"
	// open is an attempt with room for exactly one more call of 30.
	open := func(edit func(*Attempt)) Attempt {
		a := Attempt{
			Issuance: 2, TokenIssuance: 2, ExpiresAt: now.Add(time.Nanosecond),
			Models:  []string{"openai/gpt-5.5", model},
			Ceiling: 100, Charged: 70, Calls: MaxCalls - 1, InFlight: MaxCallsInFlight - 1,
		}
		if edit != nil {
			edit(&a)
		}
		return a
	}
	for _, tc := range []struct {
		name        string
		attempt     Attempt
		model       string
		reservation MicroUSD
		want        Reason
		token       Reason // what the token alone reads as
	}{
		{name: "at every bound", attempt: open(nil), reservation: 30},
		{name: "one micro-dollar past the ceiling", attempt: open(nil), reservation: 31, want: ReasonCeiling},
		{name: "past it by what a running call holds", attempt: open(func(a *Attempt) { a.Running = 1 }), reservation: 31, want: ReasonCeilingHeld},
		{name: "past it even once every running call ends", attempt: open(func(a *Attempt) { a.Running = 50 }), reservation: 81, want: ReasonCeiling},
		{name: "as much as they hold", attempt: open(func(a *Attempt) { a.Running = 50 }), reservation: 80, want: ReasonCeilingHeld},
		{name: "charged past the ceiling by a call that cost more than its bound", attempt: open(func(a *Attempt) { a.Charged = 130 }), reservation: 1, want: ReasonCeiling},
		{name: "revoked", attempt: open(func(a *Attempt) { a.Revoked = true }), reservation: 30, want: ReasonTokenRevoked, token: ReasonTokenRevoked},
		{name: "a token of an earlier issuance", attempt: open(func(a *Attempt) { a.TokenIssuance = 1 }), reservation: 30, want: ReasonTokenReplaced, token: ReasonTokenReplaced},
		{name: "at its deadline", attempt: open(func(a *Attempt) { a.ExpiresAt = now }), reservation: 30, want: ReasonTokenExpired, token: ReasonTokenExpired},
		{name: "a model the attempt does not name", attempt: open(nil), model: "anthropic/claude-opus-5", reservation: 30, want: ReasonModelNotAllowed},
		{name: "the same model of another provider", attempt: open(nil), model: "openai/claude-sonnet-5", reservation: 30, want: ReasonModelNotAllowed},
		{name: "as many calls in flight as it may have", attempt: open(func(a *Attempt) { a.InFlight++ }), reservation: 30, want: ReasonCallsInFlight},
		{name: "as many calls as it may make", attempt: open(func(a *Attempt) { a.Calls++ }), reservation: 30, want: ReasonCallLimit},
		{name: "revoked, and replaced before", attempt: open(func(a *Attempt) { a.Revoked, a.TokenIssuance = true, 1 }), reservation: 30, want: ReasonTokenRevoked, token: ReasonTokenRevoked},
		{name: "what waiting does not lift is said first", attempt: open(func(a *Attempt) { a.InFlight++ }), reservation: 31, want: ReasonCeiling},
		{name: "the calls in flight before what they hold", attempt: open(func(a *Attempt) { a.InFlight, a.Running = a.InFlight+1, 1 }), reservation: 31, want: ReasonCallsInFlight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.model == "" {
				tc.model = model
			}
			if got := tc.attempt.CheckCall(now, tc.model, tc.reservation); got != tc.want {
				t.Errorf("CheckCall = %q, want %q", got, tc.want)
			}
			if got := tc.attempt.CheckToken(now); got != tc.token {
				t.Errorf("CheckToken = %q, want %q", got, tc.token)
			}
		})
	}
}

func TestReasonEndsAttempt(t *testing.T) {
	ends := map[Reason]bool{ReasonCeiling: true, ReasonCallLimit: true}
	for _, r := range []Reason{
		"", ReasonMalformed, ReasonModelNotAllowed, ReasonTokenUnknown, ReasonTokenRevoked, ReasonTokenReplaced,
		ReasonTokenExpired, ReasonCallsInFlight, ReasonCallLimit, ReasonCeiling, ReasonCeilingHeld,
	} {
		if got := r.EndsAttempt(); got != ends[r] {
			t.Errorf("%q.EndsAttempt() = %v, want %v", r, got, ends[r])
		}
	}
}

func TestCallStateCanBecome(t *testing.T) {
	states := []CallState{CallOpen, CallAnswered, CallFailed, "", "other"}
	for _, from := range states {
		for _, to := range states {
			want := from == CallOpen && (to == CallAnswered || to == CallFailed)
			if got := from.CanBecome(to); got != want {
				t.Errorf("%q.CanBecome(%q) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestModelSettle(t *testing.T) {
	// One micro-dollar a token, in and out.
	m := Model{ID: "m", Prices: addedmodel.Prices{Input: 1e6, Output: 1e6, CacheRead: 1e6, CacheWrite: 1e6}}
	const reservation = MicroUSD(1_000)
	usage := func(edit func(*Usage)) *Usage {
		u := Usage{Model: "m", InputTokens: 100, OutputTokens: 20, Geo: "global"}
		if edit != nil {
			edit(&u)
		}
		return &u
	}
	for _, tc := range []struct {
		name  string
		end   Ending
		state CallState
		cost  MicroUSD
	}{
		{"finished", Ending{Usage: usage(nil), HTTPStatus: 200}, CallAnswered, 120},
		{"finished with no output", Ending{Usage: usage(func(u *Usage) { u.OutputTokens = 0 }), HTTPStatus: 200}, CallAnswered, 100},
		{"finished past its bound: its real cost", Ending{Usage: usage(func(u *Usage) { u.InputTokens = 5_000 }), HTTPStatus: 200}, CallAnswered, 5_020},
		{"finished by another model", Ending{Usage: usage(func(u *Usage) { u.Model = "n" }), HTTPStatus: 200}, CallAnswered, reservation},
		{"nothing known", Ending{}, CallFailed, reservation},
		{"cut after a 200", Ending{HTTPStatus: 200}, CallFailed, reservation},
		{"an error that may have run", Ending{HTTPStatus: 504}, CallFailed, reservation},
		{"an error left unbilled", Ending{HTTPStatus: 529, Unbilled: true}, CallFailed, 0},
		{"a finished message is never unbilled", Ending{Usage: usage(nil), Unbilled: true}, CallAnswered, 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, cost := m.Settle(reservation, tc.end)
			if state != tc.state || cost != tc.cost {
				t.Errorf("Settle = %q, %d; want %q, %d", state, cost, tc.state, tc.cost)
			}
		})
	}
}
