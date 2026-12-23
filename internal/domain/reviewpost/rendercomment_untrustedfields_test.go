package reviewpost_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// digestInjectionPayload is the SAME "<details>...</details>" / "List<int>"
// shaped injection concretely named by the Phase 5 audit's MEDIUM finding:
// an unclosed "<details>" in model-authored digest text would be rendered
// as raw HTML by GitHub's markdown engine, swallowing the Architecture/
// Risks sections that follow it -- hiding exactly the merge-decision
// content §26.1 front-loads this readout around, and it is also the §16
// inbox headline. "List<int>" is the SAME hazard's simpler, more common
// form: any generic/comparison a model plausibly writes about the diff it
// is reviewing.
const digestInjectionPayload = "<details><summary>evil</summary>swallowed content</details> uses List<int> here"

// digestInjectionEscaped is what escapeFindingDescription (rendercomment.go)
// must turn digestInjectionPayload into.
const digestInjectionEscaped = "&lt;details&gt;&lt;summary&gt;evil&lt;/summary&gt;swallowed content&lt;/details&gt; uses List&lt;int&gt; here"

// TestRenderVerdictComment_UntrustedDigestFieldsAreEscaped is the Phase 5
// audit's MEDIUM-finding regression test: table-driven over every
// model-authored free-text Digest field the audit found rendered
// UNESCAPED (§26.1/§26.2/§26.4's own additions, never brought in line with
// f.Description's pre-existing escaping discipline) -- proving each one
// now neutralizes an injected "<details>"/"</details>"/"List<int>" rather
// than emitting it raw into the rendered comment, matching Description's
// own pre-existing TestRenderVerdictComment_FindingDescriptionEscapesAngleBrackets
// treatment (rendercomment_test.go).
func TestRenderVerdictComment_UntrustedDigestFieldsAreEscaped(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		digest reviewpost.Digest
	}{
		{
			name:   "Digest.Summary",
			digest: reviewpost.Digest{Summary: digestInjectionPayload},
		},
		{
			name:   "Digest.AdequacyExplanation",
			digest: reviewpost.Digest{Summary: "No changes of note.", AdequacyExplanation: digestInjectionPayload},
		},
		{
			name:   "Digest.StackRisks",
			digest: reviewpost.Digest{Summary: "No changes of note.", StackRisks: digestInjectionPayload},
		},
		{
			name:   "Digest.UnverifiedLimits",
			digest: reviewpost.Digest{Summary: "No changes of note.", UnverifiedLimits: digestInjectionPayload},
		},
		{
			name: "ArchDecision.Decision",
			digest: reviewpost.Digest{Summary: "No changes of note.", ArchDecisions: []reviewpost.ArchDecision{
				{Decision: digestInjectionPayload, RejectedAlternative: "alt", ConventionConformance: "conforms"},
			}},
		},
		{
			name: "ArchDecision.RejectedAlternative",
			digest: reviewpost.Digest{Summary: "No changes of note.", ArchDecisions: []reviewpost.ArchDecision{
				{Decision: "decision", RejectedAlternative: digestInjectionPayload, ConventionConformance: "conforms"},
			}},
		},
		{
			name: "ArchDecision.ConventionConformance",
			digest: reviewpost.Digest{Summary: "No changes of note.", ArchDecisions: []reviewpost.ArchDecision{
				{Decision: "decision", RejectedAlternative: "alt", ConventionConformance: digestInjectionPayload},
			}},
		},
		{
			name:   "Digest.ProposedBody",
			digest: reviewpost.Digest{Summary: "No changes of note.", ProposedBody: digestInjectionPayload},
		},
		{
			name:   "Digest.ContestedPoints",
			digest: reviewpost.Digest{Summary: "No changes of note.", ContestedPoints: digestInjectionPayload},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := reviewpost.RenderVerdictComment(baseVerdict(), assessmentOf(baseVerdict()), reviewpost.FindingsView{Reported: nil}, tt.digest, "Summary.", "narvi-bot", reviewpost.LabelLowRisk, reviewpost.CounterReviewFamily{})

			if strings.Contains(got, "<details><summary>evil</summary>") || strings.Contains(got, "List<int>") {
				t.Errorf("RenderVerdictComment() rendered an UNESCAPED injection from %s -- want '<'/'>' escaped, got:\n%s", tt.name, got)
			}
			if !strings.Contains(got, digestInjectionEscaped) {
				t.Errorf("RenderVerdictComment() missing the escaped %s content, want to contain %q, got:\n%s", tt.name, digestInjectionEscaped, got)
			}
		})
	}
}

// TestRenderVerdictComment_FindingFilePathEscapesBacktickAndNewline is the
// Phase 5 audit's own explicitly-named FilePath case: FilePath is
// interpolated raw inside a SINGLE-backtick inline code span
// ("`%s:%d`") -- a backtick inside it closes that code span early
// (GitHub's markdown parser matches the FIRST subsequent backtick), and a
// newline breaks the finding's own one-line bullet onto new markdown
// line(s) -- either lets an attacker-controlled path splice
// attacker-chosen markdown/HTML into the surrounding comment structure.
func TestRenderVerdictComment_FindingFilePathEscapesBacktickAndNewline(t *testing.T) {
	t.Parallel()

	findings := []reviewpost.Finding{
		{Severity: review.RiskLevelMedium, FilePath: "a`b\nc\rd", Description: "an ordinary finding", StartLine: 5, EndLine: 5},
	}
	digest := reviewpost.Digest{Summary: "No changes of note."}

	got := reviewpost.RenderVerdictComment(baseVerdict(), assessmentOf(baseVerdict()), reviewpost.FindingsView{Reported: findings}, digest, "Summary.", "narvi-bot", reviewpost.LabelLowRisk, reviewpost.CounterReviewFamily{})

	if strings.Contains(got, "a`b") || strings.Contains(got, "b\nc") || strings.Contains(got, "c\rd") {
		t.Errorf("RenderVerdictComment() rendered an unescaped backtick/newline/carriage-return from Finding.FilePath, breaking out of its code span:\n%s", got)
	}
	want := "`a'b c d:5`"
	if !strings.Contains(got, want) {
		t.Errorf("RenderVerdictComment() missing the escaped FilePath inside its own code span, want %q in:\n%s", want, got)
	}
}

// TestRenderVerdictComment_FindingFilePathEscapedInEveryLineShape covers
// the OTHER two FilePath-in-backticks rendering shapes
// (range-anchored "`%s:%d-%d`" and unanchored "`%s`") --
// TestRenderVerdictComment_FindingFilePathEscapesBacktickAndNewline above
// only exercises the single-line-anchored shape.
func TestRenderVerdictComment_FindingFilePathEscapedInEveryLineShape(t *testing.T) {
	t.Parallel()

	findings := []reviewpost.Finding{
		{Severity: review.RiskLevelMedium, FilePath: "range`path", Description: "range-anchored", StartLine: 10, EndLine: 12},
		{Severity: review.RiskLevelMedium, FilePath: "unanchored`path", Description: "unanchored"},
	}
	digest := reviewpost.Digest{Summary: "No changes of note."}

	got := reviewpost.RenderVerdictComment(baseVerdict(), assessmentOf(baseVerdict()), reviewpost.FindingsView{Reported: findings}, digest, "Summary.", "narvi-bot", reviewpost.LabelLowRisk, reviewpost.CounterReviewFamily{})

	if strings.Contains(got, "range`path") || strings.Contains(got, "unanchored`path") {
		t.Errorf("RenderVerdictComment() rendered an unescaped backtick from FilePath in the range-anchored or unanchored shape:\n%s", got)
	}
	for _, want := range []string{"`range'path:10-12`", "`unanchored'path`"} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
}

// TestRenderVerdictComment_NarrativeSummaryIsEscaped covers the ONE
// model-authored free-text field RenderVerdictComment renders that the
// Phase 5 audit's MEDIUM finding did NOT name: the narrative `summary`
// parameter (VerdictInput.Summary -- the verdict's own "why" line,
// rendered immediately under the header bullets). The finding's own
// explicit scope was the fields §26.1/§26.2/§26.4 ADDED (every Digest
// field, plus Finding.FilePath); this parameter existed before that scope and so
// fell outside it -- but it is the identical hazard, in the identical
// function, one line above "### What this PR does": same untrusted
// provenance (the reviewing model authors it as open prose), same
// renderer (GitHub markdown), same failure -- an unclosed "<details>"
// here swallows EVERY section below it, hiding exactly the merge-
// decision content §26.1 front-loads this readout around.
//
// Table-driven over the two shapes
// TestRenderVerdictComment_UntrustedDigestFieldsAreEscaped already uses
// for the Digest fields: the "<details>"-swallowing payload and the
// plain "List<int>" generic (both carried by digestInjectionPayload
// above, reused here so the two tests can never drift apart on what
// "an injection" means).
func TestRenderVerdictComment_NarrativeSummaryIsEscaped(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		summary string
		want    string
	}{
		{
			name:    "details-swallowing payload plus generic",
			summary: digestInjectionPayload,
			want:    digestInjectionEscaped,
		},
		{
			name:    "bare generic a model plausibly writes about the diff",
			summary: "Refactors the List<int> cache; note that a < b now holds.",
			want:    "Refactors the List&lt;int&gt; cache; note that a &lt; b now holds.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			digest := reviewpost.Digest{Summary: "No changes of note."}

			got := reviewpost.RenderVerdictComment(baseVerdict(), assessmentOf(baseVerdict()), reviewpost.FindingsView{Reported: nil}, digest, tt.summary, "narvi-bot", reviewpost.LabelLowRisk, reviewpost.CounterReviewFamily{})

			if strings.Contains(got, "<details><summary>evil</summary>") || strings.Contains(got, "List<int>") {
				t.Errorf("RenderVerdictComment() rendered an UNESCAPED injection from the narrative summary (%s) -- want '<'/'>' escaped, got:\n%s", tt.name, got)
			}
			if !strings.Contains(got, tt.want) {
				t.Errorf("RenderVerdictComment() missing the escaped narrative summary (%s), want to contain %q, got:\n%s", tt.name, tt.want, got)
			}
			// The escaping must neutralize the injection WITHOUT
			// dropping the section that follows it -- the whole point
			// of the fix is that "What this PR does" survives.
			if !strings.Contains(got, "### What this PR does") {
				t.Errorf("RenderVerdictComment() lost the \"What this PR does\" heading after an injected narrative summary (%s):\n%s", tt.name, got)
			}
		})
	}
}

// TestRenderVerdictComment_ClosesACodeBlockLeftOpen proves no text leaves a
// code block open around what the comment renders after it: the block is
// closed at the end of the text, wherever the text stands.
func TestRenderVerdictComment_ClosesACodeBlockLeftOpen(t *testing.T) {
	decision := func(d reviewpost.ArchDecision) func(in *reviewpost.VerdictInput) {
		return func(in *reviewpost.VerdictInput) { in.Digest.ArchDecisions = []reviewpost.ArchDecision{d} }
	}
	tests := []struct {
		name   string
		change func(in *reviewpost.VerdictInput)
		want   string
	}{
		{"the summary, whose list marker is escaped", func(in *reviewpost.VerdictInput) { in.Summary = "- ```go\nx\n```" },
			"\n\n\\- ```go\nx\n```\n```\n\n### What this PR does\n"},
		{"the digest's summary", func(in *reviewpost.VerdictInput) { in.Digest.Summary = "a\n~~~~ go\nx\n~~~" },
			"\n\na\n~~~~ go\nx\n~~~\n~~~~\n\n### Architecture choices\n"},
		{"the suggested description", func(in *reviewpost.VerdictInput) { in.Digest.ProposedBody = "a\n```\nx\n~~~" },
			"\n\na\n```\nx\n~~~\n```\n\n</details>\n\n### Architecture choices\n"},
		{"a decision, in its item", decision(reviewpost.ArchDecision{Decision: "a\n  ```\n  x", RejectedAlternative: "b", ConventionConformance: "c"}),
			"- **Decision**: a\n  ```\n  x\n  ```\n  **Alternative rejected**: b\n  **Convention conformance**: c\n\n### "},
		{"a decision that starts with the block", decision(reviewpost.ArchDecision{Decision: "```\nx\n```", RejectedAlternative: "b", ConventionConformance: "c"}),
			"- **Decision**: ```\nx\n```\n```\n  **Alternative rejected**: b\n"},
		{"the alternative rejected", decision(reviewpost.ArchDecision{Decision: "a", RejectedAlternative: "b\n```\nx", ConventionConformance: "c"}),
			"  **Alternative rejected**: b\n```\nx\n```\n  **Convention conformance**: c\n"},
		{"the convention conformance", decision(reviewpost.ArchDecision{Decision: "a", RejectedAlternative: "b", ConventionConformance: "c\n```\nx"}),
			"  **Convention conformance**: c\n```\nx\n```\n\n### Risks to the stack\n"},
		{"stack risks that start with the block", func(in *reviewpost.VerdictInput) {
			in.Digest.StackRisks, in.Digest.UnverifiedLimits = "```go\nx\n```", "b"
		}, "- **Stack risks**: ```go\nx\n```\n```\n- **Not verified**: b\n"},
		{"what was not verified", func(in *reviewpost.VerdictInput) { in.Digest.UnverifiedLimits = "```go\nx\n```" },
			"- **Not verified**: ```go\nx\n```\n```\n\n<details>\n"},
		{"contested points", func(in *reviewpost.VerdictInput) { in.Digest.ContestedPoints = "a\r\n```\r\nx" },
			"### Contested points\n\na\r\n```\r\nx\n```\n\n<details>\n"},
		{"but not a block its item's end closes", func(in *reviewpost.VerdictInput) {
			in.Digest.StackRisks, in.Digest.UnverifiedLimits = "a\n  ```\n  x", "b"
		}, "- **Stack risks**: a\n  ```\n  x\n- **Not verified**: b\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validInput()
			tt.change(&in)
			_, _, body := renderBuilt(in, nil)
			checkCutFrame(t, body)
			if !strings.Contains(body, tt.want) {
				t.Errorf("the comment does not hold %q:\n%s", tt.want, body)
			}
		})
	}
}

// TestRenderVerdictComment_ClosingACodeBlockCountsTowardTheLimit proves the
// line that closes a block is part of what must fit in one comment.
func TestRenderVerdictComment_ClosingACodeBlockCountsTowardTheLimit(t *testing.T) {
	in := validInput()
	in.Summary = "```\n"
	in.Summary += strings.Repeat("x", reviewpost.MaxCommentBytes-len(renderedWithSummary(in, "```\nx"))+1)
	whole := renderedWithSummary(in, in.Summary)
	if len(whole) != reviewpost.MaxCommentBytes || !strings.Contains(whole, in.Summary+"\n```\n\n### What this PR does\n") {
		t.Fatalf("a comment of exactly the limit is not rendered whole: %d bytes", len(whole))
	}
	cut := renderedWithSummary(in, in.Summary+"x")
	checkCutFrame(t, cut)
	if !strings.Contains(cut, cutNoticeStart) {
		t.Error("one byte more is not cut")
	}
}

func renderedWithSummary(in reviewpost.VerdictInput, summary string) string {
	in.Summary = summary
	_, _, body := renderBuilt(in, nil)
	return body
}
