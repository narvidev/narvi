package autoapproval

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
)

// This file keeps a frozen copy of the sequential merge decision that
// AssessMerge replaced, and pins the one against the other over a grid.
// It is internal to the package so the copy can call the helpers the
// original called (CheckFreshness, requiredChecksReason), which keep
// their own tests. Never edit the two frozen functions to follow a
// change in AssessMerge: a change of policy shows up here as a failing
// grid row, and is made in both on purpose, saying why.
//
// Changes made on purpose since:
//
//   - §26.1, the findings resting on what the reviewer could not read: a
//     path condition after the open findings, refusing while any such
//     finding is open, lifted by an applicable acceptance as the class is.
//     It holds the pull request live, whatever class the latest verdict
//     was given, for a finding a verdict recorded after it (a late post of
//     an older attempt). frozenMergeDecision gains that condition, and
//     the grid a dimension that decides it.
//   - §26.1, the dismissed findings (a person's rebuttal): a path
//     condition after those, refusing while any dismissed finding is one
//     the merge does not name, lifted by an applicable acceptance as the
//     class is, but only for the rebuttals recorded at or before it (the
//     owner's decision of 2026-12-18). The auto-merge worker names none and honours no
//     acceptance, so it never merges such a pull request; a person's click
//     merges it by naming every one. frozenMergeDecision gains that
//     condition, and the grid a dimension that decides it; every case
//     without a dismissed finding decides as before.

// frozenEngine is computeEligibleCore as it stood before AssessMerge,
// verbatim but for its comments and CI: `!in.CIGreen` reads
// `in.CI != CIPassed`, the boolean's one true value being CIPassed.
func frozenEngine(in EligibilityInput, cfg EligibilityConfig, waiveHumanJudgment bool) (eligible bool, reason Reason, viaAcceptance bool) {
	if in.HasNeedsHumanLabel {
		return false, ReasonNeedsHumanLabel, false
	}
	if reason := CheckFreshness(in.Freshness()); reason != ReasonNone {
		return false, reason, false
	}
	if in.CIConclusionDegraded {
		return false, ReasonCIConclusionDegraded, false
	}
	if !in.RequiredChecks.Known {
		return false, ReasonRequiredChecksUnknown, false
	}
	if len(in.RequiredChecks.Shortfalls) > 0 {
		return false, requiredChecksReason(in.RequiredChecks.Shortfalls), false
	}
	if in.CI != CIPassed {
		return false, ReasonCINotGreen, false
	}
	shippableFailed := in.Verdict.Shippable != review.ShippableAuto
	if shippableFailed && !waiveHumanJudgment {
		return false, ReasonNotShippableAuto, false
	}
	diffTooLarge := in.ChangedFileCount > cfg.MaxFilesChanged
	if diffTooLarge && !waiveHumanJudgment {
		return false, ReasonDiffTooLarge, false
	}
	if !in.TouchedBlastRadiusKnown {
		return false, ReasonBlastRadiusUnknown, false
	}
	for _, tag := range in.TouchedBlastRadius {
		for _, sensitive := range cfg.SensitiveTags {
			if tag == sensitive {
				return false, ReasonSensitivePathTouched, false
			}
		}
	}
	switch {
	case shippableFailed:
		return true, ReasonNotShippableAuto, true
	case diffTooLarge:
		return true, ReasonDiffTooLarge, true
	default:
		return true, ReasonNone, false
	}
}

// frozenMergeDecision is the Merge click's sequential decision as it
// stood before AssessMerge (internal/app/decisioninbox's revalidateCore),
// over the domain's facts: the exclusions, the path conditions, the
// probe (the engine with the verdict's recorded base and chain standing
// in for the live ones, and a failed requirements read standing in as
// "requiring nothing"), the live read's failure, then the engine. It
// answers with the criterion of the first refusal. Two facts the click
// never read are taken as the inbox reads them: the release cut, an
// exclusion there (and on every path since this assessment), and an
// open-findings count that could not be read, which fails closed there
// (the click answers a 500).
func frozenMergeDecision(in MergeInput, cfg EligibilityConfig) (eligible, viaAcceptance bool, refusedBy Criterion) {
	p, e := in.Path, in.Eligibility
	switch {
	case p.Draft:
		return false, false, CriterionDraft
	case p.SentinelFixFollowUp:
		return false, false, CriterionSentinelFixFollowUp
	case p.Handoff:
		return false, false, CriterionHandoff
	case p.ReleaseCut:
		return false, false, CriterionReleaseCut
	}
	if !p.ReviewDecisionRead {
		return false, false, CriterionReviewDecision
	}
	if p.ChangesRequested {
		return false, false, CriterionChangesRequested
	}
	if p.PlatformAuthored != FactYes { // isPlatformAuthored: an error reads as false
		return false, false, CriterionPlatformAuthored
	}
	if !p.OpenFindings.Known || p.OpenFindings.Blocking > 0 {
		return false, false, CriterionOpenFindings
	}
	// §26.1 (on purpose, see the file's comment): a person decides a
	// finding resting on what the reviewer could not read.
	couldNotRead := p.OpenFindings.CouldNotRead > 0
	if couldNotRead && !in.Accepted {
		return false, false, CriterionCouldNotReadFindings
	}
	// §26.1 (on purpose, see the file's comment): a dismissed finding the
	// merge does not name waits on a person who names it.
	dismissed := p.OpenFindings.DismissedUnnamed > 0
	if dismissed && (!in.Accepted || p.OpenFindings.DismissedAfterAcceptance > 0) {
		return false, false, CriterionDismissedFindings
	}
	if !e.VerdictAssessed {
		return false, false, CriterionVerdictCurrent
	}
	probe := e
	probe.CurrentBaseSHA = e.VerdictBaseSHA
	probe.CurrentAncestorChain = e.VerdictAncestorChain
	probe.BaseAdvancedWithoutRewrite = true
	probe.AncestorChainAdvancedWithoutRewrite = true
	if !probe.RequiredChecks.Known {
		probe.RequiredChecks = ReadRequiredChecks(nil, nil, true)
	}
	if ok, reason, _ := frozenEngine(probe, cfg, in.Accepted); !ok {
		return false, false, criterionOfLegacyReason(reason)
	}
	if p.FreshnessUnread != ReasonNone {
		return false, false, CriterionVerdictCurrent
	}
	ok, reason, via := frozenEngine(e, cfg, in.Accepted)
	if !ok {
		return false, false, criterionOfLegacyReason(reason)
	}
	return true, via || couldNotRead || dismissed, ""
}

// criterionOfLegacyReason names the criterion a single-reason refusal
// was about.
func criterionOfLegacyReason(r Reason) Criterion {
	switch r {
	case ReasonNeedsHumanLabel:
		return CriterionNeedsHumanLabel
	case ReasonNotAssessed, ReasonStaleVerdict, ReasonContextUnknown, ReasonBaseSHAUnknown,
		ReasonBaseMoved, ReasonAncestorChainUnknown, ReasonAncestorChainChanged, ReasonPolicyVersionMismatch:
		return CriterionVerdictCurrent
	case ReasonCIConclusionDegraded:
		return CriterionCIRead
	case ReasonRequiredChecksUnknown:
		return CriterionRequiredChecksRead
	case ReasonCINotGreen:
		return CriterionCI
	case ReasonNotShippableAuto:
		return CriterionShippable
	case ReasonDiffTooLarge:
		return CriterionDiffSize
	case ReasonBlastRadiusUnknown:
		return CriterionBlastRadiusRead
	case ReasonSensitivePathTouched:
		return CriterionSensitivePath
	}
	if strings.HasPrefix(string(r), RequiredCheckReasonPrefix) {
		return CriterionRequiredCheck
	}
	return Criterion("unmapped: " + string(r))
}

// gridDimension is one axis of the grid: named variants, each setting
// its facts on a pull request that clears everything.
type gridDimension []struct {
	name string
	set  func(*MergeInput)
}

func gridDimensions() []gridDimension {
	check := func(name string, kind ShortfallKind) RequiredCheckShortfall {
		return RequiredCheckShortfall{Check: RequiredCheck{Name: name}, Kind: kind}
	}
	const liveFailed Reason = "the live base read failed"
	return []gridDimension{
		{ // the path facts
			{"path clear", func(*MergeInput) {}},
			{"draft", func(m *MergeInput) { m.Path.Draft = true }},
			{"sentinel fix", func(m *MergeInput) { m.Path.SentinelFixFollowUp = true }},
			{"handoff", func(m *MergeInput) { m.Path.Handoff = true }},
			{"release cut", func(m *MergeInput) { m.Path.ReleaseCut = true }},
			{"review decision unread", func(m *MergeInput) { m.Path.ReviewDecisionRead = false }},
			{"changes requested", func(m *MergeInput) { m.Path.ChangesRequested = true }},
			{"review decision unread and changes requested", func(m *MergeInput) {
				m.Path.ReviewDecisionRead = false
				m.Path.ChangesRequested = true
			}},
			{"not platform-authored", func(m *MergeInput) { m.Path.PlatformAuthored = FactNo }},
			{"platform authorship unread", func(m *MergeInput) { m.Path.PlatformAuthored = FactUnread }},
			{"open findings", func(m *MergeInput) { m.Path.OpenFindings.Blocking = 2 }},
			{"open findings unread", func(m *MergeInput) { m.Path.OpenFindings = FindingsFact{} }},
			{"changes requested and an open finding", func(m *MergeInput) {
				m.Path.ChangesRequested = true
				m.Path.OpenFindings.Blocking = 1
			}},
		},
		{ // §26.1: the findings resting on what the reviewer could not read
			{"none resting on what was not read", func(*MergeInput) {}},
			{"one resting on what was not read", func(m *MergeInput) { m.Path.OpenFindings.CouldNotRead = 1 }},
		},
		{ // §26.1: the dismissed findings the merge does not name
			{"none dismissed and unnamed", func(*MergeInput) {}},
			{"one dismissed and unnamed", func(m *MergeInput) { m.Path.OpenFindings.DismissedUnnamed = 1 }},
			{"one dismissed and unnamed, rebutted after the acceptance", func(m *MergeInput) {
				m.Path.OpenFindings.DismissedUnnamed = 1
				m.Path.OpenFindings.DismissedAfterAcceptance = 1
			}},
		},
		{ // CI
			{"CI passed", func(*MergeInput) {}},
			{"CI failed", func(m *MergeInput) { m.Eligibility.CI = CIFailed }},
			{"CI pending", func(m *MergeInput) { m.Eligibility.CI = CIPending }},
			{"CI no result", func(m *MergeInput) { m.Eligibility.CI = CINoResult }},
			{"CI unread", func(m *MergeInput) { m.Eligibility.CI = CIUnread }},
		},
		{
			{"CI read whole", func(*MergeInput) {}},
			{"CI read degraded", func(m *MergeInput) { m.Eligibility.CIConclusionDegraded = true }},
		},
		{ // the required checks
			{"requires nothing", func(*MergeInput) {}},
			{"requirements unread", func(m *MergeInput) { m.Eligibility.RequiredChecks = RequiredChecks{} }},
			{"one running", func(m *MergeInput) {
				m.Eligibility.RequiredChecks = RequiredChecks{Known: true, Shortfalls: []RequiredCheckShortfall{check("build", ShortfallPending)}}
			}},
			{"one failed", func(m *MergeInput) {
				m.Eligibility.RequiredChecks = RequiredChecks{Known: true, Shortfalls: []RequiredCheckShortfall{check("build", ShortfallFailed)}}
			}},
			{"one missing, one failed", func(m *MergeInput) {
				m.Eligibility.RequiredChecks = RequiredChecks{Known: true, Shortfalls: []RequiredCheckShortfall{check("build", ShortfallMissing), check("lint", ShortfallFailed)}}
			}},
		},
		{ // the verdict's freshness
			{"current", func(*MergeInput) {}},
			{"stale head", func(m *MergeInput) { m.Eligibility.CurrentHeadSHA = "head-2" }},
			{"base ref moved", func(m *MergeInput) { m.Eligibility.CurrentBaseRef = "release" }},
			{"base rewritten", func(m *MergeInput) { m.Eligibility.CurrentBaseSHA = "base-2" }},
			{"base fast-forwarded", func(m *MergeInput) {
				m.Eligibility.CurrentBaseSHA = "base-2"
				m.Eligibility.BaseAdvancedWithoutRewrite = true
			}},
			{"no verdict", func(m *MergeInput) { m.Eligibility.VerdictAssessed = false }},
			{"base commit unknown", func(m *MergeInput) { m.Eligibility.CurrentBaseSHA = "" }},
			{"earlier policy", func(m *MergeInput) { m.Eligibility.VerdictPolicyVersion = CurrentPolicyVersion - 1 }},
			{"live read failed", func(m *MergeInput) { m.Path.FreshnessUnread = liveFailed }},
			{"stale head and live read failed", func(m *MergeInput) {
				m.Eligibility.CurrentHeadSHA = "head-2"
				m.Path.FreshnessUnread = liveFailed
			}},
		},
		{ // the ancestor chain, recorded as one link
			{"no ancestor", func(*MergeInput) {}},
			{"ancestor moved under the same ref", func(m *MergeInput) {
				m.Eligibility.VerdictAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
				m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p2"}}
			}},
			{"ancestor fast-forwarded", func(m *MergeInput) {
				m.Eligibility.VerdictAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
				m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p2"}}
				m.Eligibility.AncestorChainAdvancedWithoutRewrite = true
			}},
			{"stack restructured", func(m *MergeInput) {
				m.Eligibility.VerdictAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
				m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "other", SHA: "p1"}}
			}},
			{"live ancestor link unknown", func(m *MergeInput) {
				m.Eligibility.VerdictAncestorChain = []review.AncestorLink{{Ref: "parent", SHA: "p1"}}
				m.Eligibility.CurrentAncestorChain = []review.AncestorLink{{Ref: "parent"}}
			}},
		},
		{
			{"class auto", func(*MergeInput) {}},
			{"class needs_human", func(m *MergeInput) { m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman }},
		},
		{
			{"diff small", func(*MergeInput) {}},
			{"diff large", func(m *MergeInput) { m.Eligibility.ChangedFileCount = 300 }},
		},
		{ // the blast radius
			{"blast radius known, clean", func(*MergeInput) {}},
			{"blast radius unknown", func(m *MergeInput) { m.Eligibility.TouchedBlastRadiusKnown = false }},
			{"sensitive path", func(m *MergeInput) { m.Eligibility.TouchedBlastRadius = []review.Tag{review.TagAuth} }},
			{"blast radius unknown, sensitive path seen", func(m *MergeInput) {
				m.Eligibility.TouchedBlastRadiusKnown = false
				m.Eligibility.TouchedBlastRadius = []review.Tag{review.TagAuth}
			}},
		},
		{
			{"no label", func(*MergeInput) {}},
			{"needs-human label", func(m *MergeInput) { m.Eligibility.HasNeedsHumanLabel = true }},
		},
		{
			{"not accepted", func(*MergeInput) {}},
			{"accepted", func(m *MergeInput) { m.Accepted = true }},
		},
	}
}

func gridBaseline() MergeInput {
	return MergeInput{
		Eligibility: EligibilityInput{
			Verdict:                 review.Verdict{Shippable: review.ShippableAuto},
			VerdictAssessed:         true,
			VerdictHeadSHA:          "head-1",
			VerdictBaseRef:          "main",
			VerdictBaseSHA:          "base-1",
			VerdictPolicyVersion:    CurrentPolicyVersion,
			CurrentHeadSHA:          "head-1",
			CurrentBaseRef:          "main",
			CurrentBaseSHA:          "base-1",
			CI:                      CIPassed,
			RequiredChecks:          ReadRequiredChecks(nil, nil, true),
			ChangedFileCount:        3,
			TouchedBlastRadius:      []review.Tag{review.TagPublicAPI},
			TouchedBlastRadiusKnown: true,
		},
		Path: PathFacts{ReviewDecisionRead: true, PlatformAuthored: FactYes, OpenFindings: FindingsFact{Known: true}},
	}
}

// gridFail reports one failing grid case, naming the case.
type gridFail func(format string, args ...any)

// runGrid runs a check on every combination of the grid's dimensions. The
// grid is large (12,480,000 cases on 2026-12-23) and each case is
// independent, so the first dimension's variants run as parallel subtests:
// newCheck makes the check of one of them, which may keep state of its own
// without a lock. runGrid returns once every case has run, and fails unless
// it ran as many as the dimensions multiply to, so splitting the grid
// cannot lose a case.
func runGrid(t *testing.T, newCheck func() func(in MergeInput, fail gridFail)) {
	t.Helper()
	dims := gridDimensions()
	want := 1
	for _, dim := range dims {
		want *= len(dim)
	}
	var cases atomic.Int64
	t.Run("grid", func(t *testing.T) {
		for first := range dims[0] {
			t.Run(dims[0][first].name, func(t *testing.T) {
				t.Parallel()
				check := newCheck()
				idx := make([]int, len(dims))
				idx[0] = first
				ran, failures := 0, 0
				fail := func(format string, args ...any) {
					failures++
					if failures <= 20 {
						names := make([]string, len(dims))
						for d, i := range idx {
							names[d] = dims[d][i].name
						}
						t.Errorf("[%s] "+format, append([]any{strings.Join(names, ", ")}, args...)...)
					}
				}
				for {
					ran++
					in := gridBaseline()
					for d, i := range idx {
						dims[d][i].set(&in)
					}
					check(in, fail)

					d := len(dims) - 1
					for d > 0 {
						idx[d]++
						if idx[d] < len(dims[d]) {
							break
						}
						idx[d] = 0
						d--
					}
					if d == 0 {
						break
					}
				}
				cases.Add(int64(ran))
				if failures > 0 {
					t.Errorf("%d failures over %d grid cases", failures, ran)
				}
			})
		}
	})
	if got := cases.Load(); got != int64(want) {
		t.Errorf("%d grid cases ran, the dimensions multiply to %d", got, want)
	}
	t.Logf("%d grid cases ran", cases.Load())
}

// TestAssessMerge_EquivalentToSequentialOracle pins "empty exactly when
// the engine answers eligible" against the decision AssessMerge
// replaced, over every combination of the grid's dimensions: the same
// eligibility and acceptance answer, the oracle's refusing criterion
// among those listed and not waived, entries in Criteria's order, and,
// for the engine alone, ComputeEligibleWithAcceptance answering byte for
// byte what the frozen engine answers.
func TestAssessMerge_EquivalentToSequentialOracle(t *testing.T) {
	t.Parallel()
	cfg := DefaultEligibilityConfig()
	order := map[Criterion]int{}
	for i, c := range Criteria() {
		order[c] = i
	}
	clearPath := gridBaseline().Path

	var mu sync.Mutex
	seenRefusedBy := map[Criterion]bool{}
	runGrid(t, func() func(MergeInput, gridFail) {
		seen := map[Criterion]bool{} // this subtest's own part of seenRefusedBy
		return func(in MergeInput, fail gridFail) {
			got := AssessMerge(in, cfg)
			wantEligible, wantVia, refusedBy := frozenMergeDecision(in, cfg)
			if got.Eligible() != wantEligible || got.ViaAcceptance() != wantVia {
				fail("Eligible %v, ViaAcceptance %v, the sequential decision %v, %v (listed %+v)", got.Eligible(), got.ViaAcceptance(), wantEligible, wantVia, got.Unmet)
			}
			if got.Empty() != (wantEligible && !wantVia) {
				fail("Empty %v, the sequential decision eligible %v via acceptance %v", got.Empty(), wantEligible, wantVia)
			}
			if !wantEligible {
				if !seen[refusedBy] {
					seen[refusedBy] = true
					mu.Lock()
					seenRefusedBy[refusedBy] = true
					mu.Unlock()
				}
				found := false
				for _, u := range got.Unmet {
					if u.Criterion == refusedBy && !u.Waived {
						found = true
					}
				}
				if !found {
					fail("the sequential decision refused on %q, which is not listed unwaived in %+v", refusedBy, got.Unmet)
				}
			}
			last := -1
			for _, u := range got.Unmet {
				pos, known := order[u.Criterion]
				if !known || pos < last {
					fail("%q out of Criteria's order in %+v", u.Criterion, got.Unmet)
					break
				}
				last = pos
			}
			if in.Path == clearPath {
				e1, r1, v1 := ComputeEligibleWithAcceptance(in.Eligibility, cfg, in.Accepted)
				e2, r2, v2 := frozenEngine(in.Eligibility, cfg, in.Accepted)
				if e1 != e2 || r1 != r2 || v1 != v2 {
					fail("ComputeEligibleWithAcceptance = (%v, %q, %v), the frozen engine (%v, %q, %v)", e1, r1, v1, e2, r2, v2)
				}
			}
		}
	})
	// The grid decides every criterion: each one refuses somewhere.
	for _, c := range Criteria() {
		if !seenRefusedBy[c] {
			t.Errorf("no grid case is refused first on %q -- a criterion the grid never decides", c)
		}
	}
}
