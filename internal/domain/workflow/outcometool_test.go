package workflow_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/upload"
	"github.com/narvidev/narvi/internal/domain/workflow"
)

const outcomeToolTestSession = "6f1c2c1e-0d7a-4b9e-9a51-3f0c9e2b7d10"

// placeholderPattern matches any {{NAME}} placeholder a prompt carries.
var placeholderPattern = regexp.MustCompile(`\{\{[A-Z_]+\}\}`)

// TestStepOutcomePrompts: every prompt a mandated step's agent reads
// carries the tool block -- the session's step-outcome path behind the
// upload tool's base-URL placeholder, its bearer and gen placeholders, the
// closed status vocabulary -- and no placeholder the sandbox agent does not
// substitute (technical plan §36.2, decision 5: no image rebuild).
func TestStepOutcomePrompts(t *testing.T) {
	t.Parallel()
	block := workflow.RenderStepOutcomeToolBlock(outcomeToolTestSession)
	for _, tc := range []struct {
		name       string
		got        string
		wantPrefix string
	}{
		{"the tool block", block, "\n\n" + workflow.StepOutcomeToolMarker},
		{"the reminder", workflow.RenderStepOutcomeReminderPrompt(outcomeToolTestSession), workflow.StepOutcomeReminderMarker},
		{"the addendum to a verdict reminder", workflow.RenderStepOutcomeReminderAddendum(outcomeToolTestSession), "\n\nThis review's workflow step also requires an outcome report"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.HasPrefix(tc.got, tc.wantPrefix) {
				t.Errorf("prompt does not open with %q:\n%s", tc.wantPrefix, tc.got)
			}
			if !strings.HasSuffix(tc.got, block) {
				t.Errorf("prompt does not end with the tool block:\n%s", tc.got)
			}
			for _, want := range []string{
				"POST " + upload.BaseURLPlaceholder + "/sessions/" + outcomeToolTestSession + "/workflow/step-outcome\n",
				"Authorization: Bearer " + upload.BearerPlaceholder + "\n",
				"X-Sandbox-Gen: " + upload.GenPlaceholder + "\n",
				`"status": "ok" | "needs_fix" | "blocked"`,
				`"summary": `,
			} {
				if !strings.Contains(tc.got, want) {
					t.Errorf("prompt lacks %q:\n%s", want, tc.got)
				}
			}
			known := map[string]bool{upload.BaseURLPlaceholder: true, upload.BearerPlaceholder: true, upload.GenPlaceholder: true}
			for _, p := range placeholderPattern.FindAllString(tc.got, -1) {
				if !known[p] {
					t.Errorf("prompt carries %s, which no deployed sandbox agent substitutes", p)
				}
			}
		})
	}
}
