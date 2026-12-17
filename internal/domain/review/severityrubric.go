package review

import "strings"

// SeverityRubricVersion is the version of the severity rubric this build
// renders into every review instruction (§26.1, §26.2). It is what a
// finding's publication records (review_findings.severity_rubric), read off
// the turn's stored prompt by PromptSeverityRubricVersion, so a low
// severity is read as optional only when the instruction that produced it
// defined low as optional. A change to the rubric's meaning bumps it, and
// severityRubricText keeps rendering every earlier version's exact text so
// a prompt stored under it still reads back as that version.
//
// The history:
//
//   - 1: the tiers, coverage findings, and reviewing rules 1 to 6.
//   - 2: rule 7, a claim resting on what the reviewer could not read keeps
//     the severity it has if true and names what was not read in the
//     finding's couldNotRead, never lowered or dropped for that reason;
//     riskLevel leaves such findings out. It changes how such a claim's
//     severity is set, so a publication records which rule it was rated
//     under. Low means optional under both, so both are rubric-rated.
const SeverityRubricVersion = 2

// severityRubricMarker is the first words of version's rubric block,
// naming its version.
func severityRubricMarker(version int) string {
	return "Severity rubric (version " + itoa(version) + ")"
}

// verdictBlockOpening opens the verdict-posting instructions, right after
// the rubric (verdictToolBlock). PromptSeverityRubricVersion anchors on it.
const verdictBlockOpening = "When you have finished reviewing"

// PromptSeverityRubricVersion reports the severity-rubric version a review
// turn's stored prompt (turns.prompt) carried: SeverityRubricVersion when
// it rendered the rubric, 0 otherwise -- a prompt rendered before the
// rubric existed, whose low severities mean nothing stable.
//
// The verdict-posting block is the last thing every renderer puts in a
// prompt, after the base text, the already-answered and other prepended
// blocks, and the turn's untrusted data blocks (the diff, the title and
// body, the stack context); nothing untrusted follows it. So the rubric
// counts only as the block that opens the prompt's last verdict-posting
// block: the rubric's whole text, then verdictBlockOpening, at its last
// occurrence. A base text, a prepended block, a title, a body, a diff or a
// stack context that quotes the marker, or the whole rubric, sits before
// that block and never counts, so a prompt rendered before the rubric
// cannot read as rubric-rated.
//
// Each version's text is compared whole (severityRubricText), the newest
// first, so a prompt stored under an earlier version reads back as that
// version, never as 0 and never as the current one.
func PromptSeverityRubricVersion(prompt string) int {
	at := strings.LastIndex(prompt, verdictBlockOpening)
	if at < 0 {
		return 0
	}
	before := prompt[:at]
	for version := SeverityRubricVersion; version >= 1; version-- {
		if strings.HasSuffix(before, severityRubricText(version)+"\n\n") {
			return version
		}
	}
	return 0
}

// severityRubric is the severity rubric and the reviewing rules (§26.1,
// §26.2, and the decisions recorded in docs/DECISIONS.md) at the current
// version, rendered at the head of verdictToolBlock so the turn prompt and
// the verdict reminder carry the same text. Every sentence about what
// holds a pull request matches what the server does with it
// (reviewpost.StoredFinding.Standing): a low finding is optional unless a
// rubric-rated publication of the same finding rated it higher, a coverage
// finding included; a coverage finding leaves the author's count only when
// rated low, and one rated above low counts like any other finding;
// testsCoverage insufficient raises nothing; a finding naming what the
// reviewer could not read holds the pull request for a person.
func severityRubric() string {
	return severityRubricText(SeverityRubricVersion)
}

// severityRubricText is version's rubric, byte for byte as that version
// rendered it: version 1's text is pinned by its hash
// (TestSeverityRubricText_EarlierVersionsUnchanged), since prompts stored
// under it must keep reading back as rubric-rated.
func severityRubricText(version int) string {
	riskLevelScope := "other than test suggestions"
	rule7 := ""
	if version >= 2 {
		riskLevelScope = "other than test suggestions and findings that rest on something you could not read"
		rule7 = "\n7. When a finding's claim depends on something you could not read (another repository, a dependency's source, a runtime setting, an external service), keep the severity the claim has if it is true and name what you could not read in \"couldNotRead\". Never lower or drop the finding for that reason. Such a finding asks the author for nothing: a person decides whether it holds."
	}
	return severityRubricMarker(version) + " -- how to rate \"riskLevel\" and every finding's \"severity\". Rate the consequence the code can cause, not how sure you feel.\n" +
		"- \"high\": a security defect; a wrong result, a crash or a hang on the main path; silent loss or corruption of data; or existing behaviour or an existing test that this change breaks.\n" +
		"- \"medium\": a defect confined to an edge input or an error path.\n" +
		"- \"low\": optional, an improvement the author may take or leave. A low finding does not hold the pull request, unless a review under this rubric rated the same finding higher.\n" +
		"- \"riskLevel\" rates the change as a whole on the same scale: at least the highest severity among your findings " + riskLevelScope + ".\n\n" +
		"Test coverage. A missing, weak or sham test is a coverage finding (\"sentinelKind\": \"coverage\"), always \"low\", worded as a test that may be useful (\"A test that ... would show ...\"), never as a defect. A coverage finding rated \"low\" holds nothing, like any low finding, and neither does \"testsCoverage\": \"insufficient\"; one you rate above \"low\" is read as a defect and holds the pull request like any other finding. An existing test this change breaks is not a coverage finding: it is an ordinary defect (\"sentinelKind\": null), rated \"high\".\n\n" +
		"Reviewing rules:\n" +
		"1. One cause, one finding. When the same cause shows in several places, report it once and name every place in its description.\n" +
		"2. A defect you can demonstrate in code this diff adds is a current defect, even if nothing calls that code yet.\n" +
		"3. A missing written contract (no spec, doc or comment saying what the code must do) never excuses behaviour that defeats the purpose the diff gives the code.\n" +
		"4. A promise in the title or body that the diff does not keep is judged in \"descriptionAdequacy\", not as a finding: stated as done, it is \"misleading\"; stated as intent, or ambiguous, it is \"drift\", and \"adequacyExplanation\" asks it as a question. Explain a promise as kept elsewhere only by a stack you actually read (this pull request's stack block, when there is one, and the other pull request's change read with a tool), never by a branch name.\n" +
		"5. Every number you state, line numbers included, comes from a tool call you made in this review, and you name that call (for example `grep -n`, `wc -l`, `go test`). Never estimate one.\n" +
		"6. A cause you infer without having read or run what proves it is stated as a hypothesis (\"likely because ...; ... would confirm it\"), never as fact." + rule7
}
