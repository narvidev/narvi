package addedmodel

// The band (the owner's answer, 2026-12-15): per provider and per price
// kind, from one tenth of the lowest to ten times the highest price of
// that kind among the provider's priced models in the running binary's
// generated catalogue. A cache price of exactly 0 is always in band. A
// price outside it takes a second administrator's confirmation before the
// model is ever probed.
//
// A zero in the catalogue is read as the owner reads a zero on the row:
// no price of that kind, never the lowest price. So a kind every priced
// model leaves at 0 (google's cache write) has no band, and so does every
// kind of a provider with no priced model: any price above 0 of that kind
// is outside. Computed at every write and in Status, from the catalogue
// of the binary that reads it: a band that moves with a pin bump never
// voids a confirmation, since the confirmation is of the figures.

// bandFactor is how far a price may sit from the catalogue's extremes of
// its kind before a second administrator must confirm it.
const bandFactor = 10

// KindBand is the band of one price kind: the lowest and the highest price
// of that kind among the provider's priced models, both above 0.
type KindBand struct {
	Lowest, Highest Micros
}

// Contains reports whether v lies from Lowest/10 to Highest*10, exactly:
// the comparison multiplies, so no bound is rounded.
func (b KindBand) Contains(v Micros) bool {
	return v*bandFactor >= b.Lowest && v <= b.Highest*bandFactor
}

// MinUSD and MaxUSD are the band's bounds in US dollars per million tokens.
func (b KindBand) MinUSD() float64 { return float64(b.Lowest) / (1e6 * bandFactor) }

// MaxUSD is the band's upper bound in US dollars per million tokens.
func (b KindBand) MaxUSD() float64 { return float64(b.Highest*bandFactor) / 1e6 }

// Bands are one provider's bands, by kind. A kind with no entry has no
// band.
type Bands map[PriceKind]KindBand

// Band returns provider's bands from generated: its priced models' prices
// above 0, per kind.
func Band(provider string, generated Catalogue) Bands {
	out := Bands{}
	for _, m := range generated {
		if m.Provider != provider || m.Prices == nil {
			continue
		}
		for _, k := range PriceKinds() {
			v := m.Prices.Of(k)
			if v <= 0 {
				continue
			}
			b, ok := out[k]
			if !ok {
				out[k] = KindBand{Lowest: v, Highest: v}
				continue
			}
			b.Lowest = min(b.Lowest, v)
			b.Highest = max(b.Highest, v)
			out[k] = b
		}
	}
	return out
}

// InBand reports whether price v of kind k is in band: a cache price of 0
// always is; any other price is when its kind has a band that contains it.
func (b Bands) InBand(k PriceKind, v Micros) bool {
	if v == 0 && (k == PriceCacheRead || k == PriceCacheWrite) {
		return true
	}
	kb, ok := b[k]
	return ok && kb.Contains(v)
}

// Outside returns the kinds of p outside the band, in display order; empty
// when every price is in band.
func (b Bands) Outside(p Prices) []PriceKind {
	var out []PriceKind
	for _, k := range PriceKinds() {
		if !b.InBand(k, p.Of(k)) {
			out = append(out, k)
		}
	}
	return out
}
