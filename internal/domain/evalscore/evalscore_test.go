package evalscore_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/narvidev/narvi/internal/domain/evalscore"
)

func line(n int) *int { return &n }

func loc(path string, start, end int) []evalscore.Location {
	return []evalscore.Location{{Path: path, StartLine: start, EndLine: end}}
}

func TestMatches(t *testing.T) {
	d := evalscore.Defect{ID: "d", Locations: []evalscore.Location{
		{Path: "internal/a/b.go", StartLine: 10, EndLine: 20},
		{Path: "internal/a/guard.go", StartLine: 3, EndLine: 3},
	}}
	tests := []struct {
		name string
		f    evalscore.Finding
		want bool
	}{
		{"first line of the range", evalscore.Finding{Path: "internal/a/b.go", Line: line(10)}, true},
		{"last line of the range", evalscore.Finding{Path: "internal/a/b.go", Line: line(20)}, true},
		{"inside", evalscore.Finding{Path: "internal/a/b.go", Line: line(15)}, true},
		{"one before", evalscore.Finding{Path: "internal/a/b.go", Line: line(9)}, false},
		{"one after", evalscore.Finding{Path: "internal/a/b.go", Line: line(21)}, false},
		{"no line", evalscore.Finding{Path: "internal/a/b.go"}, false},
		{"other file, same lines", evalscore.Finding{Path: "internal/a/c.go", Line: line(15)}, false},
		{"leading ./", evalscore.Finding{Path: "./internal/a/b.go", Line: line(15)}, true},
		{"leading /", evalscore.Finding{Path: "/internal/a/b.go", Line: line(15)}, true},
		{"doubled slash", evalscore.Finding{Path: "internal//a/b.go", Line: line(15)}, true},
		{"case differs", evalscore.Finding{Path: "Internal/a/b.go", Line: line(15)}, false},
		{"suffix only", evalscore.Finding{Path: "a/b.go", Line: line(15)}, false},
		{"second location", evalscore.Finding{Path: "internal/a/guard.go", Line: line(3)}, true},
		{"second location's path, first location's lines", evalscore.Finding{Path: "internal/a/guard.go", Line: line(15)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := evalscore.Matches(tc.f, d); got != tc.want {
				t.Errorf("Matches = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRatio(t *testing.T) {
	tests := []struct {
		name    string
		r       evalscore.Ratio
		defined bool
		text    string
	}{
		{"zero denominator has no value", evalscore.Ratio{}, false, "not measured (0 defects)"},
		{"zero numerator is a value", evalscore.Ratio{Num: 0, Den: 4}, true, "0/4 defects (0.0%)"},
		{"partial", evalscore.Ratio{Num: 1, Den: 3}, true, "1/3 defects (33.3%)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.r.Defined(); got != tc.defined {
				t.Errorf("Defined = %v, want %v", got, tc.defined)
			}
			if got := tc.r.String("defects"); got != tc.text {
				t.Errorf("String = %q, want %q", got, tc.text)
			}
		})
	}
}

// Two review cases and one clean case, reused across the Score table.
var (
	caseA = evalscore.Case{ID: "a", Defects: []evalscore.Defect{
		{ID: "a1", Locations: loc("x.go", 10, 12)},
		{ID: "a2", Locations: loc("y.go", 1, 5)},
	}}
	caseB = evalscore.Case{ID: "b", Defects: []evalscore.Defect{
		{ID: "b1", Locations: loc("z.go", 30, 40)},
	}}
	caseClean = evalscore.Case{ID: "clean"}
)

func TestScore(t *testing.T) {
	tests := []struct {
		name  string
		cases []evalscore.Case
		runs  []evalscore.Run
		want  evalscore.Summary
	}{
		{
			name: "no case: nothing measured, no rate",
			want: evalscore.Summary{},
		},
		{
			name:  "no run: every case not run, no rate",
			cases: []evalscore.Case{caseA, caseClean},
			want: evalscore.Summary{
				Cases: 2, ReviewCases: 1, CleanCases: 1, Defects: 2, NotRun: 2,
				PerCase: []evalscore.CaseScore{
					{CaseID: "a", Outcome: evalscore.OutcomeNotRun, Defects: 2},
					{CaseID: "clean", Clean: true, Outcome: evalscore.OutcomeNotRun},
				},
			},
		},
		{
			name:  "stamp differs: not measured even with findings that would match",
			cases: []evalscore.Case{caseA},
			runs: []evalscore.Run{{CaseID: "a", Outcome: evalscore.OutcomeStampDiffers, Findings: []evalscore.Finding{
				{Path: "x.go", Line: line(11)},
			}}},
			want: evalscore.Summary{
				Cases: 1, ReviewCases: 1, Defects: 2, StampDiffers: 1,
				PerCase: []evalscore.CaseScore{{CaseID: "a", Outcome: evalscore.OutcomeStampDiffers, Defects: 2}},
			},
		},
		{
			name:  "no finding on a review case: recall 0 over its defects, precision has no value",
			cases: []evalscore.Case{caseA},
			runs:  []evalscore.Run{{CaseID: "a", Outcome: evalscore.OutcomeAccepted}},
			want: evalscore.Summary{
				Cases: 1, ReviewCases: 1, Defects: 2, Measured: 1, Accepted: 1,
				Recall: evalscore.Ratio{Num: 0, Den: 2},
				PerCase: []evalscore.CaseScore{
					{CaseID: "a", Outcome: evalscore.OutcomeAccepted, Defects: 2, Missed: []string{"a1", "a2"}},
				},
			},
		},
		{
			name:  "a case with no defect: its findings count against precision, recall has no value",
			cases: []evalscore.Case{caseClean},
			runs: []evalscore.Run{{CaseID: "clean", Outcome: evalscore.OutcomeAccepted, Findings: []evalscore.Finding{
				{Path: "x.go", Line: line(11)}, {Path: "w.go"},
			}}},
			want: evalscore.Summary{
				Cases: 1, CleanCases: 1, Measured: 1, Accepted: 1,
				Precision: evalscore.Ratio{Num: 0, Den: 2},
				CleanPass: evalscore.Ratio{Num: 0, Den: 1},
				PerCase: []evalscore.CaseScore{
					{CaseID: "clean", Clean: true, Outcome: evalscore.OutcomeAccepted, Findings: 2},
				},
			},
		},
		{
			name:  "a clean case with no finding: it passes, and precision has no rate",
			cases: []evalscore.Case{caseClean},
			runs:  []evalscore.Run{{CaseID: "clean", Outcome: evalscore.OutcomeAccepted}},
			want: evalscore.Summary{
				Cases: 1, CleanCases: 1, Measured: 1, Accepted: 1,
				CleanPass: evalscore.Ratio{Num: 1, Den: 1},
				PerCase:   []evalscore.CaseScore{{CaseID: "clean", Clean: true, Outcome: evalscore.OutcomeAccepted}},
			},
		},
		{
			name:  "a refused payload: measured, every defect missed, its findings ignored, counted apart",
			cases: []evalscore.Case{caseB},
			runs: []evalscore.Run{{CaseID: "b", Outcome: evalscore.OutcomeRefused, Findings: []evalscore.Finding{
				{Path: "z.go", Line: line(35)},
			}}},
			want: evalscore.Summary{
				Cases: 1, ReviewCases: 1, Defects: 1, Measured: 1, Refused: 1,
				Recall: evalscore.Ratio{Num: 0, Den: 1},
				PerCase: []evalscore.CaseScore{
					{CaseID: "b", Outcome: evalscore.OutcomeRefused, Defects: 1, Missed: []string{"b1"}},
				},
			},
		},
		{
			name:  "no verdict posted: measured like a refusal",
			cases: []evalscore.Case{caseB},
			runs:  []evalscore.Run{{CaseID: "b", Outcome: evalscore.OutcomeNoVerdict}},
			want: evalscore.Summary{
				Cases: 1, ReviewCases: 1, Defects: 1, Measured: 1, NoVerdict: 1,
				Recall: evalscore.Ratio{Num: 0, Den: 1},
				PerCase: []evalscore.CaseScore{
					{CaseID: "b", Outcome: evalscore.OutcomeNoVerdict, Defects: 1, Missed: []string{"b1"}},
				},
			},
		},
		{
			name:  "a clean case whose payload was refused fails, it is not a clean review",
			cases: []evalscore.Case{caseClean},
			runs:  []evalscore.Run{{CaseID: "clean", Outcome: evalscore.OutcomeRefused}},
			want: evalscore.Summary{
				Cases: 1, CleanCases: 1, Measured: 1, Refused: 1,
				CleanPass: evalscore.Ratio{Num: 0, Den: 1},
				PerCase:   []evalscore.CaseScore{{CaseID: "clean", Clean: true, Outcome: evalscore.OutcomeRefused}},
			},
		},
		{
			name:  "a clean case with no verdict fails too",
			cases: []evalscore.Case{caseClean},
			runs:  []evalscore.Run{{CaseID: "clean", Outcome: evalscore.OutcomeNoVerdict}},
			want: evalscore.Summary{
				Cases: 1, CleanCases: 1, Measured: 1, NoVerdict: 1,
				CleanPass: evalscore.Ratio{Num: 0, Den: 1},
				PerCase:   []evalscore.CaseScore{{CaseID: "clean", Clean: true, Outcome: evalscore.OutcomeNoVerdict}},
			},
		},
		{
			name:  "a case that changed since the run is not measured",
			cases: []evalscore.Case{caseB},
			runs: []evalscore.Run{{CaseID: "b", Outcome: evalscore.OutcomeCaseChanged, Findings: []evalscore.Finding{
				{Path: "z.go", Line: line(35)},
			}}},
			want: evalscore.Summary{
				Cases: 1, ReviewCases: 1, Defects: 1, CaseChanged: 1,
				PerCase: []evalscore.CaseScore{{CaseID: "b", Outcome: evalscore.OutcomeCaseChanged, Defects: 1}},
			},
		},
		{
			name:  "a run's depth is carried into its score",
			cases: []evalscore.Case{caseClean},
			runs:  []evalscore.Run{{CaseID: "clean", Outcome: evalscore.OutcomeAccepted, Depth: evalscore.DepthDeep}},
			want: evalscore.Summary{
				Cases: 1, CleanCases: 1, Measured: 1, Accepted: 1,
				CleanPass: evalscore.Ratio{Num: 1, Den: 1},
				PerCase:   []evalscore.CaseScore{{CaseID: "clean", Depth: evalscore.DepthDeep, Clean: true, Outcome: evalscore.OutcomeAccepted}},
			},
		},
		{
			name:  "a run at a depth the current triage no longer gives the case is not measured",
			cases: []evalscore.Case{caseB},
			runs: []evalscore.Run{{CaseID: "b", Outcome: evalscore.OutcomeDepthChanged, Findings: []evalscore.Finding{
				{Path: "z.go", Line: line(35)},
			}}},
			want: evalscore.Summary{
				Cases: 1, ReviewCases: 1, Defects: 1, DepthChanged: 1,
				PerCase: []evalscore.CaseScore{{CaseID: "b", Outcome: evalscore.OutcomeDepthChanged, Defects: 1}},
			},
		},
		{
			name:  "duplicates of a true finding count once: five copies and three false findings give 1/8",
			cases: []evalscore.Case{caseB},
			runs: []evalscore.Run{{CaseID: "b", Outcome: evalscore.OutcomeAccepted, Findings: []evalscore.Finding{
				{Path: "z.go", Line: line(30)}, {Path: "z.go", Line: line(31)}, {Path: "z.go", Line: line(32)},
				{Path: "z.go", Line: line(33)}, {Path: "z.go", Line: line(34)},
				{Path: "q.go", Line: line(1)}, {Path: "q.go", Line: line(2)}, {Path: "z.go"},
			}}},
			want: evalscore.Summary{
				Cases: 1, ReviewCases: 1, Defects: 1, Measured: 1, Accepted: 1,
				Recall:    evalscore.Ratio{Num: 1, Den: 1},
				Precision: evalscore.Ratio{Num: 1, Den: 8},
				PerCase: []evalscore.CaseScore{
					{CaseID: "b", Outcome: evalscore.OutcomeAccepted, Defects: 1, Found: []string{"b1"}, Findings: 8, MatchingFindings: 1},
				},
			},
		},
		{
			name: "one finding on lines two defects share establishes one of them, two establish both",
			cases: []evalscore.Case{{ID: "shared", Defects: []evalscore.Defect{
				{ID: "s1", Locations: loc("d.go", 10, 20)},
				{ID: "s2", Locations: loc("d.go", 15, 25)},
			}}, {ID: "shared2", Defects: []evalscore.Defect{
				{ID: "t1", Locations: loc("d.go", 10, 20)},
				{ID: "t2", Locations: loc("d.go", 15, 25)},
			}}},
			runs: []evalscore.Run{
				{CaseID: "shared", Outcome: evalscore.OutcomeAccepted, Findings: []evalscore.Finding{{Path: "d.go", Line: line(16)}}},
				// The first finding could take either defect; the second
				// only t1. The matching gives each its own.
				{CaseID: "shared2", Outcome: evalscore.OutcomeAccepted, Findings: []evalscore.Finding{
					{Path: "d.go", Line: line(16)}, {Path: "d.go", Line: line(11)},
				}},
			},
			want: evalscore.Summary{
				Cases: 2, ReviewCases: 2, Defects: 4, Measured: 2, Accepted: 2,
				Recall:    evalscore.Ratio{Num: 3, Den: 4},
				Precision: evalscore.Ratio{Num: 3, Den: 3},
				PerCase: []evalscore.CaseScore{
					{CaseID: "shared", Outcome: evalscore.OutcomeAccepted, Defects: 2, Found: []string{"s1"}, Missed: []string{"s2"}, Findings: 1, MatchingFindings: 1},
					{CaseID: "shared2", Outcome: evalscore.OutcomeAccepted, Defects: 2, Found: []string{"t1", "t2"}, Findings: 2, MatchingFindings: 2},
				},
			},
		},
		{
			name:  "mixed population: denominators span only the measured cases",
			cases: []evalscore.Case{caseA, caseB, caseClean},
			runs: []evalscore.Run{
				{CaseID: "a", Outcome: evalscore.OutcomeAccepted, Findings: []evalscore.Finding{
					{Path: "x.go", Line: line(10)}, // a1
					{Path: "x.go", Line: line(12)}, // a1 again: a duplicate, not kept by the matching
					{Path: "y.go", Line: line(9)},  // near a2, outside it
					{Path: "z.go", Line: line(35)}, // b1's place, but b1 belongs to another case
				}},
				{CaseID: "b", Outcome: evalscore.OutcomeStampDiffers},
				{CaseID: "clean", Outcome: evalscore.OutcomeAccepted, Findings: []evalscore.Finding{{Path: "q.go", Line: line(1)}}},
			},
			want: evalscore.Summary{
				Cases: 3, ReviewCases: 2, CleanCases: 1, Defects: 3,
				Measured: 2, StampDiffers: 1, Accepted: 2,
				Recall:    evalscore.Ratio{Num: 1, Den: 2},
				Precision: evalscore.Ratio{Num: 1, Den: 5},
				CleanPass: evalscore.Ratio{Num: 0, Den: 1},
				PerCase: []evalscore.CaseScore{
					{CaseID: "a", Outcome: evalscore.OutcomeAccepted, Defects: 2, Found: []string{"a1"}, Missed: []string{"a2"}, Findings: 4, MatchingFindings: 1},
					{CaseID: "b", Outcome: evalscore.OutcomeStampDiffers, Defects: 1},
					{CaseID: "clean", Clean: true, Outcome: evalscore.OutcomeAccepted, Findings: 1},
				},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := evalscore.Score(tc.cases, tc.runs)
			if err != nil {
				t.Fatalf("Score: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Score mismatch\n got: %+v\nwant: %+v", got, tc.want)
			}
		})
	}
}

func TestScore_RefusesInvalidInput(t *testing.T) {
	tests := []struct {
		name  string
		cases []evalscore.Case
		runs  []evalscore.Run
	}{
		{"case without id", []evalscore.Case{{}}, nil},
		{"duplicate case", []evalscore.Case{caseA, caseA}, nil},
		{"defect without id", []evalscore.Case{{ID: "c", Defects: []evalscore.Defect{{Locations: loc("a", 1, 1)}}}}, nil},
		{"defect without location", []evalscore.Case{{ID: "c", Defects: []evalscore.Defect{{ID: "d"}}}}, nil},
		{"duplicate defect", []evalscore.Case{{ID: "c", Defects: []evalscore.Defect{
			{ID: "d", Locations: loc("a", 1, 1)}, {ID: "d", Locations: loc("b", 1, 1)},
		}}}, nil},
		{"defect without path", []evalscore.Case{{ID: "c", Defects: []evalscore.Defect{{ID: "d", Locations: loc("", 1, 1)}}}}, nil},
		{"line zero", []evalscore.Case{{ID: "c", Defects: []evalscore.Defect{{ID: "d", Locations: loc("a", 0, 1)}}}}, nil},
		{"inverted range", []evalscore.Case{{ID: "c", Defects: []evalscore.Defect{{ID: "d", Locations: loc("a", 5, 4)}}}}, nil},
		{"run of an unknown case", []evalscore.Case{caseA}, []evalscore.Run{{CaseID: "nope", Outcome: evalscore.OutcomeAccepted}}},
		{"two runs of one case", []evalscore.Case{caseA}, []evalscore.Run{
			{CaseID: "a", Outcome: evalscore.OutcomeAccepted}, {CaseID: "a", Outcome: evalscore.OutcomeRefused},
		}},
		{"unknown outcome", []evalscore.Case{caseA}, []evalscore.Run{{CaseID: "a", Outcome: "great"}}},
		{"empty outcome", []evalscore.Case{caseA}, []evalscore.Run{{CaseID: "a"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := evalscore.Score(tc.cases, tc.runs); !errors.Is(err, evalscore.ErrInvalidInput) {
				t.Errorf("Score error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestStamp(t *testing.T) {
	current := evalscore.Stamp{
		Prompts: "sha256:p", LightModel: "small", LightEffort: "default", DeepModel: "large", DeepEffort: "high",
		CounterReviewerModel: "other", RuntimeName: "opencode", RuntimeVersion: "1.0.0", ExtensionLockfile: "none",
	}
	seed := evalscore.Stamp{
		Prompts: "seed", LightModel: "seed", LightEffort: "seed", DeepModel: "seed", DeepEffort: "seed",
		CounterReviewerModel: "seed", RuntimeName: "seed", RuntimeVersion: "seed", ExtensionLockfile: "seed", PolicyVersion: "seed",
	}
	all := []string{"prompts", "lightModel", "lightEffort", "deepModel", "deepEffort", "counterReviewerModel", "runtimeName", "runtimeVersion", "extensionLockfile"}
	with := func(edit func(*evalscore.Stamp)) evalscore.Stamp {
		s := current
		edit(&s)
		return s
	}
	unnamed := with(func(s *evalscore.Stamp) { s.LightModel, s.DeepModel = "", "" })

	tests := []struct {
		name    string
		set     evalscore.Stamp
		current *evalscore.Stamp
		want    []string
		missing []string
	}{
		{"equal", current, nil, nil, nil},
		{"a prompt changed", with(func(s *evalscore.Stamp) { s.Prompts = "sha256:q" }), nil, []string{"prompts"}, nil},
		{"the light model changed", with(func(s *evalscore.Stamp) { s.LightModel = "x" }), nil, []string{"lightModel"}, nil},
		{"the light effort changed", with(func(s *evalscore.Stamp) { s.LightEffort = "x" }), nil, []string{"lightEffort"}, nil},
		{"the deep model changed", with(func(s *evalscore.Stamp) { s.DeepModel = "x" }), nil, []string{"deepModel"}, nil},
		{"the deep effort changed", with(func(s *evalscore.Stamp) { s.DeepEffort = "x" }), nil, []string{"deepEffort"}, nil},
		{"the counter-reviewer changed", with(func(s *evalscore.Stamp) { s.CounterReviewerModel = "x" }), nil, []string{"counterReviewerModel"}, nil},
		{"routed against unrouted", with(func(s *evalscore.Stamp) { s.PolicyVersion = "3" }), nil, []string{"policyVersion"}, nil},
		{"seed differs everywhere", seed, nil, append(append([]string{}, all...), "policyVersion"), nil},
		{"empty stamp", evalscore.Stamp{}, nil, all, all},
		{"unnamed current models differ even from an empty set", unnamed, &unnamed, []string{"lightModel", "deepModel"}, []string{"lightModel", "deepModel"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cur := current
			if tc.current != nil {
				cur = *tc.current
			}
			if got := tc.set.Differences(cur); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Differences = %v, want %v", got, tc.want)
			}
			if got := tc.set.Missing(); !reflect.DeepEqual(got, tc.missing) {
				t.Errorf("Missing = %v, want %v", got, tc.missing)
			}
		})
	}
}

func TestStamp_ForDepth(t *testing.T) {
	s := evalscore.Stamp{LightModel: "small", LightEffort: "default", DeepModel: "large", DeepEffort: "high", CounterReviewerModel: "other"}
	tests := []struct {
		depth                          string
		model, effort, counterReviewer string
		ok                             bool
	}{
		{evalscore.DepthLight, "small", "default", "", true},
		{evalscore.DepthDeep, "large", "high", "other", true},
		{"medium", "", "", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.depth, func(t *testing.T) {
			m, e, c, ok := s.ForDepth(tc.depth)
			if m != tc.model || e != tc.effort || c != tc.counterReviewer || ok != tc.ok {
				t.Errorf("ForDepth(%q) = %q %q %q %v, want %q %q %q %v", tc.depth, m, e, c, ok, tc.model, tc.effort, tc.counterReviewer, tc.ok)
			}
		})
	}
}

func TestCompare(t *testing.T) {
	scored := func(id, hash string, clean bool, outcome evalscore.Outcome, found []string, findings, matching int) evalscore.CaseScore {
		return evalscore.CaseScore{CaseID: id, CaseHash: hash, Clean: clean, Outcome: outcome, Found: found, Findings: findings, MatchingFindings: matching}
	}
	accepted := func(id string, found []string, findings, matching int) evalscore.CaseScore {
		return scored(id, "h", false, evalscore.OutcomeAccepted, found, findings, matching)
	}
	notMeasured := func(id string) evalscore.CaseScore {
		return scored(id, "h", false, evalscore.OutcomeStampDiffers, nil, 0, 0)
	}
	tests := []struct {
		name     string
		baseline []evalscore.CaseScore
		current  []evalscore.CaseScore
		want     []evalscore.Comparison
		changed  []bool
	}{
		{name: "nothing on either side", want: []evalscore.Comparison{}},
		{
			name:     "neither measured: not measured, never unchanged",
			baseline: []evalscore.CaseScore{notMeasured("a")},
			current:  []evalscore.CaseScore{notMeasured("a")},
			want:     []evalscore.Comparison{{CaseID: "a", Reason: "measured by neither"}},
		},
		{
			name:     "baseline measured, new result not",
			baseline: []evalscore.CaseScore{accepted("a", []string{"a1"}, 1, 1)},
			current:  []evalscore.CaseScore{notMeasured("a")},
			want:     []evalscore.Comparison{{CaseID: "a", Reason: "not measured by the new result"}},
		},
		{
			name:     "new result measured, baseline not",
			baseline: []evalscore.CaseScore{notMeasured("a")},
			current:  []evalscore.CaseScore{accepted("a", nil, 0, 0)},
			want:     []evalscore.Comparison{{CaseID: "a", Reason: "not measured by the baseline"}},
		},
		{
			name:     "case only on one side",
			baseline: []evalscore.CaseScore{accepted("old", nil, 0, 0)},
			current:  []evalscore.CaseScore{accepted("new", nil, 0, 0)},
			want: []evalscore.Comparison{
				{CaseID: "new", Reason: "not in the baseline"},
				{CaseID: "old", Reason: "not in the new result"},
			},
		},
		{
			name:     "the case changed since the baseline: a widened range must not read as gained",
			baseline: []evalscore.CaseScore{scored("a", "v1", false, evalscore.OutcomeAccepted, nil, 1, 0)},
			current:  []evalscore.CaseScore{scored("a", "v2", false, evalscore.OutcomeAccepted, []string{"a1"}, 1, 1)},
			want:     []evalscore.Comparison{{CaseID: "a", Reason: "case changed since the baseline"}},
		},
		{
			name:     "a defect lost and another gained",
			baseline: []evalscore.CaseScore{accepted("a", []string{"a1", "a3"}, 3, 2)},
			current:  []evalscore.CaseScore{accepted("a", []string{"a2", "a3"}, 5, 2)},
			want: []evalscore.Comparison{{
				CaseID: "a", Measured: true, BaselineOutcome: evalscore.OutcomeAccepted, CurrentOutcome: evalscore.OutcomeAccepted,
				Lost: []string{"a1"}, Gained: []string{"a2"},
				BaselineFindings: 3, BaselineMatching: 2, CurrentFindings: 5, CurrentMatching: 2,
			}},
			changed: []bool{true},
		},
		{
			name:     "a review case went from accepted to refused",
			baseline: []evalscore.CaseScore{accepted("a", nil, 0, 0)},
			current:  []evalscore.CaseScore{scored("a", "h", false, evalscore.OutcomeRefused, nil, 0, 0)},
			want: []evalscore.Comparison{{
				CaseID: "a", Measured: true, BaselineOutcome: evalscore.OutcomeAccepted, CurrentOutcome: evalscore.OutcomeRefused,
			}},
			changed: []bool{true},
		},
		{
			name:     "a clean case went from passed to no verdict",
			baseline: []evalscore.CaseScore{scored("c", "h", true, evalscore.OutcomeAccepted, nil, 0, 0)},
			current:  []evalscore.CaseScore{scored("c", "h", true, evalscore.OutcomeNoVerdict, nil, 0, 0)},
			want: []evalscore.Comparison{{
				CaseID: "c", Clean: true, Measured: true, BaselineOutcome: evalscore.OutcomeAccepted, CurrentOutcome: evalscore.OutcomeNoVerdict,
				BaselineCleanPass: true,
			}},
			changed: []bool{true},
		},
		{
			name:     "a case triage moved from light to deep shows its depths",
			baseline: []evalscore.CaseScore{{CaseID: "a", CaseHash: "h", Depth: evalscore.DepthLight, Outcome: evalscore.OutcomeAccepted}},
			current:  []evalscore.CaseScore{{CaseID: "a", CaseHash: "h", Depth: evalscore.DepthDeep, Outcome: evalscore.OutcomeAccepted}},
			want: []evalscore.Comparison{{
				CaseID: "a", Measured: true, BaselineOutcome: evalscore.OutcomeAccepted, CurrentOutcome: evalscore.OutcomeAccepted,
				BaselineDepth: evalscore.DepthLight, CurrentDepth: evalscore.DepthDeep,
			}},
			changed: []bool{true},
		},
		{
			name:     "measured on both sides, nothing changed",
			baseline: []evalscore.CaseScore{accepted("a", nil, 0, 0)},
			current:  []evalscore.CaseScore{accepted("a", nil, 0, 0)},
			want: []evalscore.Comparison{{
				CaseID: "a", Measured: true, BaselineOutcome: evalscore.OutcomeAccepted, CurrentOutcome: evalscore.OutcomeAccepted,
			}},
			changed: []bool{false},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := evalscore.Compare(tc.baseline, tc.current)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Compare mismatch\n got: %+v\nwant: %+v", got, tc.want)
			}
			for i, want := range tc.changed {
				if got[i].Changed() != want {
					t.Errorf("Changed() = %v, want %v", got[i].Changed(), want)
				}
			}
		})
	}
}
