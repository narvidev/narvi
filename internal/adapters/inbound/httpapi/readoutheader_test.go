package httpapi

import (
	"encoding/json"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// TestReadoutHeaderToWire pins the two wire shapes a verdict's stored
// header reaches (§26.1 item 1): ReviewReadoutVerdict, which the Code
// review view reads, and SessionOutcomeVerdict, which
// narvi_get_session_result returns. Both say the same: a field not
// recorded is JSON null on the readout and absent from the session result
// (optional there, contracts 1.50.0's CHANGELOG says why), never "" or [];
// a recorded auto verdict carries its why-line and an empty list, [] on
// the wire; a held one carries each blocker as stored, in order.
func TestReadoutHeaderToWire(t *testing.T) {
	coverage := review.Blocker{Input: review.ShippableInputTestsCoverage, Value: "insufficient", Level: review.ShippableNeedsHuman}
	findings := review.Blocker{Input: review.ShippableInputOpenFindings, Value: "1 high", Level: review.ShippableNeedsHuman}
	tests := []struct {
		name         string
		header       reviewverdict.ReadoutHeader
		wantWhyLine  string // the member's JSON value; "null" for not recorded
		wantBlockers string
	}{
		{"not recorded", reviewverdict.ReadoutHeader{}, `null`, `null`},
		{"auto: the why-line and an empty list", reviewverdict.ReadoutHeader{WhyLine: "Bumps a patch.", WhyLineRecorded: true, BlockersRecorded: true}, `"Bumps a patch."`, `[]`},
		{"held: each blocker in order", reviewverdict.ReadoutHeader{WhyLine: "Thin coverage.", WhyLineRecorded: true, Blockers: []review.Blocker{coverage, findings}, BlockersRecorded: true}, `"Thin coverage."`,
			`[{"input":"tests_coverage","level":"needs_human","value":"insufficient"},{"input":"open_findings","level":"needs_human","value":"1 high"}]`},
		{"why-line alone recorded", reviewverdict.ReadoutHeader{WhyLine: "Only this.", WhyLineRecorded: true}, `"Only this."`, `null`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := reviewverdict.Record{ID: "v", HeadSHA: "h", Verdict: review.Verdict{RiskLevel: review.RiskLevelLow, Shippable: review.ShippableAuto}, Header: tc.header}
			for _, surface := range []struct {
				name         string
				dto          any
				nullIsAbsent bool
			}{
				{"ReviewReadoutVerdict", reviewReadoutVerdictToWire(rec), false},
				{"SessionOutcomeVerdict", verdictDTO(rec), true},
			} {
				raw, err := json.Marshal(surface.dto)
				if err != nil {
					t.Fatalf("%s: marshal: %v", surface.name, err)
				}
				var members map[string]json.RawMessage
				if err := json.Unmarshal(raw, &members); err != nil {
					t.Fatalf("%s: unmarshal: %v", surface.name, err)
				}
				for key, want := range map[string]string{"whyLine": tc.wantWhyLine, "blockers": tc.wantBlockers} {
					got, present := members[key]
					switch {
					case want == "null" && surface.nullIsAbsent:
						if present {
							t.Errorf("%s.%s = %s, want absent: not recorded", surface.name, key, got)
						}
					case !present || string(got) != want:
						t.Errorf("%s.%s = %s (present %v), want %s", surface.name, key, got, present, want)
					}
				}
			}
		})
	}
}
