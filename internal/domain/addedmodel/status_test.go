package addedmodel_test

import (
	"errors"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// inBand is a row of anthropic's, every price in the fixture's band, set
// by admin "a1" at revision 3, unconfirmed.
func inBand() addedmodel.Row {
	return addedmodel.Row{
		Provider: "anthropic", ModelID: "claude-next-1",
		Prices: *prices(2, 10, 0.2, 2.5), Revision: 3, PricesSetBy: "a1",
		DefaultEffort: "medium",
	}
}

// outOfBand is inBand with its input a thousand times too high.
func outOfBand() addedmodel.Row {
	r := inBand()
	r.Prices.Input = usd(2000)
	return r
}

func confirmedAt(r addedmodel.Row, revision int32) addedmodel.Row {
	r.PriceConfirmedBy, r.PriceConfirmedRevision = "a2", revision
	return r
}

// TestStatus: every reason alone, then each adjacent pair in precedence
// (retired over superseded over unpriced over awaiting confirmation over
// probe pending). No row is ever active before the probe lands.
func TestStatus(t *testing.T) {
	t.Parallel()
	retired := func(r addedmodel.Row) addedmodel.Row { r.Retired = true; return r }
	listed := func(r addedmodel.Row) addedmodel.Row { r.ModelID = "claude-small"; return r }
	unpriced := func(r addedmodel.Row) addedmodel.Row { r.Prices.Input = 0; return r }
	for _, tc := range []struct {
		name string
		row  addedmodel.Row
		want addedmodel.Reason
	}{
		{"probe pending alone", inBand(), addedmodel.ReasonProbePending},
		{"awaiting confirmation alone", outOfBand(), addedmodel.ReasonAwaitingConfirmation},
		{"unpriced alone (confirmed, so the band does not apply)", confirmedAt(unpriced(inBand()), 3), addedmodel.ReasonUnpriced},
		{"superseded alone", listed(inBand()), addedmodel.ReasonSuperseded},
		{"retired alone", retired(inBand()), addedmodel.ReasonRetired},
		{"confirmed out of band: probe pending", confirmedAt(outOfBand(), 3), addedmodel.ReasonProbePending},
		{"confirmed at an older revision: awaiting", confirmedAt(outOfBand(), 2), addedmodel.ReasonAwaitingConfirmation},
		{"awaiting over probe pending", outOfBand(), addedmodel.ReasonAwaitingConfirmation},
		{"unpriced over awaiting", unpriced(inBand()), addedmodel.ReasonUnpriced},
		{"superseded over unpriced", listed(unpriced(inBand())), addedmodel.ReasonSuperseded},
		{"retired over superseded", retired(listed(inBand())), addedmodel.ReasonRetired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			active, reason := addedmodel.Status(addedmodel.StatusInput{Row: tc.row, Generated: fixture})
			if active || reason != tc.want {
				t.Fatalf("Status = (%v, %s), want (false, %s)", active, reason, tc.want)
			}
		})
	}
}

// TestStatus_NonPositivePriceIsNeverActive: the third defence of the
// exit "a model without an input or output price, or with a negative one,
// cannot be activated": whatever else the row says, Status reads it
// unpriced. Each row is confirmed at its revision and has a probe that
// passed at this pin keeping its default, so without the unpriced arm it
// would read active.
func TestStatus_NonPositivePriceIsNeverActive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*addedmodel.Prices)
	}{
		{"input 0", func(p *addedmodel.Prices) { p.Input = 0 }},
		{"input negative", func(p *addedmodel.Prices) { p.Input = -usd(2) }},
		{"output 0", func(p *addedmodel.Prices) { p.Output = 0 }},
		{"output negative", func(p *addedmodel.Prices) { p.Output = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := confirmedAt(inBand(), 3)
			passed := addedmodel.StatusInput{Row: confirmedAt(inBand(), 3), Generated: fixture, Pin: "p1", Probes: []addedmodel.Probe{passedAt("p1", "medium")}}
			if active, _ := addedmodel.Status(passed); !active {
				t.Fatal("the priced row with a passed probe reads inactive: the case proves nothing")
			}
			tc.edit(&row.Prices)
			passed.Row = row
			if active, reason := addedmodel.Status(passed); active || reason != addedmodel.ReasonUnpriced {
				t.Fatalf("Status = (%v, %s), want (false, unpriced)", active, reason)
			}
		})
	}
}

// TestStatus_OutOfBandAwaitsConfirmation: a price outside the band reads
// awaiting confirmation until a second administrator confirms this
// revision's prices, for every kind, and on a provider with no band.
func TestStatus_OutOfBandAwaitsConfirmation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  func() addedmodel.Row
	}{
		{"input above", func() addedmodel.Row { r := inBand(); r.Prices.Input = usd(30) + 1; return r }},
		{"output below", func() addedmodel.Row { r := inBand(); r.Prices.Output = usd(0.5) - 1; return r }},
		{"cache read above", func() addedmodel.Row { r := inBand(); r.Prices.CacheRead = usd(3) + 1; return r }},
		{"cache write above", func() addedmodel.Row { r := inBand(); r.Prices.CacheWrite = usd(37.5) + 1; return r }},
		{"a provider with no priced model", func() addedmodel.Row { r := inBand(); r.Provider = "openai"; return r }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := tc.row()
			if _, reason := addedmodel.Status(addedmodel.StatusInput{Row: row, Generated: fixture}); reason != addedmodel.ReasonAwaitingConfirmation {
				t.Fatalf("unconfirmed: reason %s, want awaiting_confirmation", reason)
			}
			if _, reason := addedmodel.Status(addedmodel.StatusInput{Row: confirmedAt(row, row.Revision), Generated: fixture}); reason != addedmodel.ReasonProbePending {
				t.Fatalf("confirmed: reason %s, want probe_pending", reason)
			}
		})
	}
}

// TestStatus_SupersededWhenTheCatalogueListsIt: after a pin bump whose
// catalogue lists the row's id, the row reads superseded, whatever else it
// says; under the old catalogue it did not.
func TestStatus_SupersededWhenTheCatalogueListsIt(t *testing.T) {
	t.Parallel()
	row := confirmedAt(outOfBand(), 3)
	if _, reason := addedmodel.Status(addedmodel.StatusInput{Row: row, Generated: fixture}); reason != addedmodel.ReasonProbePending {
		t.Fatalf("before the bump: reason %s, want probe_pending", reason)
	}
	bumped := append(addedmodel.Catalogue{{Provider: "anthropic", ID: "claude-next-1", Prices: prices(2, 10, 0.2, 2.5)}}, fixture...)
	if active, reason := addedmodel.Status(addedmodel.StatusInput{Row: row, Generated: bumped}); active || reason != addedmodel.ReasonSuperseded {
		t.Fatalf("after the bump: (%v, %s), want (false, superseded)", active, reason)
	}
	other := row
	other.Provider = "google"
	if _, reason := addedmodel.Status(addedmodel.StatusInput{Row: other, Generated: bumped}); reason == addedmodel.ReasonSuperseded {
		t.Fatal("the same id under another provider read superseded")
	}
}

func TestCanConfirm(t *testing.T) {
	t.Parallel()
	retired := outOfBand()
	retired.Retired = true
	for _, tc := range []struct {
		name     string
		row      addedmodel.Row
		expected int32
		actor    string
		want     error
	}{
		{"a second administrator confirms", outOfBand(), 3, "a2", nil},
		{"the revision moved", outOfBand(), 2, "a2", addedmodel.ErrRevisionMoved},
		{"retired", retired, 3, "a2", addedmodel.ErrRetired},
		{"the administrator who set the prices", outOfBand(), 3, "a1", addedmodel.ErrSameAdministrator},
		{"every price in band", inBand(), 3, "a2", addedmodel.ErrNothingToConfirm},
		{"already confirmed at this revision", confirmedAt(outOfBand(), 3), 3, "a3", addedmodel.ErrAlreadyConfirmed},
		{"confirmed at an older revision only", confirmedAt(outOfBand(), 2), 3, "a2", nil},
		{"the setter of an in-band row: refused as the setter first", inBand(), 3, "a1", addedmodel.ErrSameAdministrator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := addedmodel.CanConfirm(tc.row, tc.expected, tc.actor, fixture); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("CanConfirm = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestRevise: every revision moves by one; a price edit makes its author
// the setter and voids the confirmation; any other edit keeps the setter
// and carries a confirmation of the current revision to the next.
func TestRevise(t *testing.T) {
	t.Parallel()
	newPrices := *prices(2000, 10, 0.2, 3)
	for _, tc := range []struct {
		name          string
		row           addedmodel.Row
		prices        addedmodel.Prices
		actor         string
		wantSetter    string
		wantConfirmer string
	}{
		{"a price edit by the confirmer voids the confirmation", confirmedAt(outOfBand(), 3), newPrices, "a2", "a2", ""},
		{"a price edit by the setter voids it too", confirmedAt(outOfBand(), 3), newPrices, "a1", "a1", ""},
		{"another edit carries the confirmation", confirmedAt(outOfBand(), 3), outOfBand().Prices, "a2", "a1", "a2"},
		{"another edit of an unconfirmed row", outOfBand(), outOfBand().Prices, "a3", "a1", ""},
		{"a stale confirmation is not carried", confirmedAt(outOfBand(), 2), outOfBand().Prices, "a2", "a1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := addedmodel.Revise(tc.row, tc.prices, tc.actor)
			if got.Revision != tc.row.Revision+1 || got.Prices != tc.prices || got.PricesSetBy != tc.wantSetter || got.PriceConfirmedBy != tc.wantConfirmer {
				t.Fatalf("Revise = %+v, want revision %d, setter %q, confirmer %q", got, tc.row.Revision+1, tc.wantSetter, tc.wantConfirmer)
			}
			if tc.wantConfirmer != "" && (got.PriceConfirmedRevision != got.Revision || !got.Confirmed()) {
				t.Fatalf("Revise = %+v, want the confirmation at the new revision", got)
			}
			if tc.wantConfirmer == "" && (got.PriceConfirmedRevision != 0 || got.Confirmed()) {
				t.Fatalf("Revise = %+v, want no confirmation", got)
			}
		})
	}
}
