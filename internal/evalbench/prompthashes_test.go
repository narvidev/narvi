package evalbench_test

import (
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"sort"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/opencode"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/platform"
)

var updatePromptHashes = flag.Bool("update-prompt-hashes", false, "rewrite evals/prompt-hashes.json from the rendered review prompts")

// renderReviewPrompts renders every review prompt from fixed inputs. The
// inputs never change; only a change to the code that renders a prompt
// changes its hash.
func renderReviewPrompts(t *testing.T) map[string]string {
	t.Helper()
	sentinel := reviewpost.SentinelKind("coverage")
	rebuttal := "The retry is bounded by the caller's context."
	alreadyAnswered := reviewpost.RenderAlreadyAnsweredFacts([]reviewpost.ReconciledFinding{
		{IdentityHash: "0123456789abcdef0123456789abcdef", FilePath: "internal/app/retry.go", Description: "The retry loop has no upper bound.", Status: reviewpost.FindingStatusRebutted, RebuttalText: &rebuttal},
		{IdentityHash: "fedcba9876543210fedcba9876543210", SentinelKind: &sentinel, FilePath: "internal/app/gone.go", Description: "No test covers the new branch.", Status: reviewpost.FindingStatusOpen},
	}, []string{"internal/app/retry.go"}, false)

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

	subAgents, err := opencode.MergeReviewSubAgentsConfig(nil, "provider/counter-reviewer-model")
	if err != nil {
		t.Fatalf("MergeReviewSubAgentsConfig: %v", err)
	}
	const base = "Please review this pull request."
	return map[string]string{
		"instruction-light": review.RenderTurnPrompt(base, light),
		"instruction-deep":  review.RenderTurnPrompt(base, deep),
		"subagents":         string(subAgents),
		"already-answered":  alreadyAnswered,
		"rereview":          review.RenderTurnPrompt(alreadyAnswered+sessionactor.AutoRetriggerPromptText, light),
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
