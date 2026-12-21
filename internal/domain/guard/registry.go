package guard

import (
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	domainautonomy "github.com/narvidev/narvi/internal/domain/autonomy"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// Key names one guard. The values are stable identifiers, a metric's
// label and a stored record's column: a value is never renamed, only
// added.
type Key string

// The verdict floors (review.ComputeShippable).
const (
	FloorTestsCoverage       Key = "floor.tests_coverage"
	FloorPremise             Key = "floor.premise"
	FloorDescriptionAdequacy Key = "floor.description_adequacy"
	FloorCounterReview       Key = "floor.counter_review"
	FloorOpenFindings        Key = "floor.open_findings"
	FloorCouldNotRead        Key = "floor.could_not_read"
	FloorContestedPoints     Key = "floor.contested_points"
)

// The merge criteria (autoapproval.AssessMerge), one per
// autoapproval.Criterion.
const (
	CriterionDraft                Key = "criterion.draft"
	CriterionSentinelFixFollowUp  Key = "criterion.sentinel_fix_follow_up"
	CriterionHandoff              Key = "criterion.handoff"
	CriterionReleaseCut           Key = "criterion.release_cut"
	CriterionReviewDecision       Key = "criterion.review_decision"
	CriterionChangesRequested     Key = "criterion.changes_requested"
	CriterionPlatformAuthored     Key = "criterion.platform_authored"
	CriterionOpenFindings         Key = "criterion.open_findings"
	CriterionCouldNotReadFindings Key = "criterion.could_not_read_findings"
	CriterionDismissedFindings    Key = "criterion.dismissed_findings"
	CriterionNeedsHumanLabel      Key = "criterion.needs_human_label"
	CriterionVerdictCurrent       Key = "criterion.verdict_current"
	CriterionCIRead               Key = "criterion.ci_read"
	CriterionRequiredChecksRead   Key = "criterion.required_checks_read"
	CriterionRequiredCheck        Key = "criterion.required_check"
	CriterionCI                   Key = "criterion.ci"
	CriterionShippable            Key = "criterion.shippable"
	CriterionDiffSize             Key = "criterion.diff_size"
	CriterionBlastRadiusRead      Key = "criterion.blast_radius_read"
	CriterionSensitivePath        Key = "criterion.sensitive_path"
)

// The session guard's bounds (sessionguard.Decide).
const (
	SessionSpendCap   Key = "session.spend_cap"
	SessionNoProgress Key = "session.no_progress"
)

// The operator switches.
const (
	SwitchAutonomyFreeze Key = "switch.autonomy_freeze"
	SwitchRolloutCohort  Key = "switch.rollout_cohort"
)

// The platform switches (technical plan §40.2's amendment), one per
// platformswitch.Switch: operator switches too (§33.6), each counted on
// platform_switch_refused_total.
const (
	SwitchIngressSlack   Key = "switch.ingress_slack"
	SwitchIngressLinear  Key = "switch.ingress_linear"
	SwitchIngressGitHub  Key = "switch.ingress_github"
	SwitchOutboundGitHub Key = "switch.outbound_github"
	SwitchMCP            Key = "switch.mcp"
	SwitchMCPCIMD        Key = "switch.mcp_cimd"
	SwitchMCPDCR         Key = "switch.mcp_dcr"
)

// Family is the kind of guard, which says where its Source is declared.
type Family string

const (
	// FamilyFloor is a review.ShippableInput other than the risk level.
	FamilyFloor Family = "floor"
	// FamilyCriterion is an autoapproval.Criterion.
	FamilyCriterion Family = "criterion"
	// FamilySessionBound is a sessionguard.Reason.
	FamilySessionBound Family = "session_bound"
	// FamilySwitch refuses exactly when an operator sets it.
	FamilySwitch Family = "switch"
)

// Host is the operation that evaluates a guard.
type Host string

// The counted hosts: where a case-counted guard is evaluated.
const (
	// HostVerdictPosted is a review verdict posted (the verdict endpoint).
	HostVerdictPosted Host = "verdict_posted"
	// HostMergeClick is the decision inbox's Merge click
	// (decisioninbox.RevalidateForMerge).
	HostMergeClick Host = "merge_click"
	// HostAutoMergeTick is the auto-merge worker's re-validation of a
	// candidate (decisioninbox.RevalidateForAutoMerge).
	HostAutoMergeTick Host = "auto_merge_tick"
	// HostTurnAdmitted is the session guard admitting or refusing a turn
	// (turnguard's Admit, and its refusal record).
	HostTurnAdmitted Host = "turn_admitted"
)

// The rollout cohort gate's three call sites (technical plan §32.4), named
// but not counted.
const (
	HostSessionCreated Host = "session_created"
	HostSessionSpawn   Host = "session_spawn"
	HostTurnDispatch   Host = "turn_dispatch"
)

// CountedHosts are the hosts a case-counted guard is evaluated by, in a
// fixed order.
func CountedHosts() []Host {
	return []Host{HostVerdictPosted, HostMergeClick, HostAutoMergeTick, HostTurnAdmitted}
}

// Reason is why a guard refused: a closed set per guard (Guard.Reasons).
// A value the guard does not list reads ReasonUnrecognized.
type Reason string

// The reasons this package names itself; the others are the domain's own
// values (a premise state, a criterion kind, a session guard reason, a
// freeze skip reason).
const (
	// ReasonUnrecognized is a refusing value a guard does not list.
	ReasonUnrecognized Reason = "unrecognized"
	// ReasonPresent is a count floor's refusal: at least one finding, or
	// contested points.
	ReasonPresent Reason = "present"
	// ReasonUnread is a count that could not be read, or a criterion's
	// fact that was not read.
	ReasonUnread Reason = "unread"
	// ReasonNotEnrolled is the rollout cohort gate's refusal: a named
	// repository not enrolled.
	ReasonNotEnrolled Reason = "not_enrolled"
	// ReasonOff and ReasonUnreadable are a platform switch's refusals, as
	// platform_switch_refused_total's reason label spells them: turned off
	// at runtime, or the runtime switches could not be read.
	ReasonOff        Reason = "off"
	ReasonUnreadable Reason = "unreadable"
)

// Counting is how a guard's cases are counted.
type Counting string

const (
	// CountingCase counts a guard once per case: a pull request and head,
	// or a session (technical plan §33.6).
	CountingCase Counting = "case"
	// CountingEvent is a guard counted by its own existing event counter
	// only.
	CountingEvent Counting = "event"
)

// Readout is how a guard's readout is shown.
type Readout string

const (
	// ReadoutAlert is a guard whose "never evaluated" status alerts.
	ReadoutAlert Readout = "alert"
	// ReadoutAppear is a guard whose every status appears and none alerts.
	ReadoutAppear Readout = "appear"
)

// Guard is one registered guard.
type Guard struct {
	Key    Key
	Family Family
	// Source is the domain value the guard registers: a
	// review.ShippableInput for a floor, an autoapproval.Criterion for a
	// criterion, a sessionguard.Reason for a bound, a
	// platformswitch.Switch for a platform switch; empty for the autonomy
	// freeze and the rollout cohort.
	Source string
	// Hosts evaluate the guard. A case-counted guard's are CountedHosts.
	Hosts []Host
	// Reasons is the closed set of reasons the guard refuses for; empty
	// for a guard that never refuses.
	Reasons []Reason
	// EventCounter is the instrument that already counts the guard's
	// refusals one by one, empty when there is none.
	EventCounter string
	Counting     Counting
	Readout      Readout
	// Backstop is a guard that cannot refuse through its production
	// caller; Note says why.
	Backstop bool
	// Note says why a guard is a backstop, appears only, or is evaluated
	// only under a condition.
	Note string
}

// HasReason reports whether r is one of g's reasons.
func (g Guard) HasReason(r Reason) bool {
	for _, x := range g.Reasons {
		if x == r {
			return true
		}
	}
	return false
}

// Alerts reports whether g's readout alerts for status s: only "never
// evaluated", and only for a guard whose readout is alert (technical plan
// §33.6, the owner's decision of 2026-12-18).
func (g Guard) Alerts(s Status) bool {
	return g.Readout == ReadoutAlert && s == StatusNeverEvaluated
}

var (
	reviewHosts   = []Host{HostVerdictPosted}
	mergeHosts    = []Host{HostMergeClick, HostAutoMergeTick}
	admitHosts    = []Host{HostTurnAdmitted}
	rolloutHosts  = []Host{HostSessionCreated, HostSessionSpawn, HostTurnDispatch}
	criterionRead = []Reason{ReasonUnread}
	needsPerson   = []Reason{Reason(autoapproval.CriterionKindNeedsPerson)}
)

func floorEntry(key Key, input review.ShippableInput, readout Readout, reasons ...Reason) Guard {
	return Guard{Key: key, Family: FamilyFloor, Source: string(input), Hosts: reviewHosts, Reasons: reasons, Counting: CountingCase, Readout: readout}
}

func criterionEntry(key Key, c autoapproval.Criterion, reasons ...Reason) Guard {
	return Guard{Key: key, Family: FamilyCriterion, Source: string(c), Hosts: mergeHosts, Reasons: reasons, Counting: CountingCase, Readout: ReadoutAlert}
}

// registry is every guard, in a fixed order: the floors in
// ComputeShippable's parameter order, the criteria in Criteria's order,
// then the bounds and the switches.
var registry = []Guard{
	func() Guard {
		g := floorEntry(FloorTestsCoverage, review.ShippableInputTestsCoverage, ReadoutAppear, ReasonUnrecognized)
		g.Backstop = true
		g.Note = "every value the verdict payload accepts (adequate, insufficient, skipped) gives auto; only an unrecognized value raises the class, and the payload's closed enum refuses one before the floor runs"
		return g
	}(),
	floorEntry(FloorPremise, review.ShippableInputPremise, ReadoutAlert,
		Reason(review.PremiseStateQuestionable), Reason(review.PremiseStateNotAPR), ReasonUnrecognized),
	floorEntry(FloorDescriptionAdequacy, review.ShippableInputDescriptionAdequacy, ReadoutAlert,
		Reason(review.DescriptionAdequacyMisleading), ReasonUnrecognized),
	func() Guard {
		g := floorEntry(FloorCounterReview, review.ShippableInputCounterReview, ReadoutAlert,
			Reason(review.CounterReviewSkipped), Reason(review.CounterReviewUncorroborated), ReasonUnrecognized)
		g.Note = "evaluated on the deep path, or where the reviewer reported skipped; elsewhere BuildVerdict substitutes done (reviewpost.CounterReviewEvaluated)"
		return g
	}(),
	floorEntry(FloorOpenFindings, review.ShippableInputOpenFindings, ReadoutAlert, ReasonPresent, ReasonUnread),
	floorEntry(FloorCouldNotRead, review.ShippableInputCouldNotRead, ReadoutAlert, ReasonPresent),
	floorEntry(FloorContestedPoints, review.ShippableInputContestedPoints, ReadoutAlert, ReasonPresent, ReasonUnrecognized),

	criterionEntry(CriterionDraft, autoapproval.CriterionDraft, needsPerson...),
	func() Guard {
		g := criterionEntry(CriterionSentinelFixFollowUp, autoapproval.CriterionSentinelFixFollowUp)
		g.Readout = ReadoutAppear
		g.Note = "its only kind is waiting -- the follow-up merges itself once its own checks pass -- so it is evaluated but never refuses"
		return g
	}(),
	criterionEntry(CriterionHandoff, autoapproval.CriterionHandoff, needsPerson...),
	criterionEntry(CriterionReleaseCut, autoapproval.CriterionReleaseCut, needsPerson...),
	criterionEntry(CriterionReviewDecision, autoapproval.CriterionReviewDecision, criterionRead...),
	criterionEntry(CriterionChangesRequested, autoapproval.CriterionChangesRequested, needsPerson...),
	criterionEntry(CriterionPlatformAuthored, autoapproval.CriterionPlatformAuthored, Reason(autoapproval.CriterionKindNeedsPerson), ReasonUnread),
	criterionEntry(CriterionOpenFindings, autoapproval.CriterionOpenFindings, ReasonUnread, Reason(autoapproval.CriterionKindReview)),
	criterionEntry(CriterionCouldNotReadFindings, autoapproval.CriterionCouldNotReadFindings, needsPerson...),
	criterionEntry(CriterionDismissedFindings, autoapproval.CriterionDismissedFindings, needsPerson...),
	criterionEntry(CriterionNeedsHumanLabel, autoapproval.CriterionNeedsHumanLabel, needsPerson...),
	criterionEntry(CriterionVerdictCurrent, autoapproval.CriterionVerdictCurrent, ReasonUnread, Reason(autoapproval.CriterionKindReview)),
	criterionEntry(CriterionCIRead, autoapproval.CriterionCIRead, criterionRead...),
	criterionEntry(CriterionRequiredChecksRead, autoapproval.CriterionRequiredChecksRead, criterionRead...),
	criterionEntry(CriterionRequiredCheck, autoapproval.CriterionRequiredCheck, Reason(autoapproval.CriterionKindFailed), ReasonUnread),
	criterionEntry(CriterionCI, autoapproval.CriterionCI, Reason(autoapproval.CriterionKindFailed), Reason(autoapproval.CriterionKindNeedsPerson), ReasonUnread),
	criterionEntry(CriterionShippable, autoapproval.CriterionShippable, Reason(autoapproval.CriterionKindReview)),
	criterionEntry(CriterionDiffSize, autoapproval.CriterionDiffSize, needsPerson...),
	criterionEntry(CriterionBlastRadiusRead, autoapproval.CriterionBlastRadiusRead, criterionRead...),
	criterionEntry(CriterionSensitivePath, autoapproval.CriterionSensitivePath, needsPerson...),

	{
		Key: SessionSpendCap, Family: FamilySessionBound, Source: string(sessionguard.ReasonSpendCap), Hosts: admitHosts,
		Reasons: []Reason{Reason(sessionguard.ReasonSpendCap)}, EventCounter: "session_guard_refused_total",
		Counting: CountingCase, Readout: ReadoutAppear,
		Note: "evaluated only for a session with a cap, and no cap is set by default: its evaluation waits on an operator's setting",
	},
	{
		Key: SessionNoProgress, Family: FamilySessionBound, Source: string(sessionguard.ReasonNoProgress), Hosts: admitHosts,
		Reasons: []Reason{Reason(sessionguard.ReasonNoProgress)}, EventCounter: "session_guard_refused_total",
		Counting: CountingCase, Readout: ReadoutAlert,
		Note: "evaluated for an automatic or dispatched turn the spend cap did not refuse; a person's own act is never bound",
	},

	{
		Key: SwitchAutonomyFreeze, Family: FamilySwitch, Hosts: freezeHosts(),
		Reasons:      []Reason{Reason(domainautonomy.SkipFrozen), Reason(domainautonomy.SkipFreezeUnreadable)},
		EventCounter: "autonomy_freeze_skip_total", Counting: CountingEvent, Readout: ReadoutAppear,
		Note: "refuses exactly while an operator holds the freeze; every site's read is checked at build time by ScanAutonomyFreezeSites",
	},
	{
		Key: SwitchRolloutCohort, Family: FamilySwitch, Hosts: rolloutHosts,
		Reasons:      []Reason{ReasonNotEnrolled},
		EventCounter: "session_rollout_refused_total", Counting: CountingEvent, Readout: ReadoutAppear,
		Note: "refuses only in cohort mode, for a repository an operator did not enroll; a transient read is never a refusal (§32.7)",
	},

	platformSwitchEntry(SwitchIngressSlack, platformswitch.IngressSlack, platformswitch.SiteWebhook, platformswitch.SiteOutbox),
	platformSwitchEntry(SwitchIngressLinear, platformswitch.IngressLinear, platformswitch.SiteWebhook, platformswitch.SiteOutbox),
	platformSwitchEntry(SwitchIngressGitHub, platformswitch.IngressGitHub, platformswitch.SiteWebhook),
	platformSwitchEntry(SwitchOutboundGitHub, platformswitch.OutboundGitHub,
		platformswitch.SiteOutbox, platformswitch.SiteAutoMergeTick, platformswitch.SiteReleaseManifestTick,
		platformswitch.SiteSentinelFixPR, platformswitch.SiteReviewContextCheck, platformswitch.SiteAutoReReview,
		platformswitch.SiteSessionResult, platformswitch.SiteReviewReadout, platformswitch.SiteReviewRetrigger,
		platformswitch.SiteReviewVerdict, platformswitch.SiteDecisionInbox),
	platformSwitchEntry(SwitchMCP, platformswitch.MCP, platformswitch.SiteMCPGate),
	platformSwitchEntry(SwitchMCPCIMD, platformswitch.MCPCIMD, platformswitch.SiteMCPAuthorization, platformswitch.SiteMCPBearer),
	platformSwitchEntry(SwitchMCPDCR, platformswitch.MCPDCR, platformswitch.SiteMCPGate, platformswitch.SiteMCPAuthorization, platformswitch.SiteMCPBearer),
}

// platformSwitchEntry registers one platform switch, hosted by the sites
// that read it.
func platformSwitchEntry(key Key, s platformswitch.Switch, sites ...platformswitch.Site) Guard {
	hosts := make([]Host, len(sites))
	for i, site := range sites {
		hosts[i] = Host(site)
	}
	return Guard{
		Key: key, Family: FamilySwitch, Source: string(s), Hosts: hosts,
		Reasons:      []Reason{ReasonOff, ReasonUnreadable},
		EventCounter: "platform_switch_refused_total", Counting: CountingEvent, Readout: ReadoutAppear,
		Note: "refuses exactly while an operator holds it off at runtime, or when the runtime switches cannot be read; a switch the environment has off is configuration and is not counted",
	}
}

// freezeHosts is every site that reads the autonomy freeze, as a host.
func freezeHosts() []Host {
	out := make([]Host, 0, len(domainautonomy.AllSites))
	for _, s := range domainautonomy.AllSites {
		out = append(out, Host(s))
	}
	return out
}

// Registry returns every guard, in a fixed order. The slice and every
// entry's slices are copies.
func Registry() []Guard {
	out := make([]Guard, len(registry))
	for i, g := range registry {
		out[i] = g.clone()
	}
	return out
}

// Lookup returns the guard registered under k.
func Lookup(k Key) (Guard, bool) {
	for _, g := range registry {
		if g.Key == k {
			return g.clone(), true
		}
	}
	return Guard{}, false
}

func (g Guard) clone() Guard {
	g.Hosts = append([]Host(nil), g.Hosts...)
	g.Reasons = append([]Reason(nil), g.Reasons...)
	return g
}

// bySource returns the guard of family f whose Source is source.
func bySource(f Family, source string) (Guard, bool) {
	for _, g := range registry {
		if g.Family == f && g.Source == source {
			return g, true
		}
	}
	return Guard{}, false
}
