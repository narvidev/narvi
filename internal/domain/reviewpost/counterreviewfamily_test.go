package reviewpost_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// TestRenderComment_NotCrossFamilyLine (technical plan §45.2): a deep
// review whose reviewer reported the counter-review done, on a gen
// recorded as same_family, says in one line that the counter-review was
// not cross-family, naming the session's runtime, between "Risks to the
// stack" and "Contested points". Every other case -- the counter-review
// skipped, the light path, an opposed pin, a pin not recorded -- renders
// byte for byte what a verdict with no record renders.
func TestRenderComment_NotCrossFamilyLine(t *testing.T) {
	v := review.Verdict{
		RiskLevel:         review.RiskLevelLow,
		Premise:           review.PremiseStateOK,
		FilesChanged:      2,
		TestsCoverage:     review.TestsCoverageStateAdequate,
		DocsDrift:         review.DocsDriftStateNone,
		ProposedShippable: review.ProposedShippableAuto,
		Shippable:         review.ShippableAuto,
	}
	digest := reviewpost.Digest{
		Summary:             "Adds a retry helper.",
		StackRisks:          "None of note.",
		DescriptionAdequacy: review.DescriptionAdequacyOK,
		AdequacyExplanation: "The body describes the helper.",
		ContestedPoints:     "Whether the retry budget is too high.",
	}
	render := func(f reviewpost.CounterReviewFamily) string {
		return reviewpost.RenderVerdictComment(v, assessmentOf(v), reviewpost.FindingsView{}, digest, "Looks fine.", "narvi-bot", reviewpost.LabelLowRisk, f)
	}
	unrecorded := render(reviewpost.CounterReviewFamily{})
	const line = "_The counter-review was not cross-family: this session's runtime `pi` runs no model of another family with the credentials it resolves._\n\n"

	deepDone := reviewpost.CounterReviewFamily{Path: reviewtriage.DepthDeep, Reported: review.CounterReviewDone, Pin: review.CounterReviewPinSameFamily, Runtime: "pi"}
	tests := []struct {
		name     string
		family   func(reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily
		wantLine string
	}{
		{name: "deep_done_same_family", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily { return f }, wantLine: line},
		{name: "runtime_unread", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily {
			f.Runtime = ""
			return f
		}, wantLine: "_The counter-review was not cross-family: this session's runtime runs no model of another family with the credentials it resolves._\n\n"},
		{name: "skipped", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily {
			f.Reported = review.CounterReviewSkipped
			return f
		}},
		{name: "reported_nothing", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily {
			f.Reported = ""
			return f
		}},
		{name: "light", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily {
			f.Path = reviewtriage.DepthLight
			return f
		}},
		{name: "no_depth", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily {
			f.Path = ""
			return f
		}},
		{name: "opposed", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily {
			f.Pin = review.CounterReviewPinOpposed
			return f
		}},
		{name: "not_recorded", family: func(f reviewpost.CounterReviewFamily) reviewpost.CounterReviewFamily {
			f.Pin = ""
			return f
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			family := tc.family(deepDone)
			got := render(family)
			if family.NotCrossFamily() != (tc.wantLine != "") {
				t.Fatalf("NotCrossFamily() = %v, want %v", family.NotCrossFamily(), tc.wantLine != "")
			}
			if tc.wantLine == "" {
				if got != unrecorded {
					t.Fatalf("the comment differs from a verdict with no record:\n%s", got)
				}
				if strings.Contains(got, "cross-family") {
					t.Fatalf("the comment speaks of the counter-review's family:\n%s", got)
				}
				return
			}
			risks := strings.Index(got, "### Risks to the stack")
			at := strings.Index(got, tc.wantLine)
			contested := strings.Index(got, "### Contested points")
			if at < 0 || strings.Count(got, "cross-family") != 1 {
				t.Fatalf("the comment does not carry the line %q exactly once:\n%s", tc.wantLine, got)
			}
			if risks >= at || at >= contested {
				t.Fatalf("the line sits at %d, want between Risks to the stack (%d) and Contested points (%d)", at, risks, contested)
			}
			if strings.Replace(got, tc.wantLine, "", 1) != unrecorded {
				t.Fatalf("the comment changes more than the one line:\n%s", got)
			}
		})
	}
}
