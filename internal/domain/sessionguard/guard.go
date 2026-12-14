package sessionguard

import (
	"errors"
	"fmt"
	"time"
)

// Reason names why the guard refused a turn. It is also the turn's end
// reason when a queued turn is ended at dispatch (internal/domain/turn's
// EndReason values), the reason key of a refusal's HTTP body, and the
// reason label of session_guard_refused_total.
type Reason string

// ReasonSpendCap is the reason of a session that has spent its cap
// (technical plan §40.1).
const ReasonSpendCap Reason = "spend_cap"

// ErrSpendCapReached is what a ReasonSpendCap Refusal unwraps to, so a
// caller recognizes it with errors.Is.
var ErrSpendCapReached = errors.New("sessionguard: the session has reached its spend cap")

// Origin is who or what asked for the turn being decided.
type Origin int

const (
	// OriginPerson is a person's act through a human surface -- a prompt,
	// a plan approval, a workflow step decision -- and not one made
	// through an MCP client's grant.
	OriginPerson Origin = iota + 1
	// OriginAutomatic is every producer no person asked right then: a
	// workflow's own advance, the automatic re-review, an owed review
	// request's re-run, the release composition review; and a turn an MCP
	// client or a bot-attributed caller asked for.
	OriginAutomatic
	// OriginDispatch is a queued turn about to be dispatched: the second
	// check, made whoever created it.
	OriginDispatch
)

// String names the origin for logs.
func (o Origin) String() string {
	switch o {
	case OriginPerson:
		return "person"
	case OriginAutomatic:
		return "automatic"
	case OriginDispatch:
		return "dispatch"
	default:
		return fmt.Sprintf("Origin(%d)", int(o))
	}
}

// The kinds of thing a cap is set on.
const (
	CapSourceRepo       = "repo"
	CapSourceAutomation = "automation"
)

// CapSource is where a session's effective cap was set: a repository
// (Kind CapSourceRepo, Name and ID its owner/name) or an automation (Kind
// CapSourceAutomation, Name its name, ID its id).
type CapSource struct {
	Kind string
	Name string
	ID   string
}

// Facts is what the guard reads about one session, in the transaction that
// holds the session's row lock: what it has spent, and the caps that apply
// to it.
type Facts struct {
	// SessionID is the session the facts are about.
	SessionID [16]byte
	// ObservedAt is the database's own instant of the read.
	ObservedAt time.Time
	// SpentUSD is SUM(cost_usd) over the session's dispatched turns: a
	// lower bound of what it cost (technical plan §25.15).
	SpentUSD MicroUSD
	// AutomationCap is the session spend cap of the automation that created
	// the session, nil when none did or it sets none.
	AutomationCap    *MicroUSD
	AutomationSource CapSource
	// RepoCap is the strictest session spend cap among the session's
	// repositories, nil when none sets one.
	RepoCap    *MicroUSD
	RepoSource CapSource
	// Turns is how many turns the session has: every turn it was ever
	// admitted, whatever became of it. Turns are never deleted, and a turn
	// exists only once the guard admitted it, so the count grows exactly
	// when the session is admitted a turn -- it names the crossing a
	// refusal belongs to (WarningKey).
	Turns int64
	// HasUnpricedSteps is whether at least one step of the session was
	// recorded unpriced: its tokens arrived without a cost above zero, as a
	// step's do on a model with no price here, or when it ends before its
	// cost is known (technical plan §25.15). Such a step is in no sum, so
	// SpentUSD never includes it, as anything: the cap cannot see it, and
	// the guard only says so (UnpricedSpendUnseen), never refuses for it.
	HasUnpricedSteps bool
	// Window is the session's current no-progress window: its start, what
	// opened it, and the turns, agent time and priced spend since
	// (technical plan §40.3's amendment), read in the same statement.
	Window Window
}

// EffectiveCap is the cap the session is held to, and where it was set:
// the automation's own when it sets one -- even above its repository's,
// since both are written by an administrator alone -- and the strictest of
// its repositories' otherwise. nil when no cap applies.
func (f Facts) EffectiveCap() (*MicroUSD, CapSource) {
	if f.AutomationCap != nil {
		return f.AutomationCap, f.AutomationSource
	}
	if f.RepoCap != nil {
		return f.RepoCap, f.RepoSource
	}
	return nil, CapSource{}
}

// Refusal is the guard's answer for a turn the session may not take. It is
// an error, and unwraps to the sentinel of its reason (ErrSpendCapReached,
// ErrNoProgress), so it travels through every caller's error chain and is
// recognized there with errors.Is, or read whole with AsRefusal.
type Refusal struct {
	Reason    Reason
	SessionID [16]byte
	// Cap and Spent are the effective cap and the recorded spend the
	// decision compared: a ReasonSpendCap refusal's.
	Cap   MicroUSD
	Spent MicroUSD
	// Source is where Cap was set.
	Source CapSource
	// Turns is Facts.Turns at the refusal: the crossing it belongs to.
	Turns int64
	// Unpriced is Facts.HasUnpricedSteps at the refusal: part of the
	// session's spend was recorded without a price and is not in Spent.
	// Text says so; WarningKey ignores it, so it never makes a crossing.
	Unpriced bool
	// Window, Budget and Exceeded are a ReasonNoProgress refusal's: the
	// session's window as read, the budget it was compared against, and
	// every quantity at or past its budget (Window.Exceeded), never empty
	// for that reason.
	Window   Window
	Budget   NoProgressBudget
	Exceeded []Quantity
}

// Error is the refusal's text: what every surface tells a person (Text).
func (r *Refusal) Error() string { return Text(*r) }

// Unwrap returns the sentinel of the refusal's reason.
func (r *Refusal) Unwrap() error {
	switch r.Reason {
	case ReasonSpendCap:
		return ErrSpendCapReached
	case ReasonNoProgress:
		return ErrNoProgress
	default:
		return nil
	}
}

// AsRefusal returns the Refusal err carries, if any.
func AsRefusal(err error) (*Refusal, bool) {
	var r *Refusal
	if errors.As(err, &r) && r != nil {
		return r, true
	}
	return nil, false
}

// Admission is the proof a turn of one session was admitted: the argument
// postgres.TurnStore.CreateAndArmDispatch requires. Its fields are
// unexported, so outside this package one is had only from Decide or
// AdmitNewSession; the zero value admits nothing.
type Admission struct {
	sessionID [16]byte
	ok        bool
}

// Admits reports whether a admits a turn of sessionID.
func (a Admission) Admits(sessionID [16]byte) bool {
	return a.ok && a.sessionID == sessionID
}

// Decide is the guard's decision for one turn of f's session. The cap is
// checked first, for every origin: a session whose recorded spend is at or
// past its effective cap is refused (ReasonSpendCap), compared in
// micro-dollars. Then, for a turn the no-progress budget binds -- an
// automatic producer, a turn an MCP client or a bot-attributed caller asked
// for, a queued turn's dispatch (BoundByNoProgress) -- a session whose
// window holds any quantity at or past its budget is refused
// (ReasonNoProgress), naming each one reached. A person's own act is never
// refused by the budget. Otherwise the turn is admitted.
func Decide(f Facts, origin Origin, budget NoProgressBudget) (Admission, *Refusal) {
	if limit, source := f.EffectiveCap(); limit != nil && f.SpentUSD >= *limit {
		return Admission{}, &Refusal{
			Reason:    ReasonSpendCap,
			SessionID: f.SessionID,
			Cap:       *limit,
			Spent:     f.SpentUSD,
			Source:    source,
			Turns:     f.Turns,
			Unpriced:  f.HasUnpricedSteps,
		}
	}
	// The absolute session bounds (technical plan §40.3's
	// MaxTurnsPerSession and SessionWallClock), when they land, are checked
	// here: after the cap, before the no-progress budget.
	if BoundByNoProgress(origin) {
		if exceeded := f.Window.Exceeded(budget); len(exceeded) > 0 {
			return Admission{}, &Refusal{
				Reason:    ReasonNoProgress,
				SessionID: f.SessionID,
				Turns:     f.Turns,
				Unpriced:  f.HasUnpricedSteps,
				Window:    f.Window,
				Budget:    budget,
				Exceeded:  exceeded,
			}
		}
	}
	return Admission{sessionID: f.SessionID, ok: true}, nil
}

// UnpricedSpendUnseen reports whether part of f's session's spend is
// outside its cap: an effective cap, and at least one unpriced step. It
// decides nothing about admission -- an unpriced step is never a refusal
// (the owner, 2026-12-08) -- only whether the session is told so, once
// (UnpricedWarningKey, UnpricedText). A session with no cap is never told:
// nothing it spends is held to one.
func UnpricedSpendUnseen(f Facts) bool {
	limit, _ := f.EffectiveCap()
	return limit != nil && f.HasUnpricedSteps
}

// UnpricedWarningKey is the stable name of the one warning that tells a
// capped session its unpriced spend is outside its cap: the session alone,
// so the warning is stored once, ever, however many unpriced steps, turns,
// admissions or caps follow. Its text names no amount and no cap value, so
// it stays true through all of them.
func UnpricedWarningKey(sessionID [16]byte) string {
	return "urn:narvi:session-guard:unpriced:" + formatSessionID(sessionID)
}

// AdmitNewSession admits the first turn of sessionID, a session created in
// the same transaction that creates the turn: it has no turn yet, so it
// has spent nothing, and no cap above zero -- the only kind a cap can be --
// can refuse it. Only the session-creation transaction calls it
// (httpapi's CreateSessionOnTx), which a source scan keeps so.
func AdmitNewSession(sessionID [16]byte) Admission {
	return Admission{sessionID: sessionID, ok: true}
}

// WarningKey is the stable name of one crossing of the guard: the session,
// the reason, what the decision compared against -- for the cap, its value
// and where it was set; for the no-progress budget, the window's start --
// and the session's turn count (Refusal.Turns).
//
// A crossing is the session refused after it was last admitted a turn,
// under one cap. Every refusal of the same crossing has the same key, so
// the warning it records (internal/app/turnguard derives its message id
// from this key) is stored once however many turns are refused: while the
// session is refused it is admitted nothing, so its turn count holds still,
// and the turn in flight, its re-sends, and the queued turns ended at
// dispatch were all counted before the crossing. Once the session is
// admitted a turn again -- the cap raised, cleared or moved, and a turn
// taken -- its count has grown, so the next refusal is a new crossing even
// at a cap value the session crossed before; and a cap changed to a new
// value or source is a new crossing at once. A cap moved away and back with
// no turn admitted in between is the same crossing: the session took
// nothing in between, and its warning still says what it spent.
//
// A no-progress crossing is the same rule under one window: refused after
// the session was last admitted a turn, since the same observable progress.
// A new window -- a pull request opened or merged, a person's act -- is a
// new crossing even with no turn admitted, and so is a turn admitted since.
// The cap's key is unchanged by the budget, byte for byte, so every stored
// warning keeps its id.
func WarningKey(r Refusal) string {
	if r.Reason == ReasonNoProgress {
		return noProgressKey(r)
	}
	return fmt.Sprintf("urn:narvi:session-guard:%s:%s:%d:%s:%s:%d",
		r.Reason, formatSessionID(r.SessionID), int64(r.Cap), r.Source.Kind, r.Source.ID, r.Turns)
}

// formatSessionID prints id in the canonical 8-4-4-4-12 form.
func formatSessionID(id [16]byte) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}
