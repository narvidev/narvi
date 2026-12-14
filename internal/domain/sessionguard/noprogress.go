package sessionguard

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// ReasonNoProgress is the reason of a session that has run its budget of
// work with no observable progress (technical plan §40.3's amendment): since
// its window opened (Window.Start), the turns it was dispatched, their agent
// time or their priced spend reached this deployment's budget
// (NoProgressBudget). It refuses an automatic producer, a turn an MCP client
// or a bot-attributed caller asked for, and a queued turn's dispatch; never a
// person's own act, which is what resumes the session.
const ReasonNoProgress Reason = "no_progress"

// ErrNoProgress is what a ReasonNoProgress Refusal unwraps to, so a caller
// recognizes it with errors.Is.
var ErrNoProgress = errors.New("sessionguard: the session has run its budget of work without observable progress")

// Quantity names one of the three quantities a no-progress window measures,
// and so one budget a refusal can name as reached (Refusal.Exceeded).
type Quantity string

// The quantities, in the order a refusal names them.
const (
	// QuantityTurns: the turns the server dispatched in the window.
	QuantityTurns Quantity = "turns"
	// QuantityActiveTime: their agent time, each from its dispatch to its
	// completion, or to the read for one still running.
	QuantityActiveTime Quantity = "active_time"
	// QuantitySpend: their priced spend.
	QuantitySpend Quantity = "spend"
)

// NoProgressBudget is how much work a session may do with no observable
// progress before it takes new turns only from a person (technical plan
// §40.3's amendment): one budget for every session of the deployment, set
// in platform.Timeouts (NoProgressActiveTime, NoProgressMaxTurns,
// NoProgressSpendCents) and converted once (Timeouts.NoProgressBudget). A
// session is refused once any one quantity of its window is at or past its
// budget. Every field is above zero in a deployment (platform.Timeouts'
// Validate); a zero field is at once reached, so a budget nobody set refuses
// every automatic turn rather than none.
type NoProgressBudget struct {
	// ActiveTime is the agent time, summed over the window's turns.
	ActiveTime time.Duration
	// Turns is the count of the window's turns.
	Turns int64
	// Spend is the window's priced spend.
	Spend MicroUSD
}

// Window is a session's current no-progress window, as the guard read it:
// its start (sessions.progress_observed_at, migrations/000199) and the
// observable progress that opened it, and the three quantities over the
// session's turns dispatched since that start.
//
// A turn counts once, when the server dispatched it: a re-send of it to a
// new gen or after an interruption keeps its dispatched_at, and a turn never
// dispatched -- pending, or ended at dispatch by the guard or a moved
// context -- counts nothing. Its agent time runs from its dispatch to its
// completion, or to the read's own instant while it still runs, so time the
// session waits on a person is never counted; a turn ended with no
// completion recorded counts none. The spend is priced spend only: a step
// recorded unpriced is in no sum (technical plan §25.15), so a session on a
// model with no price here is bounded by its turns and agent time alone.
type Window struct {
	Start  time.Time
	Kind   ProgressKind
	Turns  int64
	Spent  MicroUSD
	Active time.Duration
}

// Exceeded is every quantity of w at or past its budget in b, in the order
// QuantityTurns, QuantityActiveTime, QuantitySpend; nil when none is.
func (w Window) Exceeded(b NoProgressBudget) []Quantity {
	var out []Quantity
	if w.Turns >= b.Turns {
		out = append(out, QuantityTurns)
	}
	if w.Active >= b.ActiveTime {
		out = append(out, QuantityActiveTime)
	}
	if w.Spent >= b.Spend {
		out = append(out, QuantitySpend)
	}
	return out
}

// BoundByNoProgress reports whether the no-progress budget binds a turn of
// origin: an automatic producer, a turn an MCP client or a bot-attributed
// caller asked for (OriginAutomatic) and a queued turn's dispatch
// (OriginDispatch) are bound; a person's own act never is -- it is the
// resumption the budget waits for (MarksProgress), and refusing it would
// leave the session no remedy.
func BoundByNoProgress(origin Origin) bool {
	return origin == OriginAutomatic || origin == OriginDispatch
}

// noProgressKey is WarningKey for a ReasonNoProgress refusal: the session,
// its window's start in Unix microseconds -- the database's own precision --
// and the session's turn count. A refusal after the session was last
// admitted, in one window, is one crossing; a new window (a pull request
// opened or merged, a person's act) or a turn admitted since is a new one.
func noProgressKey(r Refusal) string {
	return fmt.Sprintf("urn:narvi:session-guard:%s:%s:%d:%d",
		r.Reason, formatSessionID(r.SessionID), r.Window.Start.UnixMicro(), r.Turns)
}

// noProgressText is Text for a ReasonNoProgress refusal. Every sentence
// holds on every path that emits it -- a refused creation, a queued turn
// ended at dispatch, an automatic producer dropped, a workflow run
// escalated: it names when and why the window opened, the three quantities
// and each budget reached; says what counts as observable progress, and that
// nothing the agent reports about itself does; says a turn already running
// is left to finish, without claiming one was; says the guard fails no
// session and cancels no turn -- never that the session has not failed,
// which the refused reminder's path can make it (Text's doc comment); and
// gives the remedy, a person's own act.
func noProgressText(r Refusal) string {
	reached := make([]string, 0, len(r.Exceeded))
	for _, q := range r.Exceeded {
		switch q {
		case QuantityTurns:
			reached = append(reached, turnsText(r.Budget.Turns))
		case QuantityActiveTime:
			reached = append(reached, agentTimeText(r.Budget.ActiveTime)+" of agent time")
		case QuantitySpend:
			reached = append(reached, r.Budget.Spend.String()+" of priced spend")
		}
	}
	budget := "budget"
	if len(reached) > 1 {
		budget = "budgets"
	}
	return fmt.Sprintf("This session now takes new turns only from a person's own act: since %s at %s, it has run %s, %s of agent time and %s of priced spend "+
		"with no observable progress, at or past this deployment's %s of %s. "+
		"Observable progress is a pull request opened or merged, as the code host reports it, or a person's own act; nothing the agent reports about itself counts. "+
		"A turn already running when the budget is reached is left to finish. The guard fails no session and cancels no turn. "+
		"Send it a prompt, approve its plan or decide its workflow step to resume it.",
		windowKindText(r.Window.Kind), r.Window.Start.UTC().Format("2006-01-02 15:04:05 UTC"),
		turnsText(r.Window.Turns), agentTimeText(r.Window.Active), r.Window.Spent,
		budget, joinAnd(reached))
}

// agentTimeText prints d in whole seconds, truncated, as time.Duration's
// String prints a whole number of seconds: "4h0m0s", "15m7s", "42s", "0s".
func agentTimeText(d time.Duration) string {
	secs := int64(d.Seconds())
	if secs < 0 {
		secs = 0
	}
	h, m, sec := secs/3600, secs%3600/60, secs%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%dm%ds", h, m, sec)
	case m > 0:
		return fmt.Sprintf("%dm%ds", m, sec)
	default:
		return fmt.Sprintf("%ds", sec)
	}
}

// windowKindText says what opened a window, inside noProgressText's
// sentence.
func windowKindText(k ProgressKind) string {
	switch k {
	case ProgressSessionStarted:
		return "it started"
	case ProgressPRCreated:
		return "its pull request was opened"
	case ProgressPRMerged:
		return "its pull request was merged"
	case ProgressPersonResumed:
		return "a person last acted on it"
	default:
		return "this budget began to be measured"
	}
}

// turnsText is n turns, singular for one.
func turnsText(n int64) string {
	if n == 1 {
		return "1 turn"
	}
	return fmt.Sprintf("%d turns", n)
}

// joinAnd joins items as "a", "a and b", "a, b and c".
func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	default:
		return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
	}
}
