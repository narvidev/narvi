package decisiontrace

import "sort"

// Delta is one step's presence as a manifest records it: the units that
// entered at the step and the ordinals that left, or, when Rebased, the
// full listing.
type Delta struct {
	Index   int
	Rebased bool
	Entered []Unit
	Left    []int
}

// Present is a unit present at a step, with the index of the step it
// entered at.
type Present struct {
	Unit      Unit
	EnteredAt int
}

// Folded is one step's full listing, by ordinal. Complete is false when
// the listing could not be rebuilt: no rebased listing yet in the lane, or
// a step missing before it since the last one. An incomplete listing says
// so; it is never presented as whole.
type Folded struct {
	Index    int
	Complete bool
	Units    []Present
}

// Fold rebuilds each step's listing from one lane's deltas, in any order:
// a rebased step replaces the listing (a unit keeps the step it entered at
// when its ordinal was already present), any other applies its delta to
// the previous step's. A unit keeps its ordinal for the whole lane.
func Fold(deltas []Delta) []Folded {
	sorted := append([]Delta(nil), deltas...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Index < sorted[j].Index })

	present := map[int]Present{}
	complete := false
	prev := 0
	out := make([]Folded, 0, len(sorted))
	for _, d := range sorted {
		if d.Rebased {
			next := make(map[int]Present, len(d.Entered))
			for _, u := range d.Entered {
				at := d.Index
				if p, ok := present[u.Ordinal]; ok && complete {
					at = p.EnteredAt
				}
				next[u.Ordinal] = Present{Unit: u, EnteredAt: at}
			}
			present = next
			complete = true
		} else {
			if d.Index != prev+1 {
				complete = false
			}
			for _, o := range d.Left {
				delete(present, o)
			}
			for _, u := range d.Entered {
				present[u.Ordinal] = Present{Unit: u, EnteredAt: d.Index}
			}
		}
		prev = d.Index
		units := make([]Present, 0, len(present))
		for _, p := range present {
			units = append(units, p)
		}
		sort.Slice(units, func(i, j int) bool { return units[i].Unit.Ordinal < units[j].Unit.Ordinal })
		out = append(out, Folded{Index: d.Index, Complete: complete, Units: units})
	}
	return out
}
