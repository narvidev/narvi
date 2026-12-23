package modelrelay

import (
	"math/rand/v2"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// The prices below are in micro-dollars per million tokens: 5_000_000 is 5
// dollars.
var (
	flat = Model{
		ID: "claude-opus-5", ContextWindow: 1_000_000, MaxOutputTokens: 128_000,
		Prices: addedmodel.Prices{Input: 5_000_000, Output: 25_000_000, CacheRead: 500_000, CacheWrite: 6_250_000},
	}
	tiered = Model{
		ID: "claude-haiku-5-5", ContextWindow: 1_000_000, MaxOutputTokens: 128_000,
		Prices: addedmodel.Prices{Input: 100_000, Output: 500_000, CacheRead: 10_000, CacheWrite: 125_000},
		Tiers: []Tier{{InputTokensAbove: 100_000, Prices: addedmodel.Prices{
			Input: 500_000, Output: 2_500_000, CacheRead: 50_000, CacheWrite: 625_000,
		}}},
	}
)

func TestModel_Cost(t *testing.T) {
	t.Parallel()

	usage := func(change func(*Usage)) Usage {
		u := Usage{Model: "claude-opus-5", Geo: "global", Speed: "standard"}
		change(&u)
		return u
	}
	haiku := func(change func(*Usage)) Usage {
		u := usage(change)
		u.Model = "claude-haiku-5-5"
		return u
	}
	price := func(p addedmodel.Micros) addedmodel.Prices { return addedmodel.Prices{Input: p, Output: p} }
	two, twoReversed := tiered, tiered
	two.Tiers = []Tier{{100, price(2_000_000)}, {200, price(3_000_000)}}
	twoReversed.Tiers = []Tier{two.Tiers[1], two.Tiers[0]}
	unpriced := flat
	unpriced.Prices.Output = 0
	huge := flat
	huge.Prices = addedmodel.Prices{Input: addedmodel.MaxPrice, Output: addedmodel.MaxPrice, CacheRead: addedmodel.MaxPrice, CacheWrite: addedmodel.MaxPrice}

	tests := []struct {
		name  string
		model Model
		usage Usage
		want  MicroUSD
		ok    bool
	}{
		{"each category at its price", flat, usage(func(u *Usage) {
			u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.OutputTokens = 1_000, 10_000, 2_000, 400
		}), 5_000 + 5_000 + 12_500 + 10_000, true},
		{"nothing used", flat, usage(func(*Usage) {}), 0, true},
		{"rounded up", flat, usage(func(u *Usage) { u.CacheReadTokens = 1 }), 1, true},
		{"an hour's cache at twice the input", flat, usage(func(u *Usage) {
			u.CacheWriteTokens, u.CacheWrite1hTokens = 3_000, 1_000
		}), 2_000*6.25 + 1_000*10, true},
		{"in the US", flat, usage(func(u *Usage) { u.InputTokens, u.Geo = 1_000, "us" }), 5_500, true},
		{"no geography reported", flat, usage(func(u *Usage) { u.InputTokens, u.Geo = 1_000, "" }), 5_500, true},
		{"a model with no choice of geography", flat, usage(func(u *Usage) { u.InputTokens, u.Geo = 1_000, "not_available" }), 5_500, true},
		{"no speed reported", flat, usage(func(u *Usage) { u.InputTokens, u.Speed = 1_000, "" }), 5_000, true},
		{"the model's dated form", flat, usage(func(u *Usage) { u.InputTokens, u.Model = 1_000, "claude-opus-5-20260401" }), 5_000, true},

		{"at the tier's threshold", tiered, haiku(func(u *Usage) { u.InputTokens, u.OutputTokens = 100_000, 1_000 }), 10_000 + 500, true},
		{"past it", tiered, haiku(func(u *Usage) { u.InputTokens, u.OutputTokens = 100_001, 1_000 }), 50_001 + 2_500, true},
		{"past it by what the cache read", tiered, haiku(func(u *Usage) { u.InputTokens, u.CacheReadTokens = 1, 100_000 }), 5_001, true},
		{"past it by what the cache wrote", tiered, haiku(func(u *Usage) { u.InputTokens, u.CacheWriteTokens = 1, 100_000 }), 62_501, true},
		{"between two thresholds", two, haiku(func(u *Usage) { u.InputTokens = 200 }), 400, true},
		{"past both", two, haiku(func(u *Usage) { u.InputTokens = 201 }), 603, true},
		{"past both, listed the other way", twoReversed, haiku(func(u *Usage) { u.InputTokens = 201 }), 603, true},

		{"past 64 bits before the division", huge, usage(func(u *Usage) { u.InputTokens, u.OutputTokens = 10_000_000, 10_000_000 }), 19_999_999_999_980, true},

		{"another model", flat, usage(func(u *Usage) { u.Model = "claude-opus-4-8" }), 0, false},
		{"a longer model name", flat, usage(func(u *Usage) { u.Model = "claude-opus-5-5" }), 0, false},
		{"another model's dated form", flat, usage(func(u *Usage) { u.Model = "claude-opus-4-20260401" }), 0, false},
		{"a date too long", flat, usage(func(u *Usage) { u.Model = "claude-opus-5-202604011" }), 0, false},
		{"a date that is not one", flat, usage(func(u *Usage) { u.Model = "claude-opus-5-2026040a" }), 0, false},
		{"no dash before the date", flat, usage(func(u *Usage) { u.Model = "claude-opus-5020260401" }), 0, false},
		{"no model", flat, usage(func(u *Usage) { u.Model = "" }), 0, false},
		{"fast", flat, usage(func(u *Usage) { u.Speed = "fast" }), 0, false},
		{"an unknown geography", flat, usage(func(u *Usage) { u.Geo = "eu" }), 0, false},
		{"something beside the tokens", flat, usage(func(u *Usage) { u.Extra = true }), 0, false},
		{"a negative count", flat, usage(func(u *Usage) { u.InputTokens, u.OutputTokens = 10, -1 }), 0, false},
		{"a count no request reaches", flat, usage(func(u *Usage) { u.InputTokens = 1<<32 + 1 }), 0, false},
		{"more kept an hour than written", flat, usage(func(u *Usage) { u.CacheWriteTokens, u.CacheWrite1hTokens = 1, 2 }), 0, false},
		{"an unpriced model", unpriced, usage(func(u *Usage) { u.InputTokens = 1 }), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := tt.model.Cost(tt.usage); got != tt.want || ok != tt.ok {
				t.Errorf("Cost(%+v) = %d, %v, want %d, %v", tt.usage, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestModel_Priced(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*Model)
		want   bool
	}{
		{"every price", func(*Model) {}, true},
		{"a free cache", func(m *Model) { m.Prices.CacheRead, m.Prices.CacheWrite = 0, 0 }, true},
		{"no input price", func(m *Model) { m.Prices.Input = 0 }, false},
		{"no output price", func(m *Model) { m.Prices.Output = 0 }, false},
		{"a negative cache read", func(m *Model) { m.Prices.CacheRead = -1 }, false},
		{"a negative cache write", func(m *Model) { m.Prices.CacheWrite = -1 }, false},
		{"a tier with no price", func(m *Model) { m.Tiers = []Tier{{InputTokensAbove: 5}} }, false},
		{"a tier below zero", func(m *Model) { m.Tiers = []Tier{{InputTokensAbove: -1, Prices: m.Prices}} }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := tiered
			tt.change(&m)
			if got := m.Priced(); got != tt.want {
				t.Errorf("Priced() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestModel_MaxCost(t *testing.T) {
	t.Parallel()

	cheaperPastIt := tiered
	cheaperPastIt.Prices, cheaperPastIt.Tiers = tiered.Tiers[0].Prices, []Tier{{InputTokensAbove: 100_000, Prices: tiered.Prices}}
	unknownWindow := flat
	unknownWindow.ContextWindow = 0
	dearRead := flat
	dearRead.Prices.CacheRead = 7_000_000

	tests := []struct {
		name          string
		model         Model
		input, output int64
		want          MicroUSD
	}{
		{"the cache's write and the US", flat, 1_000, 100, (6_250 + 2_500) * 11 / 10},
		{"a cache read dearer than the write", dearRead, 1_000, 0, 7_700},
		{"rounded up", flat, 1, 0, 7},
		{"no more than the window", flat, 5_000_000, 0, 6_875_000},
		{"a window not known", unknownWindow, 5_000_000, 0, 34_375_000},
		{"at a tier's threshold", tiered, 100_000, 1_000, (12_500 + 500) * 11 / 10},
		{"past it, the output too", tiered, 100_001, 1_000, 71_501},
		{"past it into a cheaper tier", cheaperPastIt, 100_001, 1_000, 71_501},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.model.maxCost(tt.input, tt.output); got != tt.want {
				t.Errorf("maxCost(%d, %d) = %d, want %d", tt.input, tt.output, got, tt.want)
			}
		})
	}
}

// TestModel_MaxCostBoundsEveryUsage draws models and the usages a bounded
// request can come back with: none may cost more than the bound.
func TestModel_MaxCostBoundsEveryUsage(t *testing.T) {
	t.Parallel()

	r := rand.New(rand.NewPCG(283, 1))
	price := func() addedmodel.Micros { return addedmodel.Micros(1 + r.Int64N(100_000_000)) }
	prices := func() addedmodel.Prices {
		return addedmodel.Prices{Input: price(), Output: price(), CacheRead: price(), CacheWrite: price()}
	}
	reached := map[int]int{}
	for range 200_000 {
		m := Model{ID: "m", ContextWindow: r.Int64N(3) * 100_000, Prices: prices()}
		for i := range r.IntN(4) {
			m.Tiers = append(m.Tiers, Tier{InputTokensAbove: int64(i+1) * 50_000, Prices: prices()})
		}
		r.Shuffle(len(m.Tiers), func(i, j int) { m.Tiers[i], m.Tiers[j] = m.Tiers[j], m.Tiers[i] })
		input, output := r.Int64N(300_000), r.Int64N(MaxOutputTokens)
		bound := m.maxCost(input, output)

		// The provider refuses an input past the window, so none is used.
		if m.ContextWindow > 0 {
			input = min(input, m.ContextWindow)
		}
		if r.IntN(2) == 0 {
			input = r.Int64N(input + 1)
		}
		u := Usage{Model: "m", OutputTokens: r.Int64N(output + 1), Geo: []string{"", "us", "global"}[r.IntN(3)]}
		u.CacheReadTokens = r.Int64N(input + 1)
		u.CacheWriteTokens = r.Int64N(input - u.CacheReadTokens + 1)
		u.InputTokens = input - u.CacheReadTokens - u.CacheWriteTokens
		cost, ok := m.Cost(u)
		if !ok || cost > bound {
			t.Fatalf("Cost(%+v) = %d, %v, over maxCost = %d on %+v", u, cost, ok, bound, m)
		}
		tier := 0
		for _, t := range m.Tiers {
			if input > t.InputTokensAbove {
				tier++
			}
		}
		reached[tier]++
	}
	for tier := range 4 {
		if reached[tier] < 1_000 {
			t.Errorf("only %d usages past %d thresholds: the draw proves nothing there", reached[tier], tier)
		}
	}
}
