package decisioninbox

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/autoapproval"
)

// TestRowMergeability pins the two rules a pull-request row offers Merge on
// beside ready_to_merge and an acceptance (§21.2, §26.1): onlyDismissedRefuses,
// every refusing entry dismissed_findings, so a click naming them would merge;
// and onlyRequirementsUnread, the one refusing entry the requirements the
// inbox does not read, the dismissed findings set aside since the click names
// them through its confirmation.
func TestRowMergeability(t *testing.T) {
	t.Parallel()
	entry := func(c autoapproval.Criterion, waived bool) autoapproval.UnmetCriterion {
		return autoapproval.UnmetCriterion{Criterion: c, Kind: autoapproval.CriterionKindNeedsPerson, Waived: waived}
	}
	dismissed := entry(autoapproval.CriterionDismissedFindings, false)
	requirements := entry(autoapproval.CriterionRequiredChecksRead, false)
	ci := entry(autoapproval.CriterionCI, false)
	for _, tc := range []struct {
		name                 string
		unmet                []autoapproval.UnmetCriterion
		wantDismissed        bool
		wantRequirementsOnly bool
	}{
		{"nothing listed", nil, false, false},
		{"dismissed findings alone", []autoapproval.UnmetCriterion{dismissed}, true, false},
		{"dismissed findings beside CI", []autoapproval.UnmetCriterion{dismissed, ci}, false, false},
		{"dismissed findings waived by an acceptance", []autoapproval.UnmetCriterion{entry(autoapproval.CriterionDismissedFindings, true)}, false, false},
		{"the requirements alone", []autoapproval.UnmetCriterion{requirements}, false, true},
		{"the requirements beside dismissed findings", []autoapproval.UnmetCriterion{dismissed, requirements}, false, true},
		{"the requirements beside CI", []autoapproval.UnmetCriterion{requirements, ci}, false, false},
		{"the requirements beside dismissed findings and CI", []autoapproval.UnmetCriterion{dismissed, requirements, ci}, false, false},
	} {
		a := autoapproval.MergeAssessment{Unmet: tc.unmet}
		if got := onlyDismissedRefuses(a); got != tc.wantDismissed {
			t.Errorf("%s: onlyDismissedRefuses = %v, want %v", tc.name, got, tc.wantDismissed)
		}
		if got := onlyRequirementsUnread(a); got != tc.wantRequirementsOnly {
			t.Errorf("%s: onlyRequirementsUnread = %v, want %v", tc.name, got, tc.wantRequirementsOnly)
		}
	}
}
