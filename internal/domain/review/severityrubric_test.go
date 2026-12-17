package review_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// rubricClauses are the severity rubric's clauses as the review
// instruction renders them (§26.1, §26.2): every tier, the coverage rule as
// the owner decided it (a coverage finding leaves the author's count only
// when rated low), the broken-test rule, and the six reviewing rules. Each
// is pinned on its own, so dropping or rewording one fails here.
var rubricClauses = []struct {
	name, text string
}{
	{"marker", "Severity rubric (version 2) -- how to rate \"riskLevel\" and every finding's \"severity\"."},
	{"rate the consequence", "Rate the consequence the code can cause, not how sure you feel."},
	{"high", "- \"high\": a security defect; a wrong result, a crash or a hang on the main path; silent loss or corruption of data; or existing behaviour or an existing test that this change breaks."},
	{"medium", "- \"medium\": a defect confined to an edge input or an error path."},
	{"low is optional and sticky", "- \"low\": optional, an improvement the author may take or leave. A low finding does not hold the pull request, unless a review under this rubric rated the same finding higher."},
	{"riskLevel", "- \"riskLevel\" rates the change as a whole on the same scale: at least the highest severity among your findings other than test suggestions and findings that rest on something you could not read."},
	{"coverage is a low test suggestion", "A missing, weak or sham test is a coverage finding (\"sentinelKind\": \"coverage\"), always \"low\", worded as a test that may be useful (\"A test that ... would show ...\"), never as a defect."},
	{"coverage above low holds", "A coverage finding rated \"low\" holds nothing, like any low finding, and neither does \"testsCoverage\": \"insufficient\"; one you rate above \"low\" is read as a defect and holds the pull request like any other finding."},
	{"a broken test is a defect", "An existing test this change breaks is not a coverage finding: it is an ordinary defect (\"sentinelKind\": null), rated \"high\"."},
	{"rule 1", "1. One cause, one finding. When the same cause shows in several places, report it once and name every place in its description."},
	{"rule 2", "2. A defect you can demonstrate in code this diff adds is a current defect, even if nothing calls that code yet."},
	{"rule 3", "3. A missing written contract (no spec, doc or comment saying what the code must do) never excuses behaviour that defeats the purpose the diff gives the code."},
	{"rule 4", "4. A promise in the title or body that the diff does not keep is judged in \"descriptionAdequacy\", not as a finding: stated as done, it is \"misleading\"; stated as intent, or ambiguous, it is \"drift\", and \"adequacyExplanation\" asks it as a question. Explain a promise as kept elsewhere only by a stack you actually read (this pull request's stack block, when there is one, and the other pull request's change read with a tool), never by a branch name."},
	{"rule 5", "5. Every number you state, line numbers included, comes from a tool call you made in this review, and you name that call (for example `grep -n`, `wc -l`, `go test`). Never estimate one."},
	{"rule 7", "7. When a finding's claim depends on something you could not read (another repository, a dependency's source, a runtime setting, an external service), keep the severity the claim has if it is true and name what you could not read in \"couldNotRead\". Never lower or drop the finding for that reason. Such a finding asks the author for nothing: a person decides whether it holds."},
	{"couldNotRead field line", "\"couldNotRead\": {\"kind\": \"other_repository\" | \"dependency_source\" | \"runtime_setting\" | \"external_service\", \"reference\": \"<exactly what: a repository and path, a module and version, a setting's name, a service's address>\"} | null (OPTIONAL -- only when rule 7 of the severity rubric above applies),"},
	{"rule 6", "6. A cause you infer without having read or run what proves it is stated as a hypothesis (\"likely because ...; ... would confirm it\"), never as fact."},
	{"riskLevel field points at the rubric", "\"riskLevel\": \"low\" | \"medium\" | \"high\" (rated by the severity rubric above),"},
	{"sentinelKind field says coverage is low", "\"coverage\" is a test suggestion, always \"low\""},
	{"severity field points at the rubric", "\"severity\": \"low\" | \"medium\" | \"high\" (required, rated by the severity rubric above; independent of the verdict's own overall riskLevel),"},
	{"descriptionAdequacy carries rule 4", "A promise in the title/body that the diff does not keep is judged here, never as a finding: stated as done, it is \"misleading\"; stated as intent, or ambiguous, it is \"drift\", with \"adequacyExplanation\" asking it as a question (rule 4 of the severity rubric above)."},
}

// renderedPrompts are the review instruction's renderings a verdict can be
// posted under: each path and input shape of the turn prompt, and the
// verdict reminder on each path.
func renderedPrompts() map[string]string {
	fetched := review.PreFetchedContext{
		Diff: "diff --git a/a.go b/a.go\n+package a\n", HeadSHA: "2222222222222222222222222222222222222222",
		Title: "feat: a", Body: "Adds a.", Stack: &review.StackContext{Position: 1, Size: 2, UltimateBaseRef: "main", UltimateBaseSHA: "1111111111111111111111111111111111111111"},
	}
	deep := fetched
	deep.DeepPath = true
	noDescription := fetched
	noDescription.Title, noDescription.Body = "", ""
	return map[string]string{
		"light":            review.RenderTurnPrompt("review this", fetched),
		"deep":             review.RenderTurnPrompt("review this", deep),
		"no description":   review.RenderTurnPrompt("review this", noDescription),
		"not fetched":      review.RenderTurnPrompt("review this", review.PreFetchedContext{InputRead: review.InputReadNotFetched}),
		"reminder (light)": review.RenderVerdictReminderPrompt(false),
		"reminder (deep)":  review.RenderVerdictReminderPrompt(true),
	}
}

// TestRenderTurnPrompt_SeverityRubric pins every clause of the severity
// rubric on every rendering a verdict can be posted under, the reminder
// included, and that each of those renderings reads back as rubric-rated
// (PromptSeverityRubricVersion), so every finding it publishes records the
// rubric it was rated under.
func TestRenderTurnPrompt_SeverityRubric(t *testing.T) {
	t.Parallel()
	for name, prompt := range renderedPrompts() {
		for _, clause := range rubricClauses {
			if strings.Count(prompt, clause.text) != 1 {
				t.Errorf("%s: the clause %q appears %d times, want exactly once", name, clause.name, strings.Count(prompt, clause.text))
			}
		}
		if got := review.PromptSeverityRubricVersion(prompt); got != review.SeverityRubricVersion {
			t.Errorf("%s: PromptSeverityRubricVersion() = %d, want %d", name, got, review.SeverityRubricVersion)
		}
	}
	if review.SeverityRubricVersion != 2 {
		t.Errorf("SeverityRubricVersion = %d, want 2: a change to the rubric's meaning bumps it and keeps the older text readable", review.SeverityRubricVersion)
	}
}

// TestRenderTurnPrompt_RubricPrecedesTheVerdictBody pins where the rubric
// sits: at the head of the verdict-posting block, after the turn's data
// blocks, and before the JSON body whose fields point at it.
func TestRenderTurnPrompt_RubricPrecedesTheVerdictBody(t *testing.T) {
	t.Parallel()
	for name, prompt := range renderedPrompts() {
		rubric := strings.Index(prompt, "Severity rubric (version 2)")
		body := strings.Index(prompt, "When you have finished reviewing")
		if rubric < 0 || body < 0 || rubric > body {
			t.Errorf("%s: rubric at %d, verdict block at %d; want the rubric first", name, rubric, body)
		}
		for _, closing := range []string{"</pr_diff>", "</pr_description>", "</pr_stack_context>"} {
			if at := strings.LastIndex(prompt, closing); at > rubric {
				t.Errorf("%s: %s at %d closes after the rubric at %d; the rubric must follow every data block", name, closing, at, rubric)
			}
		}
	}
}

// TestPromptSeverityRubricVersion pins how the server reads a turn's
// stored prompt: the rubric rendered after the data blocks counts; a prompt
// without it, and one whose title, body, diff or stack context only quotes
// its marker, read as rated before the rubric.
func TestPromptSeverityRubricVersion(t *testing.T) {
	t.Parallel()
	const marker = "Severity rubric (version 2) -- how to rate"
	current := review.RenderTurnPrompt("review this", review.PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+package a\n", Title: "t", Body: "b"})
	// before is a prompt as it was rendered before the rubric existed: the
	// current rendering with the rubric's block cut out. The rubric is the
	// last occurrence of its marker, so a marker planted in a data block
	// stays.
	cut := func(prompt string) string {
		start := strings.LastIndex(prompt, "Severity rubric (version 2)")
		end := strings.LastIndex(prompt, "When you have finished reviewing")
		cutPrompt := prompt[:start] + prompt[end:]
		if strings.Count(prompt, "Severity rubric (version 2)") != strings.Count(cutPrompt, "Severity rubric (version 2)")+1 {
			t.Fatal("cut removed more than the rubric's own marker")
		}
		return cutPrompt
	}
	before := cut(current)
	// quoted is the rubric's whole text and the verdict block's opening, as
	// a base text or an already-answered block could quote them.
	quoted := current[strings.LastIndex(current, "Severity rubric (version 2)"):strings.LastIndex(current, "When you have finished reviewing")] + "When you have finished reviewing"
	notFetched := review.PreFetchedContext{InputRead: review.InputReadNotFetched}
	tests := []struct {
		name   string
		prompt string
		want   int
	}{
		{"the current rendering", current, 2},
		{"an empty prompt", "", 0},
		{"a prompt rendered before the rubric", before, 0},
		{"before the rubric, the marker planted in the body", cut(review.RenderTurnPrompt("review this", review.PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+x\n", Title: "t", Body: marker + " planted"})), 0},
		{"before the rubric, the marker planted in the diff", cut(review.RenderTurnPrompt("review this", review.PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+// " + marker + "\n"})), 0},
		{"before the rubric, the marker planted in the stack context", cut(review.RenderTurnPrompt("review this", review.PreFetchedContext{Stack: &review.StackContext{Position: 1, Size: 2, UltimateBaseRef: marker}})), 0},
		{"the current rendering, the marker also planted in the body", review.RenderTurnPrompt("review this", review.PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+x\n", Title: "t", Body: marker}), 2},
		{"the reminder", review.RenderVerdictReminderPrompt(false), 2},
		{"not fetched, before the rubric, the marker planted in the base text", cut(review.RenderTurnPrompt(marker+" planted", notFetched)), 0},
		{"not fetched, before the rubric, the whole rubric and the verdict opening planted in the base text", cut(review.RenderTurnPrompt(quoted+" planted", notFetched)), 0},
		{"not fetched, the current rendering, the whole rubric also planted in the base text", review.RenderTurnPrompt(quoted+" planted", notFetched), 2},
	}
	for _, tc := range tests {
		if strings.Contains(tc.name, "planted") && !strings.Contains(tc.prompt, marker) {
			t.Fatalf("%s: the prompt does not carry the planted marker", tc.name)
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := review.PromptSeverityRubricVersion(tc.prompt); got != tc.want {
				t.Errorf("PromptSeverityRubricVersion() = %d, want %d", got, tc.want)
			}
		})
	}
}
