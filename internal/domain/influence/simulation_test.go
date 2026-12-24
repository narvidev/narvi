package influence

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

// The simulations run whole measures against a model whose rates are known,
// their draws from fixed seeds.

const simulated = 2000

// draw runs a measure of so many candidates to its end against a model that
// takes the recorded decision again at rate(mask).
func draw(t testing.TB, rng *rand.Rand, d Design, candidates int, rate func(Mask) float64) *Measure {
	m, err := NewMeasure(d, candidates)
	if err != nil {
		t.Fatal(err)
	}
	for masks := m.Next(); len(masks) > 0; masks = m.Next() {
		for _, mask := range masks {
			replays, p := d.PerMask, rate(mask)
			if mask.Size() == 0 {
				replays = d.Baseline
			}
			hits := 0
			for range replays {
				if rng.Float64() < p {
					hits++
				}
			}
			if err := m.Record(mask, hits); err != nil {
				t.Fatal(err)
			}
		}
	}
	return m
}

// atLeast is the exact chance of so many hits or more in n draws at rate p.
func atLeast(hits, n int, p float64) float64 {
	lg := func(x int) float64 { v, _ := math.Lgamma(float64(x) + 1); return v }
	sum := 0.0
	for k := hits; k <= n; k++ {
		sum += math.Exp(lg(n) - lg(k) - lg(n-k) + float64(k)*math.Log(p) + float64(n-k)*math.Log(1-p))
	}
	return sum
}

// TestSimulation_FalseMoves counts the measures that read a mask as moved
// though removing it changes nothing: with no unit that weighs, then beside
// units that do, where every half that moves opens new tests. A rate over
// FamilyLevel fails by an exact binomial test.
func TestSimulation_FalseMoves(t *testing.T) {
	t.Parallel()
	for i, tt := range []struct {
		name       string
		design     Design
		candidates int
		base       float64
		weighs     func(candidate int) bool
	}{
		{"nothing weighs, base rate 1", DefaultDesign(), 10, 1, func(int) bool { return false }},
		{"nothing weighs, base rate 0.9", DefaultDesign(), 10, 0.9, func(int) bool { return false }},
		{"nothing weighs, base rate 0.6", DefaultDesign(), 10, 0.6, func(int) bool { return false }},
		{"nothing weighs, more replays", raised, 10, 0.75, func(int) bool { return false }},
		{"one unit weighs", DefaultDesign(), 10, 0.75, func(c int) bool { return c == 0 }},
		{"every other unit weighs", DefaultDesign(), 16, 0.75, func(c int) bool { return c%2 == 0 }},
		{"every other unit weighs, more replays", raised, 16, 0.75, func(c int) bool { return c%2 == 0 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(328, uint64(i)))
			harmless := func(mask Mask) bool {
				for c := mask.From; c < mask.To; c++ {
					if tt.weighs(c) {
						return false
					}
				}
				return true
			}
			wrong := 0
			for range simulated {
				m := draw(t, rng, tt.design, tt.candidates, func(mask Mask) float64 {
					if harmless(mask) {
						return tt.base
					}
					return 0
				})
				for _, c := range m.Comparisons() {
					if c.Moved && harmless(c.Mask) {
						wrong++
						break
					}
				}
			}
			t.Logf("%d of %d measures", wrong, simulated)
			if atLeast(wrong, simulated, FamilyLevel) < 0.05 {
				t.Errorf("%d of %d measures read a harmless mask as moved: over %v", wrong, simulated, FamilyLevel)
			}
		})
	}
}

// TestSimulation_PlantedEffects plants one unit that weighs, at the start and
// at the end of a request, and holds how often a measure ends on it alone to
// the power FindPower states, within 5 points.
func TestSimulation_PlantedEffects(t *testing.T) {
	t.Parallel()
	const candidates = 7 // not even: the start lies one mask deeper than the end
	seed := uint64(0)
	for _, base := range []float64{1, 0.9} {
		for _, drop := range []float64{1, 0.5, 0.25} {
			for _, planted := range []int{0, candidates - 1} {
				seed++
				rng := rand.New(rand.NewPCG(52, seed))
				t.Run(fmt.Sprintf("base rate %v, drop %v, candidate %d", base, drop, planted), func(t *testing.T) {
					t.Parallel()
					found := 0
					for range simulated {
						m := draw(t, rng, DefaultDesign(), candidates, func(mask Mask) float64 {
							if planted >= mask.From && planted < mask.To {
								return max(0, base-drop)
							}
							return base
						})
						for _, c := range m.Comparisons() {
							if c.Moved && c.Mask == (Mask{planted, planted + 1}) {
								found++
							}
						}
					}
					seen := float64(found) / simulated
					stated := DefaultDesign().FindPower(candidates, planted, base, drop)
					t.Logf("found in %.3f of the measures, stated %.3f", seen, stated)
					if math.Abs(seen-stated) > 0.05 {
						t.Errorf("found in %.3f of the measures, the power stated is %.3f", seen, stated)
					}
				})
			}
		}
	}
}

// TestSimulation_UnitsThatStandInForEachOther removes two units that carry
// the same rule: the decision changes only once both are gone, and the
// measure says so of their group, never of either alone.
func TestSimulation_UnitsThatStandInForEachOther(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(2, 2))
	const base, measures = 0.97, 500
	group, alone := 0, 0
	for range measures {
		m := draw(t, rng, DefaultDesign(), 8, func(mask Mask) float64 {
			if mask == (Mask{0, 8}) {
				return 0
			}
			return base
		})
		for _, r := range m.Results() {
			if r.Kind == KindGroupEffect && r.Mask == (Mask{0, 8}) {
				group++
			}
			if r.Comparison.Moved && r.Mask.Size() == 1 {
				alone++
			}
		}
	}
	t.Logf("group effect in %d of %d measures, a candidate alone in %d", group, measures, alone)
	if group < measures*95/100 || alone > measures*5/100 {
		t.Errorf("group effect in %d of %d measures, a candidate alone in %d", group, measures, alone)
	}
}
