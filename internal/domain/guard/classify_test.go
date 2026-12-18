package guard_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/guard"
)

// TestClassify pins the readout's statuses (technical plan §33.6), at the
// owner's minimum of 2026-12-18, each boundary on both sides.
func TestClassify(t *testing.T) {
	t.Parallel()
	const m = guard.ReadoutMinimumCases
	for _, tc := range []struct {
		name                          string
		hostCases, evaluated, refused int
		want                          guard.Status
	}{
		{"the host never ran", 0, 0, 0, guard.StatusNotMeasured},
		{"the host ran one case short of the minimum", m - 1, 0, 0, guard.StatusNotMeasured},
		{"the host ran the minimum, the guard never evaluated", m, 0, 0, guard.StatusNeverEvaluated},
		{"evaluated once, short of the minimum", m, 1, 1, guard.StatusNotMeasured},
		{"evaluated one short of the minimum", m * 3, m - 1, 0, guard.StatusNotMeasured},
		{"evaluated the minimum, never refusing", m, m, 0, guard.StatusNeverRefusing},
		{"evaluated the minimum, refusing every case", m, m, m, guard.StatusAlwaysRefusing},
		{"refusing all but one", m * 2, m + 1, m, guard.StatusRefusing},
		{"refusing one", m * 2, m * 2, 1, guard.StatusRefusing},
	} {
		if got := guard.Classify(tc.hostCases, tc.evaluated, tc.refused, m); got != tc.want {
			t.Errorf("%s: Classify(%d, %d, %d, %d) = %q, want %q", tc.name, tc.hostCases, tc.evaluated, tc.refused, m, got, tc.want)
		}
	}
	if guard.ReadoutMinimumCases != 20 || guard.ReadoutWindowDays != 7 {
		t.Errorf("readout window %d days, minimum %d cases; the owner decided 7 and 20 on 2026-12-18", guard.ReadoutWindowDays, guard.ReadoutMinimumCases)
	}
}
