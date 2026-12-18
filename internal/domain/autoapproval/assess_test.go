package autoapproval_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/review"
)

// clearMerge is a pull request every criterion clears: cleanInput's
// engine facts, and every path fact read and clear.
func clearMerge() autoapproval.MergeInput {
	return autoapproval.MergeInput{
		Eligibility: cleanInput(),
		Path: autoapproval.PathFacts{
			ReviewDecisionRead: true,
			PlatformAuthored:   autoapproval.FactYes,
			OpenFindings:       autoapproval.FindingsFact{Known: true},
		},
	}
}

// buildShortfall is a read requirement set whose one check, build, the
// head leaves unsatisfied in the given way.
func buildShortfall(kind autoapproval.ShortfallKind) autoapproval.RequiredChecks {
	return autoapproval.RequiredChecks{Known: true, Shortfalls: []autoapproval.RequiredCheckShortfall{shortfall("build", 0, kind)}}
}

func entry(c autoapproval.Criterion, k autoapproval.CriterionKind, r autoapproval.Reason) autoapproval.UnmetCriterion {
	return autoapproval.UnmetCriterion{Criterion: c, Kind: k, Reason: r}
}

func buildEntry(k autoapproval.CriterionKind, r autoapproval.Reason) autoapproval.UnmetCriterion {
	return autoapproval.UnmetCriterion{Criterion: autoapproval.CriterionRequiredCheck, Kind: k, Subject: "build", Reason: r}
}

const liveReadFailed autoapproval.Reason = "this pull request's base commit could not be confirmed (a live check failed) -- try again shortly"

const verdictReadFailed autoapproval.Reason = "this pull request's review verdict could not be read"

// TestAssessMerge_RunningCIAndOpenFindingListsBoth is the row's exit:
// a pull request with CI still running and an open finding lists both,
// the finding from the review and CI as waiting, never only the first.
func TestAssessMerge_RunningCIAndOpenFindingListsBoth(t *testing.T) {
	t.Parallel()
	in := clearMerge()
	in.Eligibility.CI = autoapproval.CIPending
	in.Path.OpenFindings = autoapproval.FindingsFact{Known: true, Blocking: 1}

	got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
	want := []autoapproval.UnmetCriterion{
		entry(autoapproval.CriterionOpenFindings, autoapproval.CriterionKindReview, autoapproval.ReasonOpenFinding),
		entry(autoapproval.CriterionCI, autoapproval.CriterionKindWaiting, autoapproval.ReasonCIPending),
	}
	if !slices.Equal(got.Unmet, want) {
		t.Fatalf("AssessMerge listed %+v, want %+v", got.Unmet, want)
	}
	if got.Eligible() || got.Empty() {
		t.Errorf("Eligible() = %v, Empty() = %v, want both false", got.Eligible(), got.Empty())
	}
}

// TestAssessMerge_Kinds holds every criterion in each of its states, one
// at a time from a pull request that clears everything: the entry, its
// kind (what it waits on), its subject and its sentence.
func TestAssessMerge_Kinds(t *testing.T) {
	t.Parallel()
	const (
		unread = autoapproval.CriterionKindUnread
		rev    = autoapproval.CriterionKindReview
		failed = autoapproval.CriterionKindFailed
		wait   = autoapproval.CriterionKindWaiting
		person = autoapproval.CriterionKindNeedsPerson
	)
	tests := []struct {
		name   string
		mutate func(*autoapproval.MergeInput)
		want   autoapproval.UnmetCriterion
	}{
		{"draft", func(m *autoapproval.MergeInput) { m.Path.Draft = true }, entry(autoapproval.CriterionDraft, person, autoapproval.ReasonDraft)},
		{"sentinel-fix follow-up", func(m *autoapproval.MergeInput) { m.Path.SentinelFixFollowUp = true }, entry(autoapproval.CriterionSentinelFixFollowUp, wait, autoapproval.ReasonSentinelFixFollowUp)},
		{"handoff", func(m *autoapproval.MergeInput) { m.Path.Handoff = true }, entry(autoapproval.CriterionHandoff, person, autoapproval.ReasonHandoff)},
		{"release cut", func(m *autoapproval.MergeInput) { m.Path.ReleaseCut = true }, entry(autoapproval.CriterionReleaseCut, person, autoapproval.ReasonReleaseCut)},
		{"review decision not read", func(m *autoapproval.MergeInput) { m.Path.ReviewDecisionRead = false }, entry(autoapproval.CriterionReviewDecision, unread, autoapproval.ReasonReviewDecisionUnread)},
		{"changes requested", func(m *autoapproval.MergeInput) { m.Path.ChangesRequested = true }, entry(autoapproval.CriterionChangesRequested, person, autoapproval.ReasonChangesRequested)},
		{"not platform-authored", func(m *autoapproval.MergeInput) { m.Path.PlatformAuthored = autoapproval.FactNo }, entry(autoapproval.CriterionPlatformAuthored, person, autoapproval.ReasonNotPlatformAuthored)},
		{"platform authorship not read", func(m *autoapproval.MergeInput) { m.Path.PlatformAuthored = autoapproval.FactUnread }, entry(autoapproval.CriterionPlatformAuthored, unread, autoapproval.ReasonPlatformAuthorshipUnread)},
		{"platform authorship an unknown value", func(m *autoapproval.MergeInput) { m.Path.PlatformAuthored = "maybe" }, entry(autoapproval.CriterionPlatformAuthored, unread, autoapproval.ReasonPlatformAuthorshipUnread)},
		{"an open finding", func(m *autoapproval.MergeInput) { m.Path.OpenFindings.Blocking = 2 }, entry(autoapproval.CriterionOpenFindings, rev, autoapproval.ReasonOpenFinding)},
		{"open findings not counted", func(m *autoapproval.MergeInput) { m.Path.OpenFindings = autoapproval.FindingsFact{} }, entry(autoapproval.CriterionOpenFindings, unread, autoapproval.ReasonOpenFindingsUnread)},
		{"a finding resting on what the reviewer could not read", func(m *autoapproval.MergeInput) { m.Path.OpenFindings.CouldNotRead = 1 }, entry(autoapproval.CriterionCouldNotReadFindings, person, autoapproval.ReasonCouldNotReadFinding)},
		{"a could-not-read count not read is open_findings' alone", func(m *autoapproval.MergeInput) {
			m.Path.OpenFindings = autoapproval.FindingsFact{CouldNotRead: 3}
		}, entry(autoapproval.CriterionOpenFindings, unread, autoapproval.ReasonOpenFindingsUnread)},
		{"a dismissed finding the merge does not name", func(m *autoapproval.MergeInput) { m.Path.OpenFindings.DismissedUnnamed = 1 }, entry(autoapproval.CriterionDismissedFindings, person, autoapproval.ReasonDismissedFinding)},
		{"a dismissed count not read is open_findings' alone", func(m *autoapproval.MergeInput) {
			m.Path.OpenFindings = autoapproval.FindingsFact{DismissedUnnamed: 2}
		}, entry(autoapproval.CriterionOpenFindings, unread, autoapproval.ReasonOpenFindingsUnread)},
		{"needs-human label", func(m *autoapproval.MergeInput) { m.Eligibility.HasNeedsHumanLabel = true }, entry(autoapproval.CriterionNeedsHumanLabel, person, autoapproval.ReasonNeedsHumanLabel)},
		{"no verdict", func(m *autoapproval.MergeInput) { m.Eligibility.VerdictAssessed = false }, entry(autoapproval.CriterionVerdictCurrent, rev, autoapproval.ReasonNotAssessed)},
		{"stale verdict", func(m *autoapproval.MergeInput) { m.Eligibility.CurrentHeadSHA = "def456" }, entry(autoapproval.CriterionVerdictCurrent, rev, autoapproval.ReasonStaleVerdict)},
		{"context not recorded", func(m *autoapproval.MergeInput) { m.Eligibility.VerdictBaseRef = "" }, entry(autoapproval.CriterionVerdictCurrent, rev, autoapproval.ReasonContextUnknown)},
		{"base moved", func(m *autoapproval.MergeInput) { m.Eligibility.CurrentBaseRef = "release" }, entry(autoapproval.CriterionVerdictCurrent, rev, autoapproval.ReasonBaseMoved)},
		{"ancestor chain changed", func(m *autoapproval.MergeInput) {
			m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
		}, entry(autoapproval.CriterionVerdictCurrent, rev, autoapproval.ReasonAncestorChainChanged)},
		{"earlier policy", func(m *autoapproval.MergeInput) { m.Eligibility.VerdictPolicyVersion = 1 }, entry(autoapproval.CriterionVerdictCurrent, rev, autoapproval.ReasonPolicyVersionMismatch)},
		{"base commit unknown", func(m *autoapproval.MergeInput) { m.Eligibility.CurrentBaseSHA = "" }, entry(autoapproval.CriterionVerdictCurrent, unread, autoapproval.ReasonBaseSHAUnknown)},
		{"ancestor link unknown", func(m *autoapproval.MergeInput) {
			m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "parent"}}
		}, entry(autoapproval.CriterionVerdictCurrent, unread, autoapproval.ReasonAncestorChainUnknown)},
		{"live base read failed", func(m *autoapproval.MergeInput) { m.Path.FreshnessUnread = liveReadFailed }, entry(autoapproval.CriterionVerdictCurrent, unread, liveReadFailed)},
		{"verdict not read from the store", func(m *autoapproval.MergeInput) { m.Path.VerdictUnread = verdictReadFailed }, entry(autoapproval.CriterionVerdictCurrent, unread, verdictReadFailed)},
		{"CI read degraded", func(m *autoapproval.MergeInput) { m.Eligibility.CIConclusionDegraded = true }, entry(autoapproval.CriterionCIRead, unread, autoapproval.ReasonCIConclusionDegraded)},
		{"requirements not read", func(m *autoapproval.MergeInput) { m.Eligibility.RequiredChecks = autoapproval.RequiredChecks{} }, entry(autoapproval.CriterionRequiredChecksRead, unread, autoapproval.ReasonRequiredChecksUnknown)},
		{"required check running", func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallPending)
		}, buildEntry(wait, `required check "build" is still running at the current head`)},
		{"required check not reported", func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallMissing)
		}, buildEntry(wait, `required check "build" has not reported at the current head`)},
		{"required check failed", func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallFailed)
		}, buildEntry(failed, `required check "build" did not pass at the current head`)},
		{"required check unconfirmed", func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallUnconfirmed)
		}, buildEntry(unread, `required check "build" could not be confirmed at the current head (its commit statuses were not all read)`)},
		{"required check poster unknown", func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallPosterUnknown)
		}, buildEntry(unread, `required check "build" could not be confirmed at the current head (who posted its commit status could not be read)`)},
		{"required check App unknown", func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallAppUnknown)
		}, buildEntry(unread, `required check "build" could not be confirmed at the current head (the App that posted its commit status could not be identified)`)},
		{"required check replaced", func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallReplaced)
		}, buildEntry(unread, `required check "build" could not be confirmed at the current head (its latest commit status came from another source, which does not count, over an earlier one that may be the App's)`)},
		{"CI failed", func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIFailed }, entry(autoapproval.CriterionCI, failed, autoapproval.ReasonCIFailed)},
		{"CI running", func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIPending }, entry(autoapproval.CriterionCI, wait, autoapproval.ReasonCIPending)},
		{"CI with no result", func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CINoResult }, entry(autoapproval.CriterionCI, person, autoapproval.ReasonCINoResult)},
		{"CI not read", func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIUnread }, entry(autoapproval.CriterionCI, unread, autoapproval.ReasonCIUnread)},
		{"CI an unknown state", func(m *autoapproval.MergeInput) { m.Eligibility.CI = "queued" }, entry(autoapproval.CriterionCI, unread, autoapproval.ReasonCIUnread)},
		{"class not auto", func(m *autoapproval.MergeInput) { m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman }, entry(autoapproval.CriterionShippable, rev, autoapproval.ReasonNotShippableAuto)},
		{"diff too large", func(m *autoapproval.MergeInput) { m.Eligibility.ChangedFileCount = 21 }, entry(autoapproval.CriterionDiffSize, person, autoapproval.ReasonDiffTooLarge)},
		{"blast radius not read", func(m *autoapproval.MergeInput) { m.Eligibility.TouchedBlastRadiusKnown = false }, entry(autoapproval.CriterionBlastRadiusRead, unread, autoapproval.ReasonBlastRadiusUnknown)},
		{"sensitive path", func(m *autoapproval.MergeInput) {
			m.Eligibility.TouchedBlastRadius = []review.Tag{review.TagMigrations}
		}, entry(autoapproval.CriterionSensitivePath, person, autoapproval.ReasonSensitivePathTouched)},
	}
	covered := map[autoapproval.Criterion]bool{}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := clearMerge()
			tc.mutate(&in)
			got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
			if want := []autoapproval.UnmetCriterion{tc.want}; !slices.Equal(got.Unmet, want) {
				t.Errorf("AssessMerge listed %+v, want %+v", got.Unmet, want)
			}
		})
		covered[tc.want.Criterion] = true
	}
	for _, c := range autoapproval.Criteria() {
		if !covered[c] {
			t.Errorf("criterion %q has no row in this table", c)
		}
	}
	if baseline := autoapproval.AssessMerge(clearMerge(), autoapproval.DefaultEligibilityConfig()); !baseline.Empty() {
		t.Errorf("the baseline lists %+v, want nothing", baseline.Unmet)
	}
}

// TestAssessMerge_ExclusionsListedAlone pins that a pull request an
// exclusion holds for lists that one entry, however much else fails,
// and that the exclusions rank draft, sentinel fix, handoff, release cut.
func TestAssessMerge_ExclusionsListedAlone(t *testing.T) {
	t.Parallel()
	failing := func() autoapproval.MergeInput {
		var in autoapproval.MergeInput // every fact unread
		in.Path.ChangesRequested = true
		in.Eligibility.HasNeedsHumanLabel = true
		in.Eligibility.CI = autoapproval.CIFailed
		in.Eligibility.ChangedFileCount = 500
		in.Accepted = true
		return in
	}
	tests := []struct {
		name string
		set  func(*autoapproval.PathFacts)
		want autoapproval.Criterion
	}{
		{"draft", func(p *autoapproval.PathFacts) { p.Draft = true }, autoapproval.CriterionDraft},
		{"sentinel-fix follow-up", func(p *autoapproval.PathFacts) { p.SentinelFixFollowUp = true }, autoapproval.CriterionSentinelFixFollowUp},
		{"handoff", func(p *autoapproval.PathFacts) { p.Handoff = true }, autoapproval.CriterionHandoff},
		{"release cut", func(p *autoapproval.PathFacts) { p.ReleaseCut = true }, autoapproval.CriterionReleaseCut},
		{"all four: the draft", func(p *autoapproval.PathFacts) {
			p.Draft, p.SentinelFixFollowUp, p.Handoff, p.ReleaseCut = true, true, true, true
		}, autoapproval.CriterionDraft},
		{"sentinel fix, handoff and release cut: the sentinel fix", func(p *autoapproval.PathFacts) {
			p.SentinelFixFollowUp, p.Handoff, p.ReleaseCut = true, true, true
		}, autoapproval.CriterionSentinelFixFollowUp},
		{"handoff and release cut: the handoff", func(p *autoapproval.PathFacts) { p.Handoff, p.ReleaseCut = true, true }, autoapproval.CriterionHandoff},
	}
	for _, tc := range tests {
		in := failing()
		tc.set(&in.Path)
		got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
		if len(got.Unmet) != 1 || got.Unmet[0].Criterion != tc.want || got.Unmet[0].Waived {
			t.Errorf("%s: AssessMerge listed %+v, want %q alone, not waived", tc.name, got.Unmet, tc.want)
		}
		if got.Eligible() || got.EngineClearIgnoringLabel() {
			t.Errorf("%s: Eligible() = %v, EngineClearIgnoringLabel() = %v, want both false", tc.name, got.Eligible(), got.EngineClearIgnoringLabel())
		}
	}
}

// TestAssessMerge_DegradedCIKeepsConfirmedFailure pins the CI pair: a
// half read lists ci_read, and lists ci beside it only for a confirmed
// failure, the one state a half read can still establish.
func TestAssessMerge_DegradedCIKeepsConfirmedFailure(t *testing.T) {
	t.Parallel()
	read := entry(autoapproval.CriterionCIRead, autoapproval.CriterionKindUnread, autoapproval.ReasonCIConclusionDegraded)
	tests := []struct {
		state autoapproval.CIState
		want  []autoapproval.UnmetCriterion
	}{
		{autoapproval.CIFailed, []autoapproval.UnmetCriterion{read, entry(autoapproval.CriterionCI, autoapproval.CriterionKindFailed, autoapproval.ReasonCIFailed)}},
		{autoapproval.CIPending, []autoapproval.UnmetCriterion{read}},
		{autoapproval.CINoResult, []autoapproval.UnmetCriterion{read}},
		{autoapproval.CIUnread, []autoapproval.UnmetCriterion{read}},
		{autoapproval.CIPassed, []autoapproval.UnmetCriterion{read}},
	}
	for _, tc := range tests {
		in := clearMerge()
		in.Eligibility.CIConclusionDegraded = true
		in.Eligibility.CI = tc.state
		got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
		if !slices.Equal(got.Unmet, tc.want) {
			t.Errorf("degraded, CI %q: listed %+v, want %+v", tc.state, got.Unmet, tc.want)
		}
	}
}

// TestAssessMerge_ZeroValueFailsClosed pins that a caller who fills in
// nothing gets a refusal listing every fact it did not read, never an
// eligible pull request, and that the single-reason answer is the one it
// always was.
func TestAssessMerge_ZeroValueFailsClosed(t *testing.T) {
	t.Parallel()
	cfg := autoapproval.DefaultEligibilityConfig()
	got := autoapproval.AssessMerge(autoapproval.MergeInput{}, cfg)
	want := []autoapproval.UnmetCriterion{
		entry(autoapproval.CriterionReviewDecision, autoapproval.CriterionKindUnread, autoapproval.ReasonReviewDecisionUnread),
		entry(autoapproval.CriterionPlatformAuthored, autoapproval.CriterionKindUnread, autoapproval.ReasonPlatformAuthorshipUnread),
		entry(autoapproval.CriterionOpenFindings, autoapproval.CriterionKindUnread, autoapproval.ReasonOpenFindingsUnread),
		entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonNotAssessed),
		entry(autoapproval.CriterionRequiredChecksRead, autoapproval.CriterionKindUnread, autoapproval.ReasonRequiredChecksUnknown),
		entry(autoapproval.CriterionCI, autoapproval.CriterionKindUnread, autoapproval.ReasonCIUnread),
		entry(autoapproval.CriterionBlastRadiusRead, autoapproval.CriterionKindUnread, autoapproval.ReasonBlastRadiusUnknown),
	}
	if !slices.Equal(got.Unmet, want) {
		t.Errorf("AssessMerge(zero) listed %+v, want %+v", got.Unmet, want)
	}
	if got.Eligible() || got.ViaAcceptance() || got.Empty() {
		t.Errorf("AssessMerge(zero): Eligible %v, ViaAcceptance %v, Empty %v, want all false", got.Eligible(), got.ViaAcceptance(), got.Empty())
	}
	if eligible, reason := autoapproval.ComputeEligible(autoapproval.EligibilityInput{}, cfg); eligible || reason != autoapproval.ReasonNotAssessed {
		t.Errorf("ComputeEligible(zero) = (%v, %q), want (false, %q)", eligible, reason, autoapproval.ReasonNotAssessed)
	}
	// The CI state alone at its zero value: not read, never passed.
	in := clearMerge()
	in.Eligibility.CI = ""
	if eligible, reason := autoapproval.ComputeEligible(in.Eligibility, cfg); eligible || reason != autoapproval.ReasonCINotGreen {
		t.Errorf("ComputeEligible(CI unset) = (%v, %q), want (false, %q)", eligible, reason, autoapproval.ReasonCINotGreen)
	}
}

// TestAssessMerge_WaiverLiftsExactlyTheTable pins §21.1b's waiver as
// data: with an applicable acceptance, the verdict's class, the diff size
// and the findings resting on what the reviewer could not read (§26.1)
// are waived and nothing else is, across every criterion that can be
// listed. A criterion added to the waivable table changes this test's
// want, and says so.
func TestAssessMerge_WaiverLiftsExactlyTheTable(t *testing.T) {
	t.Parallel()
	waivable := map[autoapproval.Criterion]bool{
		autoapproval.CriterionShippable:            true,
		autoapproval.CriterionDiffSize:             true,
		autoapproval.CriterionCouldNotReadFindings: true,
		autoapproval.CriterionDismissedFindings:    true,
	}
	// A: a current verdict, so the class is read, and every other
	// criterion that can stand beside it.
	a := clearMerge()
	a.Accepted = true
	a.Path.ReviewDecisionRead = false
	a.Path.ChangesRequested = true
	a.Path.PlatformAuthored = autoapproval.FactNo
	a.Path.OpenFindings.Blocking = 1
	a.Path.OpenFindings.CouldNotRead = 1
	a.Path.OpenFindings.DismissedUnnamed = 1
	a.Eligibility.HasNeedsHumanLabel = true
	a.Eligibility.RequiredChecks = autoapproval.RequiredChecks{}
	a.Eligibility.CI = autoapproval.CIPending
	a.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
	a.Eligibility.ChangedFileCount = 300
	a.Eligibility.TouchedBlastRadiusKnown = false
	a.Eligibility.TouchedBlastRadius = []review.Tag{review.TagAuth}
	// B: the criteria A cannot hold at once with it.
	b := clearMerge()
	b.Accepted = true
	b.Eligibility.CurrentHeadSHA = "def456"
	b.Eligibility.CIConclusionDegraded = true
	b.Eligibility.CI = autoapproval.CIFailed
	b.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallFailed)

	listed := map[autoapproval.Criterion]bool{}
	for _, in := range []autoapproval.MergeInput{a, b} {
		for _, u := range autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig()).Unmet {
			listed[u.Criterion] = true
			if u.Waived != waivable[u.Criterion] {
				t.Errorf("%q: Waived = %v, want %v", u.Criterion, u.Waived, waivable[u.Criterion])
			}
		}
	}
	for _, c := range autoapproval.Criteria() {
		switch c {
		case autoapproval.CriterionDraft, autoapproval.CriterionSentinelFixFollowUp, autoapproval.CriterionHandoff, autoapproval.CriterionReleaseCut:
			continue // TestAssessMerge_ExclusionsListedAlone, with an acceptance
		}
		if !listed[c] {
			t.Errorf("%q was never listed, so its waiver is untested", c)
		}
	}
	// Without an acceptance nothing is waived.
	a.Accepted = false
	for _, u := range autoapproval.AssessMerge(a, autoapproval.DefaultEligibilityConfig()).Unmet {
		if u.Waived {
			t.Errorf("%q waived without an acceptance", u.Criterion)
		}
	}
}

// TestAssessMerge_ViaAcceptance pins the three answers an acceptance
// gives: eligible only through it, eligible on the engine's own
// judgment, or still refused by an entry it cannot waive.
func TestAssessMerge_ViaAcceptance(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                           string
		mutate                         func(*autoapproval.MergeInput)
		eligible, viaAcceptance, empty bool
	}{
		{"accepted, the class waived", func(m *autoapproval.MergeInput) {
			m.Accepted = true
			m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
		}, true, true, false},
		{"accepted, both waived", func(m *autoapproval.MergeInput) {
			m.Accepted = true
			m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
			m.Eligibility.ChangedFileCount = 300
		}, true, true, false},
		{"accepted, nothing to waive", func(m *autoapproval.MergeInput) { m.Accepted = true }, true, false, true},
		{"not accepted, the class", func(m *autoapproval.MergeInput) {
			m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
		}, false, false, false},
		{"accepted, the class waived, CI running", func(m *autoapproval.MergeInput) {
			m.Accepted = true
			m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
			m.Eligibility.CI = autoapproval.CIPending
		}, false, false, false},
		{"accepted, the class waived, a sensitive path", func(m *autoapproval.MergeInput) {
			m.Accepted = true
			m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
			m.Eligibility.TouchedBlastRadius = []review.Tag{review.TagContracts}
		}, false, false, false},
	}
	for _, tc := range tests {
		in := clearMerge()
		tc.mutate(&in)
		got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
		if got.Eligible() != tc.eligible || got.ViaAcceptance() != tc.viaAcceptance || got.Empty() != tc.empty {
			t.Errorf("%s: Eligible %v, ViaAcceptance %v, Empty %v, want %v, %v, %v (listed %+v)",
				tc.name, got.Eligible(), got.ViaAcceptance(), got.Empty(), tc.eligible, tc.viaAcceptance, tc.empty, got.Unmet)
		}
	}
}

// TestAssessMerge_AcceptedStaysNotEmpty pins the inbox's ready_to_merge
// rule: an accepted pull request is eligible, yet it lists what the
// acceptance waived, so it is never empty and never reads as one the
// engine cleared on its own.
func TestAssessMerge_AcceptedStaysNotEmpty(t *testing.T) {
	t.Parallel()
	in := clearMerge()
	in.Accepted = true
	in.Eligibility.ChangedFileCount = 300
	got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
	want := []autoapproval.UnmetCriterion{{
		Criterion: autoapproval.CriterionDiffSize, Kind: autoapproval.CriterionKindNeedsPerson,
		Reason: autoapproval.ReasonDiffTooLarge, Waived: true,
	}}
	if !slices.Equal(got.Unmet, want) {
		t.Fatalf("listed %+v, want %+v", got.Unmet, want)
	}
	if got.Empty() || !got.Eligible() {
		t.Errorf("Empty() = %v, Eligible() = %v, want false and true", got.Empty(), got.Eligible())
	}
}

// TestAssessMerge_StaleVerdictBeatsLiveReadFailure pins freshness as one
// entry: a verdict about another commit is listed as such, and the live
// base read that failed beside it is not listed a second time.
func TestAssessMerge_StaleVerdictBeatsLiveReadFailure(t *testing.T) {
	t.Parallel()
	in := clearMerge()
	in.Eligibility.CurrentHeadSHA = "def456"
	in.Path.FreshnessUnread = liveReadFailed
	got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
	want := []autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonStaleVerdict)}
	if !slices.Equal(got.Unmet, want) {
		t.Errorf("listed %+v, want %+v", got.Unmet, want)
	}
}

// TestAssessMerge_ClassReadOnlyFromAVerdictAboutThisHead pins when the
// verdict's class is listed: never for a verdict about another commit or
// under other rules, whose class is about other code; beside a moved
// base or ancestor chain, or a failed live read of them, since that
// verdict still judged this head (the Merge click's probe, which read
// the recorded base and chain, has always named its class first).
func TestAssessMerge_ClassReadOnlyFromAVerdictAboutThisHead(t *testing.T) {
	t.Parallel()
	class := entry(autoapproval.CriterionShippable, autoapproval.CriterionKindReview, autoapproval.ReasonNotShippableAuto)
	tests := []struct {
		name   string
		mutate func(*autoapproval.MergeInput)
		want   []autoapproval.UnmetCriterion
	}{
		{"an earlier policy", func(m *autoapproval.MergeInput) { m.Eligibility.VerdictPolicyVersion = 1 },
			[]autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonPolicyVersionMismatch)}},
		{"another head", func(m *autoapproval.MergeInput) { m.Eligibility.CurrentHeadSHA = "def456" },
			[]autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonStaleVerdict)}},
		{"another base branch", func(m *autoapproval.MergeInput) { m.Eligibility.CurrentBaseRef = "release" },
			[]autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonBaseMoved)}},
		{"no context recorded", func(m *autoapproval.MergeInput) { m.Eligibility.VerdictBaseRef = "" },
			[]autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonContextUnknown)}},
		{"the base rewritten", func(m *autoapproval.MergeInput) { m.Eligibility.CurrentBaseSHA = "base-rewritten" },
			[]autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonBaseMoved), class}},
		{"the live base commit unknown", func(m *autoapproval.MergeInput) { m.Eligibility.CurrentBaseSHA = "" },
			[]autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindUnread, autoapproval.ReasonBaseSHAUnknown), class}},
		{"the live base read failed", func(m *autoapproval.MergeInput) { m.Path.FreshnessUnread = liveReadFailed },
			[]autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindUnread, liveReadFailed), class}},
		{"the ancestor moved", func(m *autoapproval.MergeInput) {
			m.Eligibility.VerdictAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
			m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p2"}}
		}, []autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonAncestorChainChanged), class}},
		{"the stack restructured", func(m *autoapproval.MergeInput) {
			m.Eligibility.VerdictAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
			m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "other", SHA: "p1"}}
		}, []autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindReview, autoapproval.ReasonAncestorChainChanged), class}},
		{"a live ancestor link unknown", func(m *autoapproval.MergeInput) {
			m.Eligibility.VerdictAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
			m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "parent"}}
		}, []autoapproval.UnmetCriterion{entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindUnread, autoapproval.ReasonAncestorChainUnknown), class}},
	}
	for _, tc := range tests {
		in := clearMerge()
		in.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
		tc.mutate(&in)
		got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
		if !slices.Equal(got.Unmet, tc.want) {
			t.Errorf("%s: listed %+v, want %+v", tc.name, got.Unmet, tc.want)
		}
	}
}

// TestAssessMerge_RequiredCheckEntriesNameTheirCheck pins one entry per
// unsatisfied required check, its name as the subject, and the
// single-reason answer joining them as it always did.
func TestAssessMerge_RequiredCheckEntriesNameTheirCheck(t *testing.T) {
	t.Parallel()
	in := clearMerge()
	in.Eligibility.RequiredChecks = autoapproval.ReadRequiredChecks(
		[]autoapproval.RequiredCheck{{Name: "lint"}, {Name: "build"}},
		[]autoapproval.HeadCheck{{Name: "lint", Source: autoapproval.CheckSourceCheckRun, State: autoapproval.CheckStatePending}},
		true)
	got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
	want := []autoapproval.UnmetCriterion{
		buildEntry(autoapproval.CriterionKindWaiting, `required check "build" has not reported at the current head`),
		{Criterion: autoapproval.CriterionRequiredCheck, Kind: autoapproval.CriterionKindWaiting, Subject: "lint", Reason: `required check "lint" is still running at the current head`},
	}
	if !slices.Equal(got.Unmet, want) {
		t.Fatalf("listed %+v, want %+v", got.Unmet, want)
	}
	_, reason := autoapproval.ComputeEligible(in.Eligibility, autoapproval.DefaultEligibilityConfig())
	if wantReason := autoapproval.Reason(string(want[0].Reason) + "; " + string(want[1].Reason)); reason != wantReason {
		t.Errorf("ComputeEligible reason = %q, want %q", reason, wantReason)
	}
}

// TestAssessMerge_EngineClearIgnoringLabel pins §21.2's contested
// signal: the engine alone clears the pull request, its label set aside
// and no acceptance counted, whatever the path conditions say; never for
// an excluded pull request.
func TestAssessMerge_EngineClearIgnoringLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*autoapproval.MergeInput)
		want   bool
	}{
		{"clear", func(*autoapproval.MergeInput) {}, true},
		{"the label alone", func(m *autoapproval.MergeInput) { m.Eligibility.HasNeedsHumanLabel = true }, true},
		{"the label and changes requested", func(m *autoapproval.MergeInput) {
			m.Eligibility.HasNeedsHumanLabel = true
			m.Path.ChangesRequested = true
		}, true},
		{"not platform-authored", func(m *autoapproval.MergeInput) { m.Path.PlatformAuthored = autoapproval.FactNo }, true},
		{"CI running", func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIPending }, false},
		{"the class waived by an acceptance", func(m *autoapproval.MergeInput) {
			m.Accepted = true
			m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
		}, false},
		{"the live base read failed", func(m *autoapproval.MergeInput) { m.Path.FreshnessUnread = liveReadFailed }, false},
		{"a handoff", func(m *autoapproval.MergeInput) { m.Path.Handoff = true }, false},
	}
	for _, tc := range tests {
		in := clearMerge()
		tc.mutate(&in)
		if got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig()).EngineClearIgnoringLabel(); got != tc.want {
			t.Errorf("%s: EngineClearIgnoringLabel() = %v, want %v", tc.name, got, tc.want)
		}
	}
	// An entry this build does not know is never read as clear.
	unknown := autoapproval.MergeAssessment{Unmet: []autoapproval.UnmetCriterion{{Criterion: "from_a_newer_build"}}}
	if unknown.EngineClearIgnoringLabel() {
		t.Error("EngineClearIgnoringLabel() = true over an unknown criterion, want false")
	}
}

// TestCriteria_OrderIsListOrder pins the identifiers, their order, and
// that AssessMerge lists in that order.
func TestCriteria_OrderIsListOrder(t *testing.T) {
	t.Parallel()
	want := []autoapproval.Criterion{
		"draft", "sentinel_fix_follow_up", "handoff", "release_cut",
		"review_decision", "changes_requested", "platform_authored", "open_findings", "could_not_read_findings",
		"dismissed_findings", "needs_human_label", "verdict_current", "ci_read", "required_checks_read", "required_check", "ci",
		"shippable", "diff_size", "blast_radius_read", "sensitive_path",
	}
	got := autoapproval.Criteria()
	if !slices.Equal(got, want) {
		t.Fatalf("Criteria() = %v, want %v", got, want)
	}
	got[0] = "mutated"
	if autoapproval.Criteria()[0] != "draft" {
		t.Error("Criteria() returned a shared slice")
	}

	in := clearMerge()
	in.Path.ChangesRequested = true
	in.Path.OpenFindings.Blocking = 1
	in.Eligibility.HasNeedsHumanLabel = true
	in.Eligibility.CIConclusionDegraded = true
	in.Eligibility.CI = autoapproval.CIFailed
	in.Eligibility.RequiredChecks = buildShortfall(autoapproval.ShortfallPending)
	in.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
	in.Eligibility.ChangedFileCount = 300
	in.Eligibility.TouchedBlastRadiusKnown = false
	in.Eligibility.TouchedBlastRadius = []review.Tag{review.TagAuth}
	var listed []autoapproval.Criterion
	for _, u := range autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig()).Unmet {
		listed = append(listed, u.Criterion)
	}
	wantListed := []autoapproval.Criterion{
		"changes_requested", "open_findings", "needs_human_label", "ci_read", "required_check", "ci",
		"shippable", "diff_size", "blast_radius_read", "sensitive_path",
	}
	if !slices.Equal(listed, wantListed) {
		t.Errorf("listed %v, want %v", listed, wantListed)
	}
}

// TestMergeAssessment_Text pins the refusal text: every entry that
// refuses, in order, the waived ones left out.
func TestMergeAssessment_Text(t *testing.T) {
	t.Parallel()
	in := clearMerge()
	in.Accepted = true
	in.Path.ChangesRequested = true
	in.Eligibility.CI = autoapproval.CIPending
	in.Eligibility.ChangedFileCount = 300
	got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig()).Text()
	want := string(autoapproval.ReasonChangesRequested) + "; " + string(autoapproval.ReasonCIPending)
	if got != want {
		t.Errorf("Text() = %q, want %q", got, want)
	}
	in = clearMerge()
	in.Accepted = true
	in.Eligibility.ChangedFileCount = 300
	if got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig()).Text(); got != "" {
		t.Errorf("Text() of an eligible assessment = %q, want empty", got)
	}
}

// TestComputeEligible_EveryCIStateReadsNotGreen pins the single-reason
// answer for each CI state the boolean used to fold together.
func TestComputeEligible_EveryCIStateReadsNotGreen(t *testing.T) {
	t.Parallel()
	for _, state := range []autoapproval.CIState{autoapproval.CIFailed, autoapproval.CIPending, autoapproval.CINoResult, autoapproval.CIUnread, "queued"} {
		in := cleanInput()
		in.CI = state
		eligible, reason := autoapproval.ComputeEligible(in, autoapproval.DefaultEligibilityConfig())
		if eligible || reason != autoapproval.ReasonCINotGreen {
			t.Errorf("CI %q: ComputeEligible = (%v, %q), want (false, %q)", state, eligible, reason, autoapproval.ReasonCINotGreen)
		}
	}
}

// TestAssessMerge_VerdictUnreadStandsForTheVerdict pins the store-error
// fact: a verdict that could not be read is listed unread in place of
// whatever freshness or class the input carries, and every other
// criterion is still read.
func TestAssessMerge_VerdictUnreadStandsForTheVerdict(t *testing.T) {
	t.Parallel()
	in := clearMerge()
	in.Path.VerdictUnread = verdictReadFailed
	in.Path.FreshnessUnread = liveReadFailed
	in.Eligibility.CurrentHeadSHA = "def456"
	in.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
	in.Eligibility.CI = autoapproval.CIPending
	got := autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig())
	want := []autoapproval.UnmetCriterion{
		entry(autoapproval.CriterionVerdictCurrent, autoapproval.CriterionKindUnread, verdictReadFailed),
		entry(autoapproval.CriterionCI, autoapproval.CriterionKindWaiting, autoapproval.ReasonCIPending),
	}
	if !slices.Equal(got.Unmet, want) {
		t.Errorf("listed %+v, want %+v", got.Unmet, want)
	}
	if got.EngineClearIgnoringLabel() {
		t.Error("EngineClearIgnoringLabel() = true with the verdict unread, want false")
	}
}

// TestAssessMerge_CouldNotReadFindingsWaitOnAPerson pins the live
// criterion for findings resting on what the reviewer could not read
// (§26.1), whatever class the latest verdict was given: on an auto verdict
// with nothing else unmet it alone refuses, as needs_person; an applicable
// acceptance waives it, so a person's Merge click goes through as an
// acceptance; and without one -- the auto-merge worker never passes one --
// it refuses.
func TestAssessMerge_CouldNotReadFindingsWaitOnAPerson(t *testing.T) {
	t.Parallel()
	cfg := autoapproval.DefaultEligibilityConfig()
	in := clearMerge()
	in.Path.OpenFindings.CouldNotRead = 2

	refused := autoapproval.AssessMerge(in, cfg)
	if refused.Eligible() || refused.Empty() || len(refused.Unmet) != 1 || refused.Unmet[0].Criterion != autoapproval.CriterionCouldNotReadFindings || refused.Unmet[0].Kind != autoapproval.CriterionKindNeedsPerson || refused.Unmet[0].Waived {
		t.Errorf("without an acceptance: %+v, want only could_not_read_findings, needs_person, unwaived", refused.Unmet)
	}
	in.Accepted = true
	accepted := autoapproval.AssessMerge(in, cfg)
	if !accepted.Eligible() || !accepted.ViaAcceptance() || accepted.Empty() {
		t.Errorf("with an acceptance: Eligible %v, ViaAcceptance %v, Empty %v; want true, true, false (%+v)", accepted.Eligible(), accepted.ViaAcceptance(), accepted.Empty(), accepted.Unmet)
	}
}

// TestAssessMerge_DismissedFindingsWaitOnANamingPerson pins the live
// criterion for the dismissed findings (§26.1, a person's rebuttal): on an
// auto verdict with nothing else unmet, a dismissed finding the merge does
// not name alone refuses, as needs_person; once the merge names every one
// (DismissedUnnamed 0, a person's click) nothing is listed; an applicable
// acceptance waives it, so a person's click without names goes through as
// an acceptance; and the auto-merge worker, which names none and passes no
// acceptance, is refused.
func TestAssessMerge_DismissedFindingsWaitOnANamingPerson(t *testing.T) {
	t.Parallel()
	cfg := autoapproval.DefaultEligibilityConfig()
	dismissed := []string{"h1", "h2"}
	acceptedAt := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	rebuttedAt := map[string]time.Time{"h1": acceptedAt.Add(-time.Hour), "h2": acceptedAt.Add(time.Minute)}
	for _, tc := range []struct {
		name         string
		named        []string
		accepted     bool
		wantListed   bool
		wantEligible bool
		wantVia      bool
	}{
		{"the worker: none named, no acceptance", nil, false, true, false, false},
		{"a click naming one of two", []string{"h2"}, false, true, false, false},
		{"a click naming both", []string{"h1", "h2"}, false, false, true, false},
		{"a click naming both, and a name that matches none", []string{"h2", "h9", "h1"}, false, false, true, false},
		{"a click naming none, with an applicable acceptance", nil, true, true, true, true},
		{"a click naming none, with an acceptance recorded before h2's rebuttal", nil, true, true, false, false},
		{"a click naming h2, with an acceptance recorded before h2's rebuttal", []string{"h2"}, true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := clearMerge()
			in.Accepted = tc.accepted
			in.Path.OpenFindings.DismissedUnnamed = autoapproval.UnnamedDismissed(dismissed, tc.named)
			wantWaived := tc.accepted
			if strings.Contains(tc.name, "before h2's rebuttal") {
				in.Path.OpenFindings.DismissedAfterAcceptance = autoapproval.UnnamedDismissedAfter(dismissed, tc.named, rebuttedAt, acceptedAt)
				wantWaived = tc.wantEligible
			}
			got := autoapproval.AssessMerge(in, cfg)
			listed := len(got.Unmet) == 1 && got.Unmet[0].Criterion == autoapproval.CriterionDismissedFindings &&
				got.Unmet[0].Kind == autoapproval.CriterionKindNeedsPerson && got.Unmet[0].Waived == wantWaived
			if listed != tc.wantListed || (!tc.wantListed && !got.Empty()) || got.Eligible() != tc.wantEligible || got.ViaAcceptance() != tc.wantVia {
				t.Errorf("listed %+v: Eligible %v, ViaAcceptance %v; want listed %v, eligible %v, via acceptance %v",
					got.Unmet, got.Eligible(), got.ViaAcceptance(), tc.wantListed, tc.wantEligible, tc.wantVia)
			}
		})
	}
}

// TestUnnamedDismissed pins the click's count of the dismissed findings it
// does not name: each by its own hash, a name matching none naming nothing,
// a prefix naming nothing.
func TestUnnamedDismissed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dismissed, named []string
		want             int
	}{
		{nil, nil, 0},
		{[]string{"a"}, nil, 1},
		{[]string{"a", "b"}, []string{"b"}, 1},
		{[]string{"a", "b"}, []string{"b", "a"}, 0},
		{[]string{"a", "b"}, []string{"c"}, 2},
		{[]string{"abc"}, []string{"ab"}, 1},
		{nil, []string{"a"}, 0},
	} {
		if got := autoapproval.UnnamedDismissed(tc.dismissed, tc.named); got != tc.want {
			t.Errorf("UnnamedDismissed(%v, %v) = %d, want %d", tc.dismissed, tc.named, got, tc.want)
		}
	}
}

// TestUnnamedDismissedAfter pins which unnamed rebuttals an acceptance
// cannot have seen: one recorded after it, or with no time recorded; one
// recorded at its instant or before it can be waived, and a named one is
// never counted.
func TestUnnamedDismissedAfter(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	rebutted := map[string]time.Time{"before": at.Add(-time.Second), "same": at, "after": at.Add(time.Second), "zero": {}}
	for _, tc := range []struct {
		dismissed, named []string
		want             int
	}{
		{[]string{"before", "same"}, nil, 0},
		{[]string{"after"}, nil, 1},
		{[]string{"zero"}, nil, 1},
		{[]string{"missing"}, nil, 1},
		{[]string{"after", "before"}, []string{"after"}, 0},
		{[]string{"after", "zero", "before"}, []string{"zero"}, 1},
	} {
		if got := autoapproval.UnnamedDismissedAfter(tc.dismissed, tc.named, rebutted, at); got != tc.want {
			t.Errorf("UnnamedDismissedAfter(%v, %v) = %d, want %d", tc.dismissed, tc.named, got, tc.want)
		}
	}
}
