package reviewpost_test

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

const cutNoticeStart = "**This review is too long for one GitHub comment, so this one is incomplete.** Not shown: "

// cutFinding is one reported finding of a review under test. Its path names
// it, so a test can tell which ones a comment shows.
func cutFinding(i int, severity review.RiskLevel, description string) reviewpost.FindingInput {
	return reviewpost.FindingInput{Severity: severity, FilePath: fmt.Sprintf("pkg/f%05d.go", i), Description: description, Source: reviewpost.FindingSourcePrimary}
}

// checkCutFrame checks what every comment holds, whole or cut: it fits
// GitHub's limit, is valid text, opens with the server's header, closes its
// folded appendix and ends with the server's own lines.
func checkCutFrame(t *testing.T, body string) {
	t.Helper()
	if len(body) > reviewpost.MaxCommentBytes {
		t.Errorf("the comment is %d bytes, over the %d GitHub accepts", len(body), reviewpost.MaxCommentBytes)
	}
	if !utf8.ValidString(body) {
		t.Error("the comment is not valid UTF-8")
	}
	if !strings.HasPrefix(body, "### Code review verdict\n\n- **Risk**: ") {
		t.Errorf("the comment does not open with the verdict: %.80q", body)
	}
	if opened, closed := strings.Count(body, "<details>"), strings.Count(body, "</details>"); opened == 0 || opened != closed {
		t.Errorf("the comment opens %d folded blocks and closes %d", opened, closed)
	}
	if !strings.HasSuffix(body, "\n\n"+reviewpost.RerunGuidance("narvi-bot")) || !strings.Contains(body, "labels synced: `review:") {
		t.Errorf("the comment does not end with the server's lines: %q", body[max(0, len(body)-200):])
	}
}

// TestRenderVerdictComment_CutOnlyPastTheLimit proves a comment exactly at
// GitHub's limit is whole, and one byte more is cut and says so.
func TestRenderVerdictComment_CutOnlyPastTheLimit(t *testing.T) {
	in := validInput()
	in.Summary = "x"
	_, _, short := renderBuilt(in, nil)

	in.Summary = strings.Repeat("x", 1+reviewpost.MaxCommentBytes-len(short))
	_, _, whole := renderBuilt(in, nil)
	if len(whole) != reviewpost.MaxCommentBytes || !strings.Contains(whole, in.Summary) || strings.Contains(whole, cutNoticeStart) {
		t.Fatalf("a comment of exactly the limit is not rendered whole: %d bytes", len(whole))
	}

	in.Summary += "x"
	_, _, cut := renderBuilt(in, nil)
	checkCutFrame(t, cut)
	want := cutNoticeStart + "the end of 1 text, each marked where it is cut. Open this pull request's review in Narvi to read it whole.\n\n" +
		strings.Repeat("x", 3000) + fmt.Sprintf(" _(cut here, %d more characters not shown)_\n\n", len(in.Summary)-3000)
	if !strings.Contains(cut, want) {
		t.Errorf("the cut comment does not say what is missing, right under its header:\n%.1500s", cut)
	}
}

// TestRenderVerdictComment_CutKeepsTheMostSevereFindings proves what a cut
// comment drops: the suggested description first, then the ends of long
// descriptions, then whole findings from the least severe, counted where
// they are missing and in the notice.
func TestRenderVerdictComment_CutKeepsTheMostSevereFindings(t *testing.T) {
	tests := []struct {
		name          string
		findings      int
		description   int // bytes of each
		proposedBody  int
		wantShown     int // -1: some are left out
		wantCutTexts  bool
		wantNoteOfAll string
	}{
		{"the suggested description is enough", 45, 1000, 19000, 45, false, "Not shown: the suggested pull request description. Open"},
		{"shorter descriptions are enough", 60, 1200, 0, 60, true, "Not shown: the end of 60 texts, each"},
		{"low findings are left out", 150, 700, 0, -1, true, ""},
		{"medium findings are left out too", 240, 700, 0, -1, true, ""},
		{"high findings are left out too", 900, 700, 0, -1, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validInput()
			in.Digest.ProposedBody = strings.Repeat("p", tt.proposedBody)
			for i := range tt.findings {
				in.Findings = append(in.Findings, cutFinding(i, severityOf(i), strings.Repeat("d", tt.description)))
			}
			_, _, body := renderBuilt(in, nil)
			checkCutFrame(t, body)
			if !strings.Contains(body, tt.wantNoteOfAll) {
				t.Errorf("the notice does not say %q:\n%.900s", tt.wantNoteOfAll, body)
			}
			if got := strings.Contains(body, "_(cut here, "); got != tt.wantCutTexts {
				t.Errorf("descriptions cut = %v, want %v", got, tt.wantCutTexts)
			}

			shown := map[review.RiskLevel]int{}
			for _, f := range in.Findings {
				if strings.Contains(body, "`"+f.FilePath+"`") {
					shown[f.Severity]++
				}
			}
			total := shown[review.RiskLevelHigh] + shown[review.RiskLevelMedium] + shown[review.RiskLevelLow]
			if tt.wantShown >= 0 {
				if total != tt.wantShown {
					t.Errorf("%d findings shown, want %d", total, tt.wantShown)
				}
				return
			}
			perTier := tt.findings / 3
			var counts []string
			for _, tier := range []review.RiskLevel{review.RiskLevelHigh, review.RiskLevelMedium, review.RiskLevelLow} {
				if len(counts) > 0 && shown[tier] > 0 {
					t.Errorf("shown = %v: a %s finding is shown while a more severe one is not", shown, tier)
				}
				if left := perTier - shown[tier]; left > 0 {
					counts = append(counts, fmt.Sprintf("%d %s", left, tier))
				}
			}
			if want := strings.Fields(tt.name)[0]; len(counts) == 0 || !strings.HasSuffix(counts[0], want) || strings.HasPrefix(counts[0], fmt.Sprint(perTier)+" ") {
				t.Fatalf("left out: %v of %d each; the case is about some %s ones", counts, perTier, want)
			}
			inParens := "(" + strings.Join(counts, ", ") + ")"
			for _, want := range []string{
				fmt.Sprintf("Not shown: %d findings %s; the end of ", tt.findings-total, inParens),
				fmt.Sprintf("- _%d more not shown %s._\n\n</details>", tt.findings-total, inParens),
			} {
				if !strings.Contains(body, want) {
					t.Errorf("the comment does not say %q", want)
				}
			}
		})
	}
}

// severityOf spreads findings over the three severities.
func severityOf(i int) review.RiskLevel {
	return []review.RiskLevel{review.RiskLevelLow, review.RiskLevelMedium, review.RiskLevelHigh}[i%3]
}

// TestRenderVerdictComment_CutCountsTheDecisionsLeftOut proves the count of
// the architecture decisions a cut comment leaves out.
func TestRenderVerdictComment_CutCountsTheDecisionsLeftOut(t *testing.T) {
	in := validInput()
	in.Digest.ArchDecisions = nil
	for range 200 {
		in.Digest.ArchDecisions = append(in.Digest.ArchDecisions, reviewpost.ArchDecision{Decision: strings.Repeat("a", 500), RejectedAlternative: "b", ConventionConformance: "c"})
	}
	_, _, body := renderBuilt(in, nil)
	checkCutFrame(t, body)
	shown := strings.Count(body, "- **Decision**: a")
	if shown == 0 || shown == 200 {
		t.Fatalf("%d of 200 decisions shown, want some", shown)
	}
	for _, want := range []string{
		fmt.Sprintf("Not shown: %d architecture decisions. Open", 200-shown),
		fmt.Sprintf("- _%d more decisions not shown._\n\n### Risks to the stack", 200-shown),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the comment does not say %q:\n%.900s", want, body)
		}
	}
}

// TestRenderVerdictComment_CutCoversEveryUnboundedPart renders reviews each
// too long in one place, and proves the comment fits and names that part.
func TestRenderVerdictComment_CutCoversEveryUnboundedPart(t *testing.T) {
	const mib = 1 << 20
	stored := func(n int, status reviewpost.FindingStatus) []reviewpost.StoredFinding {
		out := make([]reviewpost.StoredFinding, n)
		for i := range out {
			f := cutFinding(i, review.RiskLevelHigh, strings.Repeat("s", 900))
			out[i] = reviewpost.StoredFinding{Finding: reviewpost.Finding{IdentityHash: fmt.Sprintf("%064d", i), Severity: f.Severity, FilePath: f.FilePath, Description: f.Description}, Status: status}
		}
		return out
	}
	tests := []struct {
		name   string
		change func(in *reviewpost.VerdictInput)
		stored []reviewpost.StoredFinding
		want   []string
	}{
		{"one huge description", func(in *reviewpost.VerdictInput) {
			in.Findings = []reviewpost.FindingInput{cutFinding(0, review.RiskLevelLow, strings.Repeat("d", mib)), cutFinding(1, review.RiskLevelLow, "short")}
		}, nil, []string{"the end of 1 text,", "`pkg/f00001.go`: short\n", " _(cut here, 1044576 more characters not shown)_\n"}},
		{"one huge path", func(in *reviewpost.VerdictInput) {
			f := cutFinding(0, review.RiskLevelLow, "short")
			f.FilePath = strings.Repeat("p", mib)
			in.Findings = []reviewpost.FindingInput{f}
		}, nil, []string{"the end of 1 text,", "`" + strings.Repeat("p", 512) + "...`: short\n"}},
		{"four lists at once, with short lines", func(in *reviewpost.VerdictInput) {
			in.Digest.ProposedBody = "p"
			in.Digest.StackRisks = strings.Repeat("<", 1000)
			for range 30 {
				in.Digest.ArchDecisions = append(in.Digest.ArchDecisions, reviewpost.ArchDecision{Decision: strings.Repeat("a", 900), RejectedAlternative: "b", ConventionConformance: "c"})
			}
			for i := range 3000 {
				f := cutFinding(i, severityOf(i), "d")
				if i%2 == 0 {
					f.Source = reviewpost.FindingSourceCounterReview
				}
				in.Findings = append(in.Findings, f)
			}
		}, stored(300, reviewpost.FindingStatusOpen), []string{"**Findings:**", "**Unverified", "**Still open"}},
		{"one architecture decision that escaping lengthens", func(in *reviewpost.VerdictInput) {
			in.Digest.ArchDecisions = []reviewpost.ArchDecision{{Decision: strings.Repeat("<", 2000), RejectedAlternative: "b", ConventionConformance: "c"}}
			in.Digest.ProposedBody = strings.Repeat("<", 15000)
		}, nil, []string{"the suggested pull request description; the end of 1 text,", strings.Repeat("&lt;", 250) + " _(cut here, 1750 more characters not shown)_\n  **Alternative rejected**: b\n"}},
		{"text that starts with backticks", func(in *reviewpost.VerdictInput) {
			in.Digest.StackRisks = "```" + strings.Repeat("r", 3999)
			in.Digest.UnverifiedLimits = "```" + strings.Repeat("l", 3999)
			in.Findings = []reviewpost.FindingInput{
				cutFinding(0, review.RiskLevelLow, "```a\n```b\n"+strings.Repeat("d", mib)),
				cutFinding(1, review.RiskLevelLow, "```"+strings.Repeat("e", 9000)),
			}
		}, nil, []string{"**Stack risks**: ```" + strings.Repeat("r", 2997) + " _(cut", "**Not verified**: ```" + strings.Repeat("l", 2997) + " _(cut", "`: ```a ```b " + strings.Repeat("d", 3990) + " _(cut", "`: ```" + strings.Repeat("e", 3997) + " _(cut"}},
		{"digest texts that escaping lengthens", func(in *reviewpost.VerdictInput) {
			in.Digest.AdequacyExplanation = strings.Repeat("<", 1000)
			in.Digest.Summary = strings.Repeat("<", 2000)
			in.Digest.StackRisks = strings.Repeat("<", 4000)
			in.Digest.UnverifiedLimits = strings.Repeat("<", 4000)
			in.Digest.ContestedPoints = strings.Repeat("<", 4000)
			in.Digest.ProposedBody = strings.Repeat("<", 10000)
		}, nil, []string{"the suggested pull request description; the end of 5 texts,"}},
		{"findings carried over", func(*reviewpost.VerdictInput) {}, stored(400, reviewpost.FindingStatusOpen),
			[]string{"**Still open from earlier reviews (400):**\n\n- [general/high]", " high)._\n\n</details>"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := validInput()
			tt.change(&in)
			_, _, body := renderBuilt(in, tt.stored)
			checkCutFrame(t, body)
			if !strings.Contains(body, cutNoticeStart) {
				t.Error("the comment does not say it is incomplete")
			}
			for _, want := range tt.want {
				if !strings.Contains(body, want) {
					t.Errorf("the comment does not hold %q:\n%.1200s", want, body)
				}
			}
		})
	}
}

// TestRenderVerdictComment_CutDropsConfirmedFixesFirst proves the findings
// this review confirmed fixed, which no longer count, give way to the open
// ones whatever their severity.
func TestRenderVerdictComment_CutDropsConfirmedFixesFirst(t *testing.T) {
	in := validInput()
	for i := range 40 {
		in.Findings = append(in.Findings, cutFinding(i, review.RiskLevelLow, strings.Repeat("d", 900)))
	}
	view := reviewpost.BuildFindingsView(reviewpost.BuildFindings(in), nil)
	for i := range 100 {
		f := cutFinding(1000+i, review.RiskLevelHigh, strings.Repeat("c", 900))
		view.ConfirmedFixed = append(view.ConfirmedFixed, reviewpost.StoredFinding{Finding: reviewpost.Finding{Severity: f.Severity, FilePath: f.FilePath, Description: f.Description}})
	}
	verdict, assessment := reviewpost.BuildVerdict(in)
	body := reviewpost.RenderVerdictComment(verdict, assessment, view, in.Digest, in.Summary, "narvi-bot", "review:low-risk", reviewpost.CounterReviewFamily{})
	checkCutFrame(t, body)
	if got := strings.Count(body, "`pkg/f000"); got != 40 {
		t.Errorf("%d open findings shown, want all 40", got)
	}
	if got := strings.Count(body, "`pkg/f010"); got == 0 || got == 100 {
		t.Errorf("%d of 100 confirmed fixes shown, want some left out", got)
	}
}

var cutListCount = regexp.MustCompile(`(?m)^- _(\d+) more not shown \(`)

// TestRenderVerdictComment_AnyReviewFits renders reviews of random shapes,
// from a fixed seed, and proves each fits, cut or whole, and that a cut one
// accounts for every finding: shown, or counted as not shown.
func TestRenderVerdictComment_AnyReviewFits(t *testing.T) {
	r := rand.New(rand.NewPCG(585, 591))
	pieces := []string{"word ", "<b>", "é", "\U0001F389", "\n", "\r\n", "```\n", "\n```go\n", "`", "- item\n", "1. ", "~~~\n", "**", "xxxxxxxxxxxxxxxx"}
	text := func(limit int) string {
		var b strings.Builder
		for n := r.IntN(limit + 1); b.Len() < n; {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		return b.String()
	}
	whole, cut := 0, 0
	for i := range 60 {
		in := validInput()
		in.Summary = "s" + text([]int{200, 5000, 80000}[r.IntN(3)])
		in.Digest.Summary = "s" + text(2000)
		in.Digest.StackRisks = text(4000)
		in.Digest.UnverifiedLimits = text(4000)
		in.Digest.ContestedPoints = text(4000)
		in.Digest.ProposedBody = text(20000)
		for range r.IntN(20) {
			in.Digest.ArchDecisions = append(in.Digest.ArchDecisions, reviewpost.ArchDecision{Decision: text(2000), RejectedAlternative: text(2000), ConventionConformance: text(2000)})
		}
		n := r.IntN([]int{5, 60, 400}[r.IntN(3)])
		for j := range n {
			in.Findings = append(in.Findings, cutFinding(j, severityOf(r.IntN(3)), text([]int{100, 1500, 9000}[r.IntN(3)])))
		}
		_, _, body := renderBuilt(in, nil)
		checkCutFrame(t, body)
		if !strings.Contains(body, cutNoticeStart) {
			whole++
			continue
		}
		cut++
		shown := len(regexp.MustCompile("(?m)^- \\[general/(?:low|medium|high)\\] `pkg/f\\d{5}\\.go`").FindAllString(body, -1))
		hidden := 0
		for _, m := range cutListCount.FindAllStringSubmatch(body, -1) {
			k, _ := strconv.Atoi(m[1])
			hidden += k
		}
		if shown+hidden != n {
			t.Errorf("review %d: %d findings shown and %d counted as not shown, want %d in all", i, shown, hidden, n)
		}
		if t.Failed() {
			t.Fatalf("review %d of the seed failed", i)
		}
	}
	if whole < 10 || cut < 10 {
		t.Fatalf("%d whole and %d cut reviews: the shapes no longer cover both", whole, cut)
	}
}
