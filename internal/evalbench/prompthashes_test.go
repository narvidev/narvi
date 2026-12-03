package evalbench_test

import (
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"sort"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/platform"
)

var updatePromptHashes = flag.Bool("update-prompt-hashes", false, "rewrite evals/prompt-hashes.json from the rendered review prompts")

// promptNames are the prompts TestPromptHashes renders, one per branch of
// the renderers that changes what a reviewer reads.
var promptNames = []string{
	"already-answered",
	"false-positive-advisory",
	"instruction-deep",
	"instruction-light",
	"instruction-minimal",
	"instruction-no-description",
	"prior-decisions",
	"rereview-automatic",
	"rereview-label",
	"rereview-manual",
	"subagents",
	"subagents-default-counter-reviewer",
}

// renderReviewPrompts renders every review prompt from fixed inputs, with
// the same functions production calls: the blocks' renderers, the base
// texts, and reviewcontext.ComposeReviewTurnPrompt, which every review
// lane composes its prompt with. The inputs never change; only a change
// to the code that renders a prompt changes its hash.
func renderReviewPrompts(t *testing.T) map[string]string {
	t.Helper()
	sentinel := reviewpost.SentinelKind("coverage")
	rebuttal := "The retry is bounded by the caller's context."
	blocks := reviewcontext.ReviewPromptBlocks{
		AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts([]reviewpost.ReconciledFinding{
			{IdentityHash: "0123456789abcdef0123456789abcdef", FilePath: "internal/app/retry.go", Description: "The retry loop has no upper bound.", Status: reviewpost.FindingStatusRebutted, RebuttalText: &rebuttal},
			{IdentityHash: "fedcba9876543210fedcba9876543210", SentinelKind: &sentinel, FilePath: "internal/app/gone.go", Description: "No test covers the new branch.", Status: reviewpost.FindingStatusOpen},
		}, []string{"internal/app/retry.go"}, false),
		PriorDecisions: knowledge.RenderPriorDecisionsBlock([]knowledge.Candidate{{
			ID: "c1", VerdictID: "v1", RepoFullName: "acme/app", PRNumber: 12, HeadSHA: "4444444444444444444444444444444444444444",
			Decision: "Retries live in one helper.", RejectedAlternative: "A retry loop per call site.", ConventionConformance: "Follows the platform's timeout table.",
		}}),
		Advisory: falsepositive.RenderAdvisoryBlock([]falsepositive.Pattern{{Reason: "A context-bounded loop is not unbounded."}}),
	}

	light := review.PreFetchedContext{
		Diff:                          "diff --git a/internal/app/retry.go b/internal/app/retry.go\n--- a/internal/app/retry.go\n+++ b/internal/app/retry.go\n@@ -1,3 +1,4 @@\n package app\n+// Retry retries.\n",
		DiffTruncated:                 true,
		Stack:                         &review.StackContext{Position: 2, Size: 3, UltimateBaseRef: "main", UltimateBaseSHA: "1111111111111111111111111111111111111111"},
		HeadSHA:                       "2222222222222222222222222222222222222222",
		BaseRef:                       "main",
		BaseSHA:                       "3333333333333333333333333333333333333333",
		Title:                         "feat(app): retry the flaky call",
		Body:                          "Adds a bounded retry around the call.",
		ChangedPaths:                  []string{"internal/app/retry.go"},
		ReviewCostBudgetUSD:           2.5,
		CostBudgetSafetyMarginPercent: 80,
	}
	deep := light
	deep.DeepPath = true
	noDescription := light
	noDescription.Body = ""

	subAgents, err := opencode.MergeReviewSubAgentsConfig(nil, "provider/counter-reviewer-model")
	if err != nil {
		t.Fatalf("MergeReviewSubAgentsConfig: %v", err)
	}
	subAgentsDefault, err := opencode.MergeReviewSubAgentsConfig(nil, "")
	if err != nil {
		t.Fatalf("MergeReviewSubAgentsConfig: %v", err)
	}
	const mention = "Please review this pull request."
	none := reviewcontext.ReviewPromptBlocks{}
	return map[string]string{
		"instruction-light":                  reviewcontext.ComposeReviewTurnPrompt(none, mention, light),
		"instruction-deep":                   reviewcontext.ComposeReviewTurnPrompt(none, mention, deep),
		"instruction-no-description":         reviewcontext.ComposeReviewTurnPrompt(none, mention, noDescription),
		"instruction-minimal":                reviewcontext.ComposeReviewTurnPrompt(none, mention, review.PreFetchedContext{}),
		"subagents":                          string(subAgents),
		"subagents-default-counter-reviewer": string(subAgentsDefault),
		"already-answered":                   blocks.AlreadyAnswered,
		"prior-decisions":                    blocks.PriorDecisions,
		"false-positive-advisory":            blocks.Advisory,
		"rereview-automatic":                 reviewcontext.ComposeReviewTurnPrompt(blocks, reviewcontext.AutoRetriggerPromptText, light),
		"rereview-manual":                    reviewcontext.ComposeReviewTurnPrompt(blocks, reviewcontext.ManualRetriggerPromptText, light),
		"rereview-label":                     reviewcontext.ComposeReviewTurnPrompt(blocks, reviewcontext.LabelRetriggerPromptText, light),
	}
}

// TestPromptHashes_RendersEveryNamedPrompt pins the set of prompts hashed,
// so dropping one from the render is a visible change.
func TestPromptHashes_RendersEveryNamedPrompt(t *testing.T) {
	rendered := renderReviewPrompts(t)
	got := make([]string, 0, len(rendered))
	for name := range rendered {
		got = append(got, name)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, promptNames) {
		t.Errorf("rendered prompts = %v, want %v", got, promptNames)
	}
	seen := map[string]string{}
	for name, text := range rendered {
		if other, dup := seen[text]; dup {
			t.Errorf("prompts %q and %q render the same text: one of them hashes no branch of its own", name, other)
		}
		seen[text] = name
	}
}

// TestPromptHashes fails when a review prompt changed and
// evals/prompt-hashes.json did not: the pull request that changes a
// prompt must change that file too, which is how CI names it as needing a
// live run.
func TestPromptHashes(t *testing.T) {
	rendered := renderReviewPrompts(t)
	got := evalbench.PromptHashes{Prompts: map[string]string{}}
	for name, text := range rendered {
		if text == "" {
			t.Fatalf("prompt %q rendered empty", name)
		}
		got.Prompts[name] = evalbench.HashPrompt(text)
	}
	got.Combined = evalbench.CombinePromptHashes(got.Prompts)

	path := repoLayout.PromptHashes()
	if *updatePromptHashes {
		raw, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("rewrote %s", path)
		return
	}
	want, err := evalbench.LoadPromptHashes(path)
	if err != nil {
		t.Fatalf("%v (regenerate with: go test ./internal/evalbench -run TestPromptHashes -update-prompt-hashes)", err)
	}
	if reflect.DeepEqual(got, want) {
		return
	}
	var changed []string
	for name := range unionKeys(got.Prompts, want.Prompts) {
		if got.Prompts[name] != want.Prompts[name] {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	t.Errorf("review prompts changed without evals/prompt-hashes.json: %v. Regenerate it with\n\tgo test ./internal/evalbench -run TestPromptHashes -update-prompt-hashes\nand expect the pull request to be named as needing a live run.", changed)
}

func unionKeys(a, b map[string]string) map[string]bool {
	out := make(map[string]bool, len(a)+len(b))
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// TestPromptHashes_EachPromptCounts pins that every hashed prompt feeds
// the combined hash: changing any one of them changes it.
func TestPromptHashes_EachPromptCounts(t *testing.T) {
	rendered := renderReviewPrompts(t)
	hashes := map[string]string{}
	for name, text := range rendered {
		hashes[name] = evalbench.HashPrompt(text)
	}
	combined := evalbench.CombinePromptHashes(hashes)
	for name := range rendered {
		t.Run(name, func(t *testing.T) {
			changed := map[string]string{}
			for k, v := range hashes {
				changed[k] = v
			}
			changed[name] = evalbench.HashPrompt(rendered[name] + " ")
			if evalbench.CombinePromptHashes(changed) == combined {
				t.Errorf("changing %q left the combined hash unchanged", name)
			}
		})
	}
}

// TestTarget_PinsTheRuntimeVersion fails when the pinned runtime moved and
// evals/target.json did not, so a runtime bump changes the target and is
// named as needing a live run.
func TestTarget_PinsTheRuntimeVersion(t *testing.T) {
	target, err := evalbench.LoadTarget(repoLayout.Target())
	if err != nil {
		t.Fatal(err)
	}
	if target.Runtime.Name != "opencode" || target.Runtime.Version != platform.DefaultOpenCodeRuntimeVersion() {
		t.Errorf("evals/target.json runtime = %s %s, want opencode %s (platform.DefaultOpenCodeRuntimeVersion)",
			target.Runtime.Name, target.Runtime.Version, platform.DefaultOpenCodeRuntimeVersion())
	}
}
