package review_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// TestRenderVerdictReminderPrompt asks for the verdict alone: the tool
// block every review turn carries, at the reminded turn's depth, with the
// dispatch placeholder the endpoint attributes the post by, and none of
// the orchestration that would start a second review.
func TestRenderVerdictReminderPrompt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		deep bool
	}{
		{"light", false},
		{"deep", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := review.RenderVerdictReminderPrompt(tc.deep)
			if !strings.HasPrefix(got, review.VerdictReminderMarker) {
				t.Errorf("prompt does not open with the reminder marker:\n%s", got)
			}
			for _, want := range []string{
				"Do not review the pull request again",
				"do not ask the author",
				"end your turn without posting anything",
				review.VerdictToolURLPlaceholder,
				review.VerdictToolBearerPlaceholder,
				review.VerdictToolGenPlaceholder,
				review.VerdictToolDispatchMessageIDPlaceholder,
				review.FindingSourceFieldMarker,
			} {
				if !strings.Contains(got, want) {
					t.Errorf("prompt lacks %q", want)
				}
			}
			// The orchestration guidance spawns sub-tasks; a reminder starts none.
			if strings.Contains(got, "Diff-only fact-check (subagent_type") {
				t.Error("prompt carries the sub-task orchestration guidance, which would start a second review")
			}
			deepOnly := strings.Contains(got, "REQUIRED on this deep-path review (§26.4)")
			if deepOnly != tc.deep {
				t.Errorf("deep-path counterReview line present = %v, want %v", deepOnly, tc.deep)
			}
			if review.PromptIsCompositionReview(got) {
				t.Error("a verdict reminder reads as a composition review")
			}
		})
	}
}

// TestRenderTurnPrompt_ToolBlockIsTheReminders pins the split: a review
// turn's prompt carries the same tool block the reminder asks with, so the
// two can never describe different payloads.
func TestRenderTurnPrompt_ToolBlockIsTheReminders(t *testing.T) {
	t.Parallel()
	for _, deep := range []bool{false, true} {
		turnPrompt := review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{DeepPath: deep})
		reminder := review.RenderVerdictReminderPrompt(deep)
		i := strings.Index(reminder, "When you have finished reviewing")
		if i < 0 {
			t.Fatalf("deep=%v: reminder has no tool block", deep)
		}
		if !strings.HasSuffix(turnPrompt, reminder[i:]) {
			t.Errorf("deep=%v: the review turn's prompt does not end with the reminder's tool block", deep)
		}
	}
}

// TestPromptIsCompositionReview tells the release composition pass's
// stored prompt from every review prompt, a request whose text copies the
// composition prompt included, whatever the release's diff names.
func TestPromptIsCompositionReview(t *testing.T) {
	t.Parallel()
	composition := review.RenderCompositionReviewPrompt("Review this release's composition.", review.PreFetchedContext{Diff: "diff --git a/x b/x"})
	split := strings.Replace(review.VerdictToolURLPlaceholder, "VERDICT", "VER"+review.VerdictToolURLPlaceholder+"DICT", 1)
	for _, tc := range []struct {
		name   string
		prompt string
		want   bool
	}{
		{"composition pass", review.RenderCompositionReviewPrompt("Review this release's composition.", review.PreFetchedContext{Diff: "diff --git a/x b/x"}), true},
		{"review turn", review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{}), false},
		{"verdict reminder", review.RenderVerdictReminderPrompt(false), false},
		{"empty", "", false},
		{"a request that names the findings tool", review.RenderTurnPrompt("Look again, "+review.CompositionFindingsToolURLPlaceholder, review.PreFetchedContext{}), false},
		{"a request that copies the composition prompt", review.RenderTurnPrompt(composition, review.PreFetchedContext{DeepPath: true}), false},
		{"a release whose diff names the verdict tool", review.RenderCompositionReviewPrompt("Review this release's composition.", review.PreFetchedContext{Diff: "+ " + review.VerdictToolURLPlaceholder + " " + split}), true},
		{"composition pass with no diff", review.RenderCompositionReviewPrompt("Review this release's composition.", review.PreFetchedContext{}), true},
	} {
		if got := review.PromptIsCompositionReview(tc.prompt); got != tc.want {
			t.Errorf("%s: PromptIsCompositionReview = %v, want %v", tc.name, got, tc.want)
		}
	}
}
