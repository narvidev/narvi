package verdictwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	bundleOther = "89abcdef0123456789abcdef0123456789abcdef"
	answeredID  = "0123456789ab"
)

// lightBundle is the smallest bundle an engine runs on: light, every list
// empty, no diff, stack or counter-reviewer.
func lightBundle() restdtos.ReviewEngineBundle {
	return restdtos.ReviewEngineBundle{
		Head:                  recHead,
		Base:                  restdtos.ReviewEngineBase{Ref: "main"},
		Mode:                  restdtos.ReviewEngineBundleModeWhole,
		Depth:                 restdtos.ReviewEngineBundleDepthLight,
		Models:                restdtos.ReviewEngineModels{Primary: restdtos.ReviewEngineModel{Model: "claude-sonnet-5"}},
		PullRequest:           restdtos.ReviewEnginePullRequest{Repository: "o/r", Number: 7, Title: "t", Body: "b"},
		Request:               restdtos.ReviewEngineInvocation{Trigger: restdtos.ReviewEngineInvocationTriggerAuto, Text: "review"},
		AlreadyAnswered:       []restdtos.ReviewEngineAnsweredFinding{},
		FalsePositivePatterns: []restdtos.ReviewEngineFalsePositivePattern{},
		ArchDecisions:         []restdtos.ReviewEngineArchDecision{},
		Conventions: restdtos.ReviewEngineConventions{
			DefaultBranch: restdtos.ReviewEngineBranch{Ref: "main", Sha: recHead},
			Files:         []restdtos.ReviewEngineConventionsFile{},
		},
	}
}

// deepBundle is lightBundle on the deep path, with its counter-reviewer.
func deepBundle() restdtos.ReviewEngineBundle {
	b := lightBundle()
	b.Depth = restdtos.ReviewEngineBundleDepthDeep
	b.Models.CounterReviewer = &restdtos.ReviewEngineModelsCounterReviewer{Model: "gpt-5.5", Pin: restdtos.ReviewEngineCounterReviewerPinOpposed}
	return b
}

// Each bound written as a number, never read back from reviewengine, so a
// bound that moves either way fails a test.
var (
	ref255     = strings.Repeat("r", 255)
	text200    = strings.Repeat("m", 200)
	text1K     = strings.Repeat("t", 1024)
	text8000   = strings.Repeat("a", 8000)
	text4K     = strings.Repeat("d", 4096)
	text64K    = strings.Repeat("c", 64<<10)
	text256K   = strings.Repeat("b", 256<<10)
	diff4M     = strings.Repeat("x", 4<<20)
	diffEscape = strings.Repeat("<", 4<<20) // within its bound, six bytes each once encoded
)

// fullBundle is a deep bundle with every list full and every nullable part
// present, each text short: what a case that needs an entry of a list, not
// its size, starts from.
func fullBundle() restdtos.ReviewEngineBundle {
	b := deepBundle()
	b.Diff = &restdtos.ReviewEngineBundleDiff{Text: "x", Truncated: true}
	b.Stack = &restdtos.ReviewEngineBundleStack{Position: 1, Size: 2, UltimateBaseRef: "main"}
	b.AlreadyAnswered = make([]restdtos.ReviewEngineAnsweredFinding, 200)
	for i := range b.AlreadyAnswered {
		b.AlreadyAnswered[i] = restdtos.ReviewEngineAnsweredFinding{
			Id: answeredID, Kind: "general", FilePath: "a.go", Description: "d",
			Status: restdtos.ReviewEngineAnsweredFindingStatusRebutted, Rebuttal: ptr("r"),
		}
	}
	b.FalsePositivePatterns = make([]restdtos.ReviewEngineFalsePositivePattern, 100)
	for i := range b.FalsePositivePatterns {
		b.FalsePositivePatterns[i] = restdtos.ReviewEngineFalsePositivePattern{Reason: "r"}
	}
	b.ArchDecisions = make([]restdtos.ReviewEngineArchDecision, 12)
	for i := range b.ArchDecisions {
		b.ArchDecisions[i] = restdtos.ReviewEngineArchDecision{PullRequest: i + 1, Decision: "d"}
	}
	b.Conventions.Files = []restdtos.ReviewEngineConventionsFile{
		{Path: "AGENTS.md", BlobSha: recHead, Content: "c", Truncated: true},
		{Path: "CLAUDE.md", BlobSha: recHead, Content: "c"},
	}
	return b
}

// boundBundle is fullBundle with every text at its bound, all at once: the
// bounds fit the total together.
func boundBundle() restdtos.ReviewEngineBundle {
	b := fullBundle()
	b.Base.Ref = ref255
	b.Models.Primary = restdtos.ReviewEngineModel{Model: text200, Effort: &text200}
	b.Models.CounterReviewer.Model = text200
	b.PullRequest.Title = text1K
	b.PullRequest.Body = text256K
	b.Request.Text = text256K
	b.Diff.Text = diff4M
	b.Stack.UltimateBaseRef = ref255
	for i := range b.AlreadyAnswered {
		f := &b.AlreadyAnswered[i]
		f.FilePath, f.Description, f.Rebuttal = text1K, text4K, &text4K
	}
	for i := range b.FalsePositivePatterns {
		b.FalsePositivePatterns[i].Reason = text4K
	}
	for i := range b.ArchDecisions {
		d := &b.ArchDecisions[i]
		d.Decision, d.RejectedAlternative, d.ConventionConformance = text8000, text8000, text8000
	}
	b.Conventions.DefaultBranch.Ref = ref255
	b.Conventions.Files[0].Content, b.Conventions.Files[1].Content = text64K, text64K
	return b
}

func TestValidateBundle(t *testing.T) {
	const (
		commit = "not 40 lowercase hexadecimal characters"
		id     = "not 12 lowercase hexadecimal characters"
		absent = "absent, not an empty list"
		past32 = "the bundle: encodes past 33554432 bytes"
		redone = ": the contract's decoder refuses it"
	)
	type bundle = restdtos.ReviewEngineBundle
	tests := []struct {
		name   string
		base   func() bundle // fullBundle when nil
		mutate func(t *testing.T, b *bundle)
		want   string // the refusal's whole text after ErrBundleInvalid's, "" for a bundle an engine runs on
	}{
		{name: "the smallest light bundle", base: lightBundle},
		{name: "the smallest deep bundle", base: deepBundle},
		{name: "every bound at once", base: boundBundle},

		{name: "a mode this engine does not run", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Mode = "narrowed" }, want: "mode: not a mode this engine runs"},
		{name: "no mode", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Mode = "" }, want: "mode: not a mode this engine runs"},
		{name: "no depth", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Depth = "" }, want: "depth: neither light nor deep"},
		{name: "a depth neither light nor deep", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Depth = "medium" }, want: "depth: neither light nor deep"},

		{name: "a 39-character head", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Head = recHead[:39] }, want: "head: " + commit},
		{name: "a 41-character head, one after", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Head = recHead + "0" }, want: "head: " + commit},
		{name: "a 41-character head, one before", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Head = "z" + recHead }, want: "head: " + commit},
		{name: "a head in upper case", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Head = strings.ToUpper(recHead) }, want: "head: " + commit},
		{name: "a base commit", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Base.Sha = ptr(bundleOther) }},
		{name: "an empty base commit: null is the one way to say unresolved", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Base.Sha = ptr("") }, want: "base.sha: " + commit},
		{name: "a base commit off its pattern", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Base.Sha = ptr("not-a-sha") }, want: "base.sha: " + commit},
		{name: "a stack's base commit", mutate: func(_ *testing.T, b *bundle) { b.Stack.UltimateBaseSha = ptr(bundleOther) }},
		{name: "an empty stack's base commit", mutate: func(_ *testing.T, b *bundle) { b.Stack.UltimateBaseSha = ptr("") }, want: "stack.ultimateBaseSha: " + commit},
		{name: "a stack's base commit off its pattern", mutate: func(_ *testing.T, b *bundle) { b.Stack.UltimateBaseSha = ptr("not-a-sha") }, want: "stack.ultimateBaseSha: " + commit},

		{name: "no primary model", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Models.Primary.Model = "" }, want: "models.primary.model: empty"},
		{name: "a primary model past 200 bytes", mutate: func(_ *testing.T, b *bundle) { b.Models.Primary.Model = text200 + "m" }, want: "models.primary.model: over 200 bytes"},
		{name: "a primary model no run record could state back", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Models.Primary.Model = "claude\u00a0opus" }, want: "models.primary.model: not printable text"},
		{name: "a counter-reviewer with no model, what a resolution with no candidate gives", base: deepBundle, mutate: func(_ *testing.T, b *bundle) { b.Models.CounterReviewer.Model = "" }, want: "models.counterReviewer.model: empty"},
		{name: "a counter-reviewer's model past 200 bytes", mutate: func(_ *testing.T, b *bundle) { b.Models.CounterReviewer.Model = text200 + "m" }, want: "models.counterReviewer.model: over 200 bytes"},
		{name: "a counter-reviewer's model past 200 bytes on the light path", base: lightBundle, mutate: func(_ *testing.T, b *bundle) {
			b.Models.CounterReviewer = &restdtos.ReviewEngineModelsCounterReviewer{Model: text200 + "m", Pin: restdtos.ReviewEngineCounterReviewerPinOpposed}
		}, want: "models.counterReviewer.model: over 200 bytes"},
		{name: "a counter-reviewer's model that is not printable", base: deepBundle, mutate: func(_ *testing.T, b *bundle) { b.Models.CounterReviewer.Model = "gpt\n5.5" }, want: "models.counterReviewer.model: not printable text"},

		{name: "201 answered findings", mutate: func(_ *testing.T, b *bundle) {
			b.AlreadyAnswered = append(b.AlreadyAnswered, b.AlreadyAnswered[0])
		}, want: "alreadyAnswered: over 200 entries"},
		{name: "101 false-positive patterns", mutate: func(_ *testing.T, b *bundle) {
			b.FalsePositivePatterns = append(b.FalsePositivePatterns, b.FalsePositivePatterns[0])
		}, want: "falsePositivePatterns: over 100 entries"},
		{name: "13 architecture decisions", mutate: func(_ *testing.T, b *bundle) {
			b.ArchDecisions = append(b.ArchDecisions, b.ArchDecisions[0])
		}, want: "archDecisions: over 12 entries"},
		{name: "three conventions files", mutate: func(_ *testing.T, b *bundle) {
			b.Conventions.Files = append(b.Conventions.Files, b.Conventions.Files[0])
		}, want: "conventions.files: over 2 entries"},
		{name: "the lists before the texts", mutate: func(_ *testing.T, b *bundle) {
			b.Base.Ref = ref255 + "r"
			b.Conventions.Files = append(b.Conventions.Files, b.Conventions.Files[0])
		}, want: "conventions.files: over 2 entries"},
		{name: "nil answered findings", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.AlreadyAnswered = nil }, want: "alreadyAnswered: " + absent},
		{name: "nil false-positive patterns", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.FalsePositivePatterns = nil }, want: "falsePositivePatterns: " + absent},
		{name: "nil architecture decisions", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.ArchDecisions = nil }, want: "archDecisions: " + absent},
		{name: "nil conventions files", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Conventions.Files = nil }, want: "conventions.files: " + absent},

		{name: "a rebuttal past its bound on a finding that is not rebutted", mutate: func(_ *testing.T, b *bundle) {
			b.AlreadyAnswered[199].Status = restdtos.ReviewEngineAnsweredFindingStatusOpen
			b.AlreadyAnswered[199].Rebuttal = ptr(text4K + "r")
		}, want: "alreadyAnswered[199].rebuttal: over 4096 bytes"},
		{name: "an 11-character id", mutate: func(_ *testing.T, b *bundle) { b.AlreadyAnswered[3].Id = answeredID[:11] }, want: "alreadyAnswered[3].id: " + id},
		{name: "a 13-character id", mutate: func(_ *testing.T, b *bundle) { b.AlreadyAnswered[3].Id = answeredID + "c" }, want: "alreadyAnswered[3].id: " + id},
		{name: "an id in upper case", mutate: func(_ *testing.T, b *bundle) { b.AlreadyAnswered[3].Id = "0123456789AB" }, want: "alreadyAnswered[3].id: " + id},

		{name: "a diff at its bound that encodes to 24 MiB, every other bound full", base: boundBundle, mutate: func(_ *testing.T, b *bundle) { b.Diff.Text = diffEscape }},
		{name: "every text within its bound, the whole past 32 MiB once encoded", base: boundBundle, mutate: func(_ *testing.T, b *bundle) {
			b.Diff.Text = diffEscape
			b.PullRequest.Body, b.Request.Text = strings.Repeat("<", 256<<10), strings.Repeat("<", 256<<10)
			for i := range b.AlreadyAnswered {
				b.AlreadyAnswered[i].Description = strings.Repeat("<", 4096)
			}
		}, want: past32},
		{name: "a text with no bound of its own, the whole at exactly 32 MiB", mutate: func(t *testing.T, b *bundle) { padTo(t, b, 32<<20) }},
		{name: "a text with no bound of its own, the whole one byte past 32 MiB", mutate: func(t *testing.T, b *bundle) { padTo(t, b, 32<<20+1) }, want: past32},
		{name: "a bundle that does not encode", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Budget.OptionalPassUsd = math.NaN() }, want: "the bundle: does not encode as JSON"},

		{name: "no base branch", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Base.Ref = "" }, want: "base" + redone},
		{name: "no commit for the default branch", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Conventions.DefaultBranch.Sha = "" }, want: "conventions.defaultBranch" + redone},
		{name: "a trigger the contract does not have", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.Request.Trigger = "cron" }, want: "request.trigger" + redone},
		{name: "a status the contract does not have", mutate: func(_ *testing.T, b *bundle) { b.AlreadyAnswered[0].Status = "closed" }, want: "alreadyAnswered" + redone},
		{name: "a pin the contract does not have", base: deepBundle, mutate: func(_ *testing.T, b *bundle) { b.Models.CounterReviewer.Pin = "none" }, want: "models" + redone},
		{name: "a pull request numbered 0", base: lightBundle, mutate: func(_ *testing.T, b *bundle) { b.PullRequest.Number = 0 }, want: "pullRequest" + redone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := tt.base
			if base == nil {
				base = fullBundle
			}
			b := base()
			if tt.mutate != nil {
				tt.mutate(t, &b)
			}
			checkBundle(t, b, tt.want)
		})
	}
}

// checkBundle holds ValidateBundle(b) to want: the refusal's whole text
// after ErrBundleInvalid's, or "" for a bundle it passes, which must then
// decode to the same value, so the engine's own check gives the same answer.
func checkBundle(t *testing.T, b restdtos.ReviewEngineBundle, want string) {
	t.Helper()
	err := verdictwire.ValidateBundle(b)
	if want != "" {
		if !errors.Is(err, verdictwire.ErrBundleInvalid) || err.Error() != "invalid review engine bundle: "+want {
			t.Fatalf("got %v, want ErrBundleInvalid: %q", err, want)
		}
		return
	}
	if err != nil {
		t.Fatalf("got %v, want the bundle run", err)
	}
	if b.Diff != nil && b.Diff.Text == diffEscape || len(b.PullRequest.Repository) > 1<<20 {
		return // tens of MiB: ValidateBundle decoded it, the smaller cases compare the value
	}
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var decoded restdtos.ReviewEngineBundle
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("a bundle ValidateBundle passed does not decode: %v", err)
	}
	if !reflect.DeepEqual(decoded, b) {
		t.Fatal("a bundle ValidateBundle passed is another one once decoded")
	}
}

// bundleText is one free text of a bundle: where it is, its bound in bytes
// (0 for none of its own), and the assignment of its value.
type bundleText struct {
	field string
	path  string // as stringPaths names it
	limit int
	set   func(b *restdtos.ReviewEngineBundle, v string)
}

// bundleTexts lists every free text of fullBundle, in its last list entry
// for a list's, each bound written as a number.
var bundleTexts = []bundleText{
	{"base.ref", "Base.Ref", 255, func(b *restdtos.ReviewEngineBundle, v string) { b.Base.Ref = v }},
	{"models.primary.effort", "Models.Primary.Effort", 200, func(b *restdtos.ReviewEngineBundle, v string) { b.Models.Primary.Effort = &v }},
	{"pullRequest.repository", "PullRequest.Repository", 0, func(b *restdtos.ReviewEngineBundle, v string) { b.PullRequest.Repository = v }},
	{"pullRequest.title", "PullRequest.Title", 1024, func(b *restdtos.ReviewEngineBundle, v string) { b.PullRequest.Title = v }},
	{"pullRequest.body", "PullRequest.Body", 262144, func(b *restdtos.ReviewEngineBundle, v string) { b.PullRequest.Body = v }},
	{"request.text", "Request.Text", 262144, func(b *restdtos.ReviewEngineBundle, v string) { b.Request.Text = v }},
	{"diff.text", "Diff.Text", 4194304, func(b *restdtos.ReviewEngineBundle, v string) { b.Diff.Text = v }},
	{"stack.ultimateBaseRef", "Stack.UltimateBaseRef", 255, func(b *restdtos.ReviewEngineBundle, v string) { b.Stack.UltimateBaseRef = v }},
	{"alreadyAnswered[199].kind", "AlreadyAnswered.Kind", 0, func(b *restdtos.ReviewEngineBundle, v string) { b.AlreadyAnswered[199].Kind = v }},
	{"alreadyAnswered[199].filePath", "AlreadyAnswered.FilePath", 1024, func(b *restdtos.ReviewEngineBundle, v string) { b.AlreadyAnswered[199].FilePath = v }},
	{"alreadyAnswered[199].description", "AlreadyAnswered.Description", 4096, func(b *restdtos.ReviewEngineBundle, v string) { b.AlreadyAnswered[199].Description = v }},
	{"alreadyAnswered[199].rebuttal", "AlreadyAnswered.Rebuttal", 4096, func(b *restdtos.ReviewEngineBundle, v string) { b.AlreadyAnswered[199].Rebuttal = &v }},
	{"falsePositivePatterns[99].reason", "FalsePositivePatterns.Reason", 4096, func(b *restdtos.ReviewEngineBundle, v string) { b.FalsePositivePatterns[99].Reason = v }},
	{"archDecisions[11].decision", "ArchDecisions.Decision", 8000, func(b *restdtos.ReviewEngineBundle, v string) { b.ArchDecisions[11].Decision = v }},
	{"archDecisions[11].rejectedAlternative", "ArchDecisions.RejectedAlternative", 8000, func(b *restdtos.ReviewEngineBundle, v string) { b.ArchDecisions[11].RejectedAlternative = v }},
	{"archDecisions[11].conventionConformance", "ArchDecisions.ConventionConformance", 8000, func(b *restdtos.ReviewEngineBundle, v string) { b.ArchDecisions[11].ConventionConformance = v }},
	{"conventions.defaultBranch.ref", "Conventions.DefaultBranch.Ref", 255, func(b *restdtos.ReviewEngineBundle, v string) { b.Conventions.DefaultBranch.Ref = v }},
	{"conventions.files[1].path", "Conventions.Files.Path", 0, func(b *restdtos.ReviewEngineBundle, v string) { b.Conventions.Files[1].Path = v }},
	{"conventions.files[1].content", "Conventions.Files.Content", 65536, func(b *restdtos.ReviewEngineBundle, v string) { b.Conventions.Files[1].Content = v }},
}

// ofBytes is a text of exactly n bytes, mostly two-byte characters, so it
// holds about half as many characters.
func ofBytes(n int) string {
	return strings.Repeat("\u00e9", n/2) + strings.Repeat("e", n%2)
}

// TestValidateBundle_Texts: each free text is held to its bound in bytes,
// not in characters, and to valid UTF-8, wherever it is in the bundle.
func TestValidateBundle_Texts(t *testing.T) {
	for _, tt := range bundleTexts {
		t.Run(tt.field, func(t *testing.T) {
			b := fullBundle()
			if tt.limit != 0 {
				tt.set(&b, ofBytes(tt.limit))
				checkBundle(t, b, "")
				tt.set(&b, ofBytes(tt.limit+1))
				checkBundle(t, b, fmt.Sprintf("%s: over %d bytes", tt.field, tt.limit))
			}
			tt.set(&b, "caf\xe9") // Latin-1
			checkBundle(t, b, tt.field+": not valid UTF-8")
			tt.set(&b, "caf\xc3") // cut inside a character
			checkBundle(t, b, tt.field+": not valid UTF-8")
		})
	}
}

// TestMaxBundleBytesIsThePromptFrame: a bundle may take what a review's
// prompt may take. TestValidateBundle holds a diff at its bound, every byte
// escaped, under it.
func TestMaxBundleBytesIsThePromptFrame(t *testing.T) {
	if verdictwire.MaxBundleBytes != platform.MaxPromptFrameBytes {
		t.Fatalf("verdictwire.MaxBundleBytes is %d, the prompt frame's bound %d", verdictwire.MaxBundleBytes, platform.MaxPromptFrameBytes)
	}
}

// TestArchDecisionFieldFitsAsStored: a decision a verdict may post fits the
// bundle as the verdict's write path stores it, whatever it holds.
func TestArchDecisionFieldFitsAsStored(t *testing.T) {
	posted := strings.Repeat("<", reviewpost.MaxArchDecisionFieldBytes)
	stored := reviewpost.SanitizeDigest(reviewpost.Digest{ArchDecisions: []reviewpost.ArchDecision{
		{Decision: posted, RejectedAlternative: strings.ReplaceAll(posted, "<", ">"), ConventionConformance: posted},
	}}).ArchDecisions[0]
	if len(stored.Decision) != reviewengine.MaxArchDecisionFieldBytes {
		t.Fatalf("a posted decision of %d bytes is stored on %d, the bundle's bound is %d", len(posted), len(stored.Decision), reviewengine.MaxArchDecisionFieldBytes)
	}
	b := lightBundle()
	b.ArchDecisions = []restdtos.ReviewEngineArchDecision{{
		PullRequest: 1, Decision: stored.Decision, RejectedAlternative: stored.RejectedAlternative, ConventionConformance: stored.ConventionConformance,
	}}
	checkBundle(t, b, "")
}

// TestMaxDiffBytesIsTheFetchCap: a diff the control plane fetched is within
// diff.text's bound, cut where the fetch cut it. The whole bundle's bound is
// TestMaxBundleBytesIsThePromptFrame's.
func TestMaxDiffBytesIsTheFetchCap(t *testing.T) {
	if reviewengine.MaxDiffBytes != githubapi.MaxPRDiffResponseBytes {
		t.Fatalf("reviewengine.MaxDiffBytes is %d, the fetch's cap %d", reviewengine.MaxDiffBytes, githubapi.MaxPRDiffResponseBytes)
	}
}

func TestServerFactsFromBundle(t *testing.T) {
	tests := []struct {
		name   string
		bundle restdtos.ReviewEngineBundle
		want   verdictwire.ServerFacts
	}{
		{name: "light", bundle: lightBundle(), want: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true, DefectClassList: 1}},
		{name: "deep", bundle: deepBundle(), want: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthDeep, SourceInstructed: true, DefectClassList: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := verdictwire.ServerFactsFromBundle(tt.bundle); got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestServerFactsFromBundle_ReadsAsThePromptWould: the facts the verdict
// endpoint reads off a turn's stored prompt are, for the same review, the
// ones taken from its bundle, on both paths and for the reminder.
func TestServerFactsFromBundle_ReadsAsThePromptWould(t *testing.T) {
	for _, b := range []restdtos.ReviewEngineBundle{lightBundle(), deepBundle()} {
		deep := b.Depth == restdtos.ReviewEngineBundleDepthDeep
		facts := verdictwire.ServerFactsFromBundle(b)
		for name, prompt := range map[string]string{
			"turn":     review.RenderTurnPrompt("review", review.PreFetchedContext{Diff: "+x", Title: "t", Body: "b", DeepPath: deep}),
			"reminder": review.RenderVerdictReminderPrompt(deep),
		} {
			if got := review.PromptDefectClassListVersion(prompt); facts.DefectClassList != got {
				t.Errorf("%s, %s: class list %d from the bundle, %d from the prompt", b.Depth, name, facts.DefectClassList, got)
			}
			if got := review.PromptInstructsFindingSource(prompt); facts.SourceInstructed != got {
				t.Errorf("%s, %s: sources instructed %t from the bundle, %t from the prompt", b.Depth, name, facts.SourceInstructed, got)
			}
		}
	}
}

// TestServerFactsFromBundle_EveryFactIsClassified: each field of
// ServerFacts is either set by ServerFactsFromBundle or left at zero for a
// stated reason, so a fact added to ServerFacts fails here until this
// function is looked at. A fact left at zero by omission would loosen the
// checks of every engine run with no test failing.
func TestServerFactsFromBundle_EveryFactIsClassified(t *testing.T) {
	leftAtZero := map[string]string{ // "" for a fact the function sets
		"ReviewDepth":      "",
		"SourceInstructed": "",
		"DefectClassList":  "",
		"SeverityRubric":   "changes no check; the ingest reads it from the engine digest's manifest",
	}
	facts := reflect.ValueOf(verdictwire.ServerFactsFromBundle(deepBundle()))
	seen := 0
	for f := range facts.Type().Fields() {
		why, ok := leftAtZero[f.Name]
		if !ok {
			t.Errorf("ServerFacts.%s is not classified: set it in ServerFactsFromBundle, or say here why an engine run leaves it at zero", f.Name)
			continue
		}
		seen++
		if zero := facts.FieldByIndex(f.Index).IsZero(); zero != (why != "") {
			t.Errorf("ServerFacts.%s: zero is %t, classified as %q", f.Name, zero, why)
		}
	}
	if seen != len(leftAtZero) {
		t.Errorf("%d facts classified, ServerFacts holds %d of them: drop the stale ones", len(leftAtZero), seen)
	}
}

const (
	// lightPasses agree with happyBody: the fact-check ran and removed
	// nothing.
	lightPasses = `[{"pass":"primary","status":"ran"},{"pass":"fact_check","status":"ran","inputFindings":0,"killed":0}]`
	// deepPasses agree with deepBody: the counter-review skipped on its
	// budget.
	deepPasses = `[{"pass":"primary","status":"ran"},{"pass":"fact_check","status":"ran","inputFindings":0,"killed":0},` +
		`{"pass":"counter_review","status":"skipped","reason":"budget"}]`
)

// deepBody is happyBody with the digest fields the deep path requires and
// a counter-review skipped.
var deepBody = strings.Replace(happyBody, `"factCheck": "done",`,
	`"counterReview": "skipped", "factCheck": "done",`, 1)

func init() {
	deepBody = strings.Replace(deepBody,
		`"adequacyExplanation": "The PR body accurately describes the retry helper this diff adds."`,
		`"adequacyExplanation": "The PR body accurately describes the retry helper this diff adds.",
			"stackRisks": "none", "unverifiedLimits": "none",
			"archDecisions": [{"decision": "a helper", "rejectedAlternative": "inline retries", "conventionConformance": "follows the package's style"}]`, 1)
}

func TestPreflightRunRecord(t *testing.T) {
	withSourcelessFinding := strings.Replace(happyBody, `"factCheck": "done",`,
		`"findings": [{"severity": "low", "filePath": "a.go", "description": "x"}], "factCheck": "done",`, 1)
	withFinding := func(fields string) []byte {
		return recordAround(lightPasses, []byte(strings.Replace(happyBody, `"factCheck": "done",`,
			`"findings": [{"filePath": "a.go", "description": "x", "source": "primary", `+fields+`}], "factCheck": "done",`, 1)))
	}
	// A blank summary: the schema's minLength passes it, ValidateVerdictInput does not.
	emptySummary := strings.Replace(happyBody, `"Looks good overall, one minor nit below."`, `"   "`, 1)
	tests := []struct {
		name   string
		bundle restdtos.ReviewEngineBundle
		body   []byte
		err    error // nil for a record the host may post
		status int   // RunRecordStatus's answer, for a refusal it maps
	}{
		{name: "light", bundle: lightBundle(), body: recordAround(lightPasses, []byte(happyBody))},
		{name: "deep", bundle: deepBundle(), body: recordAround(deepPasses, []byte(deepBody))},
		{name: "a body that does not decode", bundle: lightBundle(), body: []byte(`{"checkedOutCommit":`), err: verdictwire.ErrRunRecordMalformed, status: 400},
		{name: "a member named twice", bundle: lightBundle(), body: bytes.Replace(recordAround(lightPasses, []byte(happyBody)), []byte(`{"checkedOutCommit":`), []byte(`{"checkedOutCommit":"`+bundleOther+`","checkedOutCommit":`), 1), err: verdictwire.ErrRunRecordMalformed, status: 400},
		{name: "a member in another case", bundle: lightBundle(), body: bytes.Replace(recordAround(lightPasses, []byte(happyBody)), []byte(`{"checkedOutCommit":`), []byte(`{"CheckedOutCommit":"`+bundleOther+`","checkedOutCommit":`), 1), err: verdictwire.ErrRunRecordMalformed, status: 400},
		{name: "a record over its cap", bundle: lightBundle(), body: append(recordAround(lightPasses, []byte(happyBody)), bytes.Repeat([]byte(" "), verdictwire.MaxRunRecordBytes)...), err: verdictwire.ErrRunRecordMalformed, status: 400},
		{name: "another head", bundle: withHead(lightBundle(), bundleOther), body: recordAround(lightPasses, []byte(happyBody)), err: reviewengine.ErrRunRecordCommit, status: 409},
		{name: "a disagreement with the payload", bundle: lightBundle(), body: recordAround(strings.Replace(lightPasses, `"inputFindings":0,"killed":0`, `"inputFindings":1,"killed":1`, 1), []byte(happyBody)), err: reviewengine.ErrRunRecordInvalid, status: 400},
		{name: "a deep payload without the deep digest", bundle: deepBundle(), body: recordAround(deepPasses, []byte(strings.Replace(happyBody, `"factCheck": "done",`, `"counterReview": "skipped", "factCheck": "done",`, 1))), err: reviewpost.ErrEmptyDigestArchDecisions},
		{name: "an empty summary", bundle: lightBundle(), body: recordAround(lightPasses, []byte(emptySummary)), err: reviewpost.ErrEmptySummary},
		{name: "a finding with no source: the engine always asks for one", bundle: lightBundle(), body: recordAround(lightPasses, []byte(withSourcelessFinding)), err: reviewpost.ErrInvalidFindingSource},
		{name: "a medium finding with its class and scope", bundle: lightBundle(), body: withFinding(`"severity": "medium", "defectClass": "error_path", "repairScope": "local"`)},
		{name: "a low finding with no class", bundle: lightBundle(), body: withFinding(`"severity": "low"`)},
		{name: "a medium finding with no class: the engine always asks for one", bundle: lightBundle(), body: withFinding(`"severity": "medium", "repairScope": "local"`), err: reviewpost.ErrMissingDefectClass},
		{name: "a medium finding with no scope", bundle: lightBundle(), body: withFinding(`"severity": "medium", "defectClass": "error_path"`), err: reviewpost.ErrMissingRepairScope},
		{name: "a class outside the list", bundle: lightBundle(), body: withFinding(`"severity": "medium", "defectClass": "logic", "repairScope": "local"`), err: reviewpost.ErrInvalidDefectClass},
		{name: "the commit before the payload", bundle: withHead(lightBundle(), bundleOther), body: recordAround(lightPasses, []byte(emptySummary)), err: reviewengine.ErrRunRecordCommit, status: 409},
		{name: "the record before the payload", bundle: lightBundle(), body: recordAround(`[{"pass":"primary","status":"ran"}]`, []byte(emptySummary)), err: reviewengine.ErrRunRecordInvalid, status: 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := verdictwire.ValidateBundle(tt.bundle); err != nil {
				t.Fatalf("the fixture's bundle: %v", err)
			}
			err := verdictwire.PreflightRunRecord(tt.bundle, tt.body)
			if tt.err == nil {
				if err != nil {
					t.Fatalf("got %v, want the record passed", err)
				}
				return
			}
			if !errors.Is(err, tt.err) {
				t.Fatalf("got %v, want %v", err, tt.err)
			}
			if tt.status != 0 {
				if got := verdictwire.RunRecordStatus(err); got != tt.status {
					t.Fatalf("RunRecordStatus: got %d, want %d", got, tt.status)
				}
			}
		})
	}
}

// padTo lengthens b's repository name, a text no bound of its own holds,
// until b encodes to exactly n bytes.
func padTo(t *testing.T, b *restdtos.ReviewEngineBundle, n int) {
	t.Helper()
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > n {
		t.Fatalf("the bundle already encodes to %d bytes, past %d", len(encoded), n)
	}
	b.PullRequest.Repository += strings.Repeat("o", n-len(encoded))
	if encoded, _ = json.Marshal(b); len(encoded) != n {
		t.Fatalf("padded to %d bytes, want %d", len(encoded), n)
	}
}

func withHead(b restdtos.ReviewEngineBundle, head string) restdtos.ReviewEngineBundle {
	b.Head = head
	return b
}

// TestBundleErrors_NeverQuoteContent: a marker planted in each string a
// bundle carries, each then refused, never appears in the refusal: a free
// text made invalid UTF-8 or past its bound, any other string off its
// pattern or its enum. The walk of the generated type fails it on a string
// added to the bundle until that string is planted here.
func TestBundleErrors_NeverQuoteContent(t *testing.T) {
	const marker = "zq-marker-7f"
	type planted struct {
		path, field string
		set         func(b *restdtos.ReviewEngineBundle)
	}
	plants := []planted{
		{"Mode", "mode", func(b *restdtos.ReviewEngineBundle) { b.Mode = marker }},
		{"Depth", "depth", func(b *restdtos.ReviewEngineBundle) { b.Depth = marker }},
		{"Head", "head", func(b *restdtos.ReviewEngineBundle) { b.Head = marker }},
		{"Base.Sha", "base.sha", func(b *restdtos.ReviewEngineBundle) { b.Base.Sha = ptr(marker) }},
		{"Models.Primary.Model", "models.primary.model", func(b *restdtos.ReviewEngineBundle) { b.Models.Primary.Model = marker + "\n" }},
		{"Models.Primary.Model", "models.primary.model", func(b *restdtos.ReviewEngineBundle) { b.Models.Primary.Model = marker + text200 }},
		{"Models.CounterReviewer.Model", "models.counterReviewer.model", func(b *restdtos.ReviewEngineBundle) { b.Models.CounterReviewer.Model = marker + "\n" }},
		{"Models.CounterReviewer.Pin", "models", func(b *restdtos.ReviewEngineBundle) { b.Models.CounterReviewer.Pin = marker }},
		{"Request.Trigger", "request.trigger", func(b *restdtos.ReviewEngineBundle) { b.Request.Trigger = marker }},
		{"Stack.UltimateBaseSha", "stack.ultimateBaseSha", func(b *restdtos.ReviewEngineBundle) { b.Stack.UltimateBaseSha = ptr(marker) }},
		{"AlreadyAnswered.Id", "alreadyAnswered[0].id", func(b *restdtos.ReviewEngineBundle) { b.AlreadyAnswered[0].Id = marker }},
		{"AlreadyAnswered.Status", "alreadyAnswered", func(b *restdtos.ReviewEngineBundle) { b.AlreadyAnswered[0].Status = marker }},
		{"Conventions.DefaultBranch.Sha", "conventions.defaultBranch", func(b *restdtos.ReviewEngineBundle) { b.Conventions.DefaultBranch.Sha = marker }},
		{"Conventions.Files.BlobSha", "conventions.files", func(b *restdtos.ReviewEngineBundle) { b.Conventions.Files[0].BlobSha = marker }},
	}
	for _, text := range bundleTexts {
		plants = append(plants, planted{text.path, text.field, func(b *restdtos.ReviewEngineBundle) { text.set(b, marker+"\xff") }})
		if text.limit != 0 {
			plants = append(plants, planted{text.path, text.field, func(b *restdtos.ReviewEngineBundle) { text.set(b, marker+strings.Repeat("z", text.limit)) }})
		}
	}
	reached := map[string]bool{}
	for _, p := range plants {
		reached["ReviewEngineBundle."+p.path] = true
		field := p.field
		t.Run(p.path, func(t *testing.T) {
			b := fullBundle()
			p.set(&b)
			err := verdictwire.ValidateBundle(b)
			if !errors.Is(err, verdictwire.ErrBundleInvalid) || !strings.HasPrefix(err.Error(), "invalid review engine bundle: "+field+": ") {
				t.Fatalf("got %v, want ErrBundleInvalid naming %q", err, field)
			}
			if strings.Contains(strings.ToLower(err.Error()), marker) {
				t.Fatalf("the refusal quotes the bundle: %q", err)
			}
		})
	}
	paths := stringPaths("ReviewEngineBundle", reflect.TypeFor[restdtos.ReviewEngineBundle]())
	for _, path := range paths {
		if !reached[path] {
			t.Errorf("%s is a string of the bundle no marker is planted in", path)
		}
	}
	if len(reached) != len(paths) {
		t.Errorf("%d strings planted, the bundle's definitions hold %d", len(reached), len(paths))
	}
}

// stringPaths lists the path of every string a value of type typ holds,
// through structs, pointers and slices (a slice's entries share one path).
func stringPaths(prefix string, typ reflect.Type) []string {
	switch typ.Kind() {
	case reflect.String:
		return []string{prefix}
	case reflect.Pointer, reflect.Slice:
		return stringPaths(prefix, typ.Elem())
	case reflect.Struct:
		var out []string
		for f := range typ.Fields() {
			out = append(out, stringPaths(prefix+"."+f.Name, f.Type)...)
		}
		return out
	default:
		return nil
	}
}

// TestBundleBoundsMatchTheContract: each bound reviewengine holds a bundle
// to is the one the contract's description states, so an engine built on
// the contract and the platform's check never disagree.
func TestBundleBoundsMatchTheContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "rest", "v1", "dtos.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs map[string]struct {
			Description string `json:"description"`
			Properties  map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	size := func(n int) string {
		switch {
		case n >= 1<<20 && n%(1<<20) == 0:
			return fmt.Sprintf("%d MiB", n>>20)
		case n >= 1<<10 && n%(1<<10) == 0:
			return fmt.Sprintf("%d KiB", n>>10)
		default:
			return fmt.Sprintf("%d bytes", n)
		}
	}
	entries := func(n int) string { return fmt.Sprintf("%d entries", n) }
	tests := []struct {
		def, prop string // prop "" for the definition's own description
		want      string
	}{
		{"ReviewEngineBundle", "", size(verdictwire.MaxBundleBytes)},
		{"ReviewEngineBase", "ref", size(reviewengine.MaxRefBytes)},
		{"ReviewEngineBranch", "ref", size(reviewengine.MaxRefBytes)},
		{"ReviewEngineStack", "ultimateBaseRef", size(reviewengine.MaxRefBytes)},
		{"ReviewEngineModel", "model", size(reviewengine.MaxModelBytes)},
		{"ReviewEngineModel", "effort", size(reviewengine.MaxModelBytes)},
		{"ReviewEngineCounterReviewer", "model", size(reviewengine.MaxModelBytes)},
		{"ReviewEnginePullRequest", "title", size(reviewengine.MaxTitleBytes)},
		{"ReviewEnginePullRequest", "body", size(reviewengine.MaxPullRequestBodyBytes)},
		{"ReviewEngineInvocation", "text", size(reviewengine.MaxRequestTextBytes)},
		{"ReviewEngineDiff", "text", size(reviewengine.MaxDiffBytes)},
		{"ReviewEngineBundle", "alreadyAnswered", entries(reviewengine.MaxAnsweredFindings)},
		{"ReviewEngineAnsweredFinding", "filePath", size(reviewengine.MaxAnsweredPathBytes)},
		{"ReviewEngineAnsweredFinding", "description", size(reviewengine.MaxAnsweredTextBytes)},
		{"ReviewEngineAnsweredFinding", "rebuttal", size(reviewengine.MaxAnsweredTextBytes)},
		{"ReviewEngineBundle", "falsePositivePatterns", entries(reviewengine.MaxFalsePositivePatterns)},
		{"ReviewEngineFalsePositivePattern", "reason", size(reviewengine.MaxFalsePositiveReasonBytes)},
		{"ReviewEngineBundle", "archDecisions", entries(reviewengine.MaxArchDecisions)},
		{"ReviewEngineArchDecision", "decision", size(reviewengine.MaxArchDecisionFieldBytes)},
		{"ReviewEngineArchDecision", "rejectedAlternative", size(reviewengine.MaxArchDecisionFieldBytes)},
		{"ReviewEngineArchDecision", "conventionConformance", size(reviewengine.MaxArchDecisionFieldBytes)},
		{"ReviewEngineConventionsFile", "content", size(reviewengine.MaxConventionsFileBytes)},
		{"ReviewRunPass", "model", size(reviewengine.MaxModelBytes)},
	}
	for _, tt := range tests {
		def, ok := schema.Defs[tt.def]
		if !ok {
			t.Fatalf("the contract has no %s", tt.def)
		}
		desc := def.Description
		if tt.prop != "" {
			desc = def.Properties[tt.prop].Description
		}
		if !strings.Contains(desc, "ounded at "+tt.want) && !strings.Contains(desc, "past "+tt.want) && !strings.Contains(desc, "at most "+tt.want) {
			t.Errorf("%s.%s: the contract says %q, reviewengine bounds it at %s", tt.def, tt.prop, desc, tt.want)
		}
	}
}
