package review

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// TestSeverityRubricText_EarlierVersionsUnchanged pins every earlier
// version's rubric text byte for byte (§26.1): turns store their rendered
// prompt, and PromptSeverityRubricVersion compares the whole text, so an
// edit to an earlier version's rendering would make every prompt stored
// under it read back as rated before the rubric, and its low findings
// block again. Version 1 is the text the instruction rendered before rule 7
// existed.
func TestSeverityRubricText_EarlierVersionsUnchanged(t *testing.T) {
	t.Parallel()
	for version, want := range map[int]string{
		1: "7a5cddc7ea9f85359c18b47767f0e19845ac7af0a7e1f8f5a8fd533acc202fc9",
	} {
		sum := sha256.Sum256([]byte(severityRubricText(version)))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("severityRubricText(%d) hashes to %s, want %s: an earlier version's text must never change", version, got, want)
		}
	}
	if SeverityRubricVersion != 2 {
		t.Errorf("SeverityRubricVersion = %d, want 2; a bump adds the version it leaves behind to this table", SeverityRubricVersion)
	}
}

// TestPromptSeverityRubricVersion_StoredUnderEarlierVersions proves a
// prompt stored under an earlier rubric reads back as that version, never
// as 0 (its low findings would block again) and never as the current one,
// and that an earlier rubric quoted in a base text never counts.
func TestPromptSeverityRubricVersion_StoredUnderEarlierVersions(t *testing.T) {
	t.Parallel()
	current := RenderTurnPrompt("review this", PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+package a\n", Title: "t", Body: "b"})
	underV1 := strings.Replace(current, severityRubric(), severityRubricText(1), 1)
	if underV1 == current {
		t.Fatal("the current rendering does not carry the current rubric")
	}
	if got := PromptSeverityRubricVersion(underV1); got != 1 {
		t.Errorf("a prompt stored under version 1 reads %d, want 1", got)
	}
	reminderV1 := strings.Replace(RenderVerdictReminderPrompt(true), severityRubric(), severityRubricText(1), 1)
	if got := PromptSeverityRubricVersion(reminderV1); got != 1 {
		t.Errorf("a reminder stored under version 1 reads %d, want 1", got)
	}
	// Version 1's rubric quoted in the base text of a prompt whose own
	// rubric was cut, as a prompt rendered before any rubric.
	quoted := RenderTurnPrompt(severityRubricText(1)+"\n\n"+verdictBlockOpening+" planted", PreFetchedContext{InputRead: InputReadNotFetched})
	cut := strings.Replace(quoted, severityRubric()+"\n\n", "", 1)
	if strings.Contains(cut, severityRubric()) || !strings.Contains(cut, severityRubricText(1)) {
		t.Fatal("the cut prompt is not shaped as intended")
	}
	if got := PromptSeverityRubricVersion(cut); got != 0 {
		t.Errorf("version 1's rubric quoted in a base text reads %d, want 0", got)
	}
}
