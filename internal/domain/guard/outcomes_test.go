package guard_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// refusals is outs' refused guards and their reasons.
func refusals(outs []guard.Outcome) map[guard.Key]guard.Reason {
	got := map[guard.Key]guard.Reason{}
	for _, o := range outs {
		if o.Refused {
			got[o.Guard] = o.Reason
		} else if o.Reason != "" {
			got[o.Guard] = "reason without a refusal: " + o.Reason
		}
	}
	return got
}

// evaluatedKeys is outs' guards, in order.
func evaluatedKeys(outs []guard.Outcome) []guard.Key {
	var keys []guard.Key
	for _, o := range outs {
		keys = append(keys, o.Guard)
	}
	return keys
}

// floorInputs is ComputeShippable's arguments, low risk and clean.
type floorInputs struct {
	risk      review.RiskLevel
	coverage  review.TestsCoverageState
	premise   review.PremiseState
	adequacy  review.DescriptionAdequacy
	counter   review.CounterReviewStatus
	findings  review.OpenFindings
	contested review.ContestedPoints
}

func cleanFloors() floorInputs {
	return floorInputs{review.RiskLevelLow, review.TestsCoverageStateAdequate, review.PremiseStateOK, review.DescriptionAdequacyOK,
		review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone}
}

func (in floorInputs) assess() review.ShippableAssessment {
	return review.ComputeShippable(in.risk, in.coverage, in.premise, in.adequacy, in.counter, in.findings, in.contested)
}

var allFloors = []guard.Key{guard.FloorTestsCoverage, guard.FloorPremise, guard.FloorDescriptionAdequacy, guard.FloorCounterReview,
	guard.FloorOpenFindings, guard.FloorCouldNotRead, guard.FloorContestedPoints}

// TestFloorOutcomes_EachFloorRefuses drives every floor to refuse, on its
// own, above a low risk's auto baseline, and checks its reason. The
// coverage floor is driven by a value the verdict payload's enum refuses,
// since none it accepts raises the class: the backstop. Every floor is
// evaluated in every row.
func TestFloorOutcomes_EachFloorRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		guard  guard.Key
		reason guard.Reason
		edit   func(*floorInputs)
	}{
		{guard.FloorTestsCoverage, guard.ReasonUnrecognized, func(in *floorInputs) { in.coverage = "unknown" }},
		{guard.FloorPremise, guard.Reason(review.PremiseStateQuestionable), func(in *floorInputs) { in.premise = review.PremiseStateQuestionable }},
		{guard.FloorPremise, guard.Reason(review.PremiseStateNotAPR), func(in *floorInputs) { in.premise = review.PremiseStateNotAPR }},
		{guard.FloorPremise, guard.ReasonUnrecognized, func(in *floorInputs) { in.premise = "" }},
		{guard.FloorDescriptionAdequacy, guard.Reason(review.DescriptionAdequacyMisleading), func(in *floorInputs) { in.adequacy = review.DescriptionAdequacyMisleading }},
		{guard.FloorCounterReview, guard.Reason(review.CounterReviewSkipped), func(in *floorInputs) { in.counter = review.CounterReviewSkipped }},
		{guard.FloorCounterReview, guard.Reason(review.CounterReviewUncorroborated), func(in *floorInputs) { in.counter = review.CounterReviewUncorroborated }},
		{guard.FloorOpenFindings, guard.ReasonPresent, func(in *floorInputs) { in.findings = review.OpenFindings{Known: true, Low: 1} }},
		{guard.FloorOpenFindings, guard.ReasonUnread, func(in *floorInputs) { in.findings = review.OpenFindings{} }},
		{guard.FloorCouldNotRead, guard.ReasonPresent, func(in *floorInputs) {
			in.findings = review.OpenFindings{Known: true, CouldNotRead: review.SeverityCounts{Medium: 2}}
		}},
		{guard.FloorContestedPoints, guard.ReasonPresent, func(in *floorInputs) { in.contested = review.ContestedPointsPresent }},
		{guard.FloorContestedPoints, guard.ReasonUnrecognized, func(in *floorInputs) { in.contested = "" }},
	} {
		t.Run(string(tc.guard)+"/"+string(tc.reason), func(t *testing.T) {
			t.Parallel()
			in := cleanFloors()
			tc.edit(&in)
			outs := guard.FloorOutcomes(in.assess(), true)
			if got := evaluatedKeys(outs); !reflect.DeepEqual(got, allFloors) {
				t.Errorf("evaluated %v, want every floor %v", got, allFloors)
			}
			if got, want := refusals(outs), map[guard.Key]guard.Reason{tc.guard: tc.reason}; !reflect.DeepEqual(got, want) {
				t.Errorf("refusals %v, want %v", got, want)
			}
			g, _ := guard.Lookup(tc.guard)
			if !g.HasReason(tc.reason) {
				t.Errorf("%s refused for %q, which it does not list", tc.guard, tc.reason)
			}
		})
	}
}

// TestFloorOutcomes_Evaluation: a clean verdict evaluates every floor and
// refuses none; a floor at a medium risk's baseline is evaluated, not
// refused; the counter-review floor BuildVerdict gave done is not
// evaluated; the zero assessment evaluated nothing.
func TestFloorOutcomes_Evaluation(t *testing.T) {
	t.Parallel()
	clean := guard.FloorOutcomes(cleanFloors().assess(), true)
	if got := evaluatedKeys(clean); !reflect.DeepEqual(got, allFloors) || len(refusals(clean)) != 0 {
		t.Errorf("a clean verdict: evaluated %v refused %v, want every floor and none", got, refusals(clean))
	}

	medium := cleanFloors()
	medium.risk, medium.adequacy, medium.contested = review.RiskLevelMedium, review.DescriptionAdequacyMisleading, review.ContestedPointsPresent
	if got := refusals(guard.FloorOutcomes(medium.assess(), true)); len(got) != 0 {
		t.Errorf("floors at a medium risk's baseline refused %v, want none", got)
	}

	light := cleanFloors()
	light.premise = review.PremiseStateQuestionable
	outs := guard.FloorOutcomes(light.assess(), false)
	want := []guard.Key{guard.FloorTestsCoverage, guard.FloorPremise, guard.FloorDescriptionAdequacy, guard.FloorOpenFindings, guard.FloorCouldNotRead, guard.FloorContestedPoints}
	if got := evaluatedKeys(outs); !reflect.DeepEqual(got, want) {
		t.Errorf("counter review not evaluated: evaluated %v, want %v", got, want)
	}

	if got := guard.FloorOutcomes(review.ShippableAssessment{}, true); got != nil {
		t.Errorf("zero assessment: %+v, want nil", got)
	}
}

// mergeBaseline is a pull request no criterion refuses.
func mergeBaseline() autoapproval.MergeInput {
	return autoapproval.MergeInput{
		Eligibility: autoapproval.EligibilityInput{
			Verdict:                 review.Verdict{Shippable: review.ShippableAuto},
			VerdictAssessed:         true,
			VerdictHeadSHA:          "head-1",
			VerdictBaseRef:          "main",
			VerdictBaseSHA:          "base-1",
			VerdictPolicyVersion:    autoapproval.CurrentPolicyVersion,
			CurrentHeadSHA:          "head-1",
			CurrentBaseRef:          "main",
			CurrentBaseSHA:          "base-1",
			CI:                      autoapproval.CIPassed,
			RequiredChecks:          autoapproval.ReadRequiredChecks(nil, nil, true),
			ChangedFileCount:        3,
			TouchedBlastRadius:      []review.Tag{review.TagPublicAPI},
			TouchedBlastRadiusKnown: true,
		},
		Path: autoapproval.PathFacts{ReviewDecisionRead: true, PlatformAuthored: autoapproval.FactYes, OpenFindings: autoapproval.FindingsFact{Known: true}},
	}
}

func shortfall(kind autoapproval.ShortfallKind) autoapproval.RequiredChecks {
	return autoapproval.RequiredChecks{Known: true, Shortfalls: []autoapproval.RequiredCheckShortfall{{Check: autoapproval.RequiredCheck{Name: "build"}, Kind: kind}}}
}

// TestCriterionOutcomes_EachCriterionRefuses drives every criterion to
// refuse, with the default configuration, and checks its reason against
// the kinds it lists; the sentinel-fix follow-up, whose only kind is
// waiting, is shown evaluated and never refused.
func TestCriterionOutcomes_EachCriterionRefuses(t *testing.T) {
	t.Parallel()
	needsPerson, reviewKind, failed := guard.Reason(autoapproval.CriterionKindNeedsPerson), guard.Reason(autoapproval.CriterionKindReview), guard.Reason(autoapproval.CriterionKindFailed)
	for _, tc := range []struct {
		guard  guard.Key
		reason guard.Reason // empty: evaluated, never refused
		edit   func(*autoapproval.MergeInput)
	}{
		{guard.CriterionDraft, needsPerson, func(m *autoapproval.MergeInput) { m.Path.Draft = true }},
		{guard.CriterionSentinelFixFollowUp, "", func(m *autoapproval.MergeInput) { m.Path.SentinelFixFollowUp = true }},
		{guard.CriterionHandoff, needsPerson, func(m *autoapproval.MergeInput) { m.Path.Handoff = true }},
		{guard.CriterionReleaseCut, needsPerson, func(m *autoapproval.MergeInput) { m.Path.ReleaseCut = true }},
		{guard.CriterionReviewDecision, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Path.ReviewDecisionRead = false }},
		{guard.CriterionChangesRequested, needsPerson, func(m *autoapproval.MergeInput) { m.Path.ChangesRequested = true }},
		{guard.CriterionPlatformAuthored, needsPerson, func(m *autoapproval.MergeInput) { m.Path.PlatformAuthored = autoapproval.FactNo }},
		{guard.CriterionPlatformAuthored, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Path.PlatformAuthored = autoapproval.FactUnread }},
		{guard.CriterionOpenFindings, reviewKind, func(m *autoapproval.MergeInput) { m.Path.OpenFindings.Blocking = 1 }},
		{guard.CriterionOpenFindings, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Path.OpenFindings = autoapproval.FindingsFact{} }},
		{guard.CriterionCouldNotReadFindings, needsPerson, func(m *autoapproval.MergeInput) { m.Path.OpenFindings.CouldNotRead = 1 }},
		{guard.CriterionDismissedFindings, needsPerson, func(m *autoapproval.MergeInput) { m.Path.OpenFindings.DismissedUnnamed = 1 }},
		{guard.CriterionNeedsHumanLabel, needsPerson, func(m *autoapproval.MergeInput) { m.Eligibility.HasNeedsHumanLabel = true }},
		{guard.CriterionVerdictCurrent, reviewKind, func(m *autoapproval.MergeInput) { m.Eligibility.CurrentHeadSHA = "head-2" }},
		{guard.CriterionVerdictCurrent, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Path.VerdictUnread = "the verdict could not be read" }},
		{guard.CriterionCIRead, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Eligibility.CIConclusionDegraded = true }},
		{guard.CriterionRequiredChecksRead, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Eligibility.RequiredChecks = autoapproval.RequiredChecks{} }},
		{guard.CriterionRequiredCheck, failed, func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = shortfall(autoapproval.ShortfallFailed)
		}},
		{guard.CriterionRequiredCheck, guard.ReasonUnread, func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = shortfall(autoapproval.ShortfallUnconfirmed)
		}},
		{guard.CriterionCI, failed, func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIFailed }},
		{guard.CriterionCI, needsPerson, func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CINoResult }},
		{guard.CriterionCI, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIUnread }},
		{guard.CriterionShippable, reviewKind, func(m *autoapproval.MergeInput) { m.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman }},
		{guard.CriterionDiffSize, needsPerson, func(m *autoapproval.MergeInput) { m.Eligibility.ChangedFileCount = 1000 }},
		{guard.CriterionBlastRadiusRead, guard.ReasonUnread, func(m *autoapproval.MergeInput) { m.Eligibility.TouchedBlastRadiusKnown = false }},
		{guard.CriterionSensitivePath, needsPerson, func(m *autoapproval.MergeInput) { m.Eligibility.TouchedBlastRadius = []review.Tag{review.TagAuth} }},
	} {
		t.Run(string(tc.guard)+"/"+string(tc.reason), func(t *testing.T) {
			t.Parallel()
			in := mergeBaseline()
			tc.edit(&in)
			outs := guard.CriterionOutcomes(autoapproval.AssessMerge(in, autoapproval.DefaultEligibilityConfig()))
			evaluated := false
			for _, o := range outs {
				evaluated = evaluated || o.Guard == tc.guard
			}
			if !evaluated {
				t.Fatalf("%s not evaluated (%v)", tc.guard, evaluatedKeys(outs))
			}
			got := refusals(outs)
			if tc.reason == "" {
				if r, refused := got[tc.guard]; refused {
					t.Errorf("%s refused for %q, want evaluated and never refused", tc.guard, r)
				}
				return
			}
			if got[tc.guard] != tc.reason {
				t.Errorf("%s: refusals %v, want it refused for %q", tc.guard, got, tc.reason)
			}
			g, _ := guard.Lookup(tc.guard)
			if !g.HasReason(tc.reason) {
				t.Errorf("%s refused for %q, which it does not list", tc.guard, tc.reason)
			}
		})
	}
}

// TestCriterionOutcomes_WhatIsNotARefusal: a waiting entry, a waived entry
// and a criterion met are evaluated and refuse nothing; a criterion not
// read has no outcome.
func TestCriterionOutcomes_WhatIsNotARefusal(t *testing.T) {
	t.Parallel()
	cfg := autoapproval.DefaultEligibilityConfig()

	clean := guard.CriterionOutcomes(autoapproval.AssessMerge(mergeBaseline(), cfg))
	if len(clean) != len(autoapproval.Criteria()) || len(refusals(clean)) != 0 {
		t.Errorf("a clean pull request: %d evaluated, refusals %v; want all %d and none", len(clean), refusals(clean), len(autoapproval.Criteria()))
	}

	waiting := mergeBaseline()
	waiting.Eligibility.CI = autoapproval.CIPending
	waiting.Eligibility.RequiredChecks = shortfall(autoapproval.ShortfallPending)
	if got := refusals(guard.CriterionOutcomes(autoapproval.AssessMerge(waiting, cfg))); len(got) != 0 {
		t.Errorf("CI and a required check still running: refusals %v, want none", got)
	}

	waived := mergeBaseline()
	waived.Eligibility.Verdict.Shippable = review.ShippableNeedsHuman
	waived.Path.OpenFindings.CouldNotRead = 1
	waived.Accepted = true
	if got := refusals(guard.CriterionOutcomes(autoapproval.AssessMerge(waived, cfg))); len(got) != 0 {
		t.Errorf("the class and a could-not-read finding waived by an acceptance: refusals %v, want none", got)
	}

	draft := mergeBaseline()
	draft.Path.Draft = true
	if got := evaluatedKeys(guard.CriterionOutcomes(autoapproval.AssessMerge(draft, cfg))); !reflect.DeepEqual(got, []guard.Key{guard.CriterionDraft}) {
		t.Errorf("a draft: evaluated %v, want the draft alone", got)
	}

	if got := guard.CriterionOutcomes(autoapproval.MergeAssessment{}); got != nil {
		t.Errorf("zero assessment: %+v, want nil", got)
	}
}

// TestCriterionOutcomes_RefusesWhatAssessMergeRefuses: over combinations of
// the facts each criterion reads, a criterion refuses exactly when it is
// listed unmet, unwaived and not waiting, and never for a reason it does
// not list.
func TestCriterionOutcomes_RefusesWhatAssessMergeRefuses(t *testing.T) {
	t.Parallel()
	cfg := autoapproval.DefaultEligibilityConfig()
	edits := []func(*autoapproval.MergeInput){
		func(*autoapproval.MergeInput) {},
		func(m *autoapproval.MergeInput) { m.Path.ReviewDecisionRead = false },
		func(m *autoapproval.MergeInput) { m.Path.PlatformAuthored = autoapproval.FactUnread },
		func(m *autoapproval.MergeInput) { m.Path.OpenFindings = autoapproval.FindingsFact{} },
		func(m *autoapproval.MergeInput) { m.Path.OpenFindings.CouldNotRead = 1 },
		func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIPending },
		func(m *autoapproval.MergeInput) { m.Eligibility.CI = autoapproval.CIFailed },
		func(m *autoapproval.MergeInput) { m.Eligibility.CIConclusionDegraded = true },
		func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = shortfall(autoapproval.ShortfallMissing)
		},
		func(m *autoapproval.MergeInput) {
			m.Eligibility.RequiredChecks = shortfall(autoapproval.ShortfallReplaced)
		},
		func(m *autoapproval.MergeInput) { m.Eligibility.CurrentBaseSHA = "" },
		func(m *autoapproval.MergeInput) { m.Eligibility.VerdictPolicyVersion = 1 },
		func(m *autoapproval.MergeInput) { m.Eligibility.Verdict.Shippable = review.ShippableBlock },
		func(m *autoapproval.MergeInput) { m.Eligibility.ChangedFileCount = 1000 },
		func(m *autoapproval.MergeInput) {
			m.Eligibility.TouchedBlastRadiusKnown = false
			m.Eligibility.TouchedBlastRadius = []review.Tag{review.TagAuth}
		},
	}
	for i := range edits {
		for j := range edits {
			for _, accepted := range []bool{false, true} {
				in := mergeBaseline()
				edits[i](&in)
				edits[j](&in)
				in.Accepted = accepted
				a := autoapproval.AssessMerge(in, cfg)
				want := map[guard.Key]bool{}
				for _, u := range a.Unmet {
					if !u.Waived && u.Kind != autoapproval.CriterionKindWaiting {
						want[guard.Key("criterion."+string(u.Criterion))] = true
					}
				}
				for _, o := range guard.CriterionOutcomes(a) {
					if o.Refused != want[o.Guard] {
						t.Errorf("edits %d, %d, accepted %v: %s refused %v, AssessMerge lists %+v", i, j, accepted, o.Guard, o.Refused, a.Unmet)
					}
					if o.Refused && o.Reason == guard.ReasonUnrecognized {
						t.Errorf("edits %d, %d: %s refused for a kind it does not list (%+v)", i, j, o.Guard, a.Unmet)
					}
					delete(want, o.Guard)
				}
				if len(want) > 0 {
					t.Errorf("edits %d, %d: refused but not evaluated: %v", i, j, want)
				}
			}
		}
	}
}

// budget is the deployment's default no-progress budget (§40.3's amendment).
var budget = sessionguard.NoProgressBudget{ActiveTime: 4 * time.Hour, Turns: 40, Spend: 50_000_000}

// TestSessionBoundOutcomes_EachBoundRefuses drives each bound to refuse
// through sessionguard.Decide with the default budget.
func TestSessionBoundOutcomes_EachBoundRefuses(t *testing.T) {
	t.Parallel()
	limit := sessionguard.MicroUSD(10_000_000)
	for _, tc := range []struct {
		guard     guard.Key
		facts     sessionguard.Facts
		origin    sessionguard.Origin
		evaluated []guard.Key
	}{
		{guard.SessionSpendCap, sessionguard.Facts{SpentUSD: limit, RepoCap: &limit}, sessionguard.OriginAutomatic, []guard.Key{guard.SessionSpendCap}},
		{guard.SessionSpendCap, sessionguard.Facts{SpentUSD: limit, AutomationCap: &limit}, sessionguard.OriginPerson, []guard.Key{guard.SessionSpendCap}},
		{guard.SessionNoProgress, sessionguard.Facts{Window: sessionguard.Window{Turns: 40}}, sessionguard.OriginAutomatic, []guard.Key{guard.SessionNoProgress}},
		{guard.SessionNoProgress, sessionguard.Facts{SpentUSD: 1, RepoCap: &limit, Window: sessionguard.Window{Turns: 40}}, sessionguard.OriginDispatch, []guard.Key{guard.SessionSpendCap, guard.SessionNoProgress}},
	} {
		_, refusal := sessionguard.Decide(tc.facts, tc.origin, budget)
		if refusal == nil {
			t.Fatalf("%s: Decide admitted the fixture", tc.guard)
		}
		outs := guard.SessionBoundOutcomes(tc.facts, tc.origin, refusal)
		if got := evaluatedKeys(outs); !reflect.DeepEqual(got, tc.evaluated) {
			t.Errorf("%s: evaluated %v, want %v", tc.guard, got, tc.evaluated)
		}
		if got, want := refusals(outs), map[guard.Key]guard.Reason{tc.guard: guard.Reason(refusal.Reason)}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: refusals %v, want %v", tc.guard, got, want)
		}
	}
}

// TestSessionBoundOutcomes_AgreeWithDecide: over every cap, origin and
// window, a bound refuses exactly when Decide refuses for its reason; the
// spend cap is evaluated exactly when the session has a cap; the no-progress
// bound exactly when the origin is bound and the cap did not refuse.
func TestSessionBoundOutcomes_AgreeWithDecide(t *testing.T) {
	t.Parallel()
	limit := sessionguard.MicroUSD(10_000_000)
	caps := []struct {
		name  string
		facts sessionguard.Facts
	}{
		{"no cap", sessionguard.Facts{SpentUSD: 99_000_000}},
		{"under the repo cap", sessionguard.Facts{SpentUSD: 1, RepoCap: &limit}},
		{"at the repo cap", sessionguard.Facts{SpentUSD: limit, RepoCap: &limit}},
		{"over the automation cap", sessionguard.Facts{SpentUSD: limit + 1, AutomationCap: &limit}},
	}
	windows := []sessionguard.Window{{}, {Turns: 40}, {Active: 5 * time.Hour}, {Spent: 50_000_000}}
	for _, c := range caps {
		for _, origin := range []sessionguard.Origin{sessionguard.OriginPerson, sessionguard.OriginAutomatic, sessionguard.OriginDispatch} {
			for _, w := range windows {
				f := c.facts
				f.Window = w
				_, refusal := sessionguard.Decide(f, origin, budget)
				outs := guard.SessionBoundOutcomes(f, origin, refusal)
				capSet, _ := f.EffectiveCap()
				capRefused := refusal != nil && refusal.Reason == sessionguard.ReasonSpendCap
				want := map[guard.Key]bool{}
				if capSet != nil {
					want[guard.SessionSpendCap] = capRefused
				}
				if !capRefused && sessionguard.BoundByNoProgress(origin) {
					want[guard.SessionNoProgress] = refusal != nil && refusal.Reason == sessionguard.ReasonNoProgress
				}
				got := map[guard.Key]bool{}
				for _, o := range outs {
					got[o.Guard] = o.Refused
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s, origin %s, window %+v: outcomes %v, want %v (Decide refused %+v)", c.name, origin, w, got, want, refusal)
				}
				if refusal != nil && len(refusals(outs)) != 1 {
					t.Errorf("%s, origin %s, window %+v: Decide refused, outcomes refused %v", c.name, origin, w, refusals(outs))
				}
			}
		}
	}
}

// TestRefusalOutcomes_AgreeWithDecide: a refusal recorded apart from its
// decision, with the session's facts and no origin, reads the outcomes the
// decision evaluated -- over every cap, origin and window Decide refuses,
// RefusalOutcomes is SessionBoundOutcomes with the origin Decide was given.
func TestRefusalOutcomes_AgreeWithDecide(t *testing.T) {
	t.Parallel()
	limit := sessionguard.MicroUSD(10_000_000)
	caps := []struct {
		name  string
		facts sessionguard.Facts
	}{
		{"no cap", sessionguard.Facts{SpentUSD: 99_000_000}},
		{"under the repo cap", sessionguard.Facts{SpentUSD: 1, RepoCap: &limit}},
		{"at the repo cap", sessionguard.Facts{SpentUSD: limit, RepoCap: &limit}},
		{"under the automation cap", sessionguard.Facts{SpentUSD: 1, AutomationCap: &limit}},
		{"over the automation cap", sessionguard.Facts{SpentUSD: limit + 1, AutomationCap: &limit}},
	}
	windows := []sessionguard.Window{{}, {Turns: 40}, {Active: 5 * time.Hour}, {Spent: 50_000_000}}
	refused := 0
	for _, c := range caps {
		for _, origin := range []sessionguard.Origin{sessionguard.OriginPerson, sessionguard.OriginAutomatic, sessionguard.OriginDispatch} {
			for _, w := range windows {
				f := c.facts
				f.Window = w
				_, refusal := sessionguard.Decide(f, origin, budget)
				if refusal == nil {
					continue
				}
				refused++
				if got, want := guard.RefusalOutcomes(f, refusal), guard.SessionBoundOutcomes(f, origin, refusal); !reflect.DeepEqual(got, want) {
					t.Errorf("%s, origin %s, window %+v: RefusalOutcomes %+v, want %+v (Decide refused %+v)", c.name, origin, w, got, want, refusal)
				}
			}
		}
	}
	if refused == 0 {
		t.Fatal("no fixture was refused")
	}
}

// TestRefusalOutcomes_TheRefusalStands: the refusing bound is always among
// the outcomes, even when the facts read again no longer show the cap that
// refused; no refusal has no outcomes.
func TestRefusalOutcomes_TheRefusalStands(t *testing.T) {
	t.Parallel()
	limit := sessionguard.MicroUSD(10_000_000)
	for _, tc := range []struct {
		name  string
		facts sessionguard.Facts
		r     *sessionguard.Refusal
		want  []guard.Outcome
	}{
		{"no refusal", sessionguard.Facts{RepoCap: &limit}, nil, nil},
		{"a cap refusal, the cap since removed", sessionguard.Facts{}, &sessionguard.Refusal{Reason: sessionguard.ReasonSpendCap},
			[]guard.Outcome{{Guard: guard.SessionSpendCap, Refused: true, Reason: guard.Reason(sessionguard.ReasonSpendCap)}}},
		{"a no-progress refusal, uncapped", sessionguard.Facts{}, &sessionguard.Refusal{Reason: sessionguard.ReasonNoProgress},
			[]guard.Outcome{{Guard: guard.SessionNoProgress, Refused: true, Reason: guard.Reason(sessionguard.ReasonNoProgress)}}},
		{"a no-progress refusal, capped", sessionguard.Facts{AutomationCap: &limit}, &sessionguard.Refusal{Reason: sessionguard.ReasonNoProgress},
			[]guard.Outcome{{Guard: guard.SessionSpendCap}, {Guard: guard.SessionNoProgress, Refused: true, Reason: guard.Reason(sessionguard.ReasonNoProgress)}}},
	} {
		if got := guard.RefusalOutcomes(tc.facts, tc.r); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
