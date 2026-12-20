package decisiontrace

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

var aggStart = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// minute is a recording time, n minutes after aggStart.
func minute(n int) time.Time { return aggStart.Add(time.Duration(n) * time.Minute) }

var (
	blobA    = strings.Repeat("a", 40)
	blobB    = strings.Repeat("b", 40)
	blobADR  = strings.Repeat("d", 40)
	shaRead  = strings.Repeat("1", 64)
	shaNarvi = strings.Repeat("2", 64)
	keyed    = strings.Repeat("e", 64)
)

func unitOf(ordinal int, kind UnitKind, repo, origin, version string) Unit {
	return Unit{Ordinal: ordinal, Kind: kind, Repo: repo, Origin: origin, Version: version}
}

// fileUnit is a file of repository app at a version.
func fileAt(ordinal int, origin, version string) Unit {
	return unitOf(ordinal, KindFile, "app", origin, version)
}

// recorded is a recorded, segmented step of the main lane.
func recorded(index int, rebased bool, at int, entered []Unit, left ...int) StepPresence {
	return StepPresence{
		StepID: fmt.Sprintf("m%d.s", index), Index: index, Capture: CaptureRecorded, Segmented: true,
		Rebased: rebased, Entered: entered, Left: left, RecordedAt: minute(at),
	}
}

func onLane(lane string, s StepPresence) StepPresence {
	s.Lane = lane
	s.StepID = lane + "." + s.StepID
	return s
}

func missing(index, at int) StepPresence {
	return StepPresence{StepID: fmt.Sprintf("m%d.s", index), Index: index, Capture: CaptureMissing, RecordedAt: minute(at)}
}

func unsegmented(index, at int) StepPresence {
	return StepPresence{
		StepID: fmt.Sprintf("m%d.s", index), Index: index, Capture: CaptureRecorded, Rebased: true,
		Entered: []Unit{{Ordinal: 90 + index, Kind: KindBackground, Origin: "request"}}, RecordedAt: minute(at),
	}
}

// presenceLine renders a Presence as "steps/turns/sessions/entered first-last".
func presenceLine(p Presence) string {
	return fmt.Sprintf("%d/%d/%d/%d %s-%s", p.Steps, p.Turns, p.Sessions, p.Entered,
		p.FirstSeen.Format("15:04"), p.LastSeen.Format("15:04"))
}

// rendered is an aggregate as lines: the coverage, then each origin
// ("kind repo origin: presence") followed by each of its versions
// ("  version: presence"), a version shown by its first character.
func rendered(a Aggregate) []string {
	out := []string{fmt.Sprintf("coverage %d/%d/%d of %d origins", a.Coverage.Steps, a.Coverage.Traced, a.Coverage.Folded, a.OriginCount)}
	for _, o := range a.Origins {
		out = append(out, fmt.Sprintf("%s %s %s: %s (%d versions)", o.Kind, o.Repo, o.Origin, presenceLine(o.Presence), o.VersionCount))
		for _, v := range o.Versions {
			short := "-"
			if v.Version != "" {
				short = v.Version[:1]
			}
			out = append(out, fmt.Sprintf("  %s: %s", short, presenceLine(v.Presence)))
		}
	}
	return out
}

func TestAggregator(t *testing.T) {
	readDecl := func(o int) Unit { return unitOf(o, KindToolDeclarations, "", "read", shaRead) }
	adr := func(o int) Unit { return unitOf(o, KindADR, "app", "docs/adr/0001-x.md", blobADR) }
	tests := []struct {
		name  string
		kind  UnitKind
		turns []TurnPresence
		want  []string
		// coverageOnly compares the coverage line alone.
		coverageOnly bool
	}{
		{
			name: "counts and versions per origin, two sessions, a sub-agent's lane and an OpenCode turn",
			turns: []TurnPresence{
				{Session: "s1", Turn: "t1", Traced: 5, Untraced: 1, Steps: []StepPresence{
					recorded(1, true, 0, []Unit{readDecl(1), unitOf(2, KindNarviInstructions, "", "instructions", shaNarvi), unitOf(3, KindTurnPrompt, "", "", keyed)}),
					recorded(2, false, 1, []Unit{fileAt(4, "main.go", blobA), unitOf(5, KindToolResult, "", "read:c1", keyed)}),
					recorded(3, false, 2, []Unit{adr(6)}),
					// main.go read again after an edit: a second version, the
					// first still in the request.
					recorded(4, false, 3, []Unit{fileAt(7, "main.go", blobB)}),
					onLane("s1", recorded(1, true, 2, []Unit{readDecl(1), fileAt(2, "main.go", blobA)})),
				}},
				{Session: "s2", Turn: "t2", Traced: 1, Steps: []StepPresence{
					recorded(1, true, 10, []Unit{readDecl(1), adr(2)}),
				}},
				{Session: "s2", Turn: "t3", Untraced: 5},
			},
			want: []string{
				"coverage 12/6/6 of 4 origins",
				"tool_declarations  read: 6/2/2/3 09:00-09:10 (1 versions)",
				"  1: 6/2/2/3 09:00-09:10",
				"file app main.go: 4/1/1/2 09:01-09:03 (2 versions)",
				"  a: 4/1/1/2 09:01-09:03",
				"  b: 1/1/1/1 09:03-09:03",
				"narvi_instructions  instructions: 4/1/1/1 09:00-09:03 (1 versions)",
				"  2: 4/1/1/1 09:00-09:03",
				"adr app docs/adr/0001-x.md: 3/2/2/2 09:02-09:10 (1 versions)",
				"  d: 3/2/2/2 09:02-09:10",
			},
		},
		{
			name: "a step whose request was not seen is not folded, and a unit after it has no known entry",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 3, Steps: []StepPresence{
				recorded(1, true, 0, []Unit{fileAt(1, "a.go", blobA)}),
				missing(2, 1),
				recorded(3, true, 2, []Unit{fileAt(1, "a.go", blobA), fileAt(2, "b.go", blobA)}),
			}}},
			want: []string{
				"coverage 3/3/2 of 2 origins",
				"file app a.go: 2/1/1/1 09:00-09:02 (1 versions)",
				"  a: 2/1/1/1 09:00-09:02",
				"file app b.go: 1/1/1/0 09:02-09:02 (1 versions)",
				"  a: 1/1/1/0 09:02-09:02",
			},
		},
		{
			name: "an unsegmented step is not folded and keeps the listing for a delta after it",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 3, Steps: []StepPresence{
				recorded(1, true, 0, []Unit{fileAt(1, "a.go", blobA)}),
				unsegmented(2, 1),
				recorded(3, false, 2, []Unit{fileAt(2, "b.go", blobA)}),
			}}},
			want: []string{
				"coverage 3/3/2 of 2 origins",
				"file app a.go: 2/1/1/1 09:00-09:02 (1 versions)",
				"  a: 2/1/1/1 09:00-09:02",
				"file app b.go: 1/1/1/0 09:02-09:02 (1 versions)",
				"  a: 1/1/1/0 09:02-09:02",
			},
		},
		{
			name: "a missing index leaves the deltas after it unknown until a full listing",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 4, Steps: []StepPresence{
				recorded(1, true, 0, []Unit{fileAt(1, "a.go", blobA)}),
				recorded(3, false, 2, []Unit{fileAt(2, "b.go", blobA)}),
				recorded(4, false, 3, []Unit{fileAt(3, "c.go", blobA)}),
				recorded(5, true, 4, []Unit{fileAt(1, "a.go", blobA), fileAt(2, "b.go", blobA), fileAt(3, "c.go", blobA)}),
			}}},
			want: []string{
				"coverage 4/4/2 of 3 origins",
				"file app a.go: 2/1/1/1 09:00-09:04 (1 versions)",
				"  a: 2/1/1/1 09:00-09:04",
				"file app b.go: 1/1/1/0 09:04-09:04 (1 versions)",
				"  a: 1/1/1/0 09:04-09:04",
				"file app c.go: 1/1/1/0 09:04-09:04 (1 versions)",
				"  a: 1/1/1/0 09:04-09:04",
			},
		},
		{
			name: "a delta before any full listing is not folded",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 1, Steps: []StepPresence{
				recorded(2, false, 0, []Unit{fileAt(1, "a.go", blobA)}),
			}}},
			want: []string{"coverage 1/1/0 of 0 origins"},
		},
		{
			name: "a unit that leaves and comes back enters twice",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 4, Steps: []StepPresence{
				recorded(1, true, 0, []Unit{fileAt(1, "a.go", blobA), fileAt(2, "b.go", blobA)}),
				recorded(2, false, 1, nil, 1),
				recorded(3, false, 2, []Unit{fileAt(3, "a.go", blobA)}),
				recorded(4, false, 3, nil, 2),
			}}},
			want: []string{
				"coverage 4/4/4 of 2 origins",
				"file app a.go: 3/1/1/2 09:00-09:03 (1 versions)",
				"  a: 3/1/1/2 09:00-09:03",
				"file app b.go: 3/1/1/1 09:00-09:02 (1 versions)",
				"  a: 3/1/1/1 09:00-09:02",
			},
		},
		{
			name: "a listing past the bound of a request's units is unknown until a full listing",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 3, Steps: []StepPresence{
				recorded(1, true, 0, manyFiles(1, MaxUnitsPerStep)),
				recorded(2, false, 1, []Unit{fileAt(MaxUnitsPerStep+1, "over.go", blobA)}),
				recorded(3, false, 2, []Unit{fileAt(MaxUnitsPerStep+2, "after.go", blobA)}),
			}}},
			want:         []string{fmt.Sprintf("coverage 3/3/1 of %d origins", MaxUnitsPerStep)},
			coverageOnly: true,
		},
		{
			name: "positional kinds and a kind this release does not know are never aggregated",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 1, Steps: []StepPresence{
				recorded(1, true, 0, []Unit{
					unitOf(1, KindTurnPrompt, "", "", keyed), unitOf(2, KindToolResult, "", "bash:c1", keyed),
					unitOf(3, KindSubagentResult, "", "c2", keyed), unitOf(4, KindAssistant, "", "", ""),
					unitOf(5, KindThinking, "", "", ""), unitOf(6, KindBackground, "", "request", ""),
					unitOf(7, "later_kind", "", "x", keyed), fileAt(8, "a.go", blobA),
				}),
			}}},
			want: []string{
				"coverage 1/1/1 of 1 origins",
				"file app a.go: 1/1/1/1 09:00-09:00 (1 versions)",
				"  a: 1/1/1/1 09:00-09:00",
			},
		},
		{
			name: "a kind asked for counts that kind alone",
			kind: KindADR,
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 2, Steps: []StepPresence{
				recorded(1, true, 0, []Unit{readDecl(1), fileAt(2, "a.go", blobA)}),
				recorded(2, false, 1, []Unit{adr(3)}),
			}}},
			want: []string{
				"coverage 2/2/2 of 1 origins",
				"adr app docs/adr/0001-x.md: 1/1/1/1 09:01-09:01 (1 versions)",
				"  d: 1/1/1/1 09:01-09:01",
			},
		},
		{
			name: "two turns of one session count one session",
			turns: []TurnPresence{
				{Session: "s1", Turn: "t1", Traced: 1, Steps: []StepPresence{recorded(1, true, 0, []Unit{readDecl(1)})}},
				{Session: "s1", Turn: "t2", Traced: 1, Steps: []StepPresence{recorded(1, true, 5, []Unit{readDecl(1)})}},
			},
			want: []string{
				"coverage 2/2/2 of 1 origins",
				"tool_declarations  read: 2/2/1/2 09:00-09:05 (1 versions)",
				"  1: 2/2/1/2 09:00-09:05",
			},
		},
		{
			name: "a bounded read of a turn's manifests still counts every step it has",
			turns: []TurnPresence{{Session: "s1", Turn: "t1", Traced: 40, Untraced: 2, Steps: []StepPresence{
				recorded(1, true, 0, []Unit{readDecl(1)}),
			}}},
			want: []string{
				"coverage 42/40/1 of 1 origins",
				"tool_declarations  read: 1/1/1/1 09:00-09:00 (1 versions)",
				"  1: 1/1/1/1 09:00-09:00",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAggregator(tt.kind)
			for _, turn := range tt.turns {
				if err := a.Add(turn); err != nil {
					t.Fatalf("add %s: %v", turn.Turn, err)
				}
			}
			got := rendered(a.Result(MaxUnitsPerStep, 20))
			if tt.coverageOnly {
				got = got[:1]
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("aggregate:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// manyFiles is n distinct files from ordinal first on.
func manyFiles(first, n int) []Unit {
	out := make([]Unit, n)
	for i := range out {
		out[i] = fileAt(first+i, fmt.Sprintf("f%05d.go", first+i), blobA)
	}
	return out
}

func TestCoverageShare(t *testing.T) {
	tests := []struct {
		name  string
		turns []TurnPresence
		want  float64
		ok    bool
	}{
		{"no step", nil, 0, false},
		{"every step folded", []TurnPresence{{Session: "s1", Turn: "t1", Traced: 1, Steps: []StepPresence{recorded(1, true, 0, nil)}}}, 1, true},
		{
			"OpenCode steps lower the share",
			[]TurnPresence{
				{Session: "s1", Turn: "t1", Traced: 1, Steps: []StepPresence{recorded(1, true, 0, nil)}},
				{Session: "s2", Turn: "t2", Untraced: 3},
			},
			0.25, true,
		},
		{
			"a missing capture is traced, not folded",
			[]TurnPresence{{Session: "s1", Turn: "t1", Traced: 2, Steps: []StepPresence{recorded(1, true, 0, nil), missing(2, 1)}}},
			0.5, true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewAggregator("")
			for _, turn := range tt.turns {
				if err := a.Add(turn); err != nil {
					t.Fatal(err)
				}
			}
			got, ok := a.Result(10, 10).Coverage.Share()
			if got != tt.want || ok != tt.ok {
				t.Errorf("share = %v, %v; want %v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestAggregatorRefusesASessionLeftEarlier(t *testing.T) {
	a := NewAggregator("")
	steps := []StepPresence{recorded(1, true, 0, []Unit{fileAt(1, "a.go", blobA)})}
	for _, tt := range []struct {
		session string
		want    error
	}{
		{"s1", nil},
		{"s1", nil},
		{"s2", nil},
		{"s1", ErrSessionNotGrouped},
		{"s2", nil},
	} {
		if err := a.Add(TurnPresence{Session: tt.session, Traced: 1, Steps: steps}); !errors.Is(err, tt.want) {
			t.Errorf("add a turn of %s = %v, want %v", tt.session, err, tt.want)
		}
	}
	if got := a.Result(10, 10).Origins[0].Sessions; got != 2 {
		t.Errorf("sessions = %d, want 2: the refused turn is not counted", got)
	}
}

func TestAggregatorResultBounds(t *testing.T) {
	a := NewAggregator("")
	var units []Unit
	for i := range 5 {
		units = append(units, fileAt(i+1, fmt.Sprintf("f%d.go", i), blobA))
	}
	// f0.go is in every step, at a new version each time; the others enter
	// one step each, so f0.go is the most present.
	steps := []StepPresence{recorded(1, true, 0, units[:1])}
	for i := 2; i <= 5; i++ {
		v := strings.Repeat(fmt.Sprint(i), 40)
		steps = append(steps, recorded(i, false, i, []Unit{units[i-1], fileAt(10+i, "f0.go", v)}, steps[len(steps)-1].Entered[len(steps[len(steps)-1].Entered)-1].Ordinal))
	}
	if err := a.Add(TurnPresence{Session: "s1", Turn: "t1", Traced: 5, Steps: steps}); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name                  string
		maxOrigins, maxVers   int
		wantOrigins, wantVers int
	}{
		{"unbounded", 10, 10, 5, 5},
		{"two origins, three versions", 2, 3, 2, 3},
		{"nothing", 0, 0, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := a.Result(tt.maxOrigins, tt.maxVers)
			if r.OriginCount != 5 || len(r.Origins) != tt.wantOrigins {
				t.Fatalf("origins = %d of %d, want %d of 5", len(r.Origins), r.OriginCount, tt.wantOrigins)
			}
			if tt.wantOrigins == 0 {
				return
			}
			first := r.Origins[0]
			if first.Origin != "f0.go" || first.VersionCount != 5 || len(first.Versions) != tt.wantVers {
				t.Fatalf("first origin %s with %d of %d versions, want f0.go with %d of 5", first.Origin, len(first.Versions), first.VersionCount, tt.wantVers)
			}
			if first.Versions[0].Version != strings.Repeat("5", 40) {
				t.Errorf("first version %s, want the latest seen", first.Versions[0].Version)
			}
		})
	}
}

// TestAggregatorAgreesWithFold holds the aggregator to Fold on lanes of
// recorded, segmented steps with no index missing: a version is counted
// at every step whose folded listing holds it, and as entering at every
// step whose listing holds it when the previous step's did not.
func TestAggregatorAgreesWithFold(t *testing.T) {
	seed := uint64(0x9e3779b97f4a7c15)
	next := func(n int) int {
		seed ^= seed << 13
		seed ^= seed >> 7
		seed ^= seed << 17
		return int(seed % uint64(n))
	}
	versions := []string{blobA, blobB}
	compared, entries := 0, 0
	for lane := range 50 {
		var deltas []Delta
		var steps []StepPresence
		present := map[int]bool{}
		ordinal := 0
		last := 2 + next(12)
		for index := 1; index <= last; index++ {
			rebased := index == 1 || next(5) == 0
			var entered []Unit
			var left []int
			if rebased {
				for _, o := range slices.Sorted(maps.Keys(present)) {
					if next(4) == 0 {
						delete(present, o)
					}
				}
				for _, o := range slices.Sorted(maps.Keys(present)) {
					entered = append(entered, fileAt(o, fmt.Sprintf("f%d.go", o%7), versions[o%2]))
				}
			} else {
				for _, o := range slices.Sorted(maps.Keys(present)) {
					if next(4) == 0 {
						left = append(left, o)
						delete(present, o)
					}
				}
			}
			for range next(4) {
				ordinal++
				present[ordinal] = true
				entered = append(entered, fileAt(ordinal, fmt.Sprintf("f%d.go", ordinal%7), versions[ordinal%2]))
			}
			deltas = append(deltas, Delta{Index: index, Rebased: rebased, Entered: entered, Left: left})
			steps = append(steps, recorded(index, rebased, index, entered, left...))
		}

		want := map[string][2]int{} // version key -> steps, entered
		prev := map[string]bool{}
		for i, f := range Fold(deltas) {
			cur := map[string]bool{}
			for _, p := range f.Units {
				cur[p.Unit.Origin+"@"+p.Unit.Version] = true
			}
			for k := range cur {
				w := want[k]
				w[0]++
				if i == 0 || !prev[k] {
					w[1]++
				}
				want[k] = w
			}
			prev = cur
		}

		a := NewAggregator("")
		if err := a.Add(TurnPresence{Session: "s", Turn: "t", Traced: len(steps), Steps: steps}); err != nil {
			t.Fatal(err)
		}
		got := map[string][2]int{}
		for _, o := range a.Result(1000, 1000).Origins {
			for _, v := range o.Versions {
				got[o.Origin+"@"+v.Version] = [2]int{v.Steps, v.Entered}
			}
		}
		if len(got) != len(want) {
			t.Fatalf("lane %d: %d versions counted, Fold gives %d", lane, len(got), len(want))
		}
		for k, w := range want {
			if got[k] != w {
				t.Errorf("lane %d: %s steps and entries %v, Fold gives %v", lane, k, got[k], w)
			}
			compared++
			entries += w[1]
		}
	}
	if compared < 200 || entries <= compared {
		t.Errorf("compared %d versions with %d entries: the lanes are too poor to hold the fold to anything", compared, entries)
	}
}
