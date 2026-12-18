package review_test

import (
	"reflect"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// shippableInputs is ComputeShippable's arguments, for a table to edit.
type shippableInputs struct {
	risk      review.RiskLevel
	coverage  review.TestsCoverageState
	premise   review.PremiseState
	adequacy  review.DescriptionAdequacy
	counter   review.CounterReviewStatus
	findings  review.OpenFindings
	contested review.ContestedPoints
}

// cleanInputs is a low-risk verdict no floor raises.
func cleanInputs() shippableInputs {
	return shippableInputs{
		risk:      review.RiskLevelLow,
		coverage:  review.TestsCoverageStateAdequate,
		premise:   review.PremiseStateOK,
		adequacy:  review.DescriptionAdequacyOK,
		counter:   review.CounterReviewDone,
		findings:  review.OpenFindings{Known: true},
		contested: review.ContestedPointsNone,
	}
}

func (in shippableInputs) assess() review.ShippableAssessment {
	return review.ComputeShippable(in.risk, in.coverage, in.premise, in.adequacy, in.counter, in.findings, in.contested)
}

// TestShippableAssessment_AboveBaseline pins what a floor's refusal is
// (technical plan §33.6): a floor whose level ranks above the class the
// reported risk alone gives, every such floor and not only the highest,
// never the risk level itself, and never a floor at the baseline's level.
func TestShippableAssessment_AboveBaseline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*shippableInputs)
		want []review.ShippableInput
	}{
		{name: "low and clean: nothing", edit: func(*shippableInputs) {}},
		{
			name: "low: every raising floor is listed, in parameter order",
			edit: func(in *shippableInputs) {
				in.premise = review.PremiseStateQuestionable
				in.adequacy = review.DescriptionAdequacyMisleading
				in.counter = review.CounterReviewSkipped
				in.findings = review.OpenFindings{Known: true, Medium: 1}
				in.contested = review.ContestedPointsPresent
			},
			want: []review.ShippableInput{review.ShippableInputPremise, review.ShippableInputDescriptionAdequacy, review.ShippableInputCounterReview, review.ShippableInputOpenFindings, review.ShippableInputContestedPoints},
		},
		{
			name: "low: a count not read refuses once, as open findings",
			edit: func(in *shippableInputs) { in.findings = review.OpenFindings{} },
			want: []review.ShippableInput{review.ShippableInputOpenFindings},
		},
		{
			name: "low: a could-not-read finding refuses on its own",
			edit: func(in *shippableInputs) {
				in.findings = review.OpenFindings{Known: true, CouldNotRead: review.SeverityCounts{High: 1}}
			},
			want: []review.ShippableInput{review.ShippableInputCouldNotRead},
		},
		{
			name: "low: an unrecognized coverage value refuses",
			edit: func(in *shippableInputs) { in.coverage = "unknown" },
			want: []review.ShippableInput{review.ShippableInputTestsCoverage},
		},
		{
			name: "low: insufficient coverage gives auto and refuses nothing",
			edit: func(in *shippableInputs) { in.coverage = review.TestsCoverageStateInsufficient },
		},
		{
			name: "medium: a needs_human floor is at the baseline and changes nothing",
			edit: func(in *shippableInputs) {
				in.risk = review.RiskLevelMedium
				in.premise = review.PremiseStateQuestionable
				in.adequacy = review.DescriptionAdequacyMisleading
				in.contested = review.ContestedPointsPresent
			},
		},
		{
			name: "medium: a block floor still ranks above",
			edit: func(in *shippableInputs) {
				in.risk = review.RiskLevelMedium
				in.premise = review.PremiseStateNotAPR
				in.adequacy = review.DescriptionAdequacyMisleading
			},
			want: []review.ShippableInput{review.ShippableInputPremise},
		},
		{
			name: "high: an open finding is at the baseline",
			edit: func(in *shippableInputs) {
				in.risk = review.RiskLevelHigh
				in.findings = review.OpenFindings{Known: true, High: 2}
			},
		},
		{
			name: "unrecognized risk: the baseline is needs_human, an unset premise blocks",
			edit: func(in *shippableInputs) {
				in.risk = ""
				in.coverage = ""
				in.premise = ""
			},
			want: []review.ShippableInput{review.ShippableInputPremise},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := cleanInputs()
			tc.edit(&in)
			a := in.assess()
			var got []review.ShippableInput
			for _, b := range a.AboveBaseline() {
				if b.Input == review.ShippableInputRiskLevel {
					t.Errorf("the risk level is listed: it is the baseline, never a refusal")
				}
				got = append(got, b.Input)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("AboveBaseline inputs = %v, want %v (blockers %+v)", got, tc.want, a.Blockers())
			}
		})
	}
}

// TestShippableAssessment_AboveBaselineIsAmongTheBlockers: every floor
// AboveBaseline lists is a blocker, with the blocker's own value and level,
// so the two never disagree; and the zero value lists none.
func TestShippableAssessment_AboveBaselineIsAmongTheBlockers(t *testing.T) {
	t.Parallel()
	if got := (review.ShippableAssessment{}).AboveBaseline(); got != nil {
		t.Errorf("zero value AboveBaseline = %+v, want nil", got)
	}
	for _, risk := range []review.RiskLevel{review.RiskLevelLow, review.RiskLevelMedium, review.RiskLevelHigh, ""} {
		for _, premise := range []review.PremiseState{review.PremiseStateOK, review.PremiseStateQuestionable, review.PremiseStateNotAPR} {
			for _, adequacy := range []review.DescriptionAdequacy{review.DescriptionAdequacyOK, review.DescriptionAdequacyMisleading} {
				in := cleanInputs()
				in.risk, in.premise, in.adequacy = risk, premise, adequacy
				a := in.assess()
				blockers := map[review.ShippableInput]review.Blocker{}
				for _, b := range a.Blockers() {
					blockers[b.Input] = b
				}
				for _, b := range a.AboveBaseline() {
					if blockers[b.Input] != b {
						t.Errorf("risk %q premise %q adequacy %q: AboveBaseline lists %+v, the blockers %+v", risk, premise, adequacy, b, a.Blockers())
					}
				}
			}
		}
	}
}
