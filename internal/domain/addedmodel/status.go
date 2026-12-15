package addedmodel

import (
	"errors"
	"slices"
	"time"
)

// Reason is why an added model is not active at this binary's pin. The
// list is open: a consumer tolerates a value it does not know.
type Reason string

const (
	// ReasonRetired means an administrator retired it. A restore brings it
	// back, as a new revision.
	ReasonRetired Reason = "retired"
	// ReasonSuperseded means the generated catalogue now lists its id, so the
	// generated model serves; the row never does again.
	ReasonSuperseded Reason = "superseded"
	// ReasonUnpriced means its input or output price is not above 0. The API
	// and the table refuse such a row; this is the third defence.
	ReasonUnpriced Reason = "unpriced"
	// ReasonAwaitingConfirmation means a price is outside the band and no
	// second administrator confirmed this revision's prices. It is never
	// probed meanwhile.
	ReasonAwaitingConfirmation Reason = "awaiting_confirmation"
	// ReasonProbePending means no probe at this revision and pin has
	// answered yet: none was queued, one is queued, or the last was
	// inconclusive and a retry is due. The probe the write queued, or the
	// retry, brings it on.
	ReasonProbePending Reason = "probe_pending"
	// ReasonProbeRunning means its probe at this revision and pin is
	// running.
	ReasonProbeRunning Reason = "probe_running"
	// ReasonRuntimeChanged means a probe of this revision passed at
	// another pin, and none at this one has answered: this binary pins
	// another runtime version than the probe ran on. The runner's
	// automatic re-probe brings it back.
	ReasonRuntimeChanged Reason = "runtime_changed"
	// ReasonProbeFailed means the last probe at this revision and pin
	// failed; the probe's reason says why. An edit, or "Probe again",
	// brings it back.
	ReasonProbeFailed Reason = "probe_failed"
	// ReasonProbeInconclusive means the last MaxInconclusive probes at
	// this revision and pin were inconclusive: no retry is queued until an
	// administrator asks again.
	ReasonProbeInconclusive Reason = "probe_inconclusive"
	// ReasonDefaultRemoved means the last probe passed without keeping the
	// default effort: an administrator picks a kept one, a new revision
	// whose probe repeats everything.
	ReasonDefaultRemoved Reason = "default_removed"
)

// Row is what Status, CanConfirm and Revise read of a stored row. The user
// ids are opaque; PriceConfirmedBy is "" when no one confirmed.
type Row struct {
	Provider               string
	ModelID                string
	Prices                 Prices
	Revision               int32
	PricesSetBy            string
	PriceConfirmedBy       string
	PriceConfirmedRevision int32
	Retired                bool
	// DefaultEffort is the row's default effort: a passed probe that did
	// not keep it leaves the row inactive.
	DefaultEffort string
}

// Confirmed reports whether a second administrator confirmed the prices
// of the row's current revision.
func (r Row) Confirmed() bool {
	return r.PriceConfirmedBy != "" && r.PriceConfirmedRevision == r.Revision
}

// StatusInput is what Status reads: the row, the running binary's
// generated catalogue (the band's source and the floor), the binary's pin
// and the probes of the row's current revision.
type StatusInput struct {
	Row       Row
	Generated Catalogue
	// Pin is the pi version this binary pins (piruntime.Pin), the pin
	// Status answers for.
	Pin string
	// Probes are the row's current revision's probes that were not
	// superseded, at every pin, oldest first.
	Probes []Probe
	// MaxInconclusive is AddedModelProbeMaxInconclusive: how many
	// inconclusive probes in a row, at one revision and pin, stop the
	// retries. Below 1 reads as 1.
	MaxInconclusive int
}

// Status reports whether the row may serve at in.Pin and, when it may
// not, why, in this precedence: retired, superseded, unpriced, awaiting
// confirmation; then, from its revision's probes at this pin -- none, and
// one passed at another pin: runtime changed; none: probe pending; the
// latest queued: probe pending; running: probe running; failed: probe
// failed; inconclusive: probe inconclusive once MaxInconclusive in a row
// were, probe pending (a retry is due) before; passed without the default
// effort: default removed; passed: active.
func Status(in StatusInput) (active bool, reason Reason) {
	r := in.Row
	switch {
	case r.Retired:
		return false, ReasonRetired
	case in.Generated.Lists(r.Provider, r.ModelID):
		return false, ReasonSuperseded
	case r.Prices.Input <= 0 || r.Prices.Output <= 0:
		return false, ReasonUnpriced
	case len(Band(r.Provider, in.Generated).Outside(r.Prices)) > 0 && !r.Confirmed():
		return false, ReasonAwaitingConfirmation
	}
	at := probesAt(in.Probes, in.Pin)
	if len(at) == 0 {
		if slices.ContainsFunc(in.Probes, func(p Probe) bool { return p.State == ProbePassed }) {
			return false, ReasonRuntimeChanged
		}
		return false, ReasonProbePending
	}
	switch latest := at[len(at)-1]; latest.State {
	case ProbeRunning:
		return false, ReasonProbeRunning
	case ProbeFailed:
		return false, ReasonProbeFailed
	case ProbeInconclusive:
		if inconclusiveRun(at) >= max(in.MaxInconclusive, 1) {
			return false, ReasonProbeInconclusive
		}
		return false, ReasonProbePending
	case ProbePassed:
		if !slices.Contains(latest.Kept, r.DefaultEffort) {
			return false, ReasonDefaultRemoved
		}
		return true, ""
	default:
		return false, ReasonProbePending
	}
}

// Stored is a stored row as the dispatch and the model catalogue read it:
// what Status reads of it (Row), what a models-file entry declares beside
// it, and its current revision's probes that were not superseded, at every
// pin, oldest first. Name is "" for none.
type Stored struct {
	Row             Row
	Name            string
	DeclaredEfforts []string
	ContextWindow   int64
	Probes          []Probe
}

// Serving reports what in.Row serves at in.Pin: Status's answer and, when
// active, the efforts the latest probe at in.Pin kept, in pi's order --
// the only efforts a models-file entry of it declares. declared bounds
// them: an effort the probe kept that the row no longer declares is never
// served. Nil when it is not active.
func Serving(in StatusInput, declared []string) (served []string, active bool, reason Reason) {
	active, reason = Status(in)
	if !active {
		return nil, false, reason
	}
	at := probesAt(in.Probes, in.Pin)
	kept := at[len(at)-1].Kept
	for _, e := range efforts {
		if slices.Contains(kept, e) && slices.Contains(declared, e) {
			served = append(served, e)
		}
	}
	return served, true, ""
}

// probesAt is probes at pin, in their order.
func probesAt(probes []Probe, pin string) []Probe {
	var out []Probe
	for _, p := range probes {
		if p.State != ProbeSuperseded && p.At(pin) {
			out = append(out, p)
		}
	}
	return out
}

// inconclusiveRun is how many of at's last probes in a row were
// inconclusive.
func inconclusiveRun(at []Probe) int {
	n := 0
	for i := len(at) - 1; i >= 0 && at[i].State == ProbeInconclusive; i-- {
		n++
	}
	return n
}

// AutomaticProbe reports whether the runner queues a probe of in's row on
// its own (technical plan §45.3, decision 24's automatic re-probe), and
// why: runtime_changed when the row reads runtime changed; retry when its
// latest probe at this pin was inconclusive and fewer than
// MaxInconclusive in a row were, not before after -- that probe's end --
// plus the backoff the caller adds. Nothing for any other row: one that
// awaits a person, has a probe pending or running, or answered.
func AutomaticProbe(in StatusInput) (cause ProbeCause, after time.Time, ok bool) {
	_, reason := Status(in)
	switch reason {
	case ReasonRuntimeChanged:
		return CauseRuntimeChanged, time.Time{}, true
	case ReasonProbePending:
		at := probesAt(in.Probes, in.Pin)
		if len(at) == 0 {
			return "", time.Time{}, false
		}
		if latest := at[len(at)-1]; latest.State == ProbeInconclusive {
			return CauseRetry, latest.FinishedAt, true
		}
	}
	return "", time.Time{}, false
}

// The refusals of a confirmation, in CanConfirm's order.
var (
	// ErrRevisionMoved: the row is no longer at the revision the caller
	// confirmed (409); the figures it saw may have changed.
	ErrRevisionMoved = errors.New("the model changed since you read it: read it again")
	// ErrRetired: a retired row is restored before anything else changes
	// on it (409).
	ErrRetired = errors.New("this model is retired: restore it first")
	// ErrSameAdministrator: the administrator who set the prices cannot
	// be the second one (403).
	ErrSameAdministrator = errors.New("another administrator must confirm these prices: you set them")
	// ErrNothingToConfirm: every price is in band (422).
	ErrNothingToConfirm = errors.New("every price is in band: there is nothing to confirm")
	// ErrAlreadyConfirmed: this revision's prices are confirmed (409).
	ErrAlreadyConfirmed = errors.New("these prices are already confirmed")
)

// CanConfirm returns nil when actor may confirm the prices of row's
// revision expected, and otherwise the first refusal: the revision moved,
// the row is retired, actor set the prices, every price is in band, or the
// prices are already confirmed. added_models' CHECK backs the third.
func CanConfirm(row Row, expected int32, actor string, generated Catalogue) error {
	switch {
	case row.Revision != expected:
		return ErrRevisionMoved
	case row.Retired:
		return ErrRetired
	case row.PricesSetBy == actor:
		return ErrSameAdministrator
	case len(Band(row.Provider, generated).Outside(row.Prices)) == 0:
		return ErrNothingToConfirm
	case row.Confirmed():
		return ErrAlreadyConfirmed
	default:
		return nil
	}
}

// Revise returns row at its next revision, with prices set by actor. A
// price change makes actor the prices' setter and voids the confirmation,
// which confirmed the old figures; any other change carries the
// confirmation to the new revision, since it confirmed these figures.
func Revise(row Row, prices Prices, actor string) Row {
	confirmed := row.Confirmed()
	out := row
	out.Revision = row.Revision + 1
	out.PriceConfirmedBy, out.PriceConfirmedRevision = "", 0
	if prices != row.Prices {
		out.Prices = prices
		out.PricesSetBy = actor
		return out
	}
	if confirmed {
		out.PriceConfirmedBy, out.PriceConfirmedRevision = row.PriceConfirmedBy, out.Revision
	}
	return out
}
