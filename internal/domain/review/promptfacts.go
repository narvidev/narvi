package review

// PromptFacts is what a review prompt asked of the findings a verdict
// posts, the facts the verdict endpoint reads a payload by. It reads them
// off the turn's stored prompt, or, when the turn stores none, from what the
// dispatch that sent it recorded (turns.review_prompt_facts, whose JSON
// these tags are).
type PromptFacts struct {
	// SourceInstructed is PromptInstructsFindingSource's answer.
	SourceInstructed bool `json:"sourceInstructed"`
	// SeverityRubric is PromptSeverityRubricVersion's, 0 for none.
	SeverityRubric int `json:"severityRubric"`
	// DefectClassList is PromptDefectClassListVersion's, 0 for none.
	DefectClassList int `json:"defectClassList"`
}

// ReadPromptFacts reads prompt's facts off its text.
func ReadPromptFacts(prompt string) PromptFacts {
	return PromptFacts{
		SourceInstructed: PromptInstructsFindingSource(prompt),
		SeverityRubric:   PromptSeverityRubricVersion(prompt),
		DefectClassList:  PromptDefectClassListVersion(prompt),
	}
}
