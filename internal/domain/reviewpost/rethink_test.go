package reviewpost_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// The rounds of a described pull request: a finding raised in round one,
// another in round two.
var (
	roundOne = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	roundTwo = roundOne.Add(time.Hour)
)

// fixedFinding is a finding of class error_path raised in round one, whose
// fix was confirmed at head-fixed.
func fixedFinding(hash string) reviewpost.StoredFinding {
	return reviewpost.StoredFinding{
		Finding: reviewpost.Finding{IdentityHash: hash, Severity: review.RiskLevelMedium, FilePath: "earlier.go", Description: "Earlier.",
			DefectClass: review.DefectClassErrorPath, DefectClassVersion: 1, RepairScope: review.RepairScopeLocal},
		Status: reviewpost.FindingStatusFixed, FixedHeadSHA: "head-fixed", LiveReported: true, FirstSeenAt: roundOne, LastSeenAt: roundOne,
	}
}

// returningFinding is a medium finding of class error_path first raised in
// round two, as the verdict reports it and as stored.
func returningFinding() reviewpost.StoredFinding {
	return reviewpost.StoredFinding{
		Finding: reviewpost.Finding{IdentityHash: "returning", Severity: review.RiskLevelMedium, FilePath: "returning.go", Description: "Returning.",
			DefectClass: review.DefectClassErrorPath, DefectClassVersion: 1, RepairScope: review.RepairScopeLocal},
		Status: reviewpost.FindingStatusOpen, FirstSeenAt: roundTwo, LastSeenAt: roundTwo,
	}
}

// TestEscalateRepairScopes is the one table for when a defect class that
// comes back after a fix asks for a rethink (§26.1). Each row changes one
// thing of the case that escalates: a whole verdict reporting a medium
// finding of the class of a finding fixed earlier, first raised after that
// finding was last raised.
func TestEscalateRepairScopes(t *testing.T) {
	t.Parallel()
	named := []reviewpost.RepairEscalation{{IdentityHash: "returning", AfterIdentityHash: "earlier", AfterHeadSHA: "head-fixed"}}
	status := func(s reviewpost.FindingStatus) func(*bool, *reviewpost.StoredFinding, *reviewpost.StoredFinding) {
		return func(_ *bool, earlier, _ *reviewpost.StoredFinding) { earlier.Status = s }
	}
	for _, tc := range []struct {
		name   string
		change func(whole *bool, earlier, returning *reviewpost.StoredFinding)
		want   []reviewpost.RepairEscalation
	}{
		{"the earlier finding is confirmed fixed", status(reviewpost.FindingStatusFixed), named},
		{"its suggestion was applied", status(reviewpost.FindingStatusFixApplied), named},
		{"its automatic fix merged", status(reviewpost.FindingStatusFixMerged), named},
		{"it is open", status(reviewpost.FindingStatusOpen), nil},
		{"it is rebutted", status(reviewpost.FindingStatusRebutted), nil},
		{"its fix was recorded, never committed", status(reviewpost.FindingStatusFixRecorded), nil},
		{"its automatic fix is in progress", status(reviewpost.FindingStatusFixPending), nil},
		{"its automatic fix is an open pull request", status(reviewpost.FindingStatusFixOpen), nil},
		{"its status is one this build does not know", status("bogus"), nil},
		{"the reported finding is high", func(_ *bool, _, r *reviewpost.StoredFinding) { r.Severity = review.RiskLevelHigh }, named},
		{"the reported finding is low", func(_ *bool, _, r *reviewpost.StoredFinding) { r.Severity = review.RiskLevelLow }, nil},
		{"the earlier finding was low", func(_ *bool, e, _ *reviewpost.StoredFinding) { e.Severity = review.RiskLevelLow }, named},
		{"the review already said rethink", func(_ *bool, _, r *reviewpost.StoredFinding) { r.RepairScope = review.RepairScopeRethink }, named},
		{"the verdict is not whole", func(whole *bool, _, _ *reviewpost.StoredFinding) { *whole = false }, nil},
		{"the classes differ", func(_ *bool, e, _ *reviewpost.StoredFinding) { e.DefectClass = review.DefectClassResourceBounds }, nil},
		{"the reported finding names no class", func(_ *bool, _, r *reviewpost.StoredFinding) { r.DefectClass, r.DefectClassVersion = "", 0 }, nil},
		{"neither names a class", func(_ *bool, e, r *reviewpost.StoredFinding) {
			e.DefectClass, e.DefectClassVersion, r.DefectClass, r.DefectClassVersion = "", 0, "", 0
		}, nil},
		{"the reported finding rests on what was not read", func(_ *bool, _, r *reviewpost.StoredFinding) {
			r.CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadRuntimeSetting, Reference: "RETRY_LIMIT"}
		}, nil},
		{"the reported finding is an unverified addition", func(_ *bool, _, r *reviewpost.StoredFinding) {
			r.Source, r.AdditionCheck = reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotRun
		}, nil},
		{"the reported finding is a checked addition", func(_ *bool, _, r *reviewpost.StoredFinding) {
			r.Source, r.AdditionCheck = reviewpost.FindingSourceCounterReview, reviewpost.AdditionChecked
		}, named},
		{"both were raised in the same round", func(_ *bool, _, r *reviewpost.StoredFinding) { r.FirstSeenAt = roundOne }, nil},
		{"the reported finding was raised first", func(_ *bool, _, r *reviewpost.StoredFinding) { r.FirstSeenAt = roundOne.Add(-time.Hour) }, nil},
		{"the earlier finding was raised again after the reported one", func(_ *bool, e, _ *reviewpost.StoredFinding) { e.LastSeenAt = roundTwo.Add(time.Hour) }, nil},
		{"the reported finding is restated in a later round", func(_ *bool, _, r *reviewpost.StoredFinding) { r.LastSeenAt = roundTwo.Add(time.Hour) }, named},
		{"the fix's head was not recorded", func(_ *bool, e, _ *reviewpost.StoredFinding) { e.FixedHeadSHA = "" },
			[]reviewpost.RepairEscalation{{IdentityHash: "returning", AfterIdentityHash: "earlier"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			whole, earlier, returning := true, fixedFinding("earlier"), returningFinding()
			tc.change(&whole, &earlier, &returning)
			got := reviewpost.EscalateRepairScopes(whole, []reviewpost.Finding{returning.Finding}, []reviewpost.StoredFinding{earlier, returning})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("EscalateRepairScopes() = %+v, want %+v", got, tc.want)
			}
		})
	}

	t.Run("a finding never matches itself", func(t *testing.T) {
		t.Parallel()
		itself := returningFinding()
		itself.Status, itself.LastSeenAt = reviewpost.FindingStatusFixed, roundOne
		if got := reviewpost.EscalateRepairScopes(true, []reviewpost.Finding{itself.Finding}, []reviewpost.StoredFinding{itself}); got != nil {
			t.Errorf("EscalateRepairScopes() = %+v, want none", got)
		}
	})

	t.Run("a finding not reported is never escalated", func(t *testing.T) {
		t.Parallel()
		if got := reviewpost.EscalateRepairScopes(true, nil, []reviewpost.StoredFinding{fixedFinding("earlier"), returningFinding()}); got != nil {
			t.Errorf("EscalateRepairScopes() = %+v, want none", got)
		}
	})
}

// TestEscalateRepairScopes_NamesTheFirstRaised proves which of several
// matches the comment names, whatever order the store returns: the first
// raised, the lowest identity among those one verdict raised together,
// with the count of the others.
func TestEscalateRepairScopes_NamesTheFirstRaised(t *testing.T) {
	t.Parallel()
	a, b, later := fixedFinding("aaa"), fixedFinding("bbb"), fixedFinding("000")
	a.FixedHeadSHA, b.FixedHeadSHA = "head-a", "head-b"
	later.FirstSeenAt, later.LastSeenAt = roundOne.Add(time.Minute), roundOne.Add(time.Minute)
	returning := returningFinding()
	want := []reviewpost.RepairEscalation{{IdentityHash: "returning", AfterIdentityHash: "aaa", AfterHeadSHA: "head-a", OthersMatched: 2}}
	for _, stored := range [][]reviewpost.StoredFinding{
		{a, b, later, returning},
		{later, b, returning, a},
		{returning, b, a, later},
	} {
		if got := reviewpost.EscalateRepairScopes(true, []reviewpost.Finding{returning.Finding}, stored); !reflect.DeepEqual(got, want) {
			t.Errorf("EscalateRepairScopes() = %+v, want %+v", got, want)
		}
	}
}

// escalatedView is the view of a verdict reporting f, escalated after
// earlier, as the endpoint builds it.
func escalatedView(f, earlier reviewpost.StoredFinding, others int) reviewpost.FindingsView {
	f.RethinkAfterIdentity, f.RethinkAfterHeadSHA = earlier.IdentityHash, earlier.FixedHeadSHA
	stored := []reviewpost.StoredFinding{earlier, f}
	view := reviewpost.BuildFindingsView([]reviewpost.Finding{f.Finding}, stored)
	view.Rethink = reviewpost.RethinkCauses(stored, []reviewpost.RepairEscalation{{IdentityHash: f.IdentityHash, AfterIdentityHash: earlier.IdentityHash, AfterHeadSHA: earlier.FixedHeadSHA, OthersMatched: others}})
	return view
}

// renderView renders the comment of a verdict over view.
func renderView(view reviewpost.FindingsView) string {
	in := validInput()
	in.OpenFindings = view.Tally.Open
	verdict, assessment := reviewpost.BuildVerdict(in)
	return reviewpost.RenderVerdictComment(verdict, assessment, view, in.Digest, in.Summary, "narvi-bot", reviewpost.RiskLabel(verdict.RiskLevel), reviewpost.CounterReviewFamily{})
}

// TestRenderVerdictComment_RethinkNote pins what the author reads on an
// escalated finding (§26.1, the owner's decision): rethink the approach,
// the class that came back, the earlier finding with its file and the head
// its fix reached, and what the review had said. The note sits on an item
// of its own under the finding, whatever backtick the description leaves
// open.
func TestRenderVerdictComment_RethinkNote(t *testing.T) {
	t.Parallel()
	const hash = "0123456789abcdef0123456789abcdef"
	const lead = "`returning.go`: Leaves `open.\n  - _(repair: rethink the approach, not this place; its class, error path, came back after finding `0123456789ab`"
	for _, tc := range []struct {
		name   string
		others int
		change func(f, earlier *reviewpost.StoredFinding)
		want   string
	}{
		{"local", 0, func(_, _ *reviewpost.StoredFinding) {}, " (`earlier.go`) was fixed at `head-fixed`; the review said local)_\n"},
		{"a pattern keeps its locator", 0, func(f, _ *reviewpost.StoredFinding) {
			f.RepairScope, f.RepairLocator = review.RepairScopePattern, "rg -n '&lt;-done' `x`"
		}, " (`earlier.go`) was fixed at `head-fixed`; the review said pattern: `rg -n '<-done' 'x'`)_\n"},
		{"rethink", 0, func(f, _ *reviewpost.StoredFinding) { f.RepairScope = review.RepairScopeRethink }, " (`earlier.go`) was fixed at `head-fixed`; the review said rethink)_\n"},
		{"no scope", 0, func(f, _ *reviewpost.StoredFinding) { f.RepairScope = "" }, " (`earlier.go`) was fixed at `head-fixed`)_\n"},
		{"one other", 1, func(_, _ *reviewpost.StoredFinding) {}, " (`earlier.go`) was fixed at `head-fixed`, and 1 other finding of this class was fixed too; the review said local)_\n"},
		{"two others", 2, func(_, _ *reviewpost.StoredFinding) {}, " (`earlier.go`) was fixed at `head-fixed`, and 2 other findings of this class were fixed too; the review said local)_\n"},
		{"no head recorded", 0, func(_, e *reviewpost.StoredFinding) { e.FixedHeadSHA = "" }, " (`earlier.go`) was fixed (head not recorded); the review said local)_\n"},
		{"a full commit id is shortened", 0, func(_, e *reviewpost.StoredFinding) { e.FixedHeadSHA = strings.Repeat("ab", 20) }, " (`earlier.go`) was fixed at `abababababab`; the review said local)_\n"},
		{"a path cannot leave its code span", 0, func(_, e *reviewpost.StoredFinding) { e.FilePath = "a`<img src=x>\n## b" }, " (`a'<img src=x> ## b`) was fixed at `head-fixed`; the review said local)_\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, earlier := returningFinding(), fixedFinding(hash)
			f.Description = "Leaves `open."
			tc.change(&f, &earlier)
			if got := renderView(escalatedView(f, earlier, tc.others)); !strings.Contains(got, lead+tc.want) {
				t.Errorf("RenderVerdictComment() missing %q in:\n%s", lead+tc.want, got)
			}
		})
	}
}

// TestRenderVerdictComment_RethinkNoteOnEveryList proves an escalation
// reads the same where a finding is listed later or apart: carried over by
// a verdict that did not report it, which knows no count of the others.
func TestRenderVerdictComment_RethinkNoteOnEveryList(t *testing.T) {
	t.Parallel()
	f, earlier := returningFinding(), fixedFinding("earlier")
	f.LiveReported = true
	f.RethinkAfterIdentity, f.RethinkAfterHeadSHA = "earlier", "head-fixed"
	stored := []reviewpost.StoredFinding{earlier, f}
	view := reviewpost.BuildFindingsView(nil, stored)
	view.Rethink = reviewpost.RethinkCauses(stored, nil)
	want := "`returning.go`: Returning.\n  - _(repair: rethink the approach, not this place; its class, error path, came back after finding `earlier` (`earlier.go`) was fixed at `head-fixed`; the review said local)_\n"
	for name, v := range map[string]reviewpost.FindingsView{"as built": view, "for a live delivery": view.ForLiveDelivery()} {
		if got := renderView(v); !strings.Contains(got, "**Still open from earlier reviews (1):**") || !strings.Contains(got, want) {
			t.Errorf("%s: the carried-over finding's note is not %q in:\n%s", name, want, got)
		}
	}

	in := validInput()
	in.DefectClassList = 1
	in.ReviewDepth = reviewtriage.DepthDeep
	in.CounterReview = review.CounterReviewDone
	addition := classedFinding()
	addition.Source = reviewpost.FindingSourceCounterReview
	in.Findings = []reviewpost.FindingInput{addition}
	reported := reviewpost.BuildFindings(in)
	row := reviewpost.StoredFinding{Finding: reported[0], Status: reviewpost.FindingStatusOpen, RethinkAfterIdentity: "earlier"}
	if !reported[0].UnverifiedAddition() {
		t.Fatal("the addition reads checked; the test needs an unverified one")
	}
	apart := reviewpost.BuildFindingsView(reported, []reviewpost.StoredFinding{earlier, row})
	apart.Rethink = reviewpost.RethinkCauses([]reviewpost.StoredFinding{earlier, row}, nil)
	if got := renderView(apart); !strings.Contains(got, "came back after finding `earlier`") {
		t.Errorf("a finding listed apart lacks its recorded note:\n%s", got)
	}
}

// TestRenderVerdictComment_RethinkNoteWithholdsShadowOnlyPath proves a
// comment delivered live names an earlier finding no live verdict reported
// by its id alone (§30.8): its file is text only shadow reviews recorded. A
// comment kept in shadow, and one naming a finding reported live, name it.
func TestRenderVerdictComment_RethinkNoteWithholdsShadowOnlyPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		reportedLive, live bool
		wantPath           bool
	}{
		{"live, the earlier finding only shadow reviews reported", false, true, false},
		{"live, the earlier finding reported live", true, true, true},
		{"kept in shadow", false, false, true},
	} {
		earlier := fixedFinding("earlier")
		earlier.LiveReported = tc.reportedLive
		view := escalatedView(returningFinding(), earlier, 0)
		if tc.live {
			view = view.ForLiveDelivery()
		}
		got := renderView(view)
		if !strings.Contains(got, "came back after finding `earlier`") {
			t.Errorf("%s: the comment does not name the earlier finding:\n%s", tc.name, got)
		}
		if strings.Contains(got, "earlier.go") != tc.wantPath {
			t.Errorf("%s: the earlier finding's file shown = %v, want %v:\n%s", tc.name, !tc.wantPath, tc.wantPath, got)
		}
	}
	shadow := fixedFinding("earlier")
	shadow.LiveReported = false
	view := escalatedView(returningFinding(), shadow, 0)
	_ = view.ForLiveDelivery()
	if view.Rethink["returning"].FilePath != "earlier.go" {
		t.Error("ForLiveDelivery changed the view it was called on")
	}
}

// TestRenderVerdictComment_UnknownStatusNoteStaysReadable proves the note on
// a reported finding whose stored status this build does not know, which
// holds a code span, sits on an item of its own: on the description's line,
// a backtick the description leaves open would pair with the note's own.
func TestRenderVerdictComment_UnknownStatusNoteStaysReadable(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	f := classedFinding()
	f.Description = "Drops the value of `ch on shutdown."
	in.Findings = []reviewpost.FindingInput{f}
	built := reviewpost.BuildFindings(in)
	_, _, got := renderBuilt(in, []reviewpost.StoredFinding{{Finding: built[0], Status: "fix_`shipped"}})
	if want := ": Drops the value of `ch on shutdown.\n  - _(stored status `fix_'shipped`; not counted)_\n"; !strings.Contains(got, want) {
		t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
	}
}

// TestRepairScopeNeverChangesStanding proves the row's non-effect (§26.1)
// over every status, severity, kind, unread claim, rubric version and
// sticky flag: neither a scope nor an escalation changes a finding's
// standing, and a tally over them counts as it did without.
func TestRepairScopeNeverChangesStanding(t *testing.T) {
	t.Parallel()
	coverage, docsDrift := reviewpost.SentinelKindCoverage, reviewpost.SentinelKindDocsDrift
	notRead := &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadRuntimeSetting, Reference: "RETRY_LIMIT"}
	var plain, escalated []reviewpost.StoredFinding
	for _, status := range []reviewpost.FindingStatus{
		reviewpost.FindingStatusOpen, reviewpost.FindingStatusRebutted, reviewpost.FindingStatusFixRecorded, reviewpost.FindingStatusFixPending,
		reviewpost.FindingStatusFixOpen, reviewpost.FindingStatusFixMerged, reviewpost.FindingStatusFixApplied, reviewpost.FindingStatusFixed, "bogus",
	} {
		for _, kind := range []*reviewpost.SentinelKind{nil, &coverage, &docsDrift} {
			for _, unread := range []*reviewpost.CouldNotRead{nil, notRead} {
				for _, severity := range []review.RiskLevel{review.RiskLevelLow, review.RiskLevelMedium, review.RiskLevelHigh, "critical"} {
					for _, rubric := range []int{0, 2} {
						for _, sticky := range []bool{false, true} {
							base := reviewpost.StoredFinding{
								Finding: reviewpost.Finding{IdentityHash: "h", SentinelKind: kind, Severity: severity, CouldNotRead: unread},
								Status:  status, SeverityRubric: rubric, RubricBlocking: sticky,
							}
							for _, scope := range []review.RepairScope{review.RepairScopeLocal, review.RepairScopePattern, review.RepairScopeRethink} {
								f := base
								f.DefectClass, f.DefectClassVersion, f.RepairScope = review.DefectClassErrorPath, 1, scope
								f.RethinkAfterIdentity, f.RethinkAfterHeadSHA = "earlier", "head-fixed"
								f.FirstSeenAt, f.LastSeenAt = roundOne, roundTwo
								if got, want := f.Standing(), base.Standing(); got != want {
									t.Errorf("%+v: standing %q, want %q", f, got, want)
								}
								plain, escalated = append(plain, base), append(escalated, f)
							}
						}
					}
				}
			}
		}
	}
	if got, want := reviewpost.TallyOpenFindings(escalated), reviewpost.TallyOpenFindings(plain); !reflect.DeepEqual(got, want) {
		t.Errorf("the tally of escalated findings = %+v, want %+v", got, want)
	}
}

// TestVerdictFindings_RecordsWhetherItEscalated pins the history's own word
// on the rule (§21.5): true or false on every finding a whole verdict
// reported, nothing on a carried-over or answered row, whatever an earlier
// verdict recorded there, nor on any row of a verdict that is not whole; and
// the scope recorded beside it stays the reviewer's.
func TestVerdictFindings_RecordsWhetherItEscalated(t *testing.T) {
	t.Parallel()
	escalated, other := returningFinding(), returningFinding()
	escalated.RethinkAfterIdentity = "earlier"
	other.IdentityHash = "other"
	carried, answered := returningFinding(), fixedFinding("answered")
	carried.IdentityHash, carried.RethinkAfterIdentity = "carried", "earlier"
	answered.RethinkAfterIdentity = "earlier"
	stored := []reviewpost.StoredFinding{fixedFinding("earlier"), answered, escalated, other, carried}
	reported := []reviewpost.Finding{escalated.Finding, other.Finding}
	outcomes := []reviewpost.MatchedOutcome{{IdentityHash: "answered", Outcome: reviewpost.OutcomeFixed}}
	yes, no := true, false
	for _, tc := range []struct {
		whole bool
		want  map[string]*bool
	}{
		{true, map[string]*bool{"returning": &yes, "other": &no, "carried": nil, "answered": nil}},
		{false, map[string]*bool{"returning": nil, "other": nil, "carried": nil, "answered": nil}},
	} {
		got := map[string]*bool{}
		for _, r := range reviewpost.VerdictFindings(reviewpost.BuildFindingsView(reported, stored), stored, nil, tc.whole, outcomes) {
			got[r.IdentityHash] = r.RethinkEscalated
			if r.RepairScope != review.RepairScopeLocal {
				t.Errorf("whole %v: %s records scope %q, want the reviewer's local", tc.whole, r.IdentityHash, r.RepairScope)
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("whole %v: escalated = %v, want %v", tc.whole, got, tc.want)
		}
	}
}
