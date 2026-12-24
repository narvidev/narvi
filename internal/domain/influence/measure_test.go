package influence

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

// play runs a measure to its end, each mask's count given by count, and
// returns it with the masks in the order they were asked for.
func play(t *testing.T, d Design, candidates int, count func(Mask) int) (*Measure, []Mask) {
	t.Helper()
	m, err := NewMeasure(d, candidates)
	if err != nil {
		t.Fatal(err)
	}
	var asked []Mask
	for masks := m.Next(); len(masks) > 0; masks = m.Next() {
		for _, mask := range masks {
			asked = append(asked, mask)
			if err := m.Record(mask, count(mask)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return m, asked
}

// weighing counts as a model that always takes the recorded decision again,
// until one of units is removed, whole when all is set.
func weighing(d Design, all bool, units ...int) func(Mask) int {
	return func(mask Mask) int {
		if mask.Size() == 0 {
			return d.Baseline
		}
		removed := 0
		for _, u := range units {
			if u >= mask.From && u < mask.To {
				removed++
			}
		}
		if removed > 0 && (!all || removed == len(units)) {
			return 0
		}
		return d.PerMask
	}
}

func kinds(results []Result) []string {
	var out []string
	for _, r := range results {
		s := fmt.Sprintf("%d-%d %s", r.Mask.From, r.Mask.To, r.Kind)
		if r.Reason != "" {
			s += " " + string(r.Reason)
		}
		if r.Comparison.Moved {
			s += " moved"
		}
		out = append(out, s)
	}
	return out
}

func levels(m *Measure) map[Mask]float64 {
	out := map[Mask]float64{}
	for _, c := range m.Comparisons() {
		out[c.Mask] = math.Round(c.Level*1e6) / 1e6
	}
	return out
}

func TestMeasure_MasksAndResults(t *testing.T) {
	t.Parallel()
	d := DefaultDesign()
	fixed := func(counts map[Mask]int) func(Mask) int {
		return func(mask Mask) int {
			n, ok := counts[mask]
			if !ok {
				t.Errorf("the mask %v was asked for", mask)
			}
			return n
		}
	}
	for _, tt := range []struct {
		name       string
		candidates int
		count      func(Mask) int
		asked      []Mask
		want       []string
	}{
		{
			"nothing weighs: the first mask ends it, and its counts were enough to say so", 7,
			weighing(d, false),
			[]Mask{{}, {0, 7}},
			[]string{"0-7 measured"},
		},
		{
			"nothing moved, on a base rate too low to say so", 7,
			fixed(map[Mask]int{{}: 29, {0, 7}: 14}),
			[]Mask{{}, {0, 7}},
			[]string{"0-7 inconclusive"},
		},
		{
			"one candidate", 1,
			weighing(d, false, 0),
			[]Mask{{}, {0, 1}},
			[]string{"0-1 measured moved"},
		},
		{
			"one unit weighs: only the half that moves is cut, the first the larger", 7,
			weighing(d, false, 2),
			[]Mask{{}, {0, 7}, {0, 4}, {4, 7}, {0, 2}, {2, 4}, {2, 3}, {3, 4}},
			[]string{"0-2 inconclusive", "2-3 measured moved", "3-4 inconclusive", "4-7 measured"},
		},
		{
			"two units weigh, in both halves", 4,
			weighing(d, false, 0, 3),
			[]Mask{{}, {0, 4}, {0, 2}, {2, 4}, {0, 1}, {1, 2}, {2, 3}, {3, 4}},
			[]string{"0-1 measured moved", "1-2 measured", "2-3 measured", "3-4 measured moved"},
		},
		{
			"two units that stand in for each other, a half apart", 8,
			weighing(d, true, 0, 7),
			[]Mask{{}, {0, 8}, {0, 4}, {4, 8}},
			[]string{"0-8 group_effect moved"},
		},
		{
			"two units that stand in for each other, side by side", 8,
			weighing(d, true, 2, 3),
			[]Mask{{}, {0, 8}, {0, 4}, {4, 8}, {0, 2}, {2, 4}, {2, 3}, {3, 4}},
			[]string{"0-2 inconclusive", "2-4 group_effect moved", "4-8 measured"},
		},
		{
			"the decision recurs in half the baseline", 2,
			fixed(map[Mask]int{{}: 16, {0, 2}: 8}),
			[]Mask{{}, {0, 2}},
			[]string{"0-2 inconclusive"},
		},
		{
			"the decision recurs in under half the baseline", 2,
			fixed(map[Mask]int{{}: 15}),
			[]Mask{{}},
			[]string{"0-2 unstable"},
		},
		{
			"removing units makes the decision recur more", 2,
			fixed(map[Mask]int{{}: 16, {0, 2}: 16}),
			[]Mask{{}, {0, 2}},
			[]string{"0-2 inconclusive"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, asked := play(t, d, tt.candidates, tt.count)
			if !slices.Equal(asked, tt.asked) {
				t.Errorf("asked for %v, want %v", asked, tt.asked)
			}
			if got := kinds(m.Results()); !slices.Equal(got, tt.want) {
				t.Errorf("results %q, want %q", got, tt.want)
			}
		})
	}
}

// TestMeasure_LevelsAreShared reads the level each mask was tested at.
func TestMeasure_LevelsAreShared(t *testing.T) {
	t.Parallel()
	d := DefaultDesign()
	for _, tt := range []struct {
		name       string
		candidates int
		count      func(Mask) int
		want       map[Mask]float64
	}{
		{
			"in proportion to the candidates", 10, weighing(d, false, 0),
			map[Mask]float64{
				{0, 10}: 0.10,
				{0, 5}:  0.05, {5, 10}: 0.05,
				{0, 3}: 0.03, {3, 5}: 0.02,
				{0, 2}: 0.02, {2, 3}: 0.01,
				// Candidate 0 moved, alone: candidate 1 takes both shares.
				{0, 1}: 0.01, {1, 2}: 0.02,
			},
		},
		{
			"the first of two hands its share to the second", 2, weighing(d, false, 0),
			map[Mask]float64{{0, 2}: 0.10, {0, 1}: 0.05, {1, 2}: 0.10},
		},
		{
			"the second of two hands its share to the first", 2, weighing(d, false, 1),
			map[Mask]float64{{0, 2}: 0.10, {0, 1}: 0.10, {1, 2}: 0.05},
		},
		{
			"a candidate alone hands its share to a group, and to its halves", 3, weighing(d, false, 0, 2),
			map[Mask]float64{{0, 3}: 0.10, {0, 2}: 0.10, {2, 3}: 0.033333, {0, 1}: 0.05, {1, 2}: 0.10},
		},
		{
			"a group that moved has its own halves to test, and hands nothing over", 4, weighing(d, false, 0),
			map[Mask]float64{{0, 4}: 0.10, {0, 2}: 0.05, {2, 4}: 0.05, {0, 1}: 0.025, {1, 2}: 0.05},
		},
		{
			"a half that did not move hands nothing over", 2, weighing(d, true, 0, 1),
			map[Mask]float64{{0, 2}: 0.10, {0, 1}: 0.05, {1, 2}: 0.05},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, _ := play(t, d, tt.candidates, tt.count)
			if got := levels(m); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("levels %v, want %v", got, tt.want)
			}
		})
	}
}

// TestMeasure_HolmsStepDecides gives one candidate a count that moves at the
// whole level and not at half of it: it moves when its neighbour did, in
// whatever order the two counts come, and not otherwise.
func TestMeasure_HolmsStepDecides(t *testing.T) {
	t.Parallel()
	d := DefaultDesign()
	const base, between = 26, 9
	if !d.moves(base, between, FamilyLevel) || d.moves(base, between, FamilyLevel/2) {
		t.Fatalf("%d against %d does not lie between the two levels: p %v", between, base, d.fisher(base, between))
	}
	first, second := Mask{0, 1}, Mask{1, 2}
	for _, order := range [][]Mask{{first, second}, {second, first}} {
		for _, neighbour := range []struct {
			count int
			moved bool
		}{{0, true}, {13, false}} {
			m, err := NewMeasure(d, 2)
			if err != nil {
				t.Fatal(err)
			}
			counts := map[Mask]int{{}: base, {0, 2}: 0, first: neighbour.count, second: between}
			for _, mask := range append([]Mask{{}, {0, 2}}, order...) {
				if err := m.Record(mask, counts[mask]); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range m.Comparisons() {
				if c.Mask == second && c.Moved != neighbour.moved {
					t.Errorf("order %v, a neighbour at %d: moved %v at level %v", order, neighbour.count, c.Moved, c.Level)
				}
			}
		}
	}
}

// TestMeasure_NeitherHalfIsReadBeforeTheOther holds a half's reading until
// its other half has a count, since that count can raise its level.
func TestMeasure_NeitherHalfIsReadBeforeTheOther(t *testing.T) {
	t.Parallel()
	m, err := NewMeasure(DefaultDesign(), 4)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		mask  Mask
		count int
		next  []Mask
	}{
		{Mask{}, 32, []Mask{{0, 4}}},
		{Mask{0, 4}, 0, []Mask{{0, 2}, {2, 4}}},
		{Mask{0, 2}, 0, []Mask{{2, 4}}},
		{Mask{2, 4}, 0, []Mask{{0, 1}, {1, 2}, {2, 3}, {3, 4}}},
		{Mask{2, 3}, 16, []Mask{{0, 1}, {1, 2}, {3, 4}}},
		{Mask{0, 1}, 16, []Mask{{1, 2}, {3, 4}}},
		{Mask{3, 4}, 0, []Mask{{1, 2}}},
		{Mask{1, 2}, 0, nil},
	} {
		if err := m.Record(step.mask, step.count); err != nil {
			t.Fatal(err)
		}
		if got := m.Next(); !slices.Equal(got, step.next) {
			t.Fatalf("after %v: %v, want %v", step.mask, got, step.next)
		}
	}
}

func TestMeasure_GivenUp(t *testing.T) {
	t.Parallel()
	d := DefaultDesign()
	start := func(t *testing.T, candidates int, counts ...int) *Measure {
		t.Helper()
		m, err := NewMeasure(d, candidates)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range counts {
			if err := m.Record(m.Next()[0], n); err != nil {
				t.Fatal(err)
			}
		}
		return m
	}
	for _, tt := range []struct {
		name   string
		counts []int // given to the first mask waiting, in turn
		give   func(*Measure) error
		want   []string
	}{
		{"the baseline", nil, func(m *Measure) error { return m.Fail(Mask{}, ReasonProviderError) }, []string{"0-4 not_measured provider_error"}},
		{"the first mask", []int{32}, func(m *Measure) error { return m.Stop(ReasonCancelled) }, []string{"0-4 not_measured cancelled"}},
		{
			"one half, the other not moving: no group effect, since one half was not seen",
			[]int{32, 0, 16}, func(m *Measure) error { return m.Fail(Mask{2, 4}, ReasonProviderError) },
			[]string{"0-2 measured", "2-4 not_measured provider_error"},
		},
		{
			"the ceiling reached once a half moved: the halves under it are given up too",
			[]int{32, 0, 0}, func(m *Measure) error { return m.Stop(ReasonCeiling) },
			[]string{"0-1 not_measured ceiling", "1-2 not_measured ceiling", "2-4 not_measured ceiling"},
		},
		{"a finished measure", []int{32, 16}, func(m *Measure) error { return m.Stop(ReasonCancelled) }, []string{"0-4 measured"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := start(t, 4, tt.counts...)
			if err := tt.give(m); err != nil {
				t.Fatal(err)
			}
			if got := m.Next(); len(got) != 0 {
				t.Errorf("%v still wait", got)
			}
			if got := kinds(m.Results()); !slices.Equal(got, tt.want) {
				t.Errorf("results %q, want %q", got, tt.want)
			}
			if counted := max(0, len(tt.counts)-1); len(m.Comparisons()) != counted {
				t.Errorf("%d comparisons kept, want the %d counted", len(m.Comparisons()), counted)
			}
		})
	}
}

func TestMeasure_Refusals(t *testing.T) {
	t.Parallel()
	if _, err := NewMeasure(DefaultDesign(), 0); err == nil {
		t.Error("a measure of no candidate starts")
	}
	if _, err := NewMeasure(Design{}, 1); err == nil {
		t.Error("a measure of no replay starts")
	}
	m, err := NewMeasure(DefaultDesign(), 2)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s was taken", what)
		}
	}
	if got := m.Results(); got != nil {
		t.Errorf("results %v before any count", got)
	}
	refused("a mask before the baseline", m.Record(Mask{0, 2}, 0))
	refused("33 of 32 replays", m.Record(Mask{}, 33))
	refused("a count under 0", m.Record(Mask{}, -1))
	refused("a mask given up for no reason", m.Fail(Mask{}, ""))
	if err := m.Record(Mask{}, 32); err != nil {
		t.Fatal(err)
	}
	refused("the baseline a second time", m.Record(Mask{}, 32))
	refused("17 of 16 replays", m.Record(Mask{0, 2}, 17))
	refused("a half before its group", m.Record(Mask{0, 1}, 0))
	if err := m.Record(Mask{0, 2}, 0); err != nil {
		t.Fatal(err)
	}
	refused("a mask a second time", m.Record(Mask{0, 2}, 0))
	if got := m.Results(); got != nil {
		t.Errorf("results %v while both halves wait", got)
	}
}

// TestMaxMasks reaches the bound when every candidate weighs, and holds it on
// any other counts, with each candidate read once.
func TestMaxMasks(t *testing.T) {
	t.Parallel()
	d := DefaultDesign()
	rng := rand.New(rand.NewPCG(1, 1))
	for candidates := 1; candidates <= 12; candidates++ {
		_, asked := play(t, d, candidates, func(mask Mask) int {
			if mask.Size() == 0 {
				return d.Baseline
			}
			return 0
		})
		if got := len(asked) - 1; got != MaxMasks(candidates) {
			t.Errorf("%d candidates that all weigh: %d masks, want %d", candidates, got, MaxMasks(candidates))
		}
		for range 10 {
			m, asked := play(t, d, candidates, func(mask Mask) int {
				if mask.Size() == 0 {
					return d.Baseline - rng.IntN(8)
				}
				return rng.IntN(d.PerMask + 1)
			})
			if got := len(asked) - 1; got > MaxMasks(candidates) {
				t.Fatalf("%d candidates: %d masks, over %d", candidates, got, MaxMasks(candidates))
			}
			next := 0
			for _, r := range m.Results() {
				if r.Mask.From != next || r.Mask.Size() < 1 {
					t.Fatalf("%d candidates: results %v", candidates, kinds(m.Results()))
				}
				next = r.Mask.To
			}
			if next != candidates {
				t.Fatalf("%d candidates: results stop at %d", candidates, next)
			}
		}
	}
}

// TestResult_Figures reads the numbers of one result, and holds the drop the
// whole path finds to be no smaller than the one its last mask does.
func TestResult_Figures(t *testing.T) {
	t.Parallel()
	d := DefaultDesign()
	m, _ := play(t, d, 10, func(mask Mask) int {
		switch {
		case mask.Size() == 0:
			return 31
		case mask.From == 0:
			return 7
		}
		return 16
	})
	results := m.Results()
	got := results[0]
	low, high := d.interval(31, 7)
	want := Comparison{
		Mask: Mask{0, 1}, Reproduced: 7, Level: got.Comparison.Level, P: d.fisher(31, 7),
		Drop: 31.0/32 - 7.0/16, Low: low, High: high, Moved: true,
	}
	if got.Kind != KindMeasured || got.Comparison != want || math.Abs(want.Level-0.01) > 1e-9 {
		t.Errorf("%+v, want %+v at level 0.01", got, want)
	}
	for _, r := range results {
		base := 31.0 / 32
		if alone := d.power([]float64{r.Comparison.Level}, 0)(base, base-r.DetectableDrop); alone < TargetPower {
			t.Errorf("%v: a detectable drop of %v has power %v", r.Mask, r.DetectableDrop, alone)
		}
		if r.PathDrop < r.DetectableDrop {
			t.Errorf("%v: the path finds %v, its last mask only %v", r.Mask, r.PathDrop, r.DetectableDrop)
		}
	}
	if got.PathDrop <= got.DetectableDrop {
		t.Errorf("five masks in a row find %v, no more than the last alone", got.PathDrop)
	}
	// Four masks lie above the first candidate; FindPower walks the same path.
	if found := d.FindPower(10, 0, 31.0/32, got.PathDrop); found < TargetPower || found > TargetPower+0.02 {
		t.Errorf("the path's drop of %v is found with power %v, want just over %v", got.PathDrop, found, TargetPower)
	}
}
