package review_test

import (
	"encoding/json"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// TestReadPromptFacts reads the facts of each prompt this release sends in a
// review session, and pins the JSON turns.review_prompt_facts stores them as.
func TestReadPromptFacts(t *testing.T) {
	current := review.PromptFacts{SourceInstructed: true, SeverityRubric: review.SeverityRubricVersion, DefectClassList: review.DefectClassListVersion}
	for _, tc := range []struct {
		name, prompt string
		want         review.PromptFacts
	}{
		{"a light review", review.RenderTurnPrompt("Review this.", review.PreFetchedContext{Diff: "+x\n"}), current},
		{"a deep review", review.RenderTurnPrompt("Review this.", review.PreFetchedContext{DeepPath: true}), current},
		{"a verdict reminder", review.RenderVerdictReminderPrompt(true), current},
		{"a source line alone", review.FindingSourceFieldMarker, review.PromptFacts{SourceInstructed: true}},
		{"no verdict block", "Review this.", review.PromptFacts{}},
		{"empty", "", review.PromptFacts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := review.ReadPromptFacts(tc.prompt); got != tc.want {
				t.Errorf("ReadPromptFacts = %+v, want %+v", got, tc.want)
			}
		})
	}

	raw, err := json.Marshal(review.PromptFacts{SourceInstructed: true, SeverityRubric: 2, DefectClassList: 1})
	if want := `{"sourceInstructed":true,"severityRubric":2,"defectClassList":1}`; err != nil || string(raw) != want {
		t.Errorf("stored as %s (%v), want %s", raw, err, want)
	}
}
