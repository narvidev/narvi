package modelrelay

import (
	"math/big"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// MicroUSD is an amount of money in whole micro-dollars.
type MicroUSD int64

// Tier is the prices that replace a model's base prices for a whole request
// whose input tokens, cached ones included, exceed InputTokensAbove.
type Tier struct {
	InputTokensAbove int64
	Prices           addedmodel.Prices
}

// Model is what the relay knows of a model it may call. ContextWindow and
// MaxOutputTokens are 0 when unknown: an administrator's own declaration for
// a model added in Settings is not the provider's, so the caller leaves it
// out and no bound rests on it.
type Model struct {
	// ID is the model's id in the provider's API.
	ID              string
	ContextWindow   int64
	MaxOutputTokens int64
	Prices          addedmodel.Prices
	Tiers           []Tier
}

// Priced reports whether every price a call could be charged at is known: a
// model with no input or output price is never free, it is not callable.
func (m Model) Priced() bool {
	ok := func(p addedmodel.Prices) bool {
		return p.Input > 0 && p.Output > 0 && p.CacheRead >= 0 && p.CacheWrite >= 0
	}
	for _, t := range m.Tiers {
		if t.InputTokensAbove < 0 || !ok(t.Prices) {
			return false
		}
	}
	return ok(m.Prices)
}

// pricesFor is the prices of a request of input tokens: the tier with the
// highest threshold it exceeds, or the base prices.
func (m Model) pricesFor(input int64) addedmodel.Prices {
	prices, above := m.Prices, int64(-1)
	for _, t := range m.Tiers {
		if input > t.InputTokensAbove && t.InputTokensAbove > above {
			prices, above = t.Prices, t.InputTokensAbove
		}
	}
	return prices
}

// The multipliers of the provider's prices that no catalogue carries.
const (
	// usGeoNum over usGeoDen is what inference kept in the US costs over
	// the same tokens anywhere, on every token category. A request that
	// names no geography runs in its workspace's default one, which the
	// relay does not know before the answer.
	usGeoNum, usGeoDen = 11, 10
	// cacheWrite1hFactor is a one-hour cache write over the input price;
	// a five-minute one is the catalogue's CacheWrite.
	cacheWrite1hFactor = 2
)

// Geographies usage.inference_geo reports. geoNotAvailable is the
// provider's word for a model that has no choice of geography.
const (
	geoGlobal       = "global"
	geoUS           = "us"
	geoNotAvailable = "not_available"
)

// Usage is what the provider reports a finished message used. Its token
// counts are disjoint: InputTokens leaves out what was read from the cache
// and what was written to it, and CacheWriteTokens includes
// CacheWrite1hTokens.
type Usage struct {
	// Model is the model that answered, as the provider names it.
	Model              string
	InputTokens        int64
	CacheReadTokens    int64
	CacheWriteTokens   int64
	CacheWrite1hTokens int64
	OutputTokens       int64
	// Geo and Speed are the provider's words, "" when it reports none.
	Geo, Speed string
	// Extra is set when the usage names something the token counts do not
	// cover: a tool the provider ran, or a second model attempt.
	Extra bool
}

// TotalInput is every input token of the request, the count a price tier is
// chosen on.
func (u Usage) TotalInput() int64 {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// maxTokens bounds a token count this package prices, far over any context
// window, so a cost always fits in a MicroUSD.
const maxTokens = 1 << 32

// Cost is what u cost on m, rounded up to a whole micro-dollar. ok is false
// for a usage m's prices do not describe: another model answered, the
// request ran in a fast mode or an unknown geography, something beside the
// tokens was billed, or a count is not one. The caller then charges the
// call's reservation. The cost is the usage's own, never held to the
// reservation: a call that cost more than its bound says so.
func (m Model) Cost(u Usage) (cost MicroUSD, ok bool) {
	if !m.Priced() || u.Extra || !answers(m.ID, u.Model) {
		return 0, false
	}
	if u.Speed != "" && u.Speed != "standard" {
		return 0, false
	}
	for _, n := range []int64{u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.CacheWrite1hTokens, u.OutputTokens} {
		if n < 0 || n > maxTokens {
			return 0, false
		}
	}
	if u.CacheWrite1hTokens > u.CacheWriteTokens {
		return 0, false
	}
	num, den := int64(1), int64(1)
	switch u.Geo {
	case geoGlobal:
	case geoUS, geoNotAvailable, "":
		// A usage that names no geography may have run in the US. A model
		// with no choice of one is at the standard price: a tenth less.
		num, den = usGeoNum, usGeoDen
	default:
		return 0, false
	}
	p := m.pricesFor(u.TotalInput())
	return charge(num, den,
		line{u.InputTokens, p.Input},
		line{u.CacheReadTokens, p.CacheRead},
		line{u.CacheWriteTokens - u.CacheWrite1hTokens, p.CacheWrite},
		line{u.CacheWrite1hTokens, cacheWrite1hFactor * p.Input},
		line{u.OutputTokens, p.Output},
	), true
}

// answers reports whether model, the id an answer carries, is the model id
// asked for: the id itself, or its dated form ("-" and eight digits).
func answers(id, model string) bool {
	if model == id {
		return true
	}
	if len(model) != len(id)+9 || model[:len(id)] != id || model[len(id)] != '-' {
		return false
	}
	for _, c := range model[len(id)+1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// maxCost is the most a request of at most input tokens can cost on m with
// output tokens of answer: every input token at the dearest price a request
// that size can reach, written to the five-minute cache or not, and the US
// geography.
func (m Model) maxCost(input, output int64) MicroUSD {
	if m.ContextWindow > 0 {
		// The provider refuses an input longer than the window.
		input = min(input, m.ContextWindow)
	}
	in, out := dearestInput(m.Prices), m.Prices.Output
	for _, t := range m.Tiers {
		if input > t.InputTokensAbove {
			in, out = max(in, dearestInput(t.Prices)), max(out, t.Prices.Output)
		}
	}
	return charge(usGeoNum, usGeoDen, line{input, in}, line{output, out})
}

// dearestInput is the most one input token costs at p.
func dearestInput(p addedmodel.Prices) addedmodel.Micros {
	return max(p.Input, p.CacheRead, p.CacheWrite)
}

// line is a count of tokens at a price per million.
type line struct {
	tokens int64
	price  addedmodel.Micros
}

// charge is the sum of lines times num over den, rounded up. It computes on
// integers of any size: a price and a count each within their bounds can
// still multiply past 64 bits.
func charge(num, den int64, lines ...line) MicroUSD {
	sum := new(big.Int)
	for _, l := range lines {
		sum.Add(sum, new(big.Int).Mul(big.NewInt(l.tokens), big.NewInt(int64(l.price))))
	}
	sum.Mul(sum, big.NewInt(num))
	den *= 1_000_000
	sum.Add(sum, big.NewInt(den-1))
	return MicroUSD(sum.Div(sum, big.NewInt(den)).Int64())
}
