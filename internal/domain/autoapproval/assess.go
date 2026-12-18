package autoapproval

import (
	"strings"
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
)

// Criterion names one merge criterion (§21.2) a pull request may leave
// unmet. The values are stable identifiers: a wire enum and a metric's
// keys read them, so a value is never renamed, only added. Criteria
// returns them in the order AssessMerge lists them.
type Criterion string

// The criteria, in the order AssessMerge lists them.
const (
	// The exclusions. A pull request one of them holds for is not a
	// code-review merge decision at all, so it is listed with that one
	// entry and nothing else.

	CriterionDraft               Criterion = "draft"
	CriterionSentinelFixFollowUp Criterion = "sentinel_fix_follow_up"
	CriterionHandoff             Criterion = "handoff"
	CriterionReleaseCut          Criterion = "release_cut"

	// The path conditions: facts the merge paths apply around the
	// engine, never inputs of ComputeEligible.

	CriterionReviewDecision   Criterion = "review_decision"
	CriterionChangesRequested Criterion = "changes_requested"
	CriterionPlatformAuthored Criterion = "platform_authored"
	CriterionOpenFindings     Criterion = "open_findings"
	// CriterionCouldNotReadFindings is the open findings resting on what
	// the reviewer could not read (§26.1): not in the author's count, so
	// not open_findings', but held for a person, live, whatever class the
	// latest verdict was given -- one posted after that verdict (a late
	// post of an older attempt, or a post whose turn had no head) is
	// counted here too.
	CriterionCouldNotReadFindings Criterion = "could_not_read_findings"
	// CriterionDismissedFindings is the findings a person rebutted
	// (§26.1, the dismissed standing) that the merge does not name: a
	// rebuttal says a person answered the finding, not that the defect is
	// gone, so the auto-merge worker, which names none, never merges such
	// a pull request, and a person's Merge click merges it only by naming
	// every one. An applicable acceptance lifts it on the click, as it
	// lifts the class.
	CriterionDismissedFindings Criterion = "dismissed_findings"

	// The engine's criteria, in ComputeEligible's order.

	CriterionNeedsHumanLabel    Criterion = "needs_human_label"
	CriterionVerdictCurrent     Criterion = "verdict_current"
	CriterionCIRead             Criterion = "ci_read"
	CriterionRequiredChecksRead Criterion = "required_checks_read"
	// CriterionRequiredCheck is listed once per required check the head
	// does not satisfy, the check's name as UnmetCriterion.Subject.
	CriterionRequiredCheck   Criterion = "required_check"
	CriterionCI              Criterion = "ci"
	CriterionShippable       Criterion = "shippable"
	CriterionDiffSize        Criterion = "diff_size"
	CriterionBlastRadiusRead Criterion = "blast_radius_read"
	CriterionSensitivePath   Criterion = "sensitive_path"
)

// criterionPart says which half of the merge decision a criterion
// belongs to.
type criterionPart int

const (
	partExclusion criterionPart = iota
	partPath
	partEngine
)

// criterionTable is the one place a criterion's order, part and
// waivability live. The waivable set is §21.1b's: an applicable
// acceptance lifts the verdict's class and the diff size, the two
// judgment-shaped criteria, the findings resting on what the reviewer
// could not read (§26.1), the claims a person decides, and the dismissed
// findings the merge does not name -- and nothing else. The auto-merge
// worker never honours an acceptance, so it never merges past any of
// them.
var criterionTable = [...]struct {
	criterion Criterion
	part      criterionPart
	waivable  bool
}{
	{CriterionDraft, partExclusion, false},
	{CriterionSentinelFixFollowUp, partExclusion, false},
	{CriterionHandoff, partExclusion, false},
	{CriterionReleaseCut, partExclusion, false},
	{CriterionReviewDecision, partPath, false},
	{CriterionChangesRequested, partPath, false},
	{CriterionPlatformAuthored, partPath, false},
	{CriterionOpenFindings, partPath, false},
	{CriterionCouldNotReadFindings, partPath, true},
	{CriterionDismissedFindings, partPath, true},
	{CriterionNeedsHumanLabel, partEngine, false},
	{CriterionVerdictCurrent, partEngine, false},
	{CriterionCIRead, partEngine, false},
	{CriterionRequiredChecksRead, partEngine, false},
	{CriterionRequiredCheck, partEngine, false},
	{CriterionCI, partEngine, false},
	{CriterionShippable, partEngine, true},
	{CriterionDiffSize, partEngine, true},
	{CriterionBlastRadiusRead, partEngine, false},
	{CriterionSensitivePath, partEngine, false},
}

// Criteria returns every criterion in the order AssessMerge lists them,
// a fresh slice on every call.
func Criteria() []Criterion {
	out := make([]Criterion, 0, len(criterionTable))
	for _, row := range criterionTable {
		out = append(out, row.criterion)
	}
	return out
}

func criterionRow(c Criterion) (part criterionPart, waivable, known bool) {
	for _, row := range criterionTable {
		if row.criterion == c {
			return row.part, row.waivable, true
		}
	}
	return 0, false, false
}

// CriterionKind is what an unmet criterion is waiting on: what tells a
// pull request still waiting apart from one refused.
type CriterionKind string

const (
	// CriterionKindUnread is a fact that could not be read, or was not
	// read at all. A retry may decide it.
	CriterionKindUnread CriterionKind = "unread"
	// CriterionKindReview is the verdict: none yet, not current, not
	// auto, or an open finding.
	CriterionKindReview CriterionKind = "review"
	// CriterionKindFailed is CI or a required check that failed.
	CriterionKindFailed CriterionKind = "failed"
	// CriterionKindWaiting is CI or a required check still running or
	// not reported yet: nothing to do but wait.
	CriterionKindWaiting CriterionKind = "waiting"
	// CriterionKindNeedsPerson is a fact only a person changes: a label,
	// a requested change, a size or path rule, an exclusion, or CI that
	// reported no result.
	CriterionKindNeedsPerson CriterionKind = "needs_person"
)

// UnmetCriterion is one entry of a MergeAssessment.
type UnmetCriterion struct {
	Criterion Criterion
	Kind      CriterionKind
	// Subject is the required check's name for CriterionRequiredCheck,
	// and empty for every other criterion.
	Subject string
	// Reason is the sentence a person reads.
	Reason Reason
	// Waived is true when an applicable acceptance lifts this entry
	// (§21.1b). A waived entry does not refuse, but it stays listed: the
	// pull request is mergeable only because a person accepted it.
	Waived bool
}

// CIState is the pull request's CI result at its current head.
type CIState string

const (
	// CIUnread is the zero value: CI was not read. It fails closed.
	CIUnread CIState = ""
	// CIPassed is the only state that meets CriterionCI.
	CIPassed CIState = "passed"
	// CIFailed is a confirmed failure.
	CIFailed CIState = "failed"
	// CIPending is CI still running at the head.
	CIPending CIState = "pending"
	// CINoResult is a complete read that found no result to go by: no
	// check at all, or only cancelled, skipped or stale ones.
	CINoResult CIState = "no_result"
)

// Fact is a yes-or-no fact that may not have been read. The zero value
// is FactUnread, so a caller that forgets one fails closed.
type Fact string

// The answers a Fact holds.
const (
	// FactUnread is the zero value: the fact was not read.
	FactUnread Fact = ""
	FactYes    Fact = "yes"
	FactNo     Fact = "no"
)

// FindingsFact is the pull request's open-findings count, the merge
// gate's own (findings that block merge).
type FindingsFact struct {
	// Known is false when the count could not be read; it fails closed.
	Known    bool
	Blocking int
	// CouldNotRead counts the open findings resting on what the reviewer
	// could not read (§26.1), from the same live tally as Blocking and
	// never in it: CriterionCouldNotReadFindings, which only a person
	// lifts.
	CouldNotRead int
	// DismissedUnnamed counts the dismissed findings (§26.1, a person's
	// rebuttal) the merge does not name, from the same live tally:
	// every one on the auto-merge worker's tick and in the decision
	// inbox, which name none, and on a person's Merge click those its
	// request does not name (UnnamedDismissed). CriterionDismissedFindings.
	DismissedUnnamed int
	// DismissedAfterAcceptance counts, of DismissedUnnamed, those rebutted
	// after the acceptance the merge applies was recorded, or at a time not
	// recorded (UnnamedDismissedAfter): an acceptance waives only the
	// rebuttals it could have seen, so these must be named (the owner's
	// decision of 2026-12-18). Zero when no acceptance applies.
	DismissedAfterAcceptance int
}

// UnnamedDismissedAfter counts the dismissed findings named does not name
// whose rebuttal, by rebuttedAt, was recorded after acceptedAt, or has no
// time recorded: the DismissedAfterAcceptance of an acceptance recorded at
// acceptedAt. A rebuttal recorded at the acceptance's instant or before is
// one it could have seen.
func UnnamedDismissedAfter(dismissed, named []string, rebuttedAt map[string]time.Time, acceptedAt time.Time) int {
	set := make(map[string]bool, len(named))
	for _, h := range named {
		set[h] = true
	}
	n := 0
	for _, h := range dismissed {
		if set[h] {
			continue
		}
		if at, ok := rebuttedAt[h]; !ok || at.IsZero() || at.After(acceptedAt) {
			n++
		}
	}
	return n
}

// UnnamedDismissed counts the dismissed findings, by identity hash, that
// named does not list: the click's DismissedUnnamed. Each dismissed
// finding is named by its own hash or not at all; a name that matches no
// dismissed finding names nothing, and a hash repeated in dismissed is
// counted each time.
func UnnamedDismissed(dismissed, named []string) int {
	set := make(map[string]bool, len(named))
	for _, h := range named {
		set[h] = true
	}
	n := 0
	for _, h := range dismissed {
		if !set[h] {
			n++
		}
	}
	return n
}

// PathFacts are the facts the merge paths apply around the engine (doc.go).
// The exclusion booleans default to "not excluded": a forgotten one
// fails open, as it does on both paths today. Every other fact's zero
// value is "not read", which fails closed.
type PathFacts struct {
	Draft               bool
	SentinelFixFollowUp bool
	Handoff             bool
	ReleaseCut          bool

	// ReviewDecisionRead is false when GitHub's review decision could
	// not be read.
	ReviewDecisionRead bool
	ChangesRequested   bool
	PlatformAuthored   Fact
	OpenFindings       FindingsFact

	// FreshnessUnread is set when the live read of the pull request's
	// base or ancestor chain failed, to the sentence naming the step
	// that failed. The caller then passes the verdict's recorded base
	// and chain as the current ones, so CheckFreshness answers every
	// question that does not need the live read, and this fact is
	// listed only when it passes.
	FreshnessUnread Reason
	// VerdictUnread is set when the review verdict itself, or the
	// repository's eligibility settings it is judged by, could not be
	// read from the store, to the sentence naming which. verdict_current
	// is then listed unread with it, in place of CheckFreshness's answer,
	// and the verdict's class is not read. The Merge click answers such
	// an error with a 500 instead; the decision inbox lists it.
	VerdictUnread Reason
}

// MergeInput is AssessMerge's input. Accepted is the caller's own
// answer to "does an applicable acceptance name this verdict"
// (ComputeEligibleWithAcceptance's doc comment).
type MergeInput struct {
	Eligibility EligibilityInput
	Path        PathFacts
	Accepted    bool
}

// MergeAssessment lists every unmet merge criterion, in Criteria's order.
type MergeAssessment struct {
	Unmet []UnmetCriterion

	// evaluated is every criterion AssessMerge read, in Criteria's order
	// (Evaluated).
	evaluated []Criterion
}

// The sentences of the criteria that are not ComputeEligible's. The
// merge path's refusals use the same constants
// (internal/app/decisioninbox/revalidate.go).
const (
	ReasonDraft                    Reason = "this pull request is a draft"
	ReasonSentinelFixFollowUp      Reason = "this pull request is a sentinel-auto-fix follow-up -- it merges automatically once its own checks pass, never through this endpoint"
	ReasonHandoff                  Reason = "this pull request is a handoff item, not an ordinary code-review merge decision"
	ReasonReleaseCut               Reason = "this pull request is a release cut, decided by the release-manifest check, not an ordinary code-review merge decision"
	ReasonReviewDecisionUnread     Reason = "this pull request's review decision could not be confirmed (a degraded GitHub read) -- failing closed rather than trusting an unconfirmed read"
	ReasonChangesRequested         Reason = "this pull request has changes requested by a reviewer"
	ReasonNotPlatformAuthored      Reason = "this pull request was not authored by a platform session"
	ReasonPlatformAuthorshipUnread Reason = "whether a platform session authored this pull request could not be read"
	ReasonOpenFinding              Reason = "this pull request has an open, unresolved review finding"
	ReasonOpenFindingsUnread       Reason = "this pull request's open review findings could not be counted"
	ReasonCouldNotReadFinding      Reason = "this pull request has an open review finding resting on what the reviewer could not read, which a person decides"
	ReasonDismissedFinding         Reason = "this pull request has a dismissed review finding the merge does not name: the auto-merge worker never merges it, and a person merges it by naming each dismissed finding"

	// The four ways CriterionCI is unmet. ComputeEligible and
	// ComputeEligibleWithAcceptance report each as ReasonCINotGreen.
	ReasonCIFailed   Reason = "CI failed at the current head"
	ReasonCIPending  Reason = "CI is still running at the current head"
	ReasonCINoResult Reason = "CI reported no result at the current head"
	ReasonCIUnread   Reason = "CI was not read at the current head"
)

// AssessMerge lists every merge criterion the pull request leaves
// unmet: the exclusions, the path conditions and the engine's criteria
// (doc.go). The list is empty exactly when the pull request may merge
// without an acceptance; Eligible is true exactly when every entry is
// waived or there is none. It reads every fact it is given and never
// stops at the first unmet criterion, except where a later criterion
// presupposes an earlier one:
//
//   - an exclusion is listed alone;
//   - the verdict's freshness is one entry, CheckFreshness's first
//     reason, and FreshnessUnread is listed only when that passes;
//   - the verdict's class is read only from a verdict about this head
//     under these rules, its live base aside (verdictAboutThisHead);
//   - a degraded CI read lists CriterionCI only for a confirmed failure;
//   - the required checks are listed one by one only once the
//     requirements were read.
func AssessMerge(in MergeInput, cfg EligibilityConfig) MergeAssessment {
	evaluated := evaluatedCriteria(in)
	if entry, excluded := exclusion(in.Path); excluded {
		return MergeAssessment{Unmet: []UnmetCriterion{entry}, evaluated: evaluated}
	}
	unmet := assessPath(in.Path, in.Accepted)
	unmet = append(unmet, assessEngine(in.Eligibility, in.Path.VerdictUnread, in.Path.FreshnessUnread, cfg, in.Accepted)...)
	return MergeAssessment{Unmet: unmet, evaluated: evaluated}
}

// evaluatedCriteria is every criterion AssessMerge reads for in, in
// Criteria's order, by the same presuppositions AssessMerge lists them
// under: the exclusions up to the first that holds, and nothing after one;
// could_not_read_findings and dismissed_findings only once the findings
// were counted;
// required_check only once the requirements were read; shippable only for
// a verdict read and about this head (verdictAboutThisHead). Every other
// criterion is read whenever no exclusion holds. It reads the facts alone
// and decides nothing: a criterion listed unmet is always among them.
func evaluatedCriteria(in MergeInput) []Criterion {
	p := in.Path
	exclusions := []struct {
		criterion Criterion
		holds     bool
	}{
		{CriterionDraft, p.Draft},
		{CriterionSentinelFixFollowUp, p.SentinelFixFollowUp},
		{CriterionHandoff, p.Handoff},
		{CriterionReleaseCut, p.ReleaseCut},
	}
	var out []Criterion
	for _, e := range exclusions {
		out = append(out, e.criterion)
		if e.holds {
			return out
		}
	}
	out = append(out, CriterionReviewDecision, CriterionChangesRequested, CriterionPlatformAuthored, CriterionOpenFindings)
	if p.OpenFindings.Known {
		out = append(out, CriterionCouldNotReadFindings, CriterionDismissedFindings)
	}
	out = append(out, CriterionNeedsHumanLabel, CriterionVerdictCurrent, CriterionCIRead, CriterionRequiredChecksRead)
	if in.Eligibility.RequiredChecks.Known {
		out = append(out, CriterionRequiredCheck)
	}
	out = append(out, CriterionCI)
	if p.VerdictUnread == ReasonNone && verdictAboutThisHead(in.Eligibility) {
		out = append(out, CriterionShippable)
	}
	return append(out, CriterionDiffSize, CriterionBlastRadiusRead, CriterionSensitivePath)
}

func exclusion(p PathFacts) (UnmetCriterion, bool) {
	switch {
	case p.Draft:
		return UnmetCriterion{Criterion: CriterionDraft, Kind: CriterionKindNeedsPerson, Reason: ReasonDraft}, true
	case p.SentinelFixFollowUp:
		// It merges itself once its own checks pass.
		return UnmetCriterion{Criterion: CriterionSentinelFixFollowUp, Kind: CriterionKindWaiting, Reason: ReasonSentinelFixFollowUp}, true
	case p.Handoff:
		return UnmetCriterion{Criterion: CriterionHandoff, Kind: CriterionKindNeedsPerson, Reason: ReasonHandoff}, true
	case p.ReleaseCut:
		return UnmetCriterion{Criterion: CriterionReleaseCut, Kind: CriterionKindNeedsPerson, Reason: ReasonReleaseCut}, true
	default:
		return UnmetCriterion{}, false
	}
}

func assessPath(p PathFacts, accepted bool) []UnmetCriterion {
	var unmet []UnmetCriterion
	if !p.ReviewDecisionRead {
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionReviewDecision, Kind: CriterionKindUnread, Reason: ReasonReviewDecisionUnread})
	}
	if p.ChangesRequested {
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionChangesRequested, Kind: CriterionKindNeedsPerson, Reason: ReasonChangesRequested})
	}
	switch p.PlatformAuthored {
	case FactYes:
	case FactNo:
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionPlatformAuthored, Kind: CriterionKindNeedsPerson, Reason: ReasonNotPlatformAuthored})
	default:
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionPlatformAuthored, Kind: CriterionKindUnread, Reason: ReasonPlatformAuthorshipUnread})
	}
	switch {
	case !p.OpenFindings.Known:
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionOpenFindings, Kind: CriterionKindUnread, Reason: ReasonOpenFindingsUnread})
	case p.OpenFindings.Blocking > 0:
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionOpenFindings, Kind: CriterionKindReview, Reason: ReasonOpenFinding})
	}
	// A count not read is open_findings' to name, once. Read, a finding
	// resting on what the reviewer could not read waits on a person, and
	// an applicable acceptance is that person's decision.
	if p.OpenFindings.Known && p.OpenFindings.CouldNotRead > 0 {
		_, waivable, _ := criterionRow(CriterionCouldNotReadFindings)
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionCouldNotReadFindings, Kind: CriterionKindNeedsPerson, Reason: ReasonCouldNotReadFinding, Waived: waivable && accepted})
	}
	// The same for a dismissed finding the merge does not name: a person
	// names it on the click, or an applicable acceptance is that person's
	// decision for the rebuttals it could have seen, never one recorded
	// after it; the worker names none and honours no acceptance.
	if p.OpenFindings.Known && p.OpenFindings.DismissedUnnamed > 0 {
		_, waivable, _ := criterionRow(CriterionDismissedFindings)
		waived := waivable && accepted && p.OpenFindings.DismissedAfterAcceptance == 0
		unmet = append(unmet, UnmetCriterion{Criterion: CriterionDismissedFindings, Kind: CriterionKindNeedsPerson, Reason: ReasonDismissedFinding, Waived: waived})
	}
	return unmet
}

// assessEngine lists ComputeEligible's unmet criteria, in its order.
// ComputeEligible and ComputeEligibleWithAcceptance are this function's
// first unwaived entry (legacyAnswer), so the two cannot disagree.
func assessEngine(in EligibilityInput, verdictUnread, freshnessUnread Reason, cfg EligibilityConfig, accepted bool) []UnmetCriterion {
	var unmet []UnmetCriterion
	add := func(c Criterion, kind CriterionKind, subject string, reason Reason) {
		_, waivable, _ := criterionRow(c)
		unmet = append(unmet, UnmetCriterion{Criterion: c, Kind: kind, Subject: subject, Reason: reason, Waived: waivable && accepted})
	}

	if in.HasNeedsHumanLabel {
		add(CriterionNeedsHumanLabel, CriterionKindNeedsPerson, "", ReasonNeedsHumanLabel)
	}
	fresh := CheckFreshness(in.Freshness())
	switch {
	case verdictUnread != ReasonNone:
		add(CriterionVerdictCurrent, CriterionKindUnread, "", verdictUnread)
	case fresh != ReasonNone:
		add(CriterionVerdictCurrent, freshnessKind(fresh), "", fresh)
	case freshnessUnread != ReasonNone:
		add(CriterionVerdictCurrent, CriterionKindUnread, "", freshnessUnread)
	}
	if in.CIConclusionDegraded {
		add(CriterionCIRead, CriterionKindUnread, "", ReasonCIConclusionDegraded)
	}
	if !in.RequiredChecks.Known {
		add(CriterionRequiredChecksRead, CriterionKindUnread, "", ReasonRequiredChecksUnknown)
	} else {
		for _, s := range in.RequiredChecks.Shortfalls {
			add(CriterionRequiredCheck, shortfallKind(s.Kind), s.Check.Name, Reason(describeShortfall(s)))
		}
	}
	if kind, reason, unmetCI := ciEntry(in.CI, in.CIConclusionDegraded); unmetCI {
		add(CriterionCI, kind, "", reason)
	}
	if verdictUnread == ReasonNone && verdictAboutThisHead(in) && in.Verdict.Shippable != review.ShippableAuto {
		add(CriterionShippable, CriterionKindReview, "", ReasonNotShippableAuto)
	}
	if in.ChangedFileCount > cfg.MaxFilesChanged {
		add(CriterionDiffSize, CriterionKindNeedsPerson, "", ReasonDiffTooLarge)
	}
	if !in.TouchedBlastRadiusKnown {
		add(CriterionBlastRadiusRead, CriterionKindUnread, "", ReasonBlastRadiusUnknown)
	}
	// A sensitive path seen in a partial listing is still touched.
	if touchesSensitivePath(in.TouchedBlastRadius, cfg.SensitiveTags) {
		add(CriterionSensitivePath, CriterionKindNeedsPerson, "", ReasonSensitivePathTouched)
	}
	return unmet
}

// verdictAboutThisHead reports whether the verdict's class is worth
// listing: the verdict is about the code at the current head, under the
// current policy, its live base and ancestor chain set aside (the
// recorded ones standing in). A verdict about another commit or under
// other rules has a class about other code (doc.go, item 3); one whose
// base alone moved still judged this head, and the Merge click has
// always named its class first (its probe).
func verdictAboutThisHead(in EligibilityInput) bool {
	return CheckFreshness(in.Freshness().withRecordedBase()) == ReasonNone
}

// freshnessKind: a fact that could not be established is unread; every
// other freshness refusal waits on a review at the current context.
func freshnessKind(r Reason) CriterionKind {
	switch r {
	case ReasonBaseSHAUnknown, ReasonAncestorChainUnknown:
		return CriterionKindUnread
	default:
		return CriterionKindReview
	}
}

// shortfallKind: missing is GitHub's own "expected, waiting for
// status"; a shortfall that could not be confirmed is unread.
func shortfallKind(k ShortfallKind) CriterionKind {
	switch k {
	case ShortfallPending, ShortfallMissing:
		return CriterionKindWaiting
	case ShortfallUnconfirmed, ShortfallPosterUnknown, ShortfallAppUnknown, ShortfallReplaced:
		return CriterionKindUnread
	default:
		return CriterionKindFailed
	}
}

// ciEntry: with a degraded read, the unread half may hold anything, so
// only a confirmed failure is listed beside CriterionCIRead.
func ciEntry(state CIState, degraded bool) (CriterionKind, Reason, bool) {
	if degraded {
		if state == CIFailed {
			return CriterionKindFailed, ReasonCIFailed, true
		}
		return "", ReasonNone, false
	}
	switch state {
	case CIPassed:
		return "", ReasonNone, false
	case CIFailed:
		return CriterionKindFailed, ReasonCIFailed, true
	case CIPending:
		return CriterionKindWaiting, ReasonCIPending, true
	case CINoResult:
		return CriterionKindNeedsPerson, ReasonCINoResult, true
	default:
		return CriterionKindUnread, ReasonCIUnread, true
	}
}

// legacyAnswer is ComputeEligibleWithAcceptance's answer read from the
// engine's list: the first unwaived entry refuses with its reason; with
// none, the first waived entry is the acceptance that made the pull
// request eligible. A CriterionCI entry reads ReasonCINotGreen, and
// consecutive required-check entries join into one reason, as the
// single-reason engine always reported them.
func legacyAnswer(unmet []UnmetCriterion) (eligible bool, reason Reason, viaAcceptance bool) {
	for i, u := range unmet {
		if u.Waived {
			continue
		}
		switch u.Criterion {
		case CriterionCI:
			return false, ReasonCINotGreen, false
		case CriterionRequiredCheck:
			parts := []string{string(u.Reason)}
			for _, next := range unmet[i+1:] {
				if next.Criterion != CriterionRequiredCheck {
					break
				}
				parts = append(parts, string(next.Reason))
			}
			return false, Reason(strings.Join(parts, "; ")), false
		default:
			return false, u.Reason, false
		}
	}
	for _, u := range unmet {
		if u.Waived {
			return true, u.Reason, true
		}
	}
	return true, ReasonNone, false
}

// Evaluated returns every criterion AssessMerge read, in Criteria's order:
// the population each criterion's refusals are counted against (technical
// plan §33.6). Every criterion of Unmet is among them. The slice is a copy;
// the zero value read none.
func (a MergeAssessment) Evaluated() []Criterion {
	return append([]Criterion(nil), a.evaluated...)
}

// Eligible reports whether no entry refuses: every entry, if any, is
// waived by an acceptance.
func (a MergeAssessment) Eligible() bool {
	for _, u := range a.Unmet {
		if !u.Waived {
			return false
		}
	}
	return true
}

// ViaAcceptance reports whether the pull request is eligible only
// because an acceptance waived at least one entry.
func (a MergeAssessment) ViaAcceptance() bool {
	if !a.Eligible() {
		return false
	}
	for _, u := range a.Unmet {
		if u.Waived {
			return true
		}
	}
	return false
}

// Empty reports whether no criterion is unmet, waived ones included:
// the decision inbox's ready_to_merge. An accepted pull request is
// never empty.
func (a MergeAssessment) Empty() bool {
	return len(a.Unmet) == 0
}

// EngineClearIgnoringLabel reports whether the engine alone would let
// the pull request merge without an acceptance, its needs-human label
// set aside: §21.2's "contested" signal, a person holding back what the
// engine allows. It is false for an excluded pull request, whose engine
// criteria are never read.
func (a MergeAssessment) EngineClearIgnoringLabel() bool {
	for _, u := range a.Unmet {
		part, _, known := criterionRow(u.Criterion)
		if !known || part == partExclusion {
			return false
		}
		if part == partEngine && u.Criterion != CriterionNeedsHumanLabel {
			return false
		}
	}
	return true
}

// Text joins the reasons of the entries that refuse, in list order, for
// a refusal's message or a log line. A waived entry does not refuse and
// is left out; an eligible assessment's Text is empty.
func (a MergeAssessment) Text() string {
	parts := make([]string, 0, len(a.Unmet))
	for _, u := range a.Unmet {
		if !u.Waived {
			parts = append(parts, string(u.Reason))
		}
	}
	return strings.Join(parts, "; ")
}
