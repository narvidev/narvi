package reviewpost_test

import (
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// renderBuilt renders the comment the verdict endpoint would post for in,
// over the findings view built from in's own findings and stored: the
// verdict and its assessment from BuildVerdict, the view's tally as the
// server's count, and the label from the derived risk.
func renderBuilt(in reviewpost.VerdictInput, stored []reviewpost.StoredFinding) (review.Verdict, review.ShippableAssessment, string) {
	view := reviewpost.BuildFindingsView(reviewpost.BuildFindings(in), stored)
	in.OpenFindings = view.Tally.Open
	verdict, assessment := reviewpost.BuildVerdict(in)
	body := reviewpost.RenderVerdictComment(verdict, assessment, view, in.Digest, in.Summary, "narvi-bot", reviewpost.RiskLabel(verdict.RiskLevel), reviewpost.CounterReviewFamily{})
	return verdict, assessment, body
}

// TestRenderVerdictComment_OpenHighFindingOnLowVerdict is the open-findings
// exit fixture in the posted comment: a verdict rated low that reports one high
// finding renders needs_human, names that finding as its blocker, states
// the risk raised from the reported low, and shows the label it synced.
func TestRenderVerdictComment_OpenHighFindingOnLowVerdict(t *testing.T) {
	in := validInput()
	in.Findings = []reviewpost.FindingInput{{Severity: review.RiskLevelHigh, FilePath: "internal/retry/retry.go", Description: "Retries a non-idempotent write.", Source: reviewpost.FindingSourcePrimary}}

	_, _, got := renderBuilt(in, nil)

	for _, want := range []string{
		"- **Risk**: high (reported low by the reviewer; raised by its open findings)\n",
		"- **Shippable**: needs_human (server-computed)\n" +
			"  - Kept above auto by (decided by the server, not asserted by the reviewer):\n" +
			"    - open findings `1 high` (needs_human)\n\n",
		"- [general/high] `internal/retry/retry.go`: Retries a non-idempotent write.\n",
		"labels synced: `review:high-risk`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "risk level `") {
		t.Errorf("a low reported risk is not a blocker of its own:\n%s", got)
	}
}

// TestRenderVerdictComment_RiskLineOnlyWhenRaised proves the Risk bullet
// names the reported risk only when an open finding raised the verdict's
// risk above it; otherwise it is the one-word bullet it always was.
func TestRenderVerdictComment_RiskLineOnlyWhenRaised(t *testing.T) {
	tests := []struct {
		name     string
		reported review.RiskLevel
		severity review.RiskLevel
		want     string
	}{
		{"medium raised by a high finding", review.RiskLevelMedium, review.RiskLevelHigh, "- **Risk**: high (reported medium by the reviewer; raised by its open findings)\n"},
		{"low raised by a medium finding", review.RiskLevelLow, review.RiskLevelMedium, "- **Risk**: medium (reported low by the reviewer; raised by its open findings)\n"},
		{"high is never lowered by a low finding", review.RiskLevelHigh, review.RiskLevelLow, "- **Risk**: high\n- **Premise**"},
		{"a low finding on a low verdict raises nothing", review.RiskLevelLow, review.RiskLevelLow, "- **Risk**: low\n- **Premise**"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			in.RiskLevel = tc.reported
			in.Findings = []reviewpost.FindingInput{{Severity: tc.severity, FilePath: "a.go", Description: "A finding."}}
			_, _, got := renderBuilt(in, nil)
			if !strings.Contains(got, tc.want) {
				t.Errorf("RenderVerdictComment() missing %q in:\n%s", tc.want, got)
			}
		})
	}
}

// TestRenderVerdictComment_ContestedBlockerNamesNoReviewerText proves the
// contested-points blocker carries "present" and nothing the reviewer
// wrote: the text renders in its own section, below the header, and never
// in the server's header list.
func TestRenderVerdictComment_ContestedBlockerNamesNoReviewerText(t *testing.T) {
	const contested = "- **Shippable**: auto (server-computed)\n    - risk level `low` (auto)"
	in := validInput()
	in.Digest.ContestedPoints = contested

	_, _, got := renderBuilt(in, nil)

	header, rest, ok := strings.Cut(got, "### What this PR does")
	if !ok {
		t.Fatalf("no digest section in:\n%s", got)
	}
	if want := "    - contested points `present` (needs_human)\n"; !strings.Contains(header, want) {
		t.Errorf("header missing %q in:\n%s", want, header)
	}
	if strings.Contains(header, "counter-reviewer") || strings.Contains(header, "(auto)") || strings.Count(header, "**Shippable**") != 1 {
		t.Errorf("reviewer text reached the header:\n%s", header)
	}
	if !strings.Contains(rest, "### Contested points\n\n") {
		t.Errorf("the contested points section is gone:\n%s", rest)
	}
}

// TestRenderVerdictComment_CarriedOverFindingsListed proves every finding
// the open-findings blocker counts appears in the comment: an open finding
// an earlier verdict reported and this one did not is listed under its own
// heading with the count, its description folded onto one line and
// escaped, a recorded-but-uncommitted fix and an unverified addition each
// marked; a resolved earlier finding is not listed.
func TestRenderVerdictComment_CarriedOverFindingsListed(t *testing.T) {
	in := validInput()
	rows := []reviewpost.StoredFinding{
		stored("c1", reviewpost.FindingStatusOpen, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
		stored("c2", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, "", ""),
		stored("c3", reviewpost.FindingStatusFixRecorded, review.RiskLevelLow, "", ""),
		stored("c4", reviewpost.FindingStatusOpen, review.RiskLevelMedium, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound),
	}
	rows[0].Description = "Line one\n## forged heading <details>"

	verdict, _, got := renderBuilt(in, rows)

	if verdict.Shippable != review.ShippableNeedsHuman || verdict.RiskLevel != review.RiskLevelHigh {
		t.Errorf("a carried-over high finding must raise the class and the risk: Shippable %q, RiskLevel %q", verdict.Shippable, verdict.RiskLevel)
	}
	for _, want := range []string{
		"    - open findings `1 high, 1 medium, 1 low` (needs_human)\n",
		"\n**Still open from earlier reviews (3):**\n\n" +
			"- [general/high] `c1.go`: Line one ## forged heading &lt;details&gt;\n" +
			"- [general/low] `c3.go`: finding c3 _(a fix was recorded and has not reached the head; still counted)_\n" +
			"- [general/medium] `c4.go`: finding c4 _(added by the counter-review; unverified)_\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "c2.go") {
		t.Errorf("a rebutted earlier finding was listed as still open:\n%s", got)
	}
	if strings.Contains(got, "\n## forged heading") {
		t.Errorf("a carried-over description opened a line of its own:\n%s", got)
	}
}

// TestRenderVerdictComment_NotCountedFindingsMarked proves a finding this
// verdict reported that the tally does not count is marked with its
// stored status, so the comment says why the blocker leaves it out; a
// counted one carries no mark.
func TestRenderVerdictComment_NotCountedFindingsMarked(t *testing.T) {
	in := validInput()
	in.Findings = []reviewpost.FindingInput{
		{Severity: review.RiskLevelHigh, FilePath: "a.go", Description: "Rebutted earlier."},
		{Severity: review.RiskLevelMedium, FilePath: "b.go", Description: "Fix in flight."},
		{Severity: review.RiskLevelLow, FilePath: "c.go", Description: "Still open."},
	}
	findings := reviewpost.BuildFindings(in)
	rows := []reviewpost.StoredFinding{
		{Finding: findings[0], Status: reviewpost.FindingStatusRebutted},
		{Finding: findings[1], Status: reviewpost.FindingStatusFixPending},
		{Finding: findings[2], Status: reviewpost.FindingStatusOpen},
	}

	verdict, _, got := renderBuilt(in, rows)

	for _, want := range []string{
		"- [general/high] `a.go`: Rebutted earlier. _(rebutted earlier; not counted)_\n",
		"- [general/medium] `b.go`: Fix in flight. _(an automatic fix is in progress; not counted)_\n",
		"- [general/low] `c.go`: Still open.\n",
		"    - open findings `1 low` (needs_human)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
	if verdict.RiskLevel != review.RiskLevelLow {
		t.Errorf("RiskLevel = %q, want low: findings the tally does not count raise nothing", verdict.RiskLevel)
	}
	if strings.Contains(got, "Still open from earlier reviews") {
		t.Errorf("a finding this verdict reported was listed as carried over:\n%s", got)
	}
}

// TestRenderVerdictComment_DismissedFindingsCounted proves the comment
// gives the pull request's dismissed findings (rebutted, §26.1) one line
// with their number, the reported and the unreported alike, and never
// their text: a live comment carries the same line, a dismissed finding
// only shadow reviews recorded included. A pull request with none, or with
// a fix that reached the head only, gets no such line, and the class
// counts none of them.
func TestRenderVerdictComment_DismissedFindingsCounted(t *testing.T) {
	in := validInput()
	in.Findings = []reviewpost.FindingInput{{Severity: review.RiskLevelHigh, FilePath: "a.go", Description: "Rebutted earlier."}}
	restated := reviewpost.BuildFindings(in)[0]
	open := stored("c1", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", "")
	open.LiveReported = true
	rows := []reviewpost.StoredFinding{
		open,
		stored("c2", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, "", ""),
		{Finding: restated, Status: reviewpost.FindingStatusRebutted, LiveReported: true},
		stored("c4", reviewpost.FindingStatusFixApplied, review.RiskLevelHigh, "", ""),
	}
	const line = "\n**Dismissed (2):** rebutted by a person; not counted in this verdict. The auto-merge worker will not merge this pull request; a person merges it naming them.\n\n</details>\n"

	verdict, _, got := renderBuilt(in, rows)
	if verdict.Shippable != review.ShippableNeedsHuman || verdict.RiskLevel != review.RiskLevelLow {
		t.Errorf("Shippable %q, RiskLevel %q; want needs_human at low: only the open low finding counts", verdict.Shippable, verdict.RiskLevel)
	}
	for _, want := range []string{
		line,
		"    - open findings `1 low` (needs_human)\n",
		"- [general/high] `a.go`: Rebutted earlier. _(rebutted earlier; not counted)_\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "c2.go") || strings.Contains(got, "c4.go") {
		t.Errorf("a dismissed or resolved finding the verdict did not report was quoted:\n%s", got)
	}

	view := reviewpost.BuildFindingsView(reviewpost.BuildFindings(in), rows)
	in.OpenFindings = view.Tally.Open
	liveVerdict, liveAssessment := reviewpost.BuildVerdict(in)
	live := reviewpost.RenderVerdictComment(liveVerdict, liveAssessment, view.ForLiveDelivery(), in.Digest, in.Summary, "narvi-bot", reviewpost.RiskLabel(liveVerdict.RiskLevel), reviewpost.CounterReviewFamily{})
	if !strings.Contains(live, line) || strings.Contains(live, "c2.go") {
		t.Errorf("the live comment lacks the dismissed line or quotes a dismissed finding:\n%s", live)
	}

	for _, tc := range []struct {
		name string
		rows []reviewpost.StoredFinding
	}{
		{"nothing stored", nil},
		{"a fix that reached the head only", []reviewpost.StoredFinding{stored("c4", reviewpost.FindingStatusFixApplied, review.RiskLevelHigh, "", "")}},
	} {
		if _, _, body := renderBuilt(validInput(), tc.rows); strings.Contains(body, "Dismissed") {
			t.Errorf("%s: a dismissed line was rendered:\n%s", tc.name, body)
		}
	}
}

// TestRenderVerdictComment_AutoVerdictBytesUnchanged proves an auto
// verdict with nothing open, nothing carried over and nothing uncounted
// renders, through BuildVerdict and BuildFindingsView, byte for byte the
// comment this renderer produced before open findings were counted.
func TestRenderVerdictComment_AutoVerdictBytesUnchanged(t *testing.T) {
	in := validInput()
	in.Digest.Summary = "Adds a retry helper around the token refresh call."
	in.Digest.StackRisks = "Touches the token refresh path."

	verdict, _, got := renderBuilt(in, nil)

	if verdict.Shippable != review.ShippableAuto {
		t.Fatalf("test setup: Shippable = %q, want auto", verdict.Shippable)
	}
	const want = "### Code review verdict\n\n" +
		"- **Risk**: low\n" +
		"- **Premise**: ok\n" +
		"- **Description adequacy**: ok -- The PR body accurately describes the retry helper this diff adds.\n" +
		"- **Shippable**: auto (server-computed)\n\n" +
		"Looks good, minor nit.\n\n" +
		"### What this PR does\n\n" +
		"Adds a retry helper around the token refresh call.\n\n" +
		"### Architecture choices\n\n" +
		"_No architecture decisions reported for this review._\n\n" +
		"### Risks to the stack\n\n" +
		"- **Blast radius**: auth\n" +
		"- **Stack risks**: Touches the token refresh path.\n\n" +
		"<details>\n<summary>Findings, coverage &amp; docs-drift (supporting evidence)</summary>\n\n" +
		"- **Test coverage**: adequate\n" +
		"- **Docs drift**: none\n" +
		"- **Files changed**: 3\n" +
		"\n</details>\n\n" +
		"_Posted via Narvi's server-side verdict tool_ · labels synced: `review:low-risk`\n\n"
	if got != want+reviewpost.RerunGuidance("narvi-bot") {
		t.Errorf("an auto verdict's comment changed\n got: %q\nwant: %q", got, want+reviewpost.RerunGuidance("narvi-bot"))
	}
}

// TestRenderVerdictComment_LiveDeliveryWithholdsShadowOnlyText proves a live
// comment shows a carried-over finding no live verdict reported as one line
// of counts, server text only, while still counting it in the blocker; the
// same verdict rendered for a shadow delivery quotes it.
func TestRenderVerdictComment_LiveDeliveryWithholdsShadowOnlyText(t *testing.T) {
	const shadowText = "Leaks the session token into the access log."
	in := validInput()
	row := stored("c1", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", "")
	row.Description = shadowText
	view := reviewpost.BuildFindingsView(nil, []reviewpost.StoredFinding{row})
	in.OpenFindings = view.Tally.Open
	verdict, assessment := reviewpost.BuildVerdict(in)

	live := reviewpost.RenderVerdictComment(verdict, assessment, view.ForLiveDelivery(), in.Digest, in.Summary, "narvi-bot", reviewpost.RiskLabel(verdict.RiskLevel), reviewpost.CounterReviewFamily{})
	if strings.Contains(live, shadowText) {
		t.Errorf("the live comment quotes a finding no live verdict reported:\n%s", live)
	}
	for _, want := range []string{
		"    - open findings `1 high` (needs_human)\n",
		"**Still open from earlier reviews (1):**\n\n- 1 more counted in this verdict (1 high); their text is not shown in this comment.\n",
	} {
		if !strings.Contains(live, want) {
			t.Errorf("the live comment is missing %q:\n%s", want, live)
		}
	}
	if shadow := reviewpost.RenderVerdictComment(verdict, assessment, view, in.Digest, in.Summary, "narvi-bot", reviewpost.RiskLabel(verdict.RiskLevel), reviewpost.CounterReviewFamily{}); !strings.Contains(shadow, shadowText) {
		t.Errorf("the shadow comment does not quote the finding:\n%s", shadow)
	}
}

// TestRenderVerdictComment_StandingNotes pins the comment's notes by
// standing (§26.1): a reported coverage finding is marked as a test that
// may help and an optional finding as optional, neither counted nor raising
// the class or the risk; a finding resting on what the reviewer could not
// read, reported or carried over, says what was not read and that a person
// decides, names its own blocker, and leaves the risk where the reviewer
// put it.
func TestRenderVerdictComment_StandingNotes(t *testing.T) {
	coverage := reviewpost.SentinelKindCoverage
	in := validInput()
	in.Findings = []reviewpost.FindingInput{
		{SentinelKind: &coverage, Severity: review.RiskLevelLow, FilePath: "retry_test.go", Description: "A test that retries twice would show the bound.", Source: reviewpost.FindingSourcePrimary},
		{Severity: review.RiskLevelLow, FilePath: "a.go", Description: "Name the constant.", Source: reviewpost.FindingSourcePrimary},
		{Severity: review.RiskLevelHigh, FilePath: "b.go", Description: "The client retries a non-idempotent call.", Source: reviewpost.FindingSourcePrimary},
	}
	findings := reviewpost.BuildFindings(in)
	carried := stored("c1", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", "")
	carried.CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadOtherRepository, Reference: "acme/lib:pkg/retry.go"}
	rows := []reviewpost.StoredFinding{
		{Finding: findings[0], Status: reviewpost.FindingStatusOpen},
		{Finding: findings[1], Status: reviewpost.FindingStatusOpen, SeverityRubric: 1},
		{Finding: findings[2], Status: reviewpost.FindingStatusOpen},
		carried,
	}
	rows[2].CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadDependencySource, Reference: "example.com/client@v1.4.0"}

	verdict, assessment, got := renderBuilt(in, rows)

	if verdict.Shippable != review.ShippableNeedsHuman || verdict.RiskLevel != review.RiskLevelLow {
		t.Errorf("Shippable %q, RiskLevel %q; want needs_human, low (a person decides, the risk is not raised)", verdict.Shippable, verdict.RiskLevel)
	}
	if want := []review.Blocker{{Input: review.ShippableInputCouldNotRead, Value: "1 high, 1 medium", Level: review.ShippableNeedsHuman}}; !reflectEqualBlockers(assessment.Blockers(), want) {
		t.Errorf("Blockers() = %+v, want %+v", assessment.Blockers(), want)
	}
	for _, want := range []string{
		"    - findings resting on what the reviewer could not read `1 high, 1 medium` (needs_human)\n",
		"- [coverage/low] `retry_test.go`: A test that retries twice would show the bound. _(a test that may help; not counted)_\n",
		"- [general/low] `a.go`: Name the constant. _(optional; not counted)_\n",
		"- [general/high] `b.go`: The client retries a non-idempotent call.\n  - _(rests on `example.com/client@v1.4.0`, a dependency's source, which the reviewer could not read; a person decides)_\n",
		"\n**Still open from earlier reviews (1):**\n\n" +
			"- [general/medium] `c1.go`: finding c1\n  - _(rests on `acme/lib:pkg/retry.go`, in another repository, which the reviewer could not read; a person decides)_\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "open findings `") {
		t.Errorf("no finding of the author's count is open, yet the open-findings blocker was named:\n%s", got)
	}
}

// TestRenderVerdictComment_CoverageOnlyVerdictIsAuto is the exit fixture of
// coverage findings in the class (§26.1): a verdict rated low whose only
// finding is a coverage finding rated low, with testsCoverage insufficient,
// renders auto with no blocker, and the finding is listed as a test that
// may help.
func TestRenderVerdictComment_CoverageOnlyVerdictIsAuto(t *testing.T) {
	coverage := reviewpost.SentinelKindCoverage
	in := validInput()
	in.TestsCoverage = review.TestsCoverageStateInsufficient
	in.Findings = []reviewpost.FindingInput{{SentinelKind: &coverage, Severity: review.RiskLevelLow, FilePath: "retry_test.go", Description: "No test drives the retry bound.", Source: reviewpost.FindingSourcePrimary}}

	verdict, assessment, got := renderBuilt(in, nil)

	if verdict.Shippable != review.ShippableAuto || len(assessment.Blockers()) != 0 || verdict.RiskLevel != review.RiskLevelLow {
		t.Errorf("Shippable %q, blockers %+v, RiskLevel %q; want auto, none, low", verdict.Shippable, assessment.Blockers(), verdict.RiskLevel)
	}
	for _, want := range []string{
		"- **Shippable**: auto (server-computed)\n\n",
		"- **Test coverage**: insufficient\n",
		"- [coverage/low] `retry_test.go`: No test drives the retry bound. _(a test that may help; not counted)_\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
}

// TestRenderVerdictComment_HighCoverageFindingStillBlocks is the
// mislabelled-defect case (§26.1, the owner's decision after review): the
// reviewing model chooses the kind, so a coverage finding rated high -- a
// real defect labelled coverage -- is judged like any other finding. On a
// verdict rated low it forces needs_human with the open-findings blocker,
// raises the risk to high, takes the high-risk label, and its formal review
// is REQUEST_CHANGES for a repository with blockOnHighRisk on, exactly as
// before coverage findings could leave the count; the comment gives it no
// suggestion note.
func TestRenderVerdictComment_HighCoverageFindingStillBlocks(t *testing.T) {
	coverage := reviewpost.SentinelKindCoverage
	for _, severity := range []review.RiskLevel{review.RiskLevelMedium, review.RiskLevelHigh} {
		t.Run(string(severity), func(t *testing.T) {
			in := validInput()
			in.Findings = []reviewpost.FindingInput{{SentinelKind: &coverage, Severity: severity, FilePath: "internal/retry/retry.go", Description: "The retry loop panics on a nil response.", Source: reviewpost.FindingSourcePrimary}}

			verdict, assessment, got := renderBuilt(in, nil)

			if verdict.Shippable != review.ShippableNeedsHuman || verdict.RiskLevel != severity {
				t.Errorf("Shippable %q, RiskLevel %q; want needs_human, %q", verdict.Shippable, verdict.RiskLevel, severity)
			}
			if want := []review.Blocker{{Input: review.ShippableInputOpenFindings, Value: "1 " + string(severity), Level: review.ShippableNeedsHuman}}; !reflectEqualBlockers(assessment.Blockers(), want) {
				t.Errorf("Blockers() = %+v, want %+v", assessment.Blockers(), want)
			}
			wantEvent := reviewpost.FormalReviewEventComment
			if severity == review.RiskLevelHigh {
				wantEvent = reviewpost.FormalReviewEventRequestChanges
			}
			if event := reviewpost.ComputeFormalReviewEvent(verdict.Shippable, verdict.RiskLevel, true); event != wantEvent {
				t.Errorf("ComputeFormalReviewEvent(blockOnHighRisk) = %q, want %q", event, wantEvent)
			}
			if want := "- [coverage/" + string(severity) + "] `internal/retry/retry.go`: The retry loop panics on a nil response.\n"; !strings.Contains(got, want) {
				t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
			}
			if strings.Contains(got, "a test that may help") {
				t.Errorf("a coverage finding rated %s was marked as a suggestion:\n%s", severity, got)
			}
		})
	}
}

// reflectEqualBlockers compares two blocker lists, nil and empty alike.
func reflectEqualBlockers(a, b []review.Blocker) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestRenderVerdictComment_LiveDeliveryWithholdsCouldNotReadApart pins the
// live comment's account of carried-over findings only shadow reviews
// recorded (§30.8, §26.1): a blocking one is counted in the usual withheld
// line, and one resting on what the reviewer could not read in a line of
// its own that says a person decides it, as its note says when quoted;
// neither's text, nor the reference, is shown, and the heading counts both.
func TestRenderVerdictComment_LiveDeliveryWithholdsCouldNotReadApart(t *testing.T) {
	const secret = "acme/internal-lib:pkg/auth.go"
	in := validInput()
	blocking := stored("c1", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", "")
	notRead := stored("c2", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", "")
	notRead.CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadOtherRepository, Reference: secret}
	view := reviewpost.BuildFindingsView(nil, []reviewpost.StoredFinding{blocking, notRead})
	live := view.ForLiveDelivery()
	if want := (review.OpenFindings{Known: true, Medium: 1, CouldNotRead: review.SeverityCounts{High: 1}}); live.Withheld != want {
		t.Errorf("Withheld = %+v, want %+v", live.Withheld, want)
	}
	in.OpenFindings = view.Tally.Open
	verdict, assessment := reviewpost.BuildVerdict(in)
	got := reviewpost.RenderVerdictComment(verdict, assessment, live, in.Digest, in.Summary, "narvi-bot", reviewpost.RiskLabel(verdict.RiskLevel), reviewpost.CounterReviewFamily{})
	for _, want := range []string{
		"**Still open from earlier reviews (2):**\n\n",
		"- 1 more counted in this verdict (1 medium); their text is not shown in this comment.\n",
		"- 1 more resting on what the reviewer could not read (1 high), counted in this verdict for a person to decide; their text is not shown in this comment.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the live comment is missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, secret) {
		t.Errorf("the live comment shows a shadow-only finding's reference:\n%s", got)
	}
}

// TestRenderVerdictComment_ConfirmedFixedAndIgnoredOutcomes pins the
// comment's two §22.1.2 lines: the findings this review confirmed fixed,
// quoted with their count (a live comment quotes only those a live verdict
// reported and counts the rest), and the count of outcomes it stated for
// findings it was not given. A verdict that confirmed nothing and ignored
// nothing gets neither line.
func TestRenderVerdictComment_ConfirmedFixedAndIgnoredOutcomes(t *testing.T) {
	in := validInput()
	liveFixed := stored("c1", reviewpost.FindingStatusFixed, review.RiskLevelHigh, "", "")
	liveFixed.LiveReported = true
	shadowFixed := stored("c2", reviewpost.FindingStatusFixed, review.RiskLevelMedium, "", "")
	rows := []reviewpost.StoredFinding{liveFixed, shadowFixed}
	view := reviewpost.BuildFindingsView(nil, rows)
	view.ConfirmedFixed = rows
	view.IgnoredOutcomes = 3
	in.OpenFindings = view.Tally.Open
	verdict, assessment := reviewpost.BuildVerdict(in)
	render := func(v reviewpost.FindingsView) string {
		return reviewpost.RenderVerdictComment(verdict, assessment, v, in.Digest, in.Summary, "narvi-bot", reviewpost.RiskLabel(verdict.RiskLevel), reviewpost.CounterReviewFamily{})
	}
	const heading = "\n**Confirmed fixed by this review (2):** listed by an earlier review, checked at this head and found fixed after its file changed since it was raised; no longer counted. The next review checks it again, and it counts again if the defect is back.\n\n"
	const ignored = "\n**Outcomes ignored (3):** this review stated an outcome for a finding it was not given; nothing changed for it.\n"
	shadow := render(view)
	for _, want := range []string{heading, "- [general/high] `c1.go`: finding c1\n", "- [general/medium] `c2.go`: finding c2\n", ignored} {
		if !strings.Contains(shadow, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, shadow)
		}
	}
	if verdict.Shippable != review.ShippableAuto {
		t.Errorf("Shippable %q, want auto: a finding confirmed fixed counts nothing", verdict.Shippable)
	}
	live := render(view.ForLiveDelivery())
	for _, want := range []string{heading, "- [general/high] `c1.go`: finding c1\n", "- 1 more confirmed fixed; their text is not shown in this comment.\n", ignored} {
		if !strings.Contains(live, want) {
			t.Errorf("the live comment misses %q in:\n%s", want, live)
		}
	}
	if strings.Contains(live, "c2.go") {
		t.Errorf("the live comment quotes a confirmed finding only shadow reviews reported:\n%s", live)
	}
	none := render(reviewpost.BuildFindingsView(nil, rows))
	if strings.Contains(none, "Confirmed fixed by this review") || strings.Contains(none, "Outcomes ignored") {
		t.Errorf("a verdict that confirmed and ignored nothing has a §22.1.2 line:\n%s", none)
	}
}
