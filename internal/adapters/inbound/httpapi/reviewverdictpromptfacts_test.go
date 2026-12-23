package httpapi

import (
	"io"
	"log/slog"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
)

// TestTurnPromptFacts pins where the verdict endpoint reads what a turn's
// prompt asked: the stored text whenever there is one, whatever the dispatch
// recorded, then the record, then nothing.
func TestTurnPromptFacts(t *testing.T) {
	prompt, plain := review.RenderTurnPrompt("Review this.", review.PreFetchedContext{}), "Review this."
	current := review.PromptFacts{SourceInstructed: true, SeverityRubric: review.SeverityRubricVersion, DefectClassList: review.DefectClassListVersion}
	recorded := []byte(`{"sourceInstructed": true, "severityRubric": 1, "defectClassList": 7}`)
	for _, tc := range []struct {
		name  string
		text  *string
		facts []byte
		want  review.PromptFacts
	}{
		{"the text, nothing recorded", &prompt, nil, current},
		{"the text before a record of another version", &prompt, recorded, current},
		{"a text that asked for nothing, before a record", &plain, recorded, review.PromptFacts{}},
		{"the record when no text is stored", nil, recorded, review.PromptFacts{SourceInstructed: true, SeverityRubric: 1, DefectClassList: 7}},
		{"neither", nil, nil, review.PromptFacts{}},
		{"a record that does not decode", nil, []byte(`{"sourceInstructed": true, "severityRubric": "two"}`), review.PromptFacts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := turnPromptFacts(slog.New(slog.NewTextHandler(io.Discard, nil)), sqlcgen.Turn{Prompt: tc.text, ReviewPromptFacts: tc.facts})
			if got != tc.want {
				t.Errorf("turnPromptFacts = %+v, want %+v", got, tc.want)
			}
		})
	}
}
