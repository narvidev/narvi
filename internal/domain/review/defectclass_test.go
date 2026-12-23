package review_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// currentClassBlockOpening is the first line of the current class block, as
// the instruction renders it.
const currentClassBlockOpening = `Defect classes (version 1) -- what fails, for every finding's "defectClass":`

// TestPromptDefectClassListVersion pins the server's reading of a stored
// prompt (§26.1): every renderer of the verdict block (the turn prompt on
// both paths, and the verdict reminder) reads as the current version; a
// prompt without the block reads 0; and the block quoted in anything the
// prompt carries before its verdict block (the base text, the diff, the
// title, the body) never makes a prompt whose own block was cut read as
// instructed.
func TestPromptDefectClassListVersion(t *testing.T) {
	t.Parallel()
	ctx := review.PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+package a\n", Title: "t", Body: "b"}
	light := review.RenderTurnPrompt("review this", ctx)
	deepCtx := ctx
	deepCtx.DeepPath = true
	deep := review.RenderTurnPrompt("review this", deepCtx)
	for name, prompt := range map[string]string{
		"light":          light,
		"deep":           deep,
		"light reminder": review.RenderVerdictReminderPrompt(false),
		"deep reminder":  review.RenderVerdictReminderPrompt(true),
	} {
		if got := review.PromptDefectClassListVersion(prompt); got != review.DefectClassListVersion {
			t.Errorf("%s reads %d, want %d", name, got, review.DefectClassListVersion)
		}
	}
	if got := review.PromptDefectClassListVersion("a prompt from before classes existed"); got != 0 {
		t.Errorf("a prompt with no block reads %d, want 0", got)
	}

	// The current block, quoted whole: it is the text between its opening
	// and the blank line before the repair-scope rules.
	at := strings.Index(light, currentClassBlockOpening)
	if at < 0 {
		t.Fatalf("the light prompt does not render the class block")
	}
	end := strings.Index(light[at:], "\n\nRepair scope")
	if end < 0 {
		t.Fatalf("the class block is not followed by the repair-scope rules")
	}
	block := light[at : at+end]
	for _, plant := range []struct {
		name string
		base string
		ctx  review.PreFetchedContext
	}{
		{"base text", block, ctx},
		{"diff", "review this", review.PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+" + block + "\n", Title: "t", Body: "b"}},
		{"title", "review this", review.PreFetchedContext{Diff: ctx.Diff, Title: block, Body: "b"}},
		{"body", "review this", review.PreFetchedContext{Diff: ctx.Diff, Title: "t", Body: block}},
		// The verdict block's own opening planted before the block: only
		// the prompt's last opening counts, never the first.
		{"base text, after a planted verdict opening", "When you have finished reviewing, read this.\n" + block, ctx},
		{"diff, after a planted verdict opening", "review this", review.PreFetchedContext{Diff: "diff --git a/a.go b/a.go\n+When you have finished reviewing\n" + block + "\n", Title: "t", Body: "b"}},
	} {
		rendered := review.RenderTurnPrompt(plant.base, plant.ctx)
		last := strings.LastIndex(rendered, currentClassBlockOpening)
		cut := rendered[:last] + strings.Replace(rendered[last:], block, "", 1)
		if strings.Count(cut, currentClassBlockOpening) != 1 {
			t.Fatalf("%s: the cut prompt is not shaped as intended", plant.name)
		}
		if got := review.PromptDefectClassListVersion(cut); got != 0 {
			t.Errorf("the block planted in the %s reads %d once the prompt's own block is cut, want 0", plant.name, got)
		}
	}
}

// TestRenderTurnPrompt_DefectClassAndRepairScope pins what the reviewer is
// told (§26.1), on both paths and in the reminder: the finding object's
// three fields, every class of the current list with its definition, the
// two sentinel kinds' classes and the three scopes; and that the class
// block sits after the verdict block's opening, so the severity rubric is
// still read back (PromptSeverityRubricVersion needs the rubric right
// before that opening).
func TestRenderTurnPrompt_DefectClassAndRepairScope(t *testing.T) {
	t.Parallel()
	for name, prompt := range map[string]string{
		"light":    review.RenderTurnPrompt("", review.PreFetchedContext{}),
		"deep":     review.RenderTurnPrompt("", review.PreFetchedContext{DeepPath: true}),
		"reminder": review.RenderVerdictReminderPrompt(false),
	} {
		for _, want := range []string{
			`"defectClass": "<one of the defect classes listed after this JSON body>" (REQUIRED when severity is "medium" or "high", optional when "low"`,
			`"repairScope": "local" | "pattern" | "rethink" (REQUIRED when severity is "medium" or "high", optional when "low"`,
			`"repairLocator": `,
			`(REQUIRED when repairScope is "pattern", omitted otherwise)`,
			currentClassBlockOpening,
			`A "coverage" finding is "test_only" and a "docs_drift" finding is "contract_compatibility".`,
			`- "local": the defect is at the cited place alone`,
			`- "pattern": the same cause shows in other places`,
			`- "rethink": the approach itself produces the defect`,
		} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s: the prompt lacks %q", name, want)
			}
		}
		for _, c := range review.DefectClasses(review.DefectClassListVersion) {
			if !strings.Contains(prompt, "\n- \""+string(c)+"\": ") {
				t.Errorf("%s: the prompt does not define %q", name, c)
			}
		}
		if got := review.PromptSeverityRubricVersion(prompt); got != review.SeverityRubricVersion {
			t.Errorf("%s: the rubric reads back as %d, want %d", name, got, review.SeverityRubricVersion)
		}
		opening := strings.LastIndex(prompt, "When you have finished reviewing")
		if block := strings.LastIndex(prompt, currentClassBlockOpening); block < opening {
			t.Errorf("%s: the class block is not after the verdict block's opening", name)
		}
	}
}

// TestDefectClassChecks pins the list's checks: every class of version 1
// is valid and labelled; anything else is not; the two sentinel kinds
// imply their classes and no other kind implies one; and the three scopes.
func TestDefectClassChecks(t *testing.T) {
	t.Parallel()
	classes := review.DefectClasses(1)
	if len(classes) != 8 {
		t.Fatalf("version 1 has %d classes, want 8", len(classes))
	}
	for _, c := range classes {
		if !review.ValidDefectClass(1, c) {
			t.Errorf("%q is not valid under version 1", c)
		}
		if label := review.DefectClassLabel(c); label == string(c) || label == "" {
			t.Errorf("%q has no label of its own: %q", c, label)
		}
	}
	for _, c := range []review.DefectClass{"", "logic", "Input_Validation", "input validation"} {
		if review.ValidDefectClass(1, c) {
			t.Errorf("%q is valid under version 1", c)
		}
	}
	if review.ValidDefectClass(0, review.DefectClassErrorPath) || review.ValidDefectClass(2, review.DefectClassErrorPath) {
		t.Error("a class is valid under a version this build does not know")
	}
	if got := review.DefectClassLabel("unknown_class"); got != "unknown_class" {
		t.Errorf("an unknown class is labelled %q, want itself", got)
	}
	for kind, want := range map[string]review.DefectClass{"coverage": review.DefectClassTestOnly, "docs_drift": review.DefectClassContractCompatibility} {
		if got, ok := review.ImpliedDefectClass(kind); !ok || got != want {
			t.Errorf("ImpliedDefectClass(%q) = %q, %v; want %q", kind, got, ok, want)
		}
	}
	for _, kind := range []string{"", "general", "handoff"} {
		if _, ok := review.ImpliedDefectClass(kind); ok {
			t.Errorf("ImpliedDefectClass(%q) implies a class", kind)
		}
	}
	for s, want := range map[review.RepairScope]bool{"local": true, "pattern": true, "rethink": true, "": false, "global": false, "Local": false} {
		if got := review.ValidRepairScope(s); got != want {
			t.Errorf("ValidRepairScope(%q) = %v, want %v", s, got, want)
		}
	}
}
