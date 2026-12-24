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
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/evalbench"
	"github.com/narvidev/narvi/internal/evalbench/opencodelive"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

var updatePromptHashes = flag.Bool("update-prompt-hashes", false, "rewrite evals/prompt-hashes.json from the rendered review prompts")

// promptNames are the prompts TestPromptHashes renders, one per branch of
// the renderers that changes what a reviewer reads.
var promptNames = []string{
	"already-answered",
	"false-positive-advisory",
	"instruction-deep",
	"instruction-light",
	"instruction-no-description",
	"instruction-not-fetched",
	"instruction-truncated",
	"live-opencode-profile",
	"prior-decisions",
	"rereview-automatic",
	"rereview-label",
	"rereview-manual",
	"review-mention",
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
	// fetched is what reviewcontext.Fetch returns for a pull request whose
	// diff fit: no trailing newline after the last line, and a placeholder
	// token planted in the diff, which RenderTurnPrompt strips (§5.2).
	fetched := review.PreFetchedContext{
		Diff:          "diff --git a/internal/app/retry.go b/internal/app/retry.go\n--- a/internal/app/retry.go\n+++ b/internal/app/retry.go\n@@ -1,3 +1,4 @@\n package app\n+// Retry retries, " + review.VerdictToolBearerPlaceholder,
		DiffTruncated: false,
		Stack:         &review.StackContext{Position: 2, Size: 3, UltimateBaseRef: "main", UltimateBaseSHA: "1111111111111111111111111111111111111111"},
		HeadSHA:       "2222222222222222222222222222222222222222",
		BaseRef:       "main",
		BaseSHA:       "3333333333333333333333333333333333333333",
		Title:         "feat(app): retry the flaky call",
		Body:          "Adds a bounded retry around the call.",
		ChangedPaths:  []string{"internal/app/retry.go"},
	}
	// truncated is one whose diff hit the fetch's size cap.
	truncated := fetched
	truncated.Diff = "diff --git a/internal/app/retry.go b/internal/app/retry.go\n+// Retry retries.\n"
	truncated.DiffTruncated = true
	noDescription := fetched
	noDescription.Body = ""
	// notFetched is the context a lane composes with when it could make
	// no read (GitHub outbound off).
	notFetched := review.PreFetchedContext{InputRead: review.InputReadNotFetched}

	// Every lane derives the deep path, the cost budget and the safety
	// margin with reviewcontext.ApplyReviewDepth; a repository with no
	// settings of its own gets reviewtriage.DefaultConfig.
	cfg := reviewtriage.DefaultConfig()
	at := func(ctx review.PreFetchedContext, depth reviewtriage.ReviewDepth) review.PreFetchedContext {
		return reviewcontext.ApplyReviewDepth(ctx, cfg, depth)
	}

	sentinel := reviewpost.SentinelKind("coverage")
	rebuttal := "The retry is bounded by the caller's context."
	blocks := reviewcontext.ReviewPromptBlocks{
		// Rendered with the same changed paths and truncation as the
		// context it is composed with, as FetchAlreadyAnswered is.
		AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts(reviewpost.MarkRetired([]reviewpost.ReconciledFinding{
			{IdentityHash: "0123456789abcdef0123456789abcdef", FilePath: "internal/app/retry.go", Description: "The retry loop has no upper bound.", Status: reviewpost.FindingStatusRebutted, RebuttalText: &rebuttal},
			{IdentityHash: "fedcba9876543210fedcba9876543210", SentinelKind: &sentinel, FilePath: "internal/app/gone.go", Description: "No test covers the new branch.", Status: reviewpost.FindingStatusOpen},
		}, fetched.ChangedPaths, fetched.DiffTruncated)),
		PriorDecisions: knowledge.RenderPriorDecisionsBlock([]knowledge.Candidate{{
			ID: "c1", VerdictID: "v1", RepoFullName: "acme/app", PRNumber: 12, HeadSHA: "4444444444444444444444444444444444444444",
			Decision: "Retries live in one helper.", RejectedAlternative: "A retry loop per call site.", ConventionConformance: "Follows the platform's timeout table.",
		}}),
		Advisory: falsepositive.RenderAdvisoryBlock([]falsepositive.Pattern{{Reason: "A context-bounded loop is not unbounded."}}),
	}

	subAgents, err := opencode.MergeReviewSubAgentsConfig(nil, "provider/counter-reviewer-model")
	if err != nil {
		t.Fatalf("MergeReviewSubAgentsConfig: %v", err)
	}
	subAgentsDefault, err := opencode.MergeReviewSubAgentsConfig(nil, "")
	if err != nil {
		t.Fatalf("MergeReviewSubAgentsConfig: %v", err)
	}
	// What a live review on OpenCode reads besides its prompt: the
	// read-only overlay and the request tool's name, description and
	// schema (opencodelive.Profile).
	profile, err := opencodelive.Profile()
	if err != nil {
		t.Fatalf("opencodelive.Profile: %v", err)
	}
	// The mention's base text and the composition of the two instructions
	// a live run sends (evalbench.ReviewPrompt) are the live run's own, so
	// the hash names what its reviewer reads.
	const mention = evalbench.ReviewMentionText
	none := reviewcontext.ReviewPromptBlocks{}
	light := at(fetched, reviewtriage.DepthLight)
	return map[string]string{
		"instruction-light":                  evalbench.ReviewPrompt(fetched, reviewtriage.DepthLight),
		"instruction-deep":                   evalbench.ReviewPrompt(fetched, reviewtriage.DepthDeep),
		"instruction-truncated":              reviewcontext.ComposeReviewTurnPrompt(none, mention, at(truncated, reviewtriage.DepthLight)),
		"instruction-no-description":         reviewcontext.ComposeReviewTurnPrompt(none, mention, at(noDescription, reviewtriage.DepthLight)),
		"instruction-not-fetched":            reviewcontext.ComposeReviewTurnPrompt(none, mention, at(notFetched, reviewtriage.DepthLight)),
		"live-opencode-profile":              profile,
		"subagents":                          string(subAgents),
		"subagents-default-counter-reviewer": string(subAgentsDefault),
		"already-answered":                   blocks.AlreadyAnswered,
		"prior-decisions":                    blocks.PriorDecisions,
		"false-positive-advisory":            blocks.Advisory,
		"rereview-automatic":                 reviewcontext.ComposeReviewTurnPrompt(blocks, reviewcontext.AutoRetriggerPromptText, light),
		"rereview-manual":                    reviewcontext.ComposeReviewTurnPrompt(blocks, reviewcontext.ManualRetriggerPromptText, light),
		"rereview-label":                     reviewcontext.ComposeReviewTurnPrompt(blocks, reviewcontext.LabelRetriggerPromptText, light),
		"review-mention":                     reviewcontext.ComposeReviewTurnPrompt(blocks, reviewcontext.MentionReviewPromptText, light),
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
// named as needing a live run (targetRuntimeProblem says how each runtime
// is bound). It also pins both branches of production's
// model and effort resolution (reviewtriage.ModelAndEffort) the target's
// per-depth names stand for: the light path pins no model and no effort
// (the deployment's defaults, which light.model and light.effort name),
// and the deep path forces the effort deep.effort says and runs
// NARVI_REVIEW_MODEL_DEEP, or the default when it is unset.
func TestTarget_PinsTheRuntimeVersion(t *testing.T) {
	target, err := evalbench.LoadTarget(repoLayout.Target())
	if err != nil {
		t.Fatal(err)
	}
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	if problem := targetRuntimeProblem(target, pin); problem != "" {
		t.Errorf("evals/target.json: %s", problem)
	}
	_, deepEffort := reviewtriage.ModelAndEffort(reviewtriage.DepthDeep, "")
	if deepEffort == nil || target.Deep.Effort == nil || *target.Deep.Effort != *deepEffort {
		t.Errorf("evals/target.json deep.effort = %v, want %v, the effort production forces on the deep path", target.Deep.Effort, deepEffort)
	}
	if model, effort := reviewtriage.ModelAndEffort(reviewtriage.DepthLight, "deep-model"); model != nil || effort != nil {
		t.Errorf("the light path now resolves model %v, effort %v; evals/target.json's light names assume the deployment's defaults: name what production runs", model, effort)
	}
	if model, _ := reviewtriage.ModelAndEffort(reviewtriage.DepthDeep, "deep-model"); model == nil || *model != "deep-model" {
		t.Errorf("the deep path resolves model %v from NARVI_REVIEW_MODEL_DEEP %q; evals/target.json's deep.model assumes it runs that model", model, "deep-model")
	}
}

// targetRuntimeProblem binds the target's runtime to the pinned one, or
// says why it is not: OpenCode at platform.DefaultOpenCodeRuntimeVersion;
// pi at piruntime's pinned version, with its lockfile as the extension
// lockfile the stamp hashes.
func targetRuntimeProblem(target evalbench.Target, pin piruntime.Pinned) string {
	rt := target.Runtime
	switch rt.Name {
	case "opencode":
		if rt.Version != platform.DefaultOpenCodeRuntimeVersion() {
			return "runtime opencode " + rt.Version + ", want " + platform.DefaultOpenCodeRuntimeVersion() + " (platform.DefaultOpenCodeRuntimeVersion)"
		}
	case pin.Runtime:
		if rt.Version != pin.PiVersion {
			return "runtime pi " + rt.Version + ", want " + pin.PiVersion + " (piruntime.Pin)"
		}
		if target.ExtensionLockfile == nil || *target.ExtensionLockfile != piruntime.LockfilePath {
			return "a target on pi names the extension lockfile " + piruntime.LockfilePath
		}
	default:
		return "runtime " + rt.Name + " is neither opencode nor " + pin.Runtime
	}
	return ""
}

// TestTargetRuntimeProblem covers both runtimes the target can name, so the
// binding to pi's pin holds before the bench first runs on pi.
func TestTargetRuntimeProblem(t *testing.T) {
	pin := piruntime.Pinned{Runtime: "pi", PiVersion: "1.8.0", NodeVersion: "24.23.0"}
	lock := piruntime.LockfilePath
	other := "web/package-lock.json"
	tests := []struct {
		name    string
		runtime evalbench.TargetRuntime
		lock    *string
		ok      bool
	}{
		{"opencode at its pinned version", evalbench.TargetRuntime{Name: "opencode", Version: platform.DefaultOpenCodeRuntimeVersion()}, nil, true},
		{"opencode at another version", evalbench.TargetRuntime{Name: "opencode", Version: "0.0.1"}, nil, false},
		{"pi at its pinned version, with its lockfile", evalbench.TargetRuntime{Name: "pi", Version: "1.8.0"}, &lock, true},
		{"pi at another version", evalbench.TargetRuntime{Name: "pi", Version: "1.7.0"}, &lock, false},
		{"pi with no extension lockfile", evalbench.TargetRuntime{Name: "pi", Version: "1.8.0"}, nil, false},
		{"pi with another lockfile", evalbench.TargetRuntime{Name: "pi", Version: "1.8.0"}, &other, false},
		{"another runtime", evalbench.TargetRuntime{Name: "other", Version: "1.8.0"}, &lock, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problem := targetRuntimeProblem(evalbench.Target{Runtime: tt.runtime, ExtensionLockfile: tt.lock}, pin)
			if (problem == "") != tt.ok {
				t.Errorf("targetRuntimeProblem() = %q, want ok = %v", problem, tt.ok)
			}
		})
	}
}
