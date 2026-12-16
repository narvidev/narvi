package evallive

import (
	"math"
	"strconv"
	"strings"

	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// Decision is what a charge tells the run: go on, or stop, and why.
type Decision int

const (
	// Continue means the run's spend is below its ceiling and every step so
	// far was priced.
	Continue Decision = iota
	// StopCeiling means a step brought the run's spend to its ceiling or
	// above.
	StopCeiling
	// StopUnpriced means a step spent tokens with no price, so the meter can
	// no longer prove the ceiling holds.
	StopUnpriced
)

// Reason is the not-measured reason of the case in flight when the run
// stopped with d; "" for Continue.
func (d Decision) Reason() Reason {
	switch d {
	case StopCeiling:
		return ReasonCeiling
	case StopUnpriced:
		return ReasonUnpriced
	default:
		return ""
	}
}

// Meter charges a live run's model steps against its ceiling. It is not
// safe for concurrent use: internal/evalbench holds it under a mutex.
//
// Every step_finish of a case's turn and of its sub-tasks is charged, and
// classified by production's own rule (turn.ClassifyStepCost): a priced
// step adds its cost, rounded up to the micro-dollar; a step with nothing
// to record adds nothing; an unpriced one (tokens, with no cost or a cost
// of zero) stops the run at once, since OpenCode reports zero for a model
// it does not price and the bench must not read that as free.
//
// The run stops at the first step that brings its spend to the ceiling
// or above; that step counts in Spent, so Spent may pass the ceiling by
// the one step that crossed it. After the stop, every charge adds to
// SpentAfterStop instead, the steps already in flight, reported apart,
// and returns the same stop.
type Meter struct {
	ceiling   sessionguard.MicroUSD
	spent     sessionguard.MicroUSD
	afterStop sessionguard.MicroUSD
	stop      Decision
}

// NewMeter returns a meter with nothing spent, under c.
func NewMeter(c Ceiling) *Meter {
	return &Meter{ceiling: c.amount}
}

// Charge records one step's tokens and cost and returns the run's
// decision.
func (m *Meter) Charge(input, output int, usd *float64) Decision {
	var amount sessionguard.MicroUSD
	unpriced := false
	switch turn.ClassifyStepCost(input, output, usd) {
	case turn.StepPriced:
		amount = microsUp(*usd)
	case turn.StepUnpriced:
		unpriced = true
	}
	if m.stop != Continue {
		m.afterStop = addSaturating(m.afterStop, amount)
		return m.stop
	}
	if unpriced {
		m.stop = StopUnpriced
		return m.stop
	}
	m.spent = addSaturating(m.spent, amount)
	if m.spent >= m.ceiling {
		m.stop = StopCeiling
	}
	return m.stop
}

// Ceiling is the meter's ceiling, in micro-dollars.
func (m *Meter) Ceiling() sessionguard.MicroUSD { return m.ceiling }

// Spent is what the steps charged before the stop cost, the step that
// stopped the run included.
func (m *Meter) Spent() sessionguard.MicroUSD { return m.spent }

// SpentAfterStop is what the steps charged after the stop cost: steps
// already in flight when the run stopped. Unpriced ones among them add
// nothing.
func (m *Meter) SpentAfterStop() sessionguard.MicroUSD { return m.afterStop }

// Stop is Continue until the run stops, then the decision that stopped
// it.
func (m *Meter) Stop() Decision { return m.stop }

// microsUp converts a positive cost in US dollars to micro-dollars,
// rounded up, from the shortest decimal that reads back as usd: the
// figure the runtime reported, not its binary approximation, so 0.4 is
// 400000 and never 400001. A cost too large for an int64 saturates.
func microsUp(usd float64) sessionguard.MicroUSD {
	if !(usd < math.MaxInt64/microPerDollar) {
		return math.MaxInt64
	}
	whole, frac, _ := strings.Cut(strconv.FormatFloat(usd, 'f', -1, 64), ".")
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return math.MaxInt64
	}
	micros := sessionguard.MicroUSD(w * microPerDollar)
	roundUp := false
	if len(frac) > 6 {
		roundUp = strings.Trim(frac[6:], "0") != ""
		frac = frac[:6]
	}
	if frac != "" {
		f, err := strconv.ParseInt(frac+strings.Repeat("0", 6-len(frac)), 10, 64)
		if err != nil {
			return math.MaxInt64
		}
		micros = addSaturating(micros, sessionguard.MicroUSD(f))
	}
	if roundUp {
		micros = addSaturating(micros, 1)
	}
	return micros
}

// addSaturating adds two non-negative amounts, saturating at the largest
// one an int64 holds.
func addSaturating(a, b sessionguard.MicroUSD) sessionguard.MicroUSD {
	if b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}
