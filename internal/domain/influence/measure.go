package influence

import (
	"errors"
	"fmt"
)

// Mask is the candidates a replay removes, [From, To) in the request's
// order. The zero Mask removes none: it is the baseline.
type Mask struct {
	From int
	To   int
}

// Size is how many candidates m removes.
func (m Mask) Size() int { return m.To - m.From }

// halves cuts m in two, in the request's order, the first half the larger
// when it cannot be even.
func (m Mask) halves() (first, second Mask) {
	middle := m.From + (m.Size()+1)/2
	return Mask{m.From, middle}, Mask{middle, m.To}
}

// MaxMasks is the most masks a measure of so many candidates replays, the
// one removing them all included: every half moves, down to each candidate
// alone. The baseline is not one of them.
func MaxMasks(candidates int) int { return 2*candidates - 1 }

// Kind is what a measure says of a group of candidates.
type Kind string

// The kinds (technical plan §52.5).
const (
	// KindMeasured is a candidate whose removal, alone, moved the decision,
	// or a group whose removal did not and would have shown a drop of
	// InformativeDrop.
	KindMeasured Kind = "measured"
	// KindGroupEffect is a group whose removal moved the decision while
	// neither of its halves did. It does not say why: the units may stand in
	// for each other, or each weigh less than a half could show.
	KindGroupEffect Kind = "group_effect"
	// KindInconclusive is a group whose removal did not move the decision, in
	// a comparison too weak to show a drop of InformativeDrop.
	KindInconclusive Kind = "inconclusive"
	// KindUnstable is a decision the request does not take again often
	// enough with nothing removed.
	KindUnstable Kind = "unstable"
	// KindNotMeasured is a group whose replays did not all run.
	KindNotMeasured Kind = "not_measured"
)

// Reason is why a group reads KindNotMeasured.
type Reason string

// The reasons that end a measure once it runs (technical plan §52.5).
const (
	ReasonCeiling       Reason = "ceiling"
	ReasonCancelled     Reason = "cancelled"
	ReasonProviderError Reason = "provider_error"
)

// Comparison is one mask against the baseline.
type Comparison struct {
	Mask Mask
	// Reproduced is how many of the mask's replays took the recorded
	// decision again.
	Reproduced int
	// Level is the share of FamilyLevel the mask was tested at.
	Level float64
	// P is Fisher's exact test, one-sided.
	P float64
	// Drop is the baseline's rate less the mask's: positive when removing the
	// candidates makes the decision recur less. Low and High are its 90%
	// interval.
	Drop, Low, High float64
	// Moved is whether the mask moved the decision.
	Moved bool
}

// Result is what a measure says of the candidates of one mask. The results
// of a finished measure hold each candidate once.
type Result struct {
	Mask Mask
	Kind Kind
	// Reason is set on KindNotMeasured alone.
	Reason Reason
	// Comparison is the mask's own; the zero value on KindUnstable and
	// KindNotMeasured, as are the drops below.
	Comparison Comparison
	// DetectableDrop is the smallest drop this comparison shows with
	// TargetPower, at the baseline's observed rate; 0 when it shows none.
	DetectableDrop float64
	// PathDrop is the smallest drop the measure finds with TargetPower from
	// its first mask down to this one: never under DetectableDrop, since every
	// mask above must move too; 0 when it finds none.
	PathDrop float64
}

// Measure is one influence measure under way: which masks to replay next,
// and what their counts say. It is not safe for concurrent use.
type Measure struct {
	design     Design
	candidates int
	baseline   trial
	root       *node
}

// trial is a mask's replays: wanted, counted, or given up with a reason.
type trial struct {
	counted    bool
	reproduced int
	reason     Reason
}

func (t trial) pending() bool { return !t.counted && t.reason == "" }

// node is a mask in the tree of halves. Its halves exist once it moved and
// holds more than one candidate.
type node struct {
	trial
	mask   Mask
	level  float64
	moved  bool
	parent *node
	halves []*node
}

// NewMeasure starts a measure of so many candidates.
func NewMeasure(design Design, candidates int) (*Measure, error) {
	if err := design.Validate(); err != nil {
		return nil, err
	}
	if candidates < 1 {
		return nil, errors.New("influence: a measure needs a candidate")
	}
	return &Measure{design: design, candidates: candidates}, nil
}

// Next is the masks waiting for their replays, in the request's order: the
// baseline alone, then the mask removing every candidate alone, then halves,
// two at a time under each group that moved. It is empty once the measure is
// over.
func (m *Measure) Next() []Mask {
	if m.baseline.pending() {
		return []Mask{{}}
	}
	var masks []Mask
	m.walk(func(n *node) {
		if n.pending() {
			masks = append(masks, n.mask)
		}
	})
	return masks
}

// Record gives a waiting mask its count: how many of its replays, all of
// which ran, took the recorded decision again.
func (m *Measure) Record(mask Mask, reproduced int) error {
	replays := m.design.PerMask
	if mask.Size() == 0 {
		replays = m.design.Baseline
	}
	if reproduced < 0 || reproduced > replays {
		return fmt.Errorf("influence: %d of %d replays", reproduced, replays)
	}
	return m.settle(mask, trial{counted: true, reproduced: reproduced})
}

// Fail gives up a waiting mask whose replays did not all run: a partial
// count is no count.
func (m *Measure) Fail(mask Mask, reason Reason) error {
	if reason == "" {
		return errors.New("influence: a mask is given up for a reason")
	}
	return m.settle(mask, trial{reason: reason})
}

// Stop ends the measure, every waiting mask given up for reason. What was
// counted stays.
func (m *Measure) Stop(reason Reason) error {
	for masks := m.Next(); len(masks) > 0; masks = m.Next() {
		for _, mask := range masks {
			if err := m.Fail(mask, reason); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *Measure) settle(mask Mask, t trial) error {
	if mask == (Mask{}) && m.baseline.pending() {
		m.baseline = t
		if t.counted && t.reproduced >= m.design.leastStable() {
			m.root = &node{mask: Mask{To: m.candidates}, level: FamilyLevel}
		}
		return nil
	}
	var waiting *node
	m.walk(func(n *node) {
		if n.mask == mask && n.pending() {
			waiting = n
		}
	})
	if waiting == nil {
		return fmt.Errorf("influence: the mask [%d, %d) waits for no replay", mask.From, mask.To)
	}
	waiting.trial = t
	m.decide(waiting.parent)
	return nil
}

// decide reads the masks under parent once they all have their counts (the
// root alone when parent is nil), and cuts those that moved in halves.
func (m *Measure) decide(parent *node) {
	masks := []*node{m.root}
	if parent != nil {
		masks = parent.halves
	}
	for _, n := range masks {
		if n.pending() {
			return
		}
	}
	for _, n := range masks {
		n.moved = m.moves(n)
	}
	if parent != nil {
		// Holm's step: a candidate alone that moved has nothing left to test
		// under it, so the other half takes the whole level.
		first, second := masks[0], masks[1]
		firstMoved, secondMoved := first.moved, second.moved
		if firstMoved && first.mask.Size() == 1 {
			second.level = parent.level
		}
		if secondMoved && second.mask.Size() == 1 {
			first.level = parent.level
		}
		first.moved, second.moved = m.moves(first), m.moves(second)
	}
	for _, n := range masks {
		if n.moved && n.mask.Size() > 1 {
			first, second := n.mask.halves()
			n.halves = []*node{
				{mask: first, level: share(n.level, first, n.mask), parent: n},
				{mask: second, level: share(n.level, second, n.mask), parent: n},
			}
		}
	}
}

func (m *Measure) moves(n *node) bool {
	return n.counted && m.design.moves(m.baseline.reproduced, n.reproduced, n.level)
}

// walk visits every mask, a group before its halves, in the request's order.
func (m *Measure) walk(visit func(*node)) {
	var down func(*node)
	down = func(n *node) {
		visit(n)
		for _, half := range n.halves {
			down(half)
		}
	}
	if m.root != nil {
		down(m.root)
	}
}

// Comparisons is every mask that has its count, a group before its halves.
// Until both halves of a group have theirs, neither reads as moved.
func (m *Measure) Comparisons() []Comparison {
	var out []Comparison
	m.walk(func(n *node) {
		if n.counted {
			out = append(out, m.compare(n))
		}
	})
	return out
}

func (m *Measure) compare(n *node) Comparison {
	base := m.baseline.reproduced
	c := Comparison{Mask: n.mask, Reproduced: n.reproduced, Level: n.level, Moved: n.moved}
	c.P = m.design.fisher(base, n.reproduced)
	c.Drop = float64(base)/float64(m.design.Baseline) - float64(n.reproduced)/float64(m.design.PerMask)
	c.Low, c.High = m.design.interval(base, n.reproduced)
	return c
}

// Results is what a finished measure says, in the request's order. Read it
// once Next is empty: a mask still waiting has no result.
func (m *Measure) Results() []Result {
	all := Mask{To: m.candidates}
	switch {
	case m.baseline.pending():
		return nil
	case !m.baseline.counted:
		return []Result{{Mask: all, Kind: KindNotMeasured, Reason: m.baseline.reason}}
	case m.root == nil:
		return []Result{{Mask: all, Kind: KindUnstable}}
	}
	return m.read(m.root)
}

func (m *Measure) read(n *node) []Result {
	switch {
	case n.pending():
		return nil
	case !n.counted:
		return []Result{{Mask: n.mask, Kind: KindNotMeasured, Reason: n.reason}}
	case !n.moved:
		kind := KindInconclusive
		base := m.baseRate()
		if m.design.power([]float64{n.level}, 0)(base, base-InformativeDrop) >= TargetPower {
			kind = KindMeasured
		}
		return []Result{m.result(n, kind)}
	case n.mask.Size() == 1:
		return []Result{m.result(n, KindMeasured)}
	}
	first, second := n.halves[0], n.halves[1]
	if first.counted && second.counted && !first.moved && !second.moved {
		return []Result{m.result(n, KindGroupEffect)}
	}
	return append(m.read(first), m.read(second)...)
}

func (m *Measure) result(n *node, kind Kind) Result {
	path := []float64{n.level}
	for above := n.parent; above != nil; above = above.parent {
		path = append(path, above.level)
	}
	return Result{
		Mask:           n.mask,
		Kind:           kind,
		Comparison:     m.compare(n),
		DetectableDrop: smallestDrop(m.design.power([]float64{n.level}, 0), m.baseRate()),
		PathDrop:       smallestDrop(m.design.power(path, 0), m.baseRate()),
	}
}

func (m *Measure) baseRate() float64 {
	return float64(m.baseline.reproduced) / float64(m.design.Baseline)
}
