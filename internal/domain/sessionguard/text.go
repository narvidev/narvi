package sessionguard

import "fmt"

// Text is what every surface tells a person about r: the REST body and
// the MCP tool error, the reply on the chat surface, the issue tracker and
// the code host, the session's persisted warning and its one outbox notice,
// and, inside a workflow run's escalation notice, why the run stopped. Every
// sentence holds on every path that emits it: it names the spend and the
// cap and where the cap was set; says that a turn already running when a
// session reaches its cap is left to finish and counted, so the spend shown
// can be past the cap, and that the recorded figure is a lower bound of the
// bill -- without claiming a turn reached the cap, which a cap set below
// the spend already recorded never has; says the guard fails no session and
// cancels no turn -- never that the session has not failed, which a path
// that emits the text can make it for another cause: a review attempt the
// guard refused a reminder for is failed by §36.2's backstop for its missing
// verdict, and the session reads that turn; claims nothing about a sandbox
// the session may not have; and gives the remedy.
//
// A refusal of a session with unpriced spend (Refusal.Unpriced) says, after
// the figure, that part of the spend is not in it, since the refusal also
// travels to surfaces where the session's unpriced warning is not seen.
//
// A ReasonNoProgress refusal's text (noProgressText) names the window and
// its quantities instead, and its remedy is a person's own act, not a raise.
func Text(r Refusal) string {
	switch r.Reason {
	case ReasonNoProgress:
		return noProgressText(r)
	case ReasonSpendCap:
		unpriced := ""
		if r.Unpriced {
			unpriced = unpricedRefusalSentence + " "
		}
		return fmt.Sprintf("This session has stopped taking new turns: it has spent %s, at or past its spend cap of %s, set on %s. "+
			"%s"+
			"A turn already running when a session reaches its cap is left to finish and its cost is counted, so the spend shown can be past the cap, "+
			"and the recorded figure is a lower bound of the bill. The guard fails no session and cancels no turn. "+
			"An administrator can raise the cap to let it take turns again.",
			r.Spent, r.Cap, capSourceText(r.Source), unpriced)
	default:
		return fmt.Sprintf("This session has stopped taking new turns (%s).", r.Reason)
	}
}

// capSourceText names where a cap was set, inside Text's sentence.
func capSourceText(s CapSource) string {
	switch s.Kind {
	case CapSourceAutomation:
		return fmt.Sprintf("the automation %q", s.Name)
	case CapSourceRepo:
		return "repository " + s.Name
	default:
		return "this session"
	}
}

// unpricedRefusalSentence is what a spend-cap refusal adds for a session
// with unpriced spend: true whatever made a step unpriced -- a model with no
// price here, or a step that ended before its cost was known -- since it
// says only that the step was recorded without a price.
const unpricedRefusalSentence = "Part of its spend was recorded without a price and is not in that figure."

// UnpricedText is the one warning a capped session with unpriced spend is
// given (UnpricedSpendUnseen, at UnpricedWarningKey). Every sentence holds
// whatever made a step unpriced -- a model with no price here, or a step
// that ended before its cost was known, which a model with a price can do
// too -- so it never says the session's model has no price; it names no
// amount and no cap value, so it stays true after a raise, a clear or more
// unpriced steps; it says the session has not failed, which nothing here
// makes it; and it names no refusal, since there is none. Its last sentence
// claims a priced step is counted only while its turn runs: a priced
// step_finish that lands after its turn ended is counted nowhere (§25.15).
func UnpricedText() string {
	return "Part of this session's spend is not seen by its spend cap: at least one of its steps reported tokens without a cost above zero, " +
		"as a step does on a model with no price here, or when it ends before its cost is known. " +
		"Such a step is recorded as unpriced, never as $0, and the cap compares only priced spend, " +
		"so the session can spend past its cap without being refused for it. The session has not failed. " +
		"A step that reports a cost above zero while its turn runs is priced, and counted against the cap."
}
