package reviewpost_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestStanding is the one table for what a stored finding holds (§26.1):
// every status crossed with its kind, whether it names what the
// reviewer could not read, every severity, the rubric version of its latest
// publication and whether a rubric-rated publication ever gave it medium or
// high. A rebutted finding stands as it would open, dismissed in place of
// blocking or could-not-read; any other status that no longer blocks merge
// is resolved; then the precedence is suggestion (a coverage finding rated
// exactly low), could-not-read, optional, blocking.
func TestStanding(t *testing.T) {
	t.Parallel()

	coverage := reviewpost.SentinelKindCoverage
	docsDrift := reviewpost.SentinelKindDocsDrift
	notRead := &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadRuntimeSetting, Reference: "RETRY_LIMIT"}

	statuses := []struct {
		status reviewpost.FindingStatus
		open   bool
	}{
		{reviewpost.FindingStatusOpen, true},
		{reviewpost.FindingStatusFixRecorded, true},
		{reviewpost.FindingStatusRebutted, false},
		{reviewpost.FindingStatusFixPending, false},
		{reviewpost.FindingStatusFixOpen, false},
		{reviewpost.FindingStatusFixMerged, false},
		{reviewpost.FindingStatusFixApplied, false},
		{reviewpost.FindingStatusFixed, false},
		{"bogus", false},
	}
	kinds := []struct {
		name string
		kind *reviewpost.SentinelKind
	}{{"ordinary", nil}, {"coverage", &coverage}, {"docs_drift", &docsDrift}}
	severities := []review.RiskLevel{review.RiskLevelLow, review.RiskLevelMedium, review.RiskLevelHigh, "", "critical"}

	for _, st := range statuses {
		for _, k := range kinds {
			for _, field := range []*reviewpost.CouldNotRead{nil, notRead} {
				for _, sev := range severities {
					for _, rubric := range []int{0, 1, 2} {
						for _, sticky := range []bool{false, true} {
							f := reviewpost.StoredFinding{
								Finding:        reviewpost.Finding{IdentityHash: "h", SentinelKind: k.kind, Severity: sev, FilePath: "a.go", Description: "d", CouldNotRead: field},
								Status:         st.status,
								SeverityRubric: rubric,
								RubricBlocking: sticky,
							}
							var asOpen reviewpost.Standing
							switch {
							case k.kind != nil && *k.kind == coverage && sev == review.RiskLevelLow && !sticky:
								asOpen = reviewpost.StandingSuggestion
							case field != nil:
								asOpen = reviewpost.StandingCouldNotRead
							case sev == review.RiskLevelLow && rubric >= 1 && !sticky:
								asOpen = reviewpost.StandingOptional
							default:
								asOpen = reviewpost.StandingBlocking
							}
							want := asOpen
							switch {
							case st.status == reviewpost.FindingStatusRebutted:
								if asOpen == reviewpost.StandingBlocking || asOpen == reviewpost.StandingCouldNotRead {
									want = reviewpost.StandingDismissed
								}
							case !st.open:
								want = reviewpost.StandingResolved
							}
							if got := f.Standing(); got != want {
								t.Errorf("status %q, %s, could-not-read %v, severity %q, rubric %d, sticky %v: Standing() = %q, want %q",
									st.status, k.name, field != nil, sev, rubric, sticky, got, want)
							}
						}
					}
				}
			}
		}
	}
}

// TestStanding_Precedence names, one by one, the cases the precedence
// decides and that a reordering would get wrong.
func TestStanding_Precedence(t *testing.T) {
	t.Parallel()

	coverage := reviewpost.SentinelKindCoverage
	notRead := &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadOtherRepository, Reference: "acme/lib:pkg/retry.go"}
	tests := []struct {
		name string
		f    reviewpost.StoredFinding
		want reviewpost.Standing
	}{
		{"a rebutted low coverage finding stays a suggestion: open, it held nothing",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusRebutted}, reviewpost.StandingSuggestion},
		{"a rebutted rubric-rated low stays optional: open, it held nothing",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusRebutted, SeverityRubric: 2}, reviewpost.StandingOptional},
		{"a rebutted low rated before the rubric is dismissed: open, it blocked",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusRebutted}, reviewpost.StandingDismissed},
		{"a rebutted high coverage finding is dismissed: open, it blocked",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelHigh}, Status: reviewpost.FindingStatusRebutted}, reviewpost.StandingDismissed},
		{"a rebutted finding naming what was not read is dismissed",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelHigh, CouldNotRead: notRead}, Status: reviewpost.FindingStatusRebutted}, reviewpost.StandingDismissed},
		{"a rebutted high finding is dismissed, whatever the sticky flag",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelHigh}, Status: reviewpost.FindingStatusRebutted, SeverityRubric: 2, RubricBlocking: true}, reviewpost.StandingDismissed},
		{"an applied fix naming what was not read is resolved, never dismissed",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelHigh, CouldNotRead: notRead}, Status: reviewpost.FindingStatusFixApplied}, reviewpost.StandingResolved},
		{"a low coverage finding naming what was not read is still a suggestion",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelLow, CouldNotRead: notRead}, Status: reviewpost.FindingStatusOpen}, reviewpost.StandingSuggestion},
		{"a high coverage finding naming what was not read holds for a person",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelHigh, CouldNotRead: notRead}, Status: reviewpost.FindingStatusOpen}, reviewpost.StandingCouldNotRead},
		{"a low coverage finding is a suggestion, rubric or not",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusOpen}, reviewpost.StandingSuggestion},
		{"a high coverage finding blocks: the kind is the model's, a higher rating a mislabelled defect",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelHigh}, Status: reviewpost.FindingStatusOpen}, reviewpost.StandingBlocking},
		{"a medium coverage finding blocks, even rated under the rubric",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelMedium}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1}, reviewpost.StandingBlocking},
		{"a coverage finding rated low after a rubric-rated publication rated it higher blocks: sticky, whatever the kind",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1, RubricBlocking: true}, reviewpost.StandingBlocking},
		{"a coverage finding of an unrecognized severity blocks",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{SentinelKind: &coverage, Severity: "LOW"}, Status: reviewpost.FindingStatusOpen}, reviewpost.StandingBlocking},
		{"a rubric-rated low naming what was not read holds for a person",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelLow, CouldNotRead: notRead}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1}, reviewpost.StandingCouldNotRead},
		{"a low rated before the rubric keeps blocking",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusOpen}, reviewpost.StandingBlocking},
		{"a rubric-rated low is optional",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1}, reviewpost.StandingOptional},
		{"a rubric-rated low once rated medium or high keeps blocking",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1, RubricBlocking: true}, reviewpost.StandingBlocking},
		{"a fix recorded and not reached on a rubric-rated low is optional",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusFixRecorded, SeverityRubric: 1}, reviewpost.StandingOptional},
		{"a rubric-rated medium blocks",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: review.RiskLevelMedium}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1}, reviewpost.StandingBlocking},
		{"an unrecognized severity blocks, rubric or not",
			reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: "LOW"}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1}, reviewpost.StandingBlocking},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.f.Standing(); got != tc.want {
				t.Errorf("Standing() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRatedBlockingUnderRubric pins what one publication contributes to the
// sticky flag (§26.1): only a publication rated under the rubric, at any
// severity but low (an unrecognized one included), rates a finding
// blocking; a publication before the rubric never does.
func TestRatedBlockingUnderRubric(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		severity review.RiskLevel
		rubric   int
		want     bool
	}{
		{review.RiskLevelLow, 1, false},
		{review.RiskLevelMedium, 1, true},
		{review.RiskLevelHigh, 1, true},
		{"critical", 1, true},
		{review.RiskLevelHigh, 2, true},
		{review.RiskLevelLow, 2, false},
		{review.RiskLevelHigh, 0, false},
		{review.RiskLevelMedium, 0, false},
		{review.RiskLevelLow, 0, false},
	} {
		if got := reviewpost.RatedBlockingUnderRubric(tc.severity, tc.rubric); got != tc.want {
			t.Errorf("RatedBlockingUnderRubric(%q, %d) = %v, want %v", tc.severity, tc.rubric, got, tc.want)
		}
	}
}
