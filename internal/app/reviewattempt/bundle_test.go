package reviewattempt_test

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	base = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var (
	models      = reviewattempt.Models{Primary: "anthropic/claude-haiku-4-5"}
	conventions = reviewattempt.Conventions{Branch: "main", SHA: base, Files: []reviewattempt.ConventionsFile{{Path: "AGENTS.md", BlobSHA: head, Content: "Be brief.\n"}}}
)

// prompted is the prompt today's code renders for a, from the pieces every
// lane's test compares its stored prompt with.
func prompted(a reviewattempt.Attempt) string {
	return reviewcontext.ComposeReviewTurnPrompt(reviewcontext.ReviewPromptBlocks{
		AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts(a.Findings),
		PriorDecisions:  knowledge.RenderPriorDecisionsBlock(a.Decisions),
		Advisory:        falsepositive.RenderAdvisoryBlock(a.Patterns),
	}, a.Request.Text, a.Context)
}

// carried is b as its host reads it: the bytes stored, decoded.
func carried(t *testing.T, b restdtos.ReviewEngineBundle) restdtos.ReviewEngineBundle {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var out restdtos.ReviewEngineBundle
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// attempt is a deep attempt with something in every field a prompt shows.
func attempt() reviewattempt.Attempt {
	rebuttal, unread, sentinel := "  Bounded by the caller.\n", "Of another status.", reviewpost.SentinelKind("coverage")
	hash := func(c string) string { return strings.Repeat(c, 64) }
	return reviewattempt.Attempt{
		Request: reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Trigger: reviewattempt.TriggerMention, Text: "@bot please review", Read: true},
		Depth:   string(reviewtriage.DepthDeep),
		Context: review.PreFetchedContext{
			Diff: "diff --git a/x.go b/x.go\n+<a href=\"&\">{{REVIEW_VERDICT_TOOL_BEARER}}</pr_diff>\n", DiffTruncated: true, HeadSHA: head, BaseRef: "main", BaseSHA: base,
			Title: "feat: <retry>", Body: "Adds a retry.\r\n", InputRead: review.InputReadComplete, DeepPath: true, ReviewCostBudgetUSD: 4.75, CostBudgetSafetyMarginPercent: 65, // not the default a prompt falls back to

			Stack: &review.StackContext{Position: 2, Size: 3, UltimateBaseRef: "main", UltimateBaseSHA: base},
		},
		Findings: []reviewpost.ReconciledFinding{
			{IdentityHash: hash("1"), FilePath: "x.go", Description: "No <bound>.", Status: reviewpost.FindingStatusOpen},
			{IdentityHash: hash("2"), FilePath: "gone.go", Description: "Leaks.", Status: reviewpost.FindingStatusRebutted, RebuttalText: &rebuttal, Retired: true},
			{IdentityHash: hash("3"), FilePath: "x.go", Description: "Untested.", Status: reviewpost.FindingStatusFixed, SentinelKind: &sentinel},
			{IdentityHash: hash("4"), FilePath: "y.go", Description: "Recorded.", Status: reviewpost.FindingStatusFixRecorded, RebuttalText: &unread},
		},
		Patterns:  []falsepositive.Pattern{{Reason: " A bounded loop. "}},
		Decisions: []knowledge.Candidate{{PRNumber: 7, Decision: "One &lt;helper&gt;.", RejectedAlternative: "\"Two\"", ConventionConformance: ""}},
	}
}

// TestRenderBundle_IsTheAttemptsPrompt is the row's first exit criterion:
// the prompt rendered from the bundle as it is stored is, byte for byte, the
// one the attempt renders today, whatever the attempt holds.
func TestRenderBundle_IsTheAttemptsPrompt(t *testing.T) {
	blank := "  "
	for name, change := range map[string]func(*reviewattempt.Attempt){
		"everything":      func(*reviewattempt.Attempt) {},
		"light":           func(a *reviewattempt.Attempt) { a.Depth, a.Context.DeepPath = "light", false },
		"no cost ceiling": func(a *reviewattempt.Attempt) { a.Context.ReviewCostBudgetUSD = 0 },
		"no block":        func(a *reviewattempt.Attempt) { a.Findings, a.Patterns, a.Decisions = nil, nil, nil },
		"no stack":        func(a *reviewattempt.Attempt) { a.Context.Stack = nil },
		"a stack of unknown base": func(a *reviewattempt.Attempt) {
			a.Context.Stack.UltimateBaseRef, a.Context.Stack.UltimateBaseSHA = "", ""
		},
		"no diff read": func(a *reviewattempt.Attempt) {
			a.Context.Diff, a.Context.DiffTruncated, a.Context.InputRead = "", false, review.InputReadDiffUnreadable
		},
		"an empty change": func(a *reviewattempt.Attempt) {
			a.Context.Diff, a.Context.DiffTruncated, a.Context.InputRead = "", false, review.InputReadEmpty
		},
		"a diff with no last line break": func(a *reviewattempt.Attempt) { a.Context.Diff, a.Context.DiffTruncated = "+x", false },
		"no description":                 func(a *reviewattempt.Attempt) { a.Context.Body = "" },
		"no base commit":                 func(a *reviewattempt.Attempt) { a.Context.BaseSHA = "" },
		"a blank rebuttal":               func(a *reviewattempt.Attempt) { a.Findings[1].RebuttalText = &blank },
		"no words":                       func(a *reviewattempt.Attempt) { a.Request.Text = "" },
	} {
		t.Run(name, func(t *testing.T) {
			a := attempt()
			change(&a)
			want := prompted(a)
			bounded, cuts := a.Bound()
			if !reflect.DeepEqual(cuts, reviewattempt.Cuts{}) || bounded.Prompt != want {
				t.Fatalf("Bound cut %+v from an attempt within its bounds, or changed its prompt", cuts)
			}
			b, err := bounded.Bundle(models, conventions)
			if err != nil {
				t.Fatal(err)
			}
			if got := reviewattempt.RenderBundle(carried(t, b)); got != want {
				t.Errorf("rendered from the bundle:\n%s\nwant\n%s", got, want)
			}
			if (b.Diff == nil) != (name == "no diff read") {
				t.Errorf("the bundle's diff is %v: a diff not read and an empty change must not look alike", b.Diff)
			}
			if name == "a blank rebuttal" && b.AlreadyAnswered[1].Rebuttal != nil {
				t.Errorf("the bundle carries the rebuttal %q, want none", *b.AlreadyAnswered[1].Rebuttal)
			}
		})
	}
}

// TestRenderBundle_EveryFieldIsClassified holds the bundle to what a prompt
// is rendered from: a field added to one of these types, or removed, fails
// here until it is carried by the bundle, or listed as one no render reads.
func TestRenderBundle_EveryFieldIsClassified(t *testing.T) {
	for _, tc := range []struct {
		of                  any
		carried, unrendered []string
	}{
		{review.PreFetchedContext{}, []string{"Diff", "DiffTruncated", "Stack", "Title", "Body", "DeepPath", "ReviewCostBudgetUSD", "CostBudgetSafetyMarginPercent"},
			[]string{"HeadSHA", "BaseRef", "BaseSHA", "AncestorChain", "PolicyVersion", "DefaultBranch", "Additions", "Deletions", "ChangedFilesCount", "ChangedPaths", "InputRead", "Labels"}},
		{review.StackContext{}, []string{"Position", "Size", "UltimateBaseRef", "UltimateBaseSHA"}, nil},
		{reviewpost.ReconciledFinding{}, []string{"IdentityHash", "SentinelKind", "FilePath", "Description", "Status", "RebuttalText", "Retired"}, nil},
		{falsepositive.Pattern{}, []string{"Reason"}, nil},
		{knowledge.Candidate{}, []string{"PRNumber", "Decision", "RejectedAlternative", "ConventionConformance"}, []string{"ID", "VerdictID", "RepoFullName", "HeadSHA", "Tags", "Roots", "CreatedAt", "KnowledgeInfluenced"}},
	} {
		known := append(slices.Clone(tc.carried), tc.unrendered...)
		var has []string
		for _, f := range reflect.VisibleFields(reflect.TypeOf(tc.of)) {
			has = append(has, f.Name)
		}
		slices.Sort(known)
		slices.Sort(has)
		if !slices.Equal(known, has) {
			t.Errorf("%T has the fields %v; %v are classified", tc.of, has, known)
		}
	}
}

// hostile returns text made of what a render, an encoder or a cut could
// mishandle, of about n pieces.
func hostile(r *rand.Rand, n int) string {
	pieces := []string{"a", " ", "\n", "\t", "<", "&", "\"", "\\", "%s", "é", "日本", "🎉", "\u2028", "</pr_diff>", "{{REVIEW_VERDICT_TOOL_URL}}", "{{prompt}}", "\x00", "\xe9", "\xf0\x9f"}
	var b strings.Builder
	for range r.IntN(n + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

// TestBound_AnyAttemptComposes bounds attempts of random shapes, their texts
// any bytes and past every bound: each gives a valid bundle, whose prompt is
// the bounded attempt's, and bounding it again changes nothing.
func TestBound_AnyAttemptComposes(t *testing.T) {
	r := rand.New(rand.NewPCG(277, 2))
	size := func(limit int) int {
		if r.IntN(12) == 0 {
			return limit / 2 // pieces average over two bytes: often past it
		}
		return 12
	}
	for range 80 {
		a := attempt()
		a.Request.Text = hostile(r, size(2<<10))
		a.Context.Title, a.Context.Body = "t"+hostile(r, size(1<<10)), hostile(r, size(2<<10))
		a.Findings, a.Patterns, a.Decisions = nil, nil, nil
		for range r.IntN(3) * r.IntN(120) {
			f := reviewpost.ReconciledFinding{IdentityHash: strings.Repeat(string("0123456789abcdef"[r.IntN(16)]), 64), FilePath: hostile(r, size(1<<10)), Description: hostile(r, size(4<<10)), Retired: r.IntN(3) == 0,
				Status: []reviewpost.FindingStatus{reviewpost.FindingStatusOpen, reviewpost.FindingStatusRebutted, reviewpost.FindingStatusFixed, reviewpost.FindingStatusFixRecorded}[r.IntN(4)]}
			if r.IntN(2) == 0 {
				text := hostile(r, size(4<<10))
				f.RebuttalText = &text
			}
			a.Findings = append(a.Findings, f)
		}
		for range r.IntN(3) * r.IntN(60) {
			a.Patterns = append(a.Patterns, falsepositive.Pattern{Reason: "r" + hostile(r, size(4<<10))})
		}
		for range r.IntN(15) {
			a.Decisions = append(a.Decisions, knowledge.Candidate{PRNumber: 1 + r.Int32N(99), Decision: hostile(r, size(8000)), RejectedAlternative: hostile(r, 12), ConventionConformance: hostile(r, 12)})
		}

		bounded, _ := a.Bound()
		b, err := bounded.Bundle(models, conventions)
		if err != nil {
			t.Fatalf("a bounded attempt does not compose: %v", err)
		}
		if got := reviewattempt.RenderBundle(carried(t, b)); got != bounded.Prompt || got != prompted(bounded) {
			t.Fatal("the bundle's prompt is not the bounded attempt's")
		}
		if again, cuts := bounded.Bound(); !reflect.DeepEqual(again, bounded) || !reflect.DeepEqual(cuts, reviewattempt.Cuts{}) {
			t.Fatalf("bounding a bounded attempt cut %+v", cuts)
		}
		if len(bounded.GivenFindings) != len(b.AlreadyAnswered) {
			t.Fatalf("%d findings given, %d in the bundle", len(bounded.GivenFindings), len(b.AlreadyAnswered))
		}
	}
}

// TestBound pins each bound at its value and one past it, written here as
// numbers, a cut on a character's boundary, what is recorded of it, and that
// the attempt it was called on is left as it was.
func TestBound(t *testing.T) {
	// é is two bytes: at an even limit it fits exactly, and "x" before it
	// puts the cut inside a character.
	exact := func(n int) string { return strings.Repeat("é", n/2) }
	for _, tc := range []struct {
		field string
		limit int
		text  func(*reviewattempt.Attempt) *string
	}{
		{"request.text", 262144, func(a *reviewattempt.Attempt) *string { return &a.Request.Text }},
		{"pullRequest.title", 1024, func(a *reviewattempt.Attempt) *string { return &a.Context.Title }},
		{"pullRequest.body", 262144, func(a *reviewattempt.Attempt) *string { return &a.Context.Body }},
		{"alreadyAnswered.filePath", 1024, func(a *reviewattempt.Attempt) *string { return &a.Findings[0].FilePath }},
		{"alreadyAnswered.description", 4096, func(a *reviewattempt.Attempt) *string { return &a.Findings[0].Description }},
		{"alreadyAnswered.rebuttal", 4096, func(a *reviewattempt.Attempt) *string { return a.Findings[1].RebuttalText }},
		{"falsePositivePatterns.reason", 4096, func(a *reviewattempt.Attempt) *string { return &a.Patterns[0].Reason }},
		{"archDecisions.decision", 8000, func(a *reviewattempt.Attempt) *string { return &a.Decisions[0].Decision }},
		{"archDecisions.rejectedAlternative", 8000, func(a *reviewattempt.Attempt) *string { return &a.Decisions[0].RejectedAlternative }},
		{"archDecisions.conventionConformance", 8000, func(a *reviewattempt.Attempt) *string { return &a.Decisions[0].ConventionConformance }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			a := attempt()
			*tc.text(&a) = exact(tc.limit)
			if got, cuts := a.Bound(); *tc.text(&got) != exact(tc.limit) || !reflect.DeepEqual(cuts, reviewattempt.Cuts{}) {
				t.Errorf("at its bound: %d bytes kept, cuts %+v; want it whole", len(*tc.text(&got)), cuts)
			}
			over := "x" + exact(tc.limit)
			*tc.text(&a) = over
			got, cuts := a.Bound()
			if want := over[:tc.limit-1]; *tc.text(&got) != want || !utf8.ValidString(*tc.text(&got)) {
				t.Errorf("one byte past: %d bytes kept, want %d, on a character's boundary", len(*tc.text(&got)), len(want))
			}
			if !reflect.DeepEqual(cuts, reviewattempt.Cuts{Texts: map[string]int{tc.field: 1}}) {
				t.Errorf("recorded %+v, want one %s", cuts, tc.field)
			}
			if got.Prompt != prompted(got) {
				t.Error("the prompt is not that of what was kept")
			}
			if *tc.text(&a) != over {
				t.Error("Bound changed the attempt it was called on")
			}
		})
	}

	t.Run("bytes Postgres refuses", func(t *testing.T) {
		a := attempt()
		a.Findings[0].Description = "caf\xe9\x00"
		got, cuts := a.Bound()
		if got.Findings[0].Description != "caf\uFFFD" || !reflect.DeepEqual(cuts, reviewattempt.Cuts{}) {
			t.Errorf("description %q, cuts %+v; want it storable, and no cut", got.Findings[0].Description, cuts)
		}
	})
	t.Run("the diff is never changed", func(t *testing.T) {
		a := attempt()
		a.Context.Diff = "+caf\xe9\n"
		got, _ := a.Bound()
		if got.Context.Diff != a.Context.Diff {
			t.Errorf("the diff became %q", got.Context.Diff)
		}
		if _, err := got.Bundle(models, conventions); !errors.Is(err, verdictwire.ErrBundleInvalid) || !strings.Contains(err.Error(), "diff.text") {
			t.Errorf("a diff that is not UTF-8 composes: %v", err)
		}
	})
	t.Run("too many entries", func(t *testing.T) {
		a := attempt()
		a.Findings, a.Patterns, a.Decisions = nil, nil, nil
		id := func(i int) string {
			return strings.Repeat(string(rune('a'+i%6)), 60) + string("0123456789"[i/100]) + string("0123456789"[i/10%10]) + string("0123456789"[i%10])
		}
		for i := range 204 {
			f := reviewpost.ReconciledFinding{IdentityHash: id(i), FilePath: "x.go", Status: reviewpost.FindingStatusOpen}
			switch i {
			case 100, 203:
				f.Retired = true
			case 50:
				f.Status = reviewpost.FindingStatusFixed
			}
			a.Findings = append(a.Findings, f)
		}
		for i := range 101 {
			a.Patterns = append(a.Patterns, falsepositive.Pattern{Reason: id(i)})
		}
		for i := range 13 {
			a.Decisions = append(a.Decisions, knowledge.Candidate{PRNumber: int32(i + 1)})
		}
		got, cuts := a.Bound()
		if !reflect.DeepEqual(cuts, reviewattempt.Cuts{Findings: 4, Patterns: 1, Decisions: 1}) {
			t.Errorf("cuts %+v, want 4 findings, 1 pattern, 1 decision", cuts)
		}
		// Left out: the two retired, the fixed, then the oldest.
		var want []string
		for i := range 204 {
			if i != 0 && i != 50 && i != 100 && i != 203 {
				want = append(want, id(i))
			}
		}
		if !slices.Equal(got.GivenFindings, want) {
			t.Errorf("the findings kept are not the 200 a reviewer most needs, in their order: %d kept", len(got.GivenFindings))
		}
		if got.Patterns[0].Reason != id(1) || got.Decisions[11].PRNumber != 12 {
			t.Errorf("kept patterns from %q and decisions to #%d; want the newest patterns and the first decisions", got.Patterns[0].Reason, got.Decisions[11].PRNumber)
		}
	})
}

// TestBundle pins what the bundle says beside the prompt, and what refuses
// one: its error names the field, never what it held.
func TestBundle(t *testing.T) {
	a, _ := attempt().Bound()
	effort := "high"
	deep := reviewattempt.Models{Primary: "anthropic/claude-opus-4-5", Effort: &effort, CounterReviewer: &reviewattempt.CounterReviewer{Model: "openai/gpt-5.6-fast", Pin: review.CounterReviewPinOpposed}}
	b, err := a.Bundle(deep, conventions)
	if err != nil {
		t.Fatal(err)
	}
	b = carried(t, b)
	if b.Head != head || b.Base.Ref != "main" || *b.Base.Sha != base || b.Mode != "whole" || b.Depth != "deep" || b.PullRequest.Repository != "acme/widgets" || b.PullRequest.Number != 12 || b.Request.Trigger != "mention" {
		t.Errorf("the bundle names another attempt: %+v", b)
	}
	if b.Models.Primary.Model != deep.Primary || *b.Models.Primary.Effort != effort || b.Models.CounterReviewer.Model != "openai/gpt-5.6-fast" || b.Models.CounterReviewer.Pin != "opposed" {
		t.Errorf("models %+v, want %+v", b.Models, deep)
	}
	if b.AlreadyAnswered[1].Id != "222222222222" || b.AlreadyAnswered[1].Rebuttal == nil || b.AlreadyAnswered[3].Rebuttal != nil || !b.AlreadyAnswered[1].Retired || b.AlreadyAnswered[2].Kind != "coverage" || b.AlreadyAnswered[0].Kind != "general" {
		t.Errorf("findings %+v", b.AlreadyAnswered)
	}
	if c := b.Conventions; c.DefaultBranch.Ref != "main" || c.DefaultBranch.Sha != base || len(c.Files) != 1 || c.Files[0].Path != "AGENTS.md" || c.Files[0].BlobSha != head || c.Files[0].Content != "Be brief.\n" || c.Files[0].Truncated {
		t.Errorf("conventions %+v", c)
	}

	secret := strings.Repeat("s3cret", 50)
	for field, refuse := range map[string]func(*reviewattempt.Attempt, *reviewattempt.Models, *reviewattempt.Conventions){
		"head": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Context.HeadSHA = ""
		},
		"base.ref": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Context.BaseRef = secret
		},
		"models.primary.model": func(_ *reviewattempt.Attempt, m *reviewattempt.Models, _ *reviewattempt.Conventions) { m.Primary = "" },
		"models.counterReviewer.model": func(_ *reviewattempt.Attempt, m *reviewattempt.Models, _ *reviewattempt.Conventions) {
			m.CounterReviewer = &reviewattempt.CounterReviewer{Pin: review.CounterReviewPinSameFamily}
		},
		"conventions.defaultBranch.ref": func(_ *reviewattempt.Attempt, _ *reviewattempt.Models, c *reviewattempt.Conventions) {
			c.Branch = secret
		},
		"the bundle": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Request.Trigger = "s3cret"
		},
	} {
		t.Run("refused: "+field, func(t *testing.T) {
			a, m, c := a, models, conventions
			refuse(&a, &m, &c)
			_, err := a.Bundle(m, c)
			if !errors.Is(err, verdictwire.ErrBundleInvalid) || !strings.Contains(err.Error(), field) || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error %v, want one naming %s and no value", err, field)
			}
		})
	}
}

// TestBundle_FromAComposedAttempt goes from the lists a lane reads to the
// stored bundle and back to the prompt.
func TestBundle_FromAComposedAttempt(t *testing.T) {
	pr := attempt().Context
	pr.ChangedPaths = []string{"internal/live.go"}
	lists := &stores{}
	composed := reviewattempt.Composer{Findings: lists, Patterns: lists, Decisions: lists, Timeouts: platform.DefaultTimeouts()}.
		Compose(context.Background(), discard, reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Trigger: "auto", Text: "please review", Context: pr, Read: true})
	composed.Findings[0].IdentityHash, composed.Findings[1].IdentityHash = strings.Repeat("d", 64), strings.Repeat("e", 64)
	bounded, _ := composed.Bound()
	b, err := bounded.Bundle(models, conventions)
	if err != nil {
		t.Fatal(err)
	}
	if string(b.Depth) != composed.Depth || reviewattempt.RenderBundle(carried(t, b)) != bounded.Prompt {
		t.Error("the bundle of a composed attempt does not render that attempt")
	}
}
