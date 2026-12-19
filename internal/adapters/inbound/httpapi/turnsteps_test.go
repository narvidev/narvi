package httpapi

import (
	"fmt"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

func stepRow(stepID, lane string, index int32, rebased bool) sqlcgen.ListTurnStepManifestsRow {
	return sqlcgen.ListTurnStepManifestsRow{
		StepID: stepID, Lane: lane, StepIndex: index, Capture: "recorded", Rebased: rebased,
		Entered: []byte(fmt.Sprintf(`[{"ordinal":%d,"kind":"file","origin":"a.md"}]`, index)), LeftOrdinals: []int32{},
		Decision: []byte(`[{"class":"read","path":"a.md"}]`),
	}
}

// TestTurnStepsToDTO: the response keeps the first steps and says when it
// dropped the last; each lane is folded apart, so a lane's completeness
// never depends on another's; a step on the main lane reads lane null.
func TestTurnStepsToDTO(t *testing.T) {
	rows := []sqlcgen.ListTurnStepManifestsRow{
		stepRow("m1", "", 1, true), stepRow("m2", "", 2, false), stepRow("m4", "", 4, false),
		stepRow("s1", "sub", 1, false), stepRow("s2", "sub", 2, true),
	}
	tests := []struct {
		name      string
		limit     int
		steps     string
		truncated bool
	}{
		{"all", 10, "m1:main:true m2:main:true m4:main:false s1:sub:false s2:sub:true", false},
		{"bounded keeps the first", 2, "m1:main:true m2:main:true", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := turnStepsToDTO(rows, tt.limit)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for i, s := range resp.Steps {
				lane := "main"
				if s.Lane != nil {
					lane = *s.Lane
				}
				if i > 0 {
					got += " "
				}
				got += fmt.Sprintf("%s:%s:%v", s.StepId, lane, s.Complete)
			}
			if got != tt.steps || resp.Truncated != tt.truncated {
				t.Errorf("steps %q truncated %v, want %q %v", got, resp.Truncated, tt.steps, tt.truncated)
			}
		})
	}
	bad := stepRow("x", "", 1, true)
	bad.Decision = []byte(`{`)
	if _, err := turnStepsToDTO([]sqlcgen.ListTurnStepManifestsRow{bad}, 10); err == nil {
		t.Error("a stored decision that does not decode was served")
	}
}

// TestTraceState: a session's runtime records manifests when it declares
// decision_trace, pi's alone; OpenCode and a runtime this release does not
// know read not_declared.
func TestTraceState(t *testing.T) {
	for runtime, want := range map[string]string{
		"pi":       traceDeclared,
		"opencode": traceNotDeclared,
		"claude":   traceNotDeclared,
		"":         traceNotDeclared,
	} {
		if got := traceState(runtime); got != want {
			t.Errorf("traceState(%q) = %q, want %q", runtime, got, want)
		}
	}
}
