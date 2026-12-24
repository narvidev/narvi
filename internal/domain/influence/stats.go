package influence

import (
	"fmt"
	"math"
	"sort"
)

// The levels and rates of a measure (technical plan §52.5).
const (
	// FamilyLevel is the most a measure risks of reading one mask or more as
	// moved when removing it changes nothing.
	FamilyLevel = 0.10
	// MinBaseRate is the share of the baseline's replays that must take the
	// recorded decision again; under it the decision is unstable.
	MinBaseRate = 0.5
	// TargetPower is the chance of being found a detectable drop has.
	TargetPower = 0.80
	// InformativeDrop is the drop a comparison that did not move must have
	// been able to detect to say something; otherwise it is inconclusive.
	InformativeDrop = 0.3
	// MaxReplaysPerArm bounds either number of a design.
	MaxReplaysPerArm = 256
)

// intervalZ is the normal quantile of a two-sided 90% interval.
const intervalZ = 1.6448536269514722

// Design is how many times a measure replays a request: Baseline (K0) with
// nothing removed, one sample every mask is compared with, and PerMask (K)
// for each mask.
type Design struct {
	Baseline int
	PerMask  int
}

// DefaultDesign is the design a measure starts from.
func DefaultDesign() Design { return Design{Baseline: 32, PerMask: 16} }

// Validate checks both numbers.
func (d Design) Validate() error {
	for _, n := range []int{d.Baseline, d.PerMask} {
		if n < 1 || n > MaxReplaysPerArm {
			return fmt.Errorf("influence: a design of %d and %d replays, want 1 to %d each", d.Baseline, d.PerMask, MaxReplaysPerArm)
		}
	}
	return nil
}

// moves reports whether a mask under which the decision recurred masked
// times, against base times with nothing removed, moved it at level: both
// Fisher's test and the interval must say so. Either alone disagrees with
// the other on a few counts, and a mask that moved with an interval holding
// zero would read both ways.
func (d Design) moves(base, masked int, level float64) bool {
	low, _ := d.interval(base, masked)
	return low > 0 && d.fisher(base, masked) <= level
}

// fisher is Fisher's exact test, one-sided: the chance, were the two rates
// one, that a mask recurs masked times or fewer given how often the decision
// recurred in all.
func (d Design) fisher(base, masked int) float64 {
	recurred := base + masked
	all := choose(d.Baseline+d.PerMask, recurred)
	p := 0.0
	for k := max(0, recurred-d.Baseline); k <= masked; k++ {
		p += choose(d.PerMask, k) * choose(d.Baseline, recurred-k) / all
	}
	return min(p, 1)
}

// interval is Newcombe's hybrid score interval at 90% for the drop: the
// baseline's rate less the mask's.
func (d Design) interval(base, masked int) (low, high float64) {
	b, bLow, bHigh := wilson(base, d.Baseline)
	m, mLow, mHigh := wilson(masked, d.PerMask)
	return b - m - math.Hypot(b-bLow, mHigh-m), b - m + math.Hypot(bHigh-b, m-mLow)
}

// wilson is the rate of hits in n and its score interval.
func wilson(hits, n int) (rate, low, high float64) {
	const z2 = intervalZ * intervalZ
	size := float64(n)
	rate = float64(hits) / size
	centre := (rate + z2/(2*size)) / (1 + z2/size)
	half := intervalZ * math.Sqrt(rate*(1-rate)/size+z2/(4*size*size)) / (1 + z2/size)
	return rate, max(0, centre-half), min(1, centre+half)
}

// leastStable is the fewest times a baseline must recur to be measured
// against.
func (d Design) leastStable() int { return int(math.Ceil(MinBaseRate * float64(d.Baseline))) }

// power is the chance that every mask of a chain, tested at levels, moves
// when the decision recurs at rate base with nothing removed and at rate
// removed under each of them, the baselines that recurred under least times
// counted as finding nothing. The masks share the baseline, so their moves
// are independent only once its count is known: the sum runs over that count.
func (d Design) power(levels []float64, least int) func(base, removed float64) float64 {
	// thresholds[i][b] is the most a mask at levels[i] may recur and still
	// move against a baseline of b; -1 when none does.
	thresholds := make([][]int, len(levels))
	for i, level := range levels {
		thresholds[i] = make([]int, d.Baseline+1)
		for b := range thresholds[i] {
			thresholds[i][b] = sort.Search(d.PerMask+1, func(masked int) bool { return !d.moves(b, masked, level) }) - 1
		}
	}
	return func(base, removed float64) float64 {
		baseline, atMost := binomial(d.Baseline, base), cumulative(binomial(d.PerMask, removed))
		found := 0.0
		for b := least; b <= d.Baseline; b++ {
			chance := baseline[b]
			for i := range thresholds {
				if thresholds[i][b] < 0 {
					chance = 0
					break
				}
				chance *= atMost[thresholds[i][b]]
			}
			found += chance
		}
		return found
	}
}

// smallestDrop is the smallest drop from base, to the thousandth, that power
// finds with TargetPower; 0 when it finds none, not even a decision that
// never recurs.
func smallestDrop(power func(base, removed float64) float64, base float64) float64 {
	const steps = 1000
	last := int(math.Ceil(base * steps))
	i := sort.Search(last+1, func(i int) bool {
		return power(base, max(0, base-float64(i)/steps)) >= TargetPower
	})
	if i > last {
		return 0
	}
	return float64(i) / steps
}

// FindPower is the chance that a measure of so many candidates ends on the
// one at index candidate alone, when the decision recurs at rate base,
// removing that candidate lowers the rate by drop, and removing any other
// changes nothing: its baseline must be stable, and every mask on the way
// down to it must move. It is far under the power of one comparison for a
// small drop, and a little under the truth: a neighbour that moves by chance
// hands its share over.
func (d Design) FindPower(candidates, candidate int, base, drop float64) float64 {
	var levels []float64
	mask, level := Mask{To: candidates}, FamilyLevel
	for {
		levels = append(levels, level)
		if mask.Size() == 1 {
			break
		}
		half, other := mask.halves()
		if candidate >= half.To {
			half = other
		}
		mask, level = half, share(level, half, mask)
	}
	return d.power(levels, d.leastStable())(base, max(0, base-drop))
}

// share is the part of a mask's level its half is tested at: in proportion
// to the candidates it holds.
func share(level float64, half, whole Mask) float64 {
	return level * float64(half.Size()) / float64(whole.Size())
}

// binomial is the chance of each count of hits in n draws at rate p.
func binomial(n int, p float64) []float64 {
	out := make([]float64, n+1)
	for k := range out {
		out[k] = choose(n, k) * math.Pow(p, float64(k)) * math.Pow(1-p, float64(n-k))
	}
	return out
}

func cumulative(chances []float64) []float64 {
	out := make([]float64, len(chances))
	sum := 0.0
	for i, c := range chances {
		sum += c
		out[i] = sum
	}
	return out
}

// choose is the number of ways to take k of n; n is at most twice
// MaxReplaysPerArm, which a float64 holds.
func choose(n, k int) float64 {
	k = min(k, n-k)
	c := 1.0
	for i := 1; i <= k; i++ {
		c = c * float64(n-k+i) / float64(i)
	}
	return c
}
