package autoapproval

import (
	"reflect"
	"slices"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// frozenUnmet is AssessMerge's list as it was built before Evaluated was
// filled (technical plan §33.6): the same three helpers, in the same order.
// Never edit it to follow a change in AssessMerge; the helpers themselves
// are pinned by TestAssessMerge_EquivalentToSequentialOracle.
func frozenUnmet(in MergeInput, cfg EligibilityConfig) []UnmetCriterion {
	if entry, excluded := exclusion(in.Path); excluded {
		return []UnmetCriterion{entry}
	}
	unmet := assessPath(in.Path, in.Accepted)
	return append(unmet, assessEngine(in.Eligibility, in.Path.VerdictUnread, in.Path.FreshnessUnread, cfg, in.Accepted)...)
}

// TestAssessMerge_EvaluatedLeavesUnmetUnchanged runs the oracle's grid:
// filling Evaluated changes no entry of Unmet, every criterion listed
// unmet is among the evaluated, and Evaluated is in Criteria's order with
// no criterion twice.
func TestAssessMerge_EvaluatedLeavesUnmetUnchanged(t *testing.T) {
	t.Parallel()
	cfg := DefaultEligibilityConfig()
	order := map[Criterion]int{}
	for i, c := range Criteria() {
		order[c] = i
	}
	runGrid(t, func() func(MergeInput, gridFail) {
		evaluated := make([]bool, len(order)) // by the criterion's place in order
		return func(in MergeInput, fail gridFail) {
			got := AssessMerge(in, cfg)
			if want := frozenUnmet(in, cfg); (got.Unmet == nil) != (want == nil) || !slices.Equal(got.Unmet, want) {
				fail("Unmet %+v, before Evaluated %+v", got.Unmet, want)
			}
			clear(evaluated)
			last := -1
			for _, c := range got.Evaluated() {
				pos, known := order[c]
				if !known || pos <= last {
					fail("Evaluated %v is not in Criteria's order, once each", got.Evaluated())
					break
				}
				evaluated[pos], last = true, pos
			}
			for _, u := range got.Unmet {
				if pos, known := order[u.Criterion]; !known || !evaluated[pos] {
					fail("%q is listed unmet but not evaluated (%v)", u.Criterion, got.Evaluated())
				}
			}
		}
	})
}

// TestAssessMerge_Evaluated pins which criteria AssessMerge reads, by the
// presuppositions it lists them under.
func TestAssessMerge_Evaluated(t *testing.T) {
	t.Parallel()
	exclusions := []Criterion{CriterionDraft, CriterionSentinelFixFollowUp, CriterionHandoff, CriterionReleaseCut}
	without := func(drop ...Criterion) []Criterion {
		var out []Criterion
		for _, c := range Criteria() {
			keep := true
			for _, d := range drop {
				keep = keep && c != d
			}
			if keep {
				out = append(out, c)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name string
		edit func(*MergeInput)
		want []Criterion
	}{
		{name: "nothing presupposed fails: every criterion", edit: func(*MergeInput) {}, want: Criteria()},
		{name: "a draft: the draft alone", edit: func(m *MergeInput) { m.Path.Draft = true }, want: exclusions[:1]},
		{name: "a sentinel-fix follow-up: up to it", edit: func(m *MergeInput) { m.Path.SentinelFixFollowUp = true }, want: exclusions[:2]},
		{name: "a handoff: up to it", edit: func(m *MergeInput) { m.Path.Handoff = true }, want: exclusions[:3]},
		{name: "a release cut: the four exclusions", edit: func(m *MergeInput) { m.Path.ReleaseCut = true }, want: exclusions},
		{name: "a draft that is also a handoff: the draft alone", edit: func(m *MergeInput) {
			m.Path.Draft = true
			m.Path.Handoff = true
		}, want: exclusions[:1]},
		{name: "findings not counted: no could-not-read or dismissed criterion", edit: func(m *MergeInput) { m.Path.OpenFindings = FindingsFact{} }, want: without(CriterionCouldNotReadFindings, CriterionDismissedFindings)},
		{name: "requirements not read: no required check", edit: func(m *MergeInput) { m.Eligibility.RequiredChecks = RequiredChecks{} }, want: without(CriterionRequiredCheck)},
		{name: "a verdict about another head: no class", edit: func(m *MergeInput) { m.Eligibility.CurrentHeadSHA = "head-2" }, want: without(CriterionShippable)},
		{name: "no verdict: no class", edit: func(m *MergeInput) { m.Eligibility.VerdictAssessed = false }, want: without(CriterionShippable)},
		{name: "the verdict not read: no class", edit: func(m *MergeInput) { m.Path.VerdictUnread = "the verdict could not be read" }, want: without(CriterionShippable)},
		{name: "a verdict whose base alone moved: its class is read", edit: func(m *MergeInput) { m.Eligibility.CurrentBaseSHA = "base-2" }, want: Criteria()},
		{name: "a degraded CI read: CI is still read", edit: func(m *MergeInput) { m.Eligibility.CIConclusionDegraded = true }, want: Criteria()},
		{name: "a non-auto class: read and refused", edit: func(m *MergeInput) { m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman }, want: Criteria()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := gridBaseline()
			tc.edit(&in)
			if got := AssessMerge(in, DefaultEligibilityConfig()).Evaluated(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Evaluated = %v, want %v", got, tc.want)
			}
		})
	}
	if got := (MergeAssessment{}).Evaluated(); got != nil {
		t.Errorf("zero value Evaluated = %v, want nil", got)
	}
}

// TestMergeAssessment_EvaluatedIsACopy: a caller cannot change what the
// assessment says it read.
func TestMergeAssessment_EvaluatedIsACopy(t *testing.T) {
	t.Parallel()
	a := AssessMerge(gridBaseline(), DefaultEligibilityConfig())
	got := a.Evaluated()
	got[0] = "tampered"
	if a.Evaluated()[0] != CriterionDraft {
		t.Errorf("Evaluated()[0] = %q after a caller's write, want %q", a.Evaluated()[0], CriterionDraft)
	}
}
