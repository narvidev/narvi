package reviewpost

import (
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
)

// TestEscalateRepairScopes_AcrossListVersions proves two classes compare as
// the current list names them, never as stored: over a described second
// version that renamed one class and split another, a fix recorded under
// version 1 still matches the renamed class, a finding a turn in flight at
// the change reports under version 1 still matches a fix recorded under
// version 2, the split class matches nothing, and two equal strings that
// mean different classes never match.
func TestEscalateRepairScopes_AcrossListVersions(t *testing.T) {
	t.Parallel()
	canonical := func(version int, c review.DefectClass) (review.DefectClass, bool) {
		if version == 2 {
			return c, true
		}
		switch c {
		case "renamed_from":
			return "renamed_to", true
		case "reused":
			return "elsewhere", true
		default:
			return "", false
		}
	}
	raised := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		fixed         review.DefectClass
		fixedUnder    int
		reported      review.DefectClass
		reportedUnder int
		want          bool
	}{
		{"a class the second version renamed", "renamed_from", 1, "renamed_to", 2, true},
		{"reported under the first version, fixed under the second", "renamed_to", 2, "renamed_from", 1, true},
		{"a class the second version split, with no successor", "split", 1, "split", 2, false},
		{"both under the first version, split since", "split", 1, "split", 1, false},
		{"one string naming two classes", "reused", 1, "reused", 2, false},
	} {
		earlier := StoredFinding{Finding: Finding{IdentityHash: "a", DefectClass: tc.fixed, DefectClassVersion: tc.fixedUnder}, Status: FindingStatusFixed, FixedAt: raised, FirstSeenAt: raised}
		reported := Finding{IdentityHash: "b", Severity: review.RiskLevelMedium, DefectClass: tc.reported, DefectClassVersion: tc.reportedUnder}
		in := RethinkInput{Whole: true, Newest: true, AttemptCreatedAt: raised.Add(time.Hour), Reported: []Finding{reported}, New: map[string]bool{"b": true},
			Stored: []StoredFinding{earlier, {Finding: reported, Status: FindingStatusOpen}}}
		if got := escalateRepairScopes(in, canonical); (len(got) == 1) != tc.want {
			t.Errorf("%s: escalations = %+v, want escalated %v", tc.name, got, tc.want)
		}
	}
}
