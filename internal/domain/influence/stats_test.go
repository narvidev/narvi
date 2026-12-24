package influence

import (
	"math"
	"math/big"
	"testing"
)

// raised is the design the feasibility measure falls back on for a decision
// that recurs less often (technical plan §52.6).
var raised = Design{Baseline: 48, PerMask: 32}

func TestDesign_Validate(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		design Design
		ok     bool
	}{
		{DefaultDesign(), true},
		{raised, true},
		{Design{1, 1}, true},
		{Design{MaxReplaysPerArm, MaxReplaysPerArm}, true},
		{Design{0, 16}, false},
		{Design{32, 0}, false},
		{Design{MaxReplaysPerArm + 1, 16}, false},
		{Design{32, MaxReplaysPerArm + 1}, false},
	} {
		if err := tt.design.Validate(); (err == nil) != tt.ok {
			t.Errorf("%+v: %v, want ok %v", tt.design, err, tt.ok)
		}
	}
}

// TestFisher_IsExact holds the test to the same sum over whole numbers of
// any size, for every count two designs can have.
func TestFisher_IsExact(t *testing.T) {
	t.Parallel()
	for _, d := range []Design{DefaultDesign(), raised} {
		for base := 0; base <= d.Baseline; base++ {
			for masked := 0; masked <= d.PerMask; masked++ {
				sum := new(big.Int)
				for k := 0; k <= masked; k++ {
					if rest := base + masked - k; rest <= d.Baseline {
						ways := new(big.Int).Binomial(int64(d.PerMask), int64(k))
						sum.Add(sum, ways.Mul(ways, new(big.Int).Binomial(int64(d.Baseline), int64(rest))))
					}
				}
				all := new(big.Int).Binomial(int64(d.Baseline+d.PerMask), int64(base+masked))
				want, _ := new(big.Rat).SetFrac(sum, all).Float64()
				if got := d.fisher(base, masked); math.Abs(got-want) > 1e-12*want {
					t.Fatalf("%+v, %d and %d: %v, want %v", d, base, masked, got, want)
				}
			}
		}
	}
}

// TestWilson_SolvesTheScoreEquation holds each bound to what defines it: the
// rate from which the observed one is exactly intervalZ standard errors away.
func TestWilson_SolvesTheScoreEquation(t *testing.T) {
	t.Parallel()
	for _, n := range []int{8, 16, 32, 48} {
		for hits := 0; hits <= n; hits++ {
			rate, low, high := wilson(hits, n)
			if rate != float64(hits)/float64(n) {
				t.Fatalf("%d of %d: rate %v", hits, n, rate)
			}
			for _, bound := range []float64{low, high} {
				if bound == rate {
					// The observed rate is 0 or 1, and so is its bound.
					if hits != 0 && hits != n {
						t.Errorf("%d of %d: a bound on the rate itself", hits, n)
					}
					continue
				}
				if z := math.Abs(rate-bound) / math.Sqrt(bound*(1-bound)/float64(n)); math.Abs(z-intervalZ) > 1e-6 {
					t.Errorf("%d of %d: the bound %v is %v errors away, want %v", hits, n, bound, z, intervalZ)
				}
			}
			if low > rate || high < rate {
				t.Errorf("%d of %d: [%v, %v] leaves %v out", hits, n, low, high, rate)
			}
		}
	}
}

// TestInterval_ContainsTheDrop holds the interval around the observed drop,
// and its sides apart: the low side comes from the baseline's low bound and
// the mask's high one.
func TestInterval_ContainsTheDrop(t *testing.T) {
	t.Parallel()
	d := DefaultDesign()
	for base := 0; base <= d.Baseline; base++ {
		for masked := 0; masked <= d.PerMask; masked++ {
			low, high := d.interval(base, masked)
			b, bLow, bHigh := wilson(base, d.Baseline)
			m, mLow, mHigh := wilson(masked, d.PerMask)
			wantLow := (b - m) - math.Sqrt((b-bLow)*(b-bLow)+(mHigh-m)*(mHigh-m))
			wantHigh := (b - m) + math.Sqrt((bHigh-b)*(bHigh-b)+(m-mLow)*(m-mLow))
			if math.Abs(low-wantLow) > 1e-12 || math.Abs(high-wantHigh) > 1e-12 {
				t.Fatalf("%d and %d: [%v, %v], want [%v, %v]", base, masked, low, high, wantLow, wantHigh)
			}
		}
	}
}

// TestMoves_NeedsBothReadings names counts on which the test and the
// interval disagree: neither alone moves a mask.
func TestMoves_NeedsBothReadings(t *testing.T) {
	t.Parallel()
	intervalAlone, testAlone := 0, 0
	for _, d := range []Design{DefaultDesign(), raised} {
		for base := 0; base <= d.Baseline; base++ {
			for masked := 0; masked <= d.PerMask; masked++ {
				low, _ := d.interval(base, masked)
				byInterval, byTest := low > 0, d.fisher(base, masked) <= FamilyLevel
				if d.moves(base, masked, FamilyLevel) != (byInterval && byTest) {
					t.Errorf("%+v, %d and %d: interval %v, test %v", d, base, masked, byInterval, byTest)
				}
				if byInterval && !byTest {
					intervalAlone++
				}
				if byTest && !byInterval {
					testAlone++
				}
			}
		}
	}
	if intervalAlone == 0 || testAlone == 0 {
		t.Errorf("%d counts move the interval alone and %d the test alone: nothing here needs both", intervalAlone, testAlone)
	}
}

// TestMoves_FollowsTheCounts holds what the thresholds rest on: a mask that
// recurs less moves whenever one that recurs more does, and a mask that
// recurs as often as the baseline, or more, never moves.
func TestMoves_FollowsTheCounts(t *testing.T) {
	t.Parallel()
	for _, d := range []Design{DefaultDesign(), raised, {Baseline: 8, PerMask: 8}} {
		for _, level := range []float64{FamilyLevel, 0.05, 0.01} {
			for base := 0; base <= d.Baseline; base++ {
				moved := true
				for masked := 0; masked <= d.PerMask; masked++ {
					now := d.moves(base, masked, level)
					if now && !moved {
						t.Errorf("%+v at %v: %d of the mask moves against %d and %d does not", d, level, masked, base, masked-1)
					}
					if now && masked*d.Baseline >= base*d.PerMask {
						t.Errorf("%+v at %v: %d against %d is no drop, and moved", d, level, masked, base)
					}
					moved = now
				}
			}
		}
	}
}

// TestPower_IsTheSumOverEveryOutcome holds the power of a chain of masks to
// the plain sum over every count of the baseline and of each mask.
func TestPower_IsTheSumOverEveryOutcome(t *testing.T) {
	t.Parallel()
	// Large enough for an unstable baseline to move a mask: 7 of 16 against 0
	// of 12.
	d := Design{Baseline: 16, PerMask: 12}
	levels := []float64{0.10, 0.05}
	for _, base := range []float64{1, 0.9, 0.6} {
		for _, removed := range []float64{0, 0.2, 0.5} {
			var moved, movedStable float64
			masks := binomial(d.PerMask, removed)
			for b, chance := range binomial(d.Baseline, base) {
				for first, p := range masks {
					for second, q := range masks {
						if d.moves(b, first, levels[0]) && d.moves(b, second, levels[1]) {
							moved += chance * p * q
							if 2*b >= d.Baseline {
								movedStable += chance * p * q
							}
						}
					}
				}
			}
			if got := d.power(levels, 0)(base, removed); math.Abs(got-moved) > 1e-12 {
				t.Errorf("from %v to %v: %v, want %v", base, removed, got, moved)
			}
			if got := d.power(levels, d.leastStable())(base, removed); math.Abs(got-movedStable) > 1e-12 {
				t.Errorf("from %v to %v, stable baselines alone: %v, want %v", base, removed, got, movedStable)
			}
		}
	}
}

// TestDetectableDrop_Table is the table of technical plan §52.5: what one
// comparison shows with 80% power, by its level and the baseline's rate,
// rounded up to the hundredth. The rows at 0.05 are the figures the plan first
// gave, before any correction.
func TestDetectableDrop_Table(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		design Design
		level  float64
		want   [3]float64 // at base rates of 1, 0.9 and 0.75
	}{
		{"32 and 16, uncorrected", DefaultDesign(), 0.05, [3]float64{0.25, 0.38, 0.42}},
		{"8 and 8, uncorrected", Design{8, 8}, 0.05, [3]float64{0.59, 0.70, 0.68}},
		{"32 and 16, every candidate", DefaultDesign(), FamilyLevel, [3]float64{0.25, 0.31, 0.36}},
		{"32 and 16, one of ten", DefaultDesign(), FamilyLevel / 10, [3]float64{0.32, 0.47, 0.51}},
		{"48 and 32, every candidate", raised, FamilyLevel, [3]float64{0.13, 0.22, 0.27}},
		{"48 and 32, one of ten", raised, FamilyLevel / 10, [3]float64{0.21, 0.33, 0.38}},
	} {
		power := tt.design.power([]float64{tt.level}, 0)
		for i, base := range []float64{1, 0.9, 0.75} {
			got := smallestDrop(power, base)
			if up := math.Ceil(math.Round(got*1000)/10) / 100; up != tt.want[i] {
				t.Errorf("%s, base rate %v: %v, so %v, want %v", tt.name, base, got, up, tt.want[i])
			}
			if at, under := power(base, base-got), power(base, base-got+0.001); at < TargetPower || under >= TargetPower {
				t.Errorf("%s, base rate %v: power %v at %v and %v a thousandth under", tt.name, base, at, got, under)
			}
		}
	}
	if got := smallestDrop(Design{2, 2}.power([]float64{0.01}, 0), 1); got != 0 {
		t.Errorf("two replays show a drop of %v, want none", got)
	}
}

// TestFalseMoves_ExactlyUnderTheFamilyLevel sums every outcome of a decision
// nothing weighs on, at every base rate to the thousandth: the first mask
// moves in at most FamilyLevel of the measures, and no other is tested
// unless it did.
func TestFalseMoves_ExactlyUnderTheFamilyLevel(t *testing.T) {
	t.Parallel()
	for _, d := range []Design{DefaultDesign(), raised} {
		moves := d.power([]float64{FamilyLevel}, 0)
		worst := 0.0
		for i := 0; i <= 1000; i++ {
			rate := float64(i) / 1000
			worst = max(worst, moves(rate, rate))
		}
		t.Logf("%+v: at most %.4f", d, worst)
		if worst > FamilyLevel || worst < 0.04 {
			t.Errorf("%+v: false moves in %v of the measures at the worst rate, want at most %v and more than a test that never moves", d, worst, FamilyLevel)
		}
	}
}
