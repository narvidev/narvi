package sessionguard_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// TestUnpricedSpendUnseen: a session is told its unpriced spend is outside
// its cap only when it has both an effective cap, the automation's or a
// repository's, and an unpriced step -- whether or not that cap refuses it.
func TestUnpricedSpendUnseen(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		facts    sessionguard.Facts
		wantTold bool
	}{
		{"no cap, no unpriced step", sessionguard.Facts{}, false},
		{"no cap, an unpriced step", sessionguard.Facts{HasUnpricedSteps: true}, false},
		{"a repository cap, no unpriced step", sessionguard.Facts{RepoCap: usd(t, "5.00"), RepoSource: repoSrc}, false},
		{"a repository cap, an unpriced step", sessionguard.Facts{RepoCap: usd(t, "5.00"), RepoSource: repoSrc, HasUnpricedSteps: true}, true},
		{"an automation cap, an unpriced step", sessionguard.Facts{AutomationCap: usd(t, "5.00"), AutomationSource: autoSrc, HasUnpricedSteps: true}, true},
		{"past its cap, an unpriced step", sessionguard.Facts{SpentUSD: *usd(t, "9.00"), RepoCap: usd(t, "5.00"), RepoSource: repoSrc, HasUnpricedSteps: true}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sessionguard.UnpricedSpendUnseen(tc.facts); got != tc.wantTold {
				t.Fatalf("UnpricedSpendUnseen = %v, want %v", got, tc.wantTold)
			}
		})
	}
}

// TestDecide_UnpricedSpendIsNeverARefusal: an unpriced step refuses no
// turn, for any origin (the owner, 2026-12-08), and is never added to the
// spend the cap compares; a session the cap does refuse carries the fact on
// its refusal.
func TestDecide_UnpricedSpendIsNeverARefusal(t *testing.T) {
	t.Parallel()
	for _, origin := range []sessionguard.Origin{sessionguard.OriginPerson, sessionguard.OriginAutomatic, sessionguard.OriginDispatch} {
		t.Run(origin.String(), func(t *testing.T) {
			t.Parallel()
			under := sessionguard.Facts{SessionID: sessionA, SpentUSD: *usd(t, "4.99"), RepoCap: usd(t, "5.00"), RepoSource: repoSrc, Turns: 3, HasUnpricedSteps: true}
			admission, refusal := sessionguard.Decide(under, origin, roomyBudget)
			if refusal != nil || !admission.Admits(sessionA) {
				t.Fatalf("under its cap with an unpriced step: refusal %v; want admitted", refusal)
			}

			at := under
			at.SpentUSD = *usd(t, "5.00")
			_, refusal = sessionguard.Decide(at, origin, roomyBudget)
			if refusal == nil {
				t.Fatal("at its cap with an unpriced step: admitted; want the cap's refusal")
			}
			if refusal.Spent != at.SpentUSD || !refusal.Unpriced || refusal.Reason != sessionguard.ReasonSpendCap {
				t.Fatalf("refusal = %+v; want the priced spend alone, Unpriced set, reason spend_cap", *refusal)
			}

			priced := at
			priced.HasUnpricedSteps = false
			if _, refusal := sessionguard.Decide(priced, origin, roomyBudget); refusal == nil || refusal.Unpriced {
				t.Fatalf("at its cap with no unpriced step: refusal %v; want one with Unpriced unset", refusal)
			}
		})
	}
}

// TestUnpricedWarningKey: one key a session, ever -- nothing but the
// session in it -- pinned, since a stored warning's message id is derived
// from it.
func TestUnpricedWarningKey(t *testing.T) {
	t.Parallel()
	if want := "urn:narvi:session-guard:unpriced:01020304-0506-0708-090a-0b0c0d0e0f10"; sessionguard.UnpricedWarningKey(sessionA) != want {
		t.Fatalf("key = %q, want %q", sessionguard.UnpricedWarningKey(sessionA), want)
	}
	if sessionguard.UnpricedWarningKey(sessionA) == sessionguard.UnpricedWarningKey(sessionB) {
		t.Fatal("two sessions share the unpriced warning's key")
	}
	refusal := sessionguard.Refusal{Reason: sessionguard.ReasonSpendCap, SessionID: sessionA, Cap: 1_000_000, Spent: 1_000_000, Source: repoSrc, Turns: 2}
	if sessionguard.UnpricedWarningKey(sessionA) == sessionguard.WarningKey(refusal) {
		t.Fatal("the unpriced warning shares its key with a cap crossing")
	}
}

// TestWarningKey_UnchangedByUnpriced: whether the session has unpriced
// spend is no part of a crossing. A refusal with Unpriced set keeps the
// key, byte for byte, a refusal without it had, so every stored warning id
// stays where it was.
func TestWarningKey_UnchangedByUnpriced(t *testing.T) {
	t.Parallel()
	base := sessionguard.Refusal{Reason: sessionguard.ReasonSpendCap, SessionID: sessionA, Cap: 25_000_000, Spent: 25_000_000, Source: repoSrc, Turns: 7}
	unpriced := base
	unpriced.Unpriced = true
	const want = "urn:narvi:session-guard:spend_cap:01020304-0506-0708-090a-0b0c0d0e0f10:25000000:repo:acme/widgets:7"
	for name, r := range map[string]sessionguard.Refusal{"priced only": base, "with unpriced spend": unpriced} {
		if got := sessionguard.WarningKey(r); got != want {
			t.Errorf("%s: key = %q, want %q", name, got, want)
		}
	}
}

// TestText_SpendCapWithUnpricedSpendSaysSo: a cap refusal of a session with
// unpriced spend says, right after the figure, that part of the spend is
// not in it -- in words true whatever made a step unpriced, so never that
// the session's model has no price -- and a refusal without unpriced spend
// says nothing of it. Every other sentence is the one the refusal always
// had.
func TestText_SpendCapWithUnpricedSpendSaysSo(t *testing.T) {
	t.Parallel()
	const sentence = "Part of its spend was recorded without a price and is not in that figure."
	base := sessionguard.Refusal{Reason: sessionguard.ReasonSpendCap, SessionID: sessionA, Cap: 1_000_000, Spent: 1_400_000, Source: repoSrc}
	unpriced := base
	unpriced.Unpriced = true

	plain, told := sessionguard.Text(base), sessionguard.Text(unpriced)
	if strings.Contains(plain, sentence) || strings.Contains(plain, "price") {
		t.Fatalf("a refusal with no unpriced spend speaks of it: %q", plain)
	}
	figure := "it has spent $1.40, at or past its spend cap of $1.00, set on repository acme/widgets. "
	if !strings.Contains(told, figure+sentence+" A turn already running") {
		t.Fatalf("text %q does not say, right after the figure, %q", told, sentence)
	}
	if strings.Replace(told, sentence+" ", "", 1) != plain {
		t.Fatalf("the sentence is not the only change:\n%q\n%q", told, plain)
	}
	for _, claim := range []string{"no price", "its model", "estimate"} {
		if strings.Contains(told, claim) {
			t.Errorf("text %q claims %q, which a priced model's unfinished step contradicts", told, claim)
		}
	}
	if unpriced.Error() != told {
		t.Error("Error() is not Text()")
	}
}

// TestUnpricedText: the one warning names both things that leave a step
// unpriced and never says the session's model has no price (a model with a
// price leaves a step unpriced when it ends before its cost is known); it
// says the session has not failed and that it is not refused for it; it
// names no amount and no cap value, so it stays true after a raise, a clear
// or more unpriced steps; and it says a priced step is counted only while
// its turn runs, since a priced step_finish that lands after its turn ended
// is counted nowhere (§25.15).
func TestUnpricedText(t *testing.T) {
	t.Parallel()
	text := sessionguard.UnpricedText()
	for _, want := range []string{
		"not seen by its spend cap",
		"tokens without a cost above zero",
		"a model with no price here",
		"when it ends before its cost is known",
		"recorded as unpriced, never as $0",
		"the cap compares only priced spend",
		"without being refused for it",
		"The session has not failed.",
		"A step that reports a cost above zero while its turn runs is priced, and counted against the cap.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text %q does not say %q", text, want)
		}
	}
	for _, claim := range []string{"its model has no price", "the session's model", "has spend its", "a cost of zero or none", "estimate", "runs to its end"} {
		if strings.Contains(text, claim) {
			t.Errorf("text %q claims %q", text, claim)
		}
	}
	if amount := regexp.MustCompile(`\$[1-9]|\$0\.|[0-9]+\.[0-9]`); amount.MatchString(text) {
		t.Errorf("text %q names an amount", text)
	}
}
