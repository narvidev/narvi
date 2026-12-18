package decisiontrace

import (
	"fmt"
	"strings"
	"testing"
)

func u(ordinal int) Unit {
	return Unit{Ordinal: ordinal, Kind: KindFile, Origin: fmt.Sprintf("f%d", ordinal)}
}

// listing renders a folded step as "complete|ordinal@enteredAt,...".
func listing(f Folded) string {
	parts := make([]string, len(f.Units))
	for i, p := range f.Units {
		parts[i] = fmt.Sprintf("%d@%d", p.Unit.Ordinal, p.EnteredAt)
	}
	state := "complete"
	if !f.Complete {
		state = "incomplete"
	}
	return state + "|" + strings.Join(parts, ",")
}

func TestFold(t *testing.T) {
	tests := []struct {
		name   string
		deltas []Delta
		want   []string
	}{
		{
			"a rebased start then deltas",
			[]Delta{
				{Index: 1, Rebased: true, Entered: []Unit{u(1), u(2)}},
				{Index: 2, Entered: []Unit{u(3)}},
				{Index: 3, Entered: []Unit{u(4)}, Left: []int{2}},
			},
			[]string{"complete|1@1,2@1", "complete|1@1,2@1,3@2", "complete|1@1,3@2,4@3"},
		},
		{
			"out of order, the same listing",
			[]Delta{
				{Index: 3, Entered: []Unit{u(4)}, Left: []int{2}},
				{Index: 1, Rebased: true, Entered: []Unit{u(1), u(2)}},
				{Index: 2, Entered: []Unit{u(3)}},
			},
			[]string{"complete|1@1,2@1", "complete|1@1,2@1,3@2", "complete|1@1,3@2,4@3"},
		},
		{
			"no rebased listing yet is incomplete",
			[]Delta{{Index: 1, Entered: []Unit{u(1)}}},
			[]string{"incomplete|1@1"},
		},
		{
			"a missing step makes the rest incomplete until a rebase",
			[]Delta{
				{Index: 1, Rebased: true, Entered: []Unit{u(1)}},
				{Index: 3, Entered: []Unit{u(3)}},
				{Index: 4, Entered: []Unit{u(4)}},
				{Index: 5, Rebased: true, Entered: []Unit{u(1), u(5)}},
			},
			[]string{"complete|1@1", "incomplete|1@1,3@3", "incomplete|1@1,3@3,4@4", "complete|1@5,5@5"},
		},
		{
			"a rebase keeps when a unit entered",
			[]Delta{
				{Index: 1, Rebased: true, Entered: []Unit{u(1), u(2)}},
				{Index: 2, Entered: []Unit{u(3)}},
				{Index: 3, Rebased: true, Entered: []Unit{u(1), u(3), u(9)}},
			},
			[]string{"complete|1@1,2@1", "complete|1@1,2@1,3@2", "complete|1@1,3@2,9@3"},
		},
		{
			"a repeated index is incomplete",
			[]Delta{
				{Index: 1, Rebased: true, Entered: []Unit{u(1)}},
				{Index: 1, Entered: []Unit{u(2)}},
			},
			[]string{"complete|1@1", "incomplete|1@1,2@1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Fold(tt.deltas)
			if len(got) != len(tt.want) {
				t.Fatalf("Fold returned %d steps, want %d", len(got), len(tt.want))
			}
			for i, f := range got {
				if l := listing(f); l != tt.want[i] {
					t.Errorf("step %d = %s, want %s", f.Index, l, tt.want[i])
				}
			}
		})
	}
}

// TestFold_EqualsFullListings builds a lane step by step, keeping the full
// listing of each step beside it, and checks the folded deltas give every
// listing back.
func TestFold_EqualsFullListings(t *testing.T) {
	full := map[int]bool{}
	var deltas []Delta
	var want []string
	next := 1
	for index := 1; index <= 40; index++ {
		d := Delta{Index: index, Rebased: index == 1 || index%13 == 0}
		if d.Rebased && index > 1 {
			// A compaction: half the units leave, the listing is given whole.
			for o := range full {
				if o%2 == 0 {
					delete(full, o)
				}
			}
		} else if index%3 == 0 {
			for o := range full {
				if o%5 == 0 {
					delete(full, o)
					d.Left = append(d.Left, o)
				}
			}
		}
		full[next] = true
		if !d.Rebased {
			d.Entered = append(d.Entered, u(next))
		}
		next++
		if d.Rebased {
			for o := range full {
				d.Entered = append(d.Entered, u(o))
			}
		}
		deltas = append(deltas, d)
		var ords []string
		for o := 1; o < next; o++ {
			if full[o] {
				ords = append(ords, fmt.Sprint(o))
			}
		}
		want = append(want, strings.Join(ords, ","))
	}
	for i, f := range Fold(deltas) {
		ords := make([]string, len(f.Units))
		for j, p := range f.Units {
			ords[j] = fmt.Sprint(p.Unit.Ordinal)
		}
		if got := strings.Join(ords, ","); got != want[i] || !f.Complete {
			t.Errorf("step %d = %s (complete %v), want %s", f.Index, got, f.Complete, want[i])
		}
	}
}
