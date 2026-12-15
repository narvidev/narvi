package addedmodel

import "errors"

// Reason is why an added model is not active at this binary's pin. The
// list is open: the probe adds its own reasons after it.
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
	// ReasonProbePending means no probe passed at this revision and pin.
	ReasonProbePending Reason = "probe_pending"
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
}

// Confirmed reports whether a second administrator confirmed the prices
// of the row's current revision.
func (r Row) Confirmed() bool {
	return r.PriceConfirmedBy != "" && r.PriceConfirmedRevision == r.Revision
}

// StatusInput is what Status reads: the row and the running binary's
// generated catalogue, the band's source and the floor.
type StatusInput struct {
	Row       Row
	Generated Catalogue
}

// Status reports whether the row may serve at this binary's pin and, when
// it may not, why, in this precedence: retired, superseded, unpriced,
// awaiting confirmation, then the probe. Until the probe lands no probe
// ever passed, so a row that clears every other reason reads probe
// pending: no added model is active yet.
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
	default:
		return false, ReasonProbePending
	}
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
