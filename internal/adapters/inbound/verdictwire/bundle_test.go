package verdictwire_test

import (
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
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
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
	text128    = strings.Repeat("m", 128)
	text1K     = strings.Repeat("t", 1024)
	text2000   = strings.Repeat("a", 2000)
	text4K     = strings.Repeat("d", 4096)
	text64K    = strings.Repeat("c", 64<<10)
	text256K   = strings.Repeat("b", 256<<10)
	diff4M     = strings.Repeat("x", 4<<20)
	diffEscape = strings.Repeat("<", 4<<20) // within its bound, six bytes each once encoded
)

// boundBundle is a deep bundle with every text at its bound and every list
// full, all at once: the bounds fit the total together.
func boundBundle() restdtos.ReviewEngineBundle {
	b := deepBundle()
	b.Base.Ref = ref255
	b.Models.Primary = restdtos.ReviewEngineModel{Model: text128, Effort: &text128}
	b.Models.CounterReviewer.Model = text128
	b.PullRequest.Title = text1K
	b.PullRequest.Body = text256K
	b.Request.Text = text256K
	b.Diff = &restdtos.ReviewEngineBundleDiff{Text: diff4M, Truncated: true}
	b.Stack = &restdtos.ReviewEngineBundleStack{Position: 1, Size: 2, UltimateBaseRef: ref255}
	b.AlreadyAnswered = make([]restdtos.ReviewEngineAnsweredFinding, 200)
	for i := range b.AlreadyAnswered {
		b.AlreadyAnswered[i] = restdtos.ReviewEngineAnsweredFinding{
			Id: answeredID, Kind: "general", FilePath: text1K, Description: text4K,
			Status: restdtos.ReviewEngineAnsweredFindingStatusRebutted, Rebuttal: &text4K,
		}
	}
	b.FalsePositivePatterns = make([]restdtos.ReviewEngineFalsePositivePattern, 100)
	for i := range b.FalsePositivePatterns {
		b.FalsePositivePatterns[i] = restdtos.ReviewEngineFalsePositivePattern{Reason: text4K}
	}
	b.ArchDecisions = make([]restdtos.ReviewEngineArchDecision, 12)
	for i := range b.ArchDecisions {
		b.ArchDecisions[i] = restdtos.ReviewEngineArchDecision{PullRequest: i + 1, Decision: text2000, RejectedAlternative: text2000, ConventionConformance: text2000}
	}
	b.Conventions.DefaultBranch.Ref = ref255
	b.Conventions.Files = []restdtos.ReviewEngineConventionsFile{
		{Path: "AGENTS.md", BlobSha: recHead, Content: text64K, Truncated: true},
		{Path: "CLAUDE.md", BlobSha: recHead, Content: text64K},
	}
	return b
}

func TestValidateBundle(t *testing.T) {
	tests := []struct {
		name   string
		base   func() restdtos.ReviewEngineBundle // boundBundle when nil
		mutate func(t *testing.T, b *restdtos.ReviewEngineBundle)
		field  string // "" for a bundle an engine runs on
	}{
		{name: "the smallest light bundle", base: lightBundle},
		{name: "the smallest deep bundle", base: deepBundle},
		{name: "every bound at once"},

		{name: "a mode this engine does not run", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Mode = "narrowed" }, field: "mode"},
		{name: "no mode", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Mode = "" }, field: "mode"},
		{name: "no depth", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Depth = "" }, field: "depth"},
		{name: "a depth neither light nor deep", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Depth = "medium" }, field: "depth"},
		{name: "a 39-character head", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Head = recHead[:39] }, field: "head"},
		{name: "a head in upper case", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Head = strings.ToUpper(recHead) }, field: "head"},

		{name: "base.ref past 255 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Base.Ref += "r" }, field: "base.ref: over 255 bytes"},
		{name: "the primary model past 128 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Models.Primary.Model += "m" }, field: "models.primary.model: over 128 bytes"},
		{name: "the primary effort past 128 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) {
			e := text128 + "e"
			b.Models.Primary.Effort = &e
		}, field: "models.primary.effort: over 128 bytes"},
		{name: "the counter-reviewer's model past 128 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Models.CounterReviewer.Model += "m" }, field: "models.counterReviewer.model: over 128 bytes"},
		{name: "the title past 1 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.PullRequest.Title += "t" }, field: "pullRequest.title: over 1024 bytes"},
		{name: "the body past 256 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.PullRequest.Body += "b" }, field: "pullRequest.body: over 262144 bytes"},
		{name: "the request past 256 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Request.Text += "q" }, field: "request.text: over 262144 bytes"},
		{name: "the diff past 4 MiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Diff.Text += "x" }, field: "diff.text: over 4194304 bytes"},
		{name: "the stack's base past 255 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Stack.UltimateBaseRef += "r" }, field: "stack.ultimateBaseRef: over 255 bytes"},
		{name: "the default branch past 255 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Conventions.DefaultBranch.Ref += "r" }, field: "conventions.defaultBranch.ref: over 255 bytes"},

		{name: "201 answered findings", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) {
			b.AlreadyAnswered = append(b.AlreadyAnswered, b.AlreadyAnswered[0])
		}, field: "alreadyAnswered: over 200 entries"},
		{name: "the last answered finding's path past 1 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.AlreadyAnswered[199].FilePath += "p" }, field: "alreadyAnswered[199].filePath: over 1024 bytes"},
		{name: "an answered description past 4 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.AlreadyAnswered[199].Description += "d" }, field: "alreadyAnswered[199].description: over 4096 bytes"},
		{name: "a rebuttal past 4 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) {
			r := text4K + "r"
			b.AlreadyAnswered[199].Rebuttal = &r
		}, field: "alreadyAnswered[199].rebuttal: over 4096 bytes"},
		{name: "an 11-character id", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.AlreadyAnswered[3].Id = answeredID[:11] }, field: "alreadyAnswered[3].id"},
		{name: "a 13-character id", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.AlreadyAnswered[3].Id = answeredID + "c" }, field: "alreadyAnswered[3].id"},
		{name: "an id in upper case", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.AlreadyAnswered[3].Id = "0123456789AB" }, field: "alreadyAnswered[3].id"},
		{name: "101 false-positive patterns", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) {
			b.FalsePositivePatterns = append(b.FalsePositivePatterns, b.FalsePositivePatterns[0])
		}, field: "falsePositivePatterns: over 100 entries"},
		{name: "the last pattern's reason past 4 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.FalsePositivePatterns[99].Reason += "r" }, field: "falsePositivePatterns[99].reason: over 4096 bytes"},
		{name: "13 architecture decisions", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) {
			b.ArchDecisions = append(b.ArchDecisions, b.ArchDecisions[0])
		}, field: "archDecisions: over 12 entries"},
		{name: "a decision past 2000 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.ArchDecisions[11].Decision += "a" }, field: "archDecisions[11].decision: over 2000 bytes"},
		{name: "a rejected alternative past 2000 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.ArchDecisions[11].RejectedAlternative += "a" }, field: "archDecisions[11].rejectedAlternative: over 2000 bytes"},
		{name: "a convention conformance past 2000 bytes", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.ArchDecisions[11].ConventionConformance += "a" }, field: "archDecisions[11].conventionConformance: over 2000 bytes"},
		{name: "three conventions files", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) {
			b.Conventions.Files = append(b.Conventions.Files, b.Conventions.Files[0])
		}, field: "conventions.files: over 2 entries"},
		{name: "a conventions file past 64 KiB", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Conventions.Files[1].Content += "c" }, field: "conventions.files[1].content: over 65536 bytes"},

		{name: "every field within its bound, the whole past 8 MiB once encoded", mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Diff.Text = diffEscape }, field: "the bundle encodes past 8388608 bytes"},
		{name: "a text with no bound of its own, the whole at exactly 8 MiB", mutate: func(t *testing.T, b *restdtos.ReviewEngineBundle) { padTo(t, b, 8<<20) }},
		{name: "a text with no bound of its own, the whole one byte past 8 MiB", mutate: func(t *testing.T, b *restdtos.ReviewEngineBundle) { padTo(t, b, 8<<20+1) }, field: "the bundle encodes past 8388608 bytes"},
		{name: "a bundle that does not encode", base: lightBundle, mutate: func(_ *testing.T, b *restdtos.ReviewEngineBundle) { b.Budget.OptionalPassUsd = math.NaN() }, field: "does not encode as JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := tt.base
			if base == nil {
				base = boundBundle
			}
			b := base()
			if tt.mutate != nil {
				tt.mutate(t, &b)
			}
			err := verdictwire.ValidateBundle(b)
			if tt.field == "" {
				if err != nil {
					t.Fatalf("got %v, want the bundle run", err)
				}
				return
			}
			if !errors.Is(err, verdictwire.ErrBundleInvalid) || !strings.Contains(err.Error(), tt.field) {
				t.Fatalf("got %v, want ErrBundleInvalid naming %q", err, tt.field)
			}
		})
	}
}

// TestMaxDiffBytesIsTheFetchCap: a diff the control plane fetched always
// fits the bundle, cut where the fetch cut it, never cut again.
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
		{name: "light", bundle: lightBundle(), want: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true}},
		{name: "deep", bundle: deepBundle(), want: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthDeep, SourceInstructed: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := verdictwire.ServerFactsFromBundle(tt.bundle); got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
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
		{name: "another head", bundle: withHead(lightBundle(), bundleOther), body: recordAround(lightPasses, []byte(happyBody)), err: reviewengine.ErrRunRecordCommit, status: 409},
		{name: "a disagreement with the payload", bundle: lightBundle(), body: recordAround(strings.Replace(lightPasses, `"inputFindings":0,"killed":0`, `"inputFindings":1,"killed":1`, 1), []byte(happyBody)), err: reviewengine.ErrRunRecordInvalid, status: 400},
		{name: "a deep payload without the deep digest", bundle: deepBundle(), body: recordAround(deepPasses, []byte(strings.Replace(happyBody, `"factCheck": "done",`, `"counterReview": "skipped", "factCheck": "done",`, 1))), err: reviewpost.ErrEmptyDigestArchDecisions},
		{name: "an empty summary", bundle: lightBundle(), body: recordAround(lightPasses, []byte(emptySummary)), err: reviewpost.ErrEmptySummary},
		{name: "a finding with no source: the engine always asks for one", bundle: lightBundle(), body: recordAround(lightPasses, []byte(withSourcelessFinding)), err: reviewpost.ErrInvalidFindingSource},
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

// TestBundleErrors_NeverQuoteContent: a marker planted in each text a
// bundle carries, each refused, never appears in the refusal.
func TestBundleErrors_NeverQuoteContent(t *testing.T) {
	const marker = "zq-marker-7f"
	past := func(n int) string { return marker + strings.Repeat("z", n) }
	plant := map[string]func(b *restdtos.ReviewEngineBundle){
		"mode":                         func(b *restdtos.ReviewEngineBundle) { b.Mode = marker },
		"depth":                        func(b *restdtos.ReviewEngineBundle) { b.Depth = marker },
		"head":                         func(b *restdtos.ReviewEngineBundle) { b.Head = marker },
		"base.ref":                     func(b *restdtos.ReviewEngineBundle) { b.Base.Ref = past(255) },
		"models.primary.model":         func(b *restdtos.ReviewEngineBundle) { b.Models.Primary.Model = past(128) },
		"models.primary.effort":        func(b *restdtos.ReviewEngineBundle) { e := past(128); b.Models.Primary.Effort = &e },
		"models.counterReviewer.model": func(b *restdtos.ReviewEngineBundle) { b.Models.CounterReviewer.Model = past(128) },
		"pullRequest.title":            func(b *restdtos.ReviewEngineBundle) { b.PullRequest.Title = past(1 << 10) },
		"pullRequest.body":             func(b *restdtos.ReviewEngineBundle) { b.PullRequest.Body = past(256 << 10) },
		"request.text":                 func(b *restdtos.ReviewEngineBundle) { b.Request.Text = past(256 << 10) },
		"diff.text":                    func(b *restdtos.ReviewEngineBundle) { b.Diff = &restdtos.ReviewEngineBundleDiff{Text: past(4 << 20)} },
		"stack.ultimateBaseRef": func(b *restdtos.ReviewEngineBundle) {
			b.Stack = &restdtos.ReviewEngineBundleStack{Position: 1, Size: 1, UltimateBaseRef: past(255)}
		},
		"conventions.defaultBranch.ref": func(b *restdtos.ReviewEngineBundle) { b.Conventions.DefaultBranch.Ref = past(255) },
		"alreadyAnswered[0].id": func(b *restdtos.ReviewEngineBundle) {
			b.AlreadyAnswered = []restdtos.ReviewEngineAnsweredFinding{{Id: marker, Kind: "general", Status: "open"}}
		},
		"alreadyAnswered[0].filePath": func(b *restdtos.ReviewEngineBundle) {
			b.AlreadyAnswered = []restdtos.ReviewEngineAnsweredFinding{{Id: answeredID, Kind: "general", FilePath: past(1 << 10), Status: "open"}}
		},
		"alreadyAnswered[0].description": func(b *restdtos.ReviewEngineBundle) {
			b.AlreadyAnswered = []restdtos.ReviewEngineAnsweredFinding{{Id: answeredID, Kind: "general", Description: past(4 << 10), Status: "open"}}
		},
		"alreadyAnswered[0].rebuttal": func(b *restdtos.ReviewEngineBundle) {
			r := past(4 << 10)
			b.AlreadyAnswered = []restdtos.ReviewEngineAnsweredFinding{{Id: answeredID, Kind: "general", Status: "rebutted", Rebuttal: &r}}
		},
		"falsePositivePatterns[0].reason": func(b *restdtos.ReviewEngineBundle) {
			b.FalsePositivePatterns = []restdtos.ReviewEngineFalsePositivePattern{{Reason: past(4 << 10)}}
		},
		"archDecisions[0].decision": func(b *restdtos.ReviewEngineBundle) {
			b.ArchDecisions = []restdtos.ReviewEngineArchDecision{{PullRequest: 1, Decision: past(2000)}}
		},
		"archDecisions[0].rejectedAlternative": func(b *restdtos.ReviewEngineBundle) {
			b.ArchDecisions = []restdtos.ReviewEngineArchDecision{{PullRequest: 1, RejectedAlternative: past(2000)}}
		},
		"archDecisions[0].conventionConformance": func(b *restdtos.ReviewEngineBundle) {
			b.ArchDecisions = []restdtos.ReviewEngineArchDecision{{PullRequest: 1, ConventionConformance: past(2000)}}
		},
		"conventions.files[0].content": func(b *restdtos.ReviewEngineBundle) {
			b.Conventions.Files = []restdtos.ReviewEngineConventionsFile{{Path: "AGENTS.md", BlobSha: recHead, Content: past(64 << 10)}}
		},
	}
	for field, mutate := range plant {
		t.Run(field, func(t *testing.T) {
			b := deepBundle()
			mutate(&b)
			err := verdictwire.ValidateBundle(b)
			if !errors.Is(err, verdictwire.ErrBundleInvalid) || !strings.Contains(err.Error(), field) {
				t.Fatalf("got %v, want ErrBundleInvalid naming %q", err, field)
			}
			if strings.Contains(strings.ToLower(err.Error()), marker) {
				t.Fatalf("the refusal quotes the bundle: %q", err)
			}
		})
	}
	if len(plant) != countBundleTexts(t) {
		t.Fatalf("%d texts planted, the bundle's definitions hold %d strings: plant every one", len(plant), countBundleTexts(t))
	}
}

// countBundleTexts counts the strings a bundle's definitions hold that the
// marker test plants, by walking the generated type: a text added to the
// bundle fails TestBundleErrors_NeverQuoteContent until it is planted. The
// texts no bound or pattern of ValidateBundle reads (an answered finding's
// kind, a conventions file's path and blob id, the repository's name, a
// counter-reviewer's pin, the shas and the enums the generated decoder
// checks) are left out by name.
func countBundleTexts(t *testing.T) int {
	t.Helper()
	unread := map[string]bool{
		"ReviewEngineBundle.Base.Sha": true, "ReviewEngineBundle.Models.CounterReviewer.Pin": true,
		"ReviewEngineBundle.PullRequest.Repository": true, "ReviewEngineBundle.Request.Trigger": true,
		"ReviewEngineBundle.Stack.UltimateBaseSha": true, "ReviewEngineBundle.AlreadyAnswered.Kind": true,
		"ReviewEngineBundle.AlreadyAnswered.Status": true, "ReviewEngineBundle.Conventions.DefaultBranch.Sha": true,
		"ReviewEngineBundle.Conventions.Files.Path": true, "ReviewEngineBundle.Conventions.Files.BlobSha": true,
	}
	n := 0
	for _, path := range stringPaths("ReviewEngineBundle", reflect.TypeFor[restdtos.ReviewEngineBundle]()) {
		if !unread[path] {
			n++
		}
	}
	return n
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
		{"ReviewEngineBundle", "", size(reviewengine.MaxBundleBytes)},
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
		{"ReviewEngineConventionsFile", "content", size(reviewengine.MaxConventionsFileBytes)},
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
		if !strings.Contains(desc, "ounded at "+tt.want) && !strings.Contains(desc, "past "+tt.want) {
			t.Errorf("%s.%s: the contract says %q, reviewengine bounds it at %s", tt.def, tt.prop, desc, tt.want)
		}
	}
}
