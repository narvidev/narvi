package sessionguard_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// ownersBudget is the owner's defaults (2026-12-08): 4 h of agent time, 40
// turns, $50.
var ownersBudget = sessionguard.NoProgressBudget{ActiveTime: 4 * time.Hour, Turns: 40, Spend: 50_000_000}

// windowStart is a window's start the tests share.
var windowStart = time.Date(2026, 12, 14, 9, 30, 0, 123456000, time.UTC)

// TestDecide_NoProgress is the no-progress budget's decision table: each
// quantity at its budget refuses alone and one below admits; equal is
// reached; every quantity at or past its budget is named; the cap is
// checked first, for every origin; and a person's act is never refused by
// the budget, whatever its window holds.
func TestDecide_NoProgress(t *testing.T) {
	t.Parallel()
	below := sessionguard.Window{Start: windowStart, Kind: sessionguard.ProgressPRCreated, Turns: 39, Active: 4*time.Hour - time.Microsecond, Spent: 49_999_999}
	cases := []struct {
		name   string
		window func(w *sessionguard.Window)
		capped bool
		want   []sessionguard.Quantity // nil: admitted
		reason sessionguard.Reason     // for a bound origin
	}{
		{name: "every quantity one below its budget admits", window: func(*sessionguard.Window) {}},
		{name: "turns at the budget refuses alone", window: func(w *sessionguard.Window) { w.Turns = 40 }, want: []sessionguard.Quantity{sessionguard.QuantityTurns}, reason: sessionguard.ReasonNoProgress},
		{name: "turns past the budget refuses", window: func(w *sessionguard.Window) { w.Turns = 41 }, want: []sessionguard.Quantity{sessionguard.QuantityTurns}, reason: sessionguard.ReasonNoProgress},
		{name: "agent time at the budget refuses alone", window: func(w *sessionguard.Window) { w.Active = 4 * time.Hour }, want: []sessionguard.Quantity{sessionguard.QuantityActiveTime}, reason: sessionguard.ReasonNoProgress},
		{name: "spend at the budget refuses alone", window: func(w *sessionguard.Window) { w.Spent = 50_000_000 }, want: []sessionguard.Quantity{sessionguard.QuantitySpend}, reason: sessionguard.ReasonNoProgress},
		{name: "all three reached are all named", window: func(w *sessionguard.Window) { w.Turns, w.Active, w.Spent = 40, 5*time.Hour, 60_000_000 }, want: []sessionguard.Quantity{sessionguard.QuantityTurns, sessionguard.QuantityActiveTime, sessionguard.QuantitySpend}, reason: sessionguard.ReasonNoProgress},
		{name: "both the cap and the budget reached: the cap first", window: func(w *sessionguard.Window) { w.Turns = 40 }, capped: true, want: []sessionguard.Quantity{}, reason: sessionguard.ReasonSpendCap},
		{name: "the cap alone, budget below", window: func(*sessionguard.Window) {}, capped: true, want: []sessionguard.Quantity{}, reason: sessionguard.ReasonSpendCap},
	}
	for _, tc := range cases {
		for _, origin := range []sessionguard.Origin{sessionguard.OriginPerson, sessionguard.OriginAutomatic, sessionguard.OriginDispatch} {
			t.Run(fmt.Sprintf("%s/%s", tc.name, origin), func(t *testing.T) {
				t.Parallel()
				w := below
				tc.window(&w)
				f := sessionguard.Facts{SessionID: sessionA, SpentUSD: 10_000_000, Turns: 57, Window: w, HasUnpricedSteps: true}
				if tc.capped {
					f.RepoCap, f.RepoSource = usd(t, "10.00"), repoSrc
				}
				admission, refusal := sessionguard.Decide(f, origin, ownersBudget)
				wantReason := tc.reason
				if origin == sessionguard.OriginPerson && wantReason == sessionguard.ReasonNoProgress {
					wantReason = "" // a person's act is never refused by the budget
				}
				if wantReason == "" {
					if refusal != nil {
						t.Fatalf("refused (%s, %v), want admitted", refusal.Reason, refusal.Exceeded)
					}
					if !admission.Admits(sessionA) {
						t.Fatal("the admission does not admit its own session")
					}
					return
				}
				if refusal == nil || admission.Admits(sessionA) {
					t.Fatalf("admitted, want refused for %s", wantReason)
				}
				if refusal.Reason != wantReason || refusal.SessionID != sessionA || refusal.Turns != f.Turns {
					t.Fatalf("refusal = %+v, want reason %s for the session at its turn count", *refusal, wantReason)
				}
				if wantReason == sessionguard.ReasonSpendCap {
					if !errors.Is(refusal, sessionguard.ErrSpendCapReached) || errors.Is(refusal, sessionguard.ErrNoProgress) {
						t.Fatal("a cap refusal does not unwrap to ErrSpendCapReached alone")
					}
					return
				}
				if !slices.Equal(refusal.Exceeded, tc.want) {
					t.Fatalf("exceeded = %v, want %v", refusal.Exceeded, tc.want)
				}
				if refusal.Window != w || refusal.Budget != ownersBudget || !refusal.Unpriced {
					t.Fatalf("refusal window %+v budget %+v unpriced %v, want the facts' and the budget compared", refusal.Window, refusal.Budget, refusal.Unpriced)
				}
				if !errors.Is(refusal, sessionguard.ErrNoProgress) || errors.Is(refusal, sessionguard.ErrSpendCapReached) {
					t.Fatal("a no-progress refusal does not unwrap to ErrNoProgress alone")
				}
			})
		}
	}
}

// TestDecide_NoProgress_ZeroBudgetIsReached: a budget nobody set is reached
// at once by every bound origin, so a Guard built without one refuses every
// automatic turn rather than none; a person's act is still admitted.
func TestDecide_NoProgress_ZeroBudgetIsReached(t *testing.T) {
	t.Parallel()
	f := sessionguard.Facts{SessionID: sessionA, Window: sessionguard.Window{Start: windowStart}}
	if _, refusal := sessionguard.Decide(f, sessionguard.OriginAutomatic, sessionguard.NoProgressBudget{}); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
		t.Fatalf("zero budget, automatic: %v, want a no-progress refusal", refusal)
	}
	if _, refusal := sessionguard.Decide(f, sessionguard.OriginPerson, sessionguard.NoProgressBudget{}); refusal != nil {
		t.Fatalf("zero budget, a person's act: %v, want admitted", refusal)
	}
}

// TestBoundByNoProgress: the budget binds an automatic producer, an
// MCP-driven or bot-attributed turn (both OriginAutomatic) and a queued
// turn's dispatch; never a person's act.
func TestBoundByNoProgress(t *testing.T) {
	t.Parallel()
	for origin, want := range map[sessionguard.Origin]bool{
		sessionguard.OriginPerson:    false,
		sessionguard.OriginAutomatic: true,
		sessionguard.OriginDispatch:  true,
		sessionguard.Origin(0):       false,
	} {
		if got := sessionguard.BoundByNoProgress(origin); got != want {
			t.Errorf("BoundByNoProgress(%s) = %v, want %v", origin, got, want)
		}
	}
}

// noProgressRefusal is a no-progress refusal of sessionA at windowStart.
func noProgressRefusal(kind sessionguard.ProgressKind, exceeded ...sessionguard.Quantity) sessionguard.Refusal {
	return sessionguard.Refusal{
		Reason: sessionguard.ReasonNoProgress, SessionID: sessionA, Turns: 57,
		Window:   sessionguard.Window{Start: windowStart, Kind: kind, Turns: 40, Active: 2*time.Hour + 15*time.Minute + 7*time.Second + 400*time.Millisecond, Spent: 12_340_000},
		Budget:   ownersBudget,
		Exceeded: exceeded,
	}
}

// TestText_NoProgress: the refusal's text names what opened the window and
// when, the three quantities, each budget reached and only those, what
// observable progress is, that a running turn is left to finish without
// claiming one ran, that the guard fails no session and cancels no turn --
// never that the session has not failed, which a review attempt failed for
// its missing verdict after a refused reminder contradicts -- and the
// remedy, a person's own act, never a raise of the cap.
func TestText_NoProgress(t *testing.T) {
	t.Parallel()
	kinds := map[sessionguard.ProgressKind]string{
		sessionguard.ProgressSessionStarted: "since it started at 2026-12-14 09:30:00 UTC",
		sessionguard.ProgressSinceMeasured:  "since this budget began to be measured at 2026-12-14 09:30:00 UTC",
		sessionguard.ProgressPRCreated:      "since its pull request was opened at",
		sessionguard.ProgressPRMerged:       "since its pull request was merged at",
		sessionguard.ProgressPersonResumed:  "since a person last acted on it at",
	}
	for kind, want := range kinds {
		t.Run("kind "+string(kind), func(t *testing.T) {
			t.Parallel()
			r := noProgressRefusal(kind, sessionguard.QuantityTurns)
			text := sessionguard.Text(r)
			for _, w := range []string{
				want,
				"it has run 40 turns, 2h15m7s of agent time and $12.34 of priced spend with no observable progress",
				"at or past this deployment's budget of 40 turns.",
				"Observable progress is a pull request opened or merged, as the code host reports it, or a person's own act; nothing the agent reports about itself counts.",
				"A turn already running when the budget is reached is left to finish.",
				"The guard fails no session and cancels no turn.",
				"Send it a prompt, approve its plan or decide its workflow step to resume it.",
			} {
				if !strings.Contains(text, w) {
					t.Errorf("text %q does not contain %q", text, w)
				}
			}
			for _, claim := range []string{"spend cap", "administrator", "raise", "sandbox", "was left to finish", "has not failed"} {
				if strings.Contains(text, claim) {
					t.Errorf("text %q claims %q, which is false or beside the point on some path that emits it", text, claim)
				}
			}
			if r.Error() != text {
				t.Error("Error() is not Text()")
			}
		})
	}
	for _, tc := range []struct {
		exceeded []sessionguard.Quantity
		want     string
		absent   []string
	}{
		{[]sessionguard.Quantity{sessionguard.QuantityActiveTime}, "this deployment's budget of 4h0m0s of agent time.", []string{"budget of 40 turns", "$50.00"}},
		{[]sessionguard.Quantity{sessionguard.QuantitySpend}, "this deployment's budget of $50.00 of priced spend.", []string{"budget of 40 turns", "4h0m0s"}},
		{[]sessionguard.Quantity{sessionguard.QuantityTurns, sessionguard.QuantitySpend}, "this deployment's budgets of 40 turns and $50.00 of priced spend.", []string{"4h0m0s"}},
		{[]sessionguard.Quantity{sessionguard.QuantityTurns, sessionguard.QuantityActiveTime, sessionguard.QuantitySpend}, "this deployment's budgets of 40 turns, 4h0m0s of agent time and $50.00 of priced spend.", nil},
	} {
		t.Run(fmt.Sprint(tc.exceeded), func(t *testing.T) {
			t.Parallel()
			text := sessionguard.Text(noProgressRefusal(sessionguard.ProgressPRMerged, tc.exceeded...))
			if !strings.Contains(text, tc.want) {
				t.Errorf("text %q does not contain %q", text, tc.want)
			}
			for _, a := range tc.absent {
				if strings.Contains(text, a) {
					t.Errorf("text %q names %q, a budget not reached", text, a)
				}
			}
		})
	}
	one := noProgressRefusal(sessionguard.ProgressSessionStarted, sessionguard.QuantitySpend)
	one.Window.Turns = 1
	if text := sessionguard.Text(one); !strings.Contains(text, "it has run 1 turn, ") {
		t.Errorf("text %q, want the singular for one turn", text)
	}
}

// TestText_NoProgress_AgentTimeInWholeSeconds: the agent time and its
// budget are printed in whole seconds, truncated, as time.Duration prints a
// whole number of seconds.
func TestText_NoProgress_AgentTimeInWholeSeconds(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, 999 * time.Millisecond, 42 * time.Second, 15*time.Minute + 7*time.Second, 4 * time.Hour, 26*time.Hour + 59*time.Minute + 59*time.Second + 999*time.Millisecond} {
		r := noProgressRefusal(sessionguard.ProgressPRCreated, sessionguard.QuantityActiveTime)
		r.Window.Active = d
		want := "1 turn, " + d.Truncate(time.Second).String() + " of agent time"
		r.Window.Turns = 1
		if text := sessionguard.Text(r); !strings.Contains(text, want) {
			t.Errorf("%v: text %q does not contain %q", d, text, want)
		}
	}
}

// TestWarningKey_SpendCapUnchanged: the cap's key is byte for byte what the
// shipped guard wrote, whatever a no-progress field of the refusal holds, so
// no stored warning id moves.
func TestWarningKey_SpendCapUnchanged(t *testing.T) {
	t.Parallel()
	base := sessionguard.Refusal{Reason: sessionguard.ReasonSpendCap, SessionID: sessionA, Cap: 25_000_000, Spent: 25_000_000, Source: repoSrc, Turns: 7}
	const want = "urn:narvi:session-guard:spend_cap:01020304-0506-0708-090a-0b0c0d0e0f10:25000000:repo:acme/widgets:7"
	// The message id a stored warning of that crossing carries today: the
	// name-based UUID of the key (internal/app/turnguard's
	// WarningMessageIDForKey), pinned there too.
	if got := sessionguard.WarningKey(base); got != want {
		t.Fatalf("key = %q, want %q", got, want)
	}
	withWindow := base
	withWindow.Window = sessionguard.Window{Start: windowStart, Turns: 40}
	withWindow.Budget = ownersBudget
	withWindow.Exceeded = []sessionguard.Quantity{sessionguard.QuantityTurns}
	if got := sessionguard.WarningKey(withWindow); got != want {
		t.Fatalf("key with a window = %q, want the cap's own %q", got, want)
	}
}

// TestWarningKey_NoProgress: one key per no-progress crossing -- the same
// for every refusal of one window while the session is admitted nothing,
// whatever its quantities grew to or which are reached; a new one for a new
// window (a new mark, even with no turn admitted) or a turn admitted since;
// and never a cap's key.
func TestWarningKey_NoProgress(t *testing.T) {
	t.Parallel()
	base := noProgressRefusal(sessionguard.ProgressPRCreated, sessionguard.QuantityTurns)
	same := base
	same.Window.Active += time.Hour
	same.Window.Spent += 1_000_000
	same.Exceeded = []sessionguard.Quantity{sessionguard.QuantityTurns, sessionguard.QuantityActiveTime}
	newWindow := base
	newWindow.Window.Start = windowStart.Add(time.Microsecond)
	newWindow.Window.Kind = sessionguard.ProgressPRMerged
	afterATurn := base
	afterATurn.Turns++
	other := base
	other.SessionID = sessionB
	capKey := sessionguard.Refusal{Reason: sessionguard.ReasonSpendCap, SessionID: sessionA, Turns: base.Turns}

	if sessionguard.WarningKey(base) != sessionguard.WarningKey(same) {
		t.Fatal("two refusals of one window's crossing have different keys")
	}
	for name, r := range map[string]sessionguard.Refusal{"a new window one microsecond later": newWindow, "a turn admitted since": afterATurn, "another session": other, "the cap": capKey} {
		if sessionguard.WarningKey(base) == sessionguard.WarningKey(r) {
			t.Errorf("%s: the key did not change", name)
		}
	}
	if want := fmt.Sprintf("urn:narvi:session-guard:no_progress:01020304-0506-0708-090a-0b0c0d0e0f10:%d:57", windowStart.UnixMicro()); sessionguard.WarningKey(base) != want {
		t.Fatalf("key = %q, want %q", sessionguard.WarningKey(base), want)
	}
}
