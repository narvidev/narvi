// Package evallive holds the pure parts of the review bench's live run
// (technical plan §21.5, evals/README.md): the spend ceiling a run is
// given, the meter that charges every model step against it, and the
// reasons a case is not measured by a run. It does no I/O and reads no
// clock; internal/evalbench runs the cases around it.
//
// Every amount is held in integer micro-dollars (sessionguard.MicroUSD),
// so "at the ceiling" is exact: a float would put the boundary between two
// representable values.
package evallive

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// The live run's spend ceiling, in US dollars, as docs/DECISIONS.md
// records it (the live-run spend ceiling: 10 USD by default, 25 USD at
// most); a test pins both to that row. The command has no default:
// a run is given its ceiling explicitly, and the workflow passes
// DefaultCeilingUSD when no input names one.
const (
	DefaultCeilingUSD = 10
	MaxCeilingUSD     = 25
)

const microPerDollar = 1_000_000

// maxCeiling is MaxCeilingUSD in micro-dollars.
const maxCeiling = sessionguard.MicroUSD(MaxCeilingUSD * microPerDollar)

// ceilingPattern is the only text a ceiling is read from: digits and at
// most six decimals, so no sign, exponent, NaN or infinity.
var ceilingPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,6})?$`)

// Why ParseCeiling refuses a ceiling.
var (
	ErrCeilingMissing   = errors.New("evallive: no spend ceiling given; a live run spends money and has no default ceiling")
	ErrCeilingMalformed = errors.New("evallive: the spend ceiling is not a plain amount of US dollars with at most six decimals")
	ErrCeilingZero      = errors.New("evallive: the spend ceiling is zero")
	ErrCeilingAboveMax  = fmt.Errorf("evallive: the spend ceiling is above the maximum of %d USD", MaxCeilingUSD)
)

// Ceiling is a validated spend ceiling: above zero and at most
// MaxCeilingUSD. The zero Ceiling is no valid ceiling; only ParseCeiling
// makes one.
type Ceiling struct {
	amount sessionguard.MicroUSD
}

// ParseCeiling reads a ceiling in US dollars, as `-ceiling-usd` gives it.
// It refuses an empty text, any text but digits with at most six
// decimals, zero, and an amount above MaxCeilingUSD.
func ParseCeiling(text string) (Ceiling, error) {
	if text == "" {
		return Ceiling{}, ErrCeilingMissing
	}
	if !ceilingPattern.MatchString(text) {
		return Ceiling{}, fmt.Errorf("%w: %q", ErrCeilingMalformed, text)
	}
	amount, err := sessionguard.ParseMicroUSD(text)
	if err != nil {
		// Only an amount too large for an int64 of micro-dollars gets
		// here, past the pattern: far above the maximum.
		return Ceiling{}, fmt.Errorf("%w: %q", ErrCeilingAboveMax, text)
	}
	switch {
	case amount == 0:
		return Ceiling{}, ErrCeilingZero
	case amount > maxCeiling:
		return Ceiling{}, fmt.Errorf("%w: %s", ErrCeilingAboveMax, FormatUSD(amount))
	}
	return Ceiling{amount: amount}, nil
}

// Amount is the ceiling in micro-dollars.
func (c Ceiling) Amount() sessionguard.MicroUSD { return c.amount }

// String prints the ceiling as FormatUSD does.
func (c Ceiling) String() string { return FormatUSD(c.amount) }

// usdPattern is how a recorded set writes an amount: six decimals, always.
var usdPattern = regexp.MustCompile(`^[0-9]+\.[0-9]{6}$`)

// FormatUSD prints an amount as US dollars with exactly six decimals
// ("1.200000"), the form a recorded set's live block carries. A run's
// amounts are never negative; one would print its sign.
func FormatUSD(m sessionguard.MicroUSD) string {
	sign, u := "", uint64(m)
	if m < 0 {
		sign, u = "-", -u
	}
	return fmt.Sprintf("%s%d.%06d", sign, u/microPerDollar, u%microPerDollar)
}

// ParseUSD reads an amount FormatUSD printed, and refuses any other form.
func ParseUSD(text string) (sessionguard.MicroUSD, error) {
	if !usdPattern.MatchString(text) {
		return 0, fmt.Errorf("evallive: amount %q is not US dollars with exactly six decimals", text)
	}
	return sessionguard.ParseMicroUSD(text)
}

// Reason is why a live run did not measure a case, and, for the three
// that end the run (Stops), why the run stopped.
type Reason string

const (
	// ReasonCeiling means the case was in flight when a step brought the
	// run's spend to its ceiling. The run stops.
	ReasonCeiling Reason = "ceiling"
	// ReasonUnpriced means a step of the case spent tokens with no price, so
	// the meter could no longer prove the ceiling held. The run stops.
	ReasonUnpriced Reason = "unpriced"
	// ReasonNotReached means the run had stopped before the case's turn.
	ReasonNotReached Reason = "not_reached"
	// ReasonNotSelected means the run's case filter left the case out.
	ReasonNotSelected Reason = "not_selected"
	// ReasonRunDeadline means the run's own deadline passed before or while
	// the case ran. The run stops.
	ReasonRunDeadline Reason = "run_deadline"
	// ReasonExecutorFailed means the executor failed: before the case's
	// first model step (boot, configuration, its own checks, a turn that
	// never reached a model), or after it with no verdict posted. A failure
	// of the bench, not of the reviewer.
	ReasonExecutorFailed Reason = "executor_failed"
	// ReasonRuntimeConfig means the case's head holds the runtime's own
	// configuration, which would merge over the bench's.
	ReasonRuntimeConfig Reason = "runtime_config"
	// ReasonCredential means an output of the case held a credential's bytes,
	// so all of its outputs were dropped.
	ReasonCredential Reason = "credential"
)

// Reasons lists every reason, in a fixed order.
func Reasons() []Reason {
	return []Reason{ReasonCeiling, ReasonUnpriced, ReasonNotReached, ReasonNotSelected, ReasonRunDeadline,
		ReasonExecutorFailed, ReasonRuntimeConfig, ReasonCredential}
}

// Known reports whether r is one of Reasons.
func (r Reason) Known() bool {
	for _, k := range Reasons() {
		if r == k {
			return true
		}
	}
	return false
}

// Stops reports whether r ends the run: a run's "stopped" is "" or one of
// these.
func (r Reason) Stops() bool {
	return r == ReasonCeiling || r == ReasonUnpriced || r == ReasonRunDeadline
}
