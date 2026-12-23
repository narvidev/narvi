package reviewattempt_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"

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
		Request: reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Trigger: reviewattempt.TriggerMention, Text: "@bot please review", PullRequest: reviewattempt.PullRequest{Read: true}},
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

// TestRenderBundle_CarriesWhateverIsRendered changes each value an attempt
// holds, one at a time and however deep, and pins that the prompt rendered
// from its bundle changes with the attempt's own: a field added to any of
// these types and shown to a reviewer fails here until the bundle carries it.
func TestRenderBundle_CarriesWhateverIsRendered(t *testing.T) {
	// Fields that restate another one, with which they are changed.
	tied := map[string]func(*reviewattempt.Attempt){
		"Context.DeepPath":         func(a *reviewattempt.Attempt) { a.Depth = "light" },
		"Request.PullRequest.Read": nil, // a pull request that was not read has no head, so no bundle
	}
	base, _ := attempt().Bound()
	shown := map[string]bool{}
	var fields int
	for n := 0; ; n++ {
		a := attempt()
		at, more := changeNth(reflect.ValueOf(&a).Elem(), "", n)
		if !more {
			break
		}
		fields++
		if with, isTied := tied[at]; isTied {
			if with == nil {
				continue
			}
			with(&a)
		}
		changed, _ := a.Bound()
		b, err := changed.Bundle(models, conventions)
		if err != nil {
			continue // a commit, an id, a depth or a status that is not one
		}
		if reviewattempt.RenderBundle(carried(t, b)) != changed.Prompt {
			t.Errorf("%s changes the attempt's prompt and not its bundle's, or the reverse", at)
		}
		if changed.Prompt != base.Prompt {
			shown[at] = true
		}
	}
	for _, at := range []string{"Request.Text", "Context.Title", "Context.Body", "Context.Diff", "Context.DiffTruncated", "Context.DeepPath", "Context.ReviewCostBudgetUSD", "Context.CostBudgetSafetyMarginPercent",
		"Context.Stack.Position", "Context.Stack.Size", "Context.Stack.UltimateBaseRef", "Findings[0].FilePath", "Findings[0].Description", "Findings[1].RebuttalText", "Findings[0].Retired", "Findings[2].SentinelKind", "Patterns[0].Reason",
		"Decisions[0].PRNumber", "Decisions[0].Decision", "Decisions[0].RejectedAlternative", "Decisions[0].ConventionConformance"} {
		if !shown[at] {
			t.Errorf("changing %s changed no prompt, of the %d values changed: this test proves nothing of it", at, fields)
		}
	}
}

// changeNth changes the nth value v holds, counting from 0 through its
// structs, pointers and lists, and returns its path from at, or false when it
// holds fewer.
func changeNth(v reflect.Value, at string, n int) (string, bool) {
	seen := 0
	var walk func(reflect.Value, string) (string, bool)
	walk = func(v reflect.Value, at string) (string, bool) {
		switch {
		case v.Type() == reflect.TypeFor[time.Time]() || v.Type() == reflect.TypeFor[pgtype.UUID]():
		case v.Kind() == reflect.Pointer && !v.IsNil():
			return walk(v.Elem(), at)
		case v.Kind() == reflect.Struct:
			for i := range v.NumField() {
				if found, ok := walk(v.Field(i), strings.TrimPrefix(at+"."+v.Type().Field(i).Name, ".")); ok {
					return found, true
				}
			}
			return "", false
		case v.Kind() == reflect.Slice && v.Len() > 0:
			for i := range v.Len() {
				if found, ok := walk(v.Index(i), fmt.Sprintf("%s[%d]", at, i)); ok {
					return found, true
				}
			}
			return "", false
		}
		if seen++; seen != n+1 {
			return "", false
		}
		switch v.Kind() {
		case reflect.String:
			v.SetString(v.String() + "changed")
		case reflect.Bool:
			v.SetBool(!v.Bool())
		case reflect.Int, reflect.Int32, reflect.Int64:
			v.SetInt(v.Int() + 1)
		case reflect.Uint8:
			v.SetUint(v.Uint() + 1)
		case reflect.Float64:
			v.SetFloat(v.Float() + 1)
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
		return at, true
	}
	return walk(v, at)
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
	t.Run("two texts of one field", func(t *testing.T) {
		a := attempt()
		a.Findings[0].Description, a.Findings[2].Description = strings.Repeat("a", 4097), strings.Repeat("b", 4097)
		if _, cuts := a.Bound(); !reflect.DeepEqual(cuts, reviewattempt.Cuts{Texts: map[string]int{"alreadyAnswered.description": 2}}) {
			t.Errorf("recorded %+v, want two descriptions", cuts)
		}
	})
	t.Run("a rebuttal no prompt shows", func(t *testing.T) {
		a := attempt()
		long := strings.Repeat("a", 5000)
		a.Findings[0].RebuttalText = &long
		if got, cuts := a.Bound(); !reflect.DeepEqual(cuts, reviewattempt.Cuts{}) || *got.Findings[0].RebuttalText != long {
			t.Errorf("cuts %+v, want none: finding 0 is not rebutted", cuts)
		}
	})
	t.Run("words after more blanks than fit", func(t *testing.T) {
		blanks := func(words string) string { return strings.Repeat(" ", 8000) + words + "\n" }
		a := attempt()
		rebuttal := blanks("Bounded by the caller.")
		a.Findings[1].RebuttalText, a.Patterns[0].Reason = &rebuttal, blanks("Not a bug.")
		a.Decisions[0].Decision, a.Decisions[0].RejectedAlternative, a.Decisions[0].ConventionConformance = blanks("One queue."), blanks("Two queues."), blanks("As documented.")
		if got, cuts := a.Bound(); !reflect.DeepEqual(cuts, reviewattempt.Cuts{}) || got.Prompt != prompted(a) {
			t.Errorf("cuts %+v, or another prompt: the words the prompt shows all fit", cuts)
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

// TestBound_WhichFindingsAreLeftOut adds one finding too many at a time, and
// pins the order they leave in: those whose file left the diff, a fixed one
// included, then the fixed, then the oldest, whatever else their status says.
func TestBound_WhichFindingsAreLeftOut(t *testing.T) {
	id := func(i int) string { return fmt.Sprintf("%064d", i) }
	leaves := []int{20, 30, 10, 0, 1}
	for over := range len(leaves) + 1 {
		a := attempt()
		a.Findings = nil
		for i := range 200 + over {
			f := reviewpost.ReconciledFinding{IdentityHash: id(i), FilePath: "x.go", Status: reviewpost.FindingStatusOpen}
			switch i {
			case 0:
				f.Status = reviewpost.FindingStatusRebutted
			case 1:
				f.Status = reviewpost.FindingStatusFixRecorded
			case 10:
				f.Status = reviewpost.FindingStatusFixed
			case 20:
				f.Status, f.Retired = reviewpost.FindingStatusFixed, true
			case 30:
				f.Retired = true
			case 40:
				f.Status = reviewpost.FindingStatusRebutted
			case 50:
				f.Status = reviewpost.FindingStatusFixRecorded
			}
			a.Findings = append(a.Findings, f)
		}
		var want []string
		for i := range a.Findings {
			if !slices.Contains(leaves[:over], i) {
				want = append(want, id(i))
			}
		}
		if got, cuts := a.Bound(); cuts.Findings != over || !slices.Equal(got.GivenFindings, want) {
			t.Errorf("%d over the bound: %d left out, not %v alone", over, cuts.Findings, leaves[:over])
		}
	}
}

// TestCuts_JSON pins the names a turn's record of what was cut is stored
// under.
func TestCuts_JSON(t *testing.T) {
	raw, err := json.Marshal(reviewattempt.Cuts{Findings: 4, Patterns: 3, Decisions: 2, Texts: map[string]int{"request.text": 1}})
	if want := `{"alreadyAnswered":4,"falsePositivePatterns":3,"archDecisions":2,"texts":{"request.text":1}}`; err != nil || string(raw) != want {
		t.Errorf("stored as %s (%v), want %s", raw, err, want)
	}
}

// TestBundle pins what the bundle says beside the prompt, and what refuses
// one: its error names the field, never what it held.
func TestBundle(t *testing.T) {
	a, _ := attempt().Bound()
	a.Request.PRNumber = 13
	conventions := reviewattempt.Conventions{Branch: conventions.Branch, SHA: conventions.SHA, Files: append(slices.Clone(conventions.Files), reviewattempt.ConventionsFile{Path: "CLAUDE.md", BlobSHA: base, Content: "Long.\n", Truncated: true})}
	effort := "high"
	deep := reviewattempt.Models{Primary: "anthropic/claude-opus-4-5", Effort: &effort, CounterReviewer: &reviewattempt.CounterReviewer{Model: "openai/gpt-5.6-fast", Pin: review.CounterReviewPinOpposed}}
	b, err := a.Bundle(deep, conventions)
	if err != nil {
		t.Fatal(err)
	}
	b = carried(t, b)
	if b.Head != head || b.Base.Ref != "main" || *b.Base.Sha != base || b.Mode != "whole" || b.Depth != "deep" || b.PullRequest.Repository != "acme/widgets" || b.PullRequest.Number != 13 || b.Request.Trigger != "mention" {
		t.Errorf("the bundle names another attempt: %+v", b)
	}
	if b.Models.Primary.Model != deep.Primary || *b.Models.Primary.Effort != effort || b.Models.CounterReviewer.Model != "openai/gpt-5.6-fast" || b.Models.CounterReviewer.Pin != "opposed" {
		t.Errorf("models %+v, want %+v", b.Models, deep)
	}
	if b.AlreadyAnswered[1].Id != "222222222222" || b.AlreadyAnswered[1].Rebuttal == nil || b.AlreadyAnswered[3].Rebuttal != nil || !b.AlreadyAnswered[1].Retired || b.AlreadyAnswered[2].Kind != "coverage" || b.AlreadyAnswered[0].Kind != "general" {
		t.Errorf("findings %+v", b.AlreadyAnswered)
	}
	if c := b.Conventions; c.DefaultBranch.Ref != "main" || c.DefaultBranch.Sha != base || len(c.Files) != 2 || !c.Files[1].Truncated || c.Files[0].Path != "AGENTS.md" || c.Files[0].BlobSha != head || c.Files[0].Content != "Be brief.\n" || c.Files[0].Truncated {
		t.Errorf("conventions %+v", c)
	}

	same := reviewattempt.Models{Primary: deep.Primary, CounterReviewer: &reviewattempt.CounterReviewer{Model: deep.Primary, Pin: review.CounterReviewPinSameFamily}}
	if b, err := a.Bundle(same, conventions); err != nil || b.Models.CounterReviewer.Model != deep.Primary || b.Models.CounterReviewer.Pin != "same_family" {
		t.Errorf("a counter-reviewer of the same family gives %+v (%v)", b.Models, err)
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
		"request.trigger": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Request.Trigger = "s3cret"
		},
		"conventions.defaultBranch:": func(_ *reviewattempt.Attempt, _ *reviewattempt.Models, c *reviewattempt.Conventions) {
			*c = reviewattempt.Conventions{}
		},
		"conventions.files": func(_ *reviewattempt.Attempt, _ *reviewattempt.Models, c *reviewattempt.Conventions) {
			c.Files = []reviewattempt.ConventionsFile{{Path: "AGENTS.md", BlobSHA: "s3cret"}}
		},
		"pullRequest": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Request.PRNumber = 0
		},
		"stack": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Context.Stack = &review.StackContext{Size: 2}
		},
		"budget": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Context.ReviewCostBudgetUSD = -1
		},
		"alreadyAnswered": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Findings = slices.Clone(a.Findings)
			a.Findings[0].Status = "s3cret"
		},
		"falsePositivePatterns": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Patterns = []falsepositive.Pattern{{}}
		},
		"archDecisions": func(a *reviewattempt.Attempt, _ *reviewattempt.Models, _ *reviewattempt.Conventions) {
			a.Decisions = []knowledge.Candidate{{Decision: "s3cret"}}
		},
	} {
		t.Run("refused: "+field, func(t *testing.T) {
			a, m, c := a, models, conventions
			refuse(&a, &m, &c)
			b, err := a.Bundle(m, c)
			if !reflect.DeepEqual(b, restdtos.ReviewEngineBundle{}) {
				t.Error("a refused bundle is returned with its error")
			}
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
		Compose(context.Background(), discard, reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Trigger: "auto", Text: "please review", PullRequest: reviewattempt.PullRequest{Context: pr, Read: true}})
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
