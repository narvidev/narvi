package decisioninbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewfreshness"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// RevalidateForMerge re-checks, LIVE and never cached (§16.2, §5.2's own
// "the rendered queue is never trusted as authority" invariant), whether
// (repoFullName, prNumber) is currently eligible for actorGitHubID to
// merge through the decision inbox's own Merge endpoint. sourceControl is
// taken as a DIRECT parameter here, deliberately never deps.SCMCache --
// the whole point of this function is a fresh read, and threading it
// through the cache would silently defeat that (this is this package's
// ONE caller that must bypass the cache on purpose; every other read in
// this package goes through deps.SCMCache exactly because staleness is
// acceptable there, per §16.2's own "SCM data is cached... never
// presented as live truth" -- an action endpoint is the one place "live
// truth" is exactly what's required).
//
// Resolves the target PR via a live, actor-scoped ListOpenPRsForUser
// search (the human path's own natural "is this PR genuinely assigned to
// the clicking actor" proof own reasoning,
// unchanged by this Step), then delegates every remaining check to
// revalidateCore below -- the SAME core RevalidateForAutoMerge (§21.2
// stage 2) shares, so a human-clicked confirm and a machine-initiated
// merge are NEVER independently-maintained checks that could silently
// drift apart (§21.2: "a deliberate reuse, not a parallel merge path").
// ONE deliberate exception (finding F4, adversarial review): this
// function alone passes honorAcceptance=true to revalidateCore --
// RevalidateForAutoMerge below always passes false. §21.1b's own
// acceptance is "a human chose to proceed despite it", recorded at the
// moment a maintainer+ clicks Accept; an unattended worker later
// consuming that SAME authorisation, with no human present at merge
// time, is a human-judgment waiver firing with nobody there to have
// judged anything -- see revalidateCore's own doc comment for the full
// reasoning.
//
// A store error from the §17 sentinel-fix exclusion or the open-findings
// count (both inside revalidateCore) is propagated outright as err,
// refusing the merge (a fail-CLOSED requirement) -- neither is a legitimate "this PR fails eligibility"
// domain answer the way every OTHER ok=false return is; both are
// infrastructure failures this function has no safe way to interpret as
// "not blocking", so the caller (httpapi's MergePullRequest) surfaces a
// 500 and the merge simply does not proceed.
//
// The answer is a RevalidateResult (see its doc comment): OK with the
// head to merge, or a refusal naming every unmet criterion.
func RevalidateForMerge(ctx context.Context, deps Deps, sourceControl ports.SourceControl, actorGitHubID, repoFullName string, prNumber int, token string) (RevalidateResult, error) {
	return RevalidateForMergeNaming(ctx, deps, sourceControl, actorGitHubID, repoFullName, prNumber, token, nil)
}

// RevalidateForMergeNaming is RevalidateForMerge for a click that names
// dismissedFindings, the identity hashes of the dismissed findings (§26.1)
// the person confirmed merging past. A dismissed finding the click does
// not name refuses it (autoapproval.CriterionDismissedFindings), unless an
// applicable acceptance waives that criterion; a name that matches no
// dismissed finding names nothing. RevalidateForMerge names none, as a
// click from a client that predates the confirmation does.
func RevalidateForMergeNaming(ctx context.Context, deps Deps, sourceControl ports.SourceControl, actorGitHubID, repoFullName string, prNumber int, token string, dismissedFindings []string) (RevalidateResult, error) {
	prs, truncated, err := sourceControl.ListOpenPRsForUser(ctx, ports.ListOpenPRsForUserSpec{GitHubExternalID: actorGitHubID, Token: token})
	if err != nil {
		return RevalidateResult{}, err
	}

	var target *ports.OpenPR
	for i := range prs {
		if prs[i].Owner+"/"+prs[i].Repo == repoFullName && prs[i].Number == prNumber {
			target = &prs[i]
			break
		}
	}
	if target == nil {
		if truncated {
			// The truncated signal, applied here: a degraded/partial
			// live read (e.g. one of GitHub's own
			// search queries failed) means this function genuinely cannot
			// tell "not assigned to you" from "we simply failed to see
			// it" -- asserting the former with confidence here would be a
			// false-confident 409 that could discourage a legitimate
			// retry. Fails as an error (500, prompting a retry) instead
			// of a confident domain "no".
			return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: could not confirm this pull request's current state (a degraded/partial GitHub read) -- please retry")
		}
		// The one refusal made outside the merge assessment: there is no
		// pull request left to assess.
		return RevalidateResult{Reason: "this pull request is no longer open, or no longer assigned to you"}, nil
	}

	return revalidateCore(ctx, deps, sourceControl, nil, token, repoFullName, prNumber, *target, true, dismissedFindings, guard.HostMergeClick)
}

// RevalidateForAutoMerge is RevalidateForMerge's own machine-initiated
// sibling (§21.2 stage 2) -- internal/app/automerge's own worker calls
// this instead, using the deployment's own bot token rather than any
// particular human actor's, since a background worker has no "clicking
// human" to scope a ListOpenPRsForUser search to (see ports.SourceControl.
// GetOpenPR's own doc comment for the full "why a different discovery
// primitive" reasoning). Every check AFTER target resolution is the
// IDENTICAL revalidateCore both functions share -- §21.2: "reuses the
// decision inbox's existing server-side re-validation-at-click contract
// unchanged... a deliberate reuse, not a parallel merge path." -- WITH
// ONE deliberate exception (finding F4, adversarial review): this
// function passes honorAcceptance=false, always -- an unattended
// auto-merge tick never consults review_verdict_acceptances at all, so a
// PR ineligible only because of a waived human-judgment criterion
// (§21.1b) never merges through this path, no matter how applicable an
// acceptance on file would otherwise be. §21.1b's own acceptance is "a
// human chose to proceed despite it" -- authorising THIS human's own
// next Merge click, not arming an unattended worker to act on that
// judgment indefinitely with nobody present. See revalidateCore's own
// doc comment for the full reasoning, and note the worker's own
// candidate list (internal/app/automerge.Worker.pumpRepo) is additionally
// pre-filtered to Shippable==auto verdicts -- so ReasonNotShippableAuto
// was already unreachable here before this fix; ReasonDiffTooLarge was
// not, and is what this fix actually closes.
//
// memo (§21.2) is the worker's per-tick memo of base branches' required
// checks (RequiredChecksMemo): candidates into the same base read its
// requirements once per tick. nil reads them on every call.
//
// found=false (GetOpenPR's own confirmed-404 signal) is reported as a
// plain refusal with no assessment, mirroring RevalidateForMerge's own "no longer
// open" case above -- a PR closed/merged through some other path between
// discovery and this call is an ordinary, expected race, never an error.
func RevalidateForAutoMerge(ctx context.Context, deps Deps, sourceControl ports.SourceControl, memo *RequiredChecksMemo, repoFullName string, prNumber int, botToken string) (RevalidateResult, error) {
	owner, repo, splitOK := reposource.SplitFullName(repoFullName)
	if !splitOK {
		return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for auto-merge: repoFullName %q is not shaped owner/repo", repoFullName)
	}

	// Bounded by platform.Timeouts.GitHubGetOpenPRTimeout (G4, fourth
	// adversarial-review round; moved to its own dedicated field, H3,
	// fifth round): this call previously ran on the bare, unbounded ctx
	// this function was handed -- ctx's own only bound is whatever the
	// automerge worker's own tick context happens to carry
	// (internal/app/automerge/worker.go's own PumpOnce/mergeCandidate,
	// which sets none), so a hung GitHub call here could stall a merge
	// tick indefinitely. See GitHubGetOpenPRTimeout's own doc comment
	// (platform/timeouts.go) for what GetOpenPR actually does and why it
	// no longer reuses GitHubGetPRTimeout.
	getPRCtx, cancel := context.WithTimeout(ctx, deps.Timeouts.GitHubGetOpenPRTimeout)
	target, found, err := sourceControl.GetOpenPR(getPRCtx, owner, repo, prNumber, botToken)
	cancel()
	if err != nil {
		return RevalidateResult{}, err
	}
	// H3 (fifth adversarial-review round; corrected, sixth round -- the
	// previous version of this paragraph asserted a uniform failure model
	// for all five of GetOpenPR's sub-calls, sourced to
	// buildOpenPRFromDetail's own doc comment, which makes no such claim
	// and is wrong for two of the five). fetchOpenPRDetail's own failure
	// is a real Go error, already caught by this function's err != nil
	// check two lines above -- a deadline firing during THAT call cannot
	// reach the branch below at all. fetchReviewDecision,
	// fetchChangedFilePaths and (since fixed) fetchCIConclusionLive each
	// swallow their own failure into a degraded field instead, per their
	// own doc comments (listopenprs.go, ports.OpenPR.
	// ReviewDecisionDegraded/ChangedFilesListDegraded/
	// CIConclusionDegraded) -- fetchCIConclusionLive USED TO carry no
	// degraded field for either of its two GETs at all, so a failed call
	// contributed nothing and a status GET confirming "success" beside a
	// failed check-runs GET produced a confident CIConclusionSuccess:
	// only a failure of BOTH GETs fell back to the honest
	// CIConclusionUnknown default. Fixed: CIConclusionDegraded is now
	// this composite's own third degraded signal, and ComputeEligible
	// refuses on it (ReasonCIConclusionDegraded) exactly like it already
	// refused on ReviewDecisionDegraded/ChangedFilesListDegraded's own
	// callers refusing via revalidateCore's hard block and
	// ReasonBlastRadiusUnknown respectively -- a half-read CI composite
	// can no longer produce an eligible PR. What THIS guard (below) closes
	// is a DIFFERENT, narrower hazard: a deadline firing partway through
	// GetOpenPR's own five-call composite still returns here with
	// err == nil and a target reflecting whichever later sub-call the
	// deadline cut short. Left unchecked, that renders downstream as an
	// ordinary, permanent-looking eligibility refusal rather than the
	// transient, retry-worthy timeout it actually was. Detected
	// via getPRCtx's OWN error, checked for DeadlineExceeded specifically
	// -- never a bare non-nil check, which the cancel() call two lines
	// above would ALSO satisfy on the ordinary, well-within-budget
	// success path (a context's recorded error is set by whichever of
	// "its own deadline fired" or "someone called its cancel func"
	// happens FIRST, and never overwritten after -- so DeadlineExceeded
	// surviving past this function's own cancel() call means the
	// deadline is what actually fired here, not this function's own
	// routine cleanup).
	if errors.Is(getPRCtx.Err(), context.DeadlineExceeded) {
		return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for auto-merge: get open pr timed out partway through its own five-call fetch (GitHubGetOpenPRTimeout) -- refusing rather than trusting whichever sub-call was cut short: %w", context.DeadlineExceeded)
	}
	if !found {
		return RevalidateResult{Reason: "this pull request is no longer open"}, nil
	}

	// The worker names no dismissed finding: a pull request that has one
	// never merges unattended (§26.1).
	return revalidateCore(ctx, deps, sourceControl, memo, botToken, repoFullName, prNumber, target, false, nil, guard.HostAutoMergeTick)
}

// RevalidateResult is a revalidation's answer. OK is true only when the
// pull request may merge now: every unmet criterion, if any, is waived
// by an acceptance this path honours. HeadSHA is then the PR's own
// CURRENT head SHA -- the caller passes it straight through to MergePR
// as its optimistic-concurrency guard (ports.MergePRSpec.HeadSHA), so a
// push landing between this revalidation and the merge fails loudly
// rather than merging code nobody just re-checked.
//
// Otherwise Reason is the refusal's text, for a 409 body or a log line,
// and Assessment lists every unmet criterion behind it. Assessment is
// empty only for the one refusal made before any criterion is read: the
// pull request no longer open, or no longer assigned to the actor.
//
// ViaAcceptance/AcceptanceID (finding F1, adversarial review) report
// whether OK was reached ONLY because an applicable acceptance waived a
// criterion the engine would have refused on: a merge this is true for
// is not evidence the engine's own judgment stood, and the caller must
// record it as a different outcome than a clean auto-approval (§21.2).
// AcceptanceID is "" whenever ViaAcceptance is false.
//
// NamedDismissed is the click's names that matched one of the dismissed
// findings this revalidation read (§26.1), in the store's order: what the
// merge's audit row records. Empty when the click named none of them.
type RevalidateResult struct {
	OK             bool
	HeadSHA        string
	Reason         string
	Assessment     autoapproval.MergeAssessment
	ViaAcceptance  bool
	AcceptanceID   string
	NamedDismissed []string
}

// reasonDoesNotMeetCriteria opens every refusal the merge assessment
// decides; the rest of the text names every unmet criterion
// (autoapproval.MergeAssessment.Text).
const reasonDoesNotMeetCriteria = "this pull request does not meet the merge criteria: "

func refusal(assessment autoapproval.MergeAssessment) RevalidateResult {
	return RevalidateResult{Reason: reasonDoesNotMeetCriteria + assessment.Text(), Assessment: assessment}
}

// The texts this package gives a merge criterion the domain does not
// word itself: a live freshness read that failed, at the step it
// failed (the Merge click names the step; the inbox's read model says
// reasonBaseCommitUnconfirmed for any), and the inbox's requirements
// not read with GitHub outbound off.
const (
	reasonBaseCommitUnconfirmed       = "this pull request's base commit could not be confirmed (a live check failed) -- try again shortly"
	reasonBaseAncestryUnconfirmed     = "this pull request's base has changed since this verdict was produced, and whether that change was safe to tolerate could not be confirmed (a live check failed) -- try again shortly"
	reasonAncestorChainUnconfirmed    = "this pull request's ancestor chain could not be confirmed (a live check failed) -- try again shortly"
	reasonAncestorAncestryUnconfirmed = "this pull request's ancestor chain has changed since this verdict was produced, and whether that change was safe to tolerate could not be confirmed (a live check failed) -- try again shortly"

	// reasonRequiredChecksNotRead is the read model's text for the
	// requirements when GitHub outbound is off (aggregate.go): the inbox
	// reads no base branch's required checks without the bot. A
	// configuration, not a failure to retry -- worded so.
	reasonRequiredChecksNotRead = "the checks this pull request's base branch requires are not read in the inbox while this deployment's GitHub outbound is off"
)

// revalidateCore is the SHARED body of RevalidateForMerge/
// RevalidateForAutoMerge -- every check both functions apply to an
// already-resolved target OpenPR, so a human-clicked confirm and a
// machine-initiated merge can never independently drift on what "still
// eligible to merge" means. It gathers every fact the merge assessment
// reads and asks autoapproval.AssessMerge once, so the refusal names
// every unmet criterion, never only the first (§21.2).
//
// The exclusions come first, each read only while none holds yet: a
// draft, a sentinel-fix follow-up, a handoff and a release cut are not
// code-review merge decisions, so such a pull request is refused with
// that one entry and nothing else is read. The release cut is read here
// as the inbox reads it (§15, owner decision 2026-12-16): a release cut
// never merges through this path, on a click or on the worker's tick.
//
// Every other fact is then read without stopping at the first unmet
// one. The one dependency kept is freshness's own: the live base and
// ancestry reads (reviewfreshness.ReadLive) run only for a verdict that
// is current but for its live base -- the verdict's recorded base and
// chain standing in -- since a verdict about another commit, another
// base branch or other rules has no base worth comparing.
//
// sourceControl/token are threaded through from whichever caller already
// resolved target: RevalidateForMerge passes the acting human's own
// OAuth token, RevalidateForAutoMerge the deployment's bot token -- the
// SAME credential each caller used to resolve target. Live reads never
// go through deps.SCMCache here: this is an action, and live truth is
// what it needs.
//
// A store error -- the sentinel-fix exclusion, the release cut, the
// open-findings count, the verdict, the acceptance, the eligibility
// settings -- is returned as err, refusing the merge with a 500: none is
// a property of the pull request, and retrying is the answer.
//
// honorAcceptance (finding F4, adversarial review) is the ONE thing that
// deliberately differs between this core's two callers: true from
// RevalidateForMerge (a human is, right now, clicking Merge), false from
// RevalidateForAutoMerge (nobody is present). When false, this function
// never looks up review_verdict_acceptances at all, so a pull request
// ineligible only through a waivable criterion (§21.1b: the verdict's
// class, the diff size) never merges unattended on the strength of an
// acceptance nobody re-confirmed at click time.
//
// named is the dismissed findings the person's click names
// (RevalidateForMergeNaming): nil from the worker, which names none, so a
// pull request with a dismissed finding never merges unattended.
//
// host is the counted host the re-validation runs for (§33.6): the Merge
// click or the auto-merge tick, under which deps.GuardCount records the
// criteria each assessment read.
func revalidateCore(ctx context.Context, deps Deps, sourceControl ports.SourceControl, memo *RequiredChecksMemo, token string, repoFullName string, prNumber int, target ports.OpenPR, honorAcceptance bool, named []string, host guard.Host) (RevalidateResult, error) {
	hasNeedsHuman, _, isHandoffPR := classifyPRLabels(target.Labels)
	path := autoapproval.PathFacts{Draft: target.Draft, Handoff: isHandoffPR}
	if !path.Draft {
		excluded, err := deps.SentinelFixes.ExistsByFixPRNumber(ctx, repoFullName, int32(prNumber))
		if err != nil {
			return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: check sentinel-fix exclusion: %w", err)
		}
		path.SentinelFixFollowUp = excluded
	}
	if !path.Draft && !path.SentinelFixFollowUp && !path.Handoff {
		releaseCut, err := releaseCutForMerge(ctx, deps, repoFullName, prNumber)
		if err != nil {
			return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: check release cut: %w", err)
		}
		path.ReleaseCut = releaseCut
	}
	if path.Draft || path.SentinelFixFollowUp || path.Handoff || path.ReleaseCut {
		excluded := autoapproval.AssessMerge(autoapproval.MergeInput{Path: path}, autoapproval.EligibilityConfig{})
		// §33.6: the criteria this re-validation read, recorded once per
		// pull request and live head under the host that ran it -- a tick
		// repeated on the same head records nothing again. The recorder
		// logs its own failure and returns nothing, so the answer below is
		// the same whether it worked, failed or is absent.
		deps.GuardCount.RecordAndCount(ctx, host, guard.PullRequestSubject(repoFullName, prNumber, target.HeadSHA), guard.CriterionOutcomes(excluded))
		return refusal(excluded), nil
	}

	// A degraded review-decision read (GitHub's reviews endpoint failed)
	// is never a clean "no changes requested": it is listed as unread
	// and refuses, on the click and on the unattended worker alike.
	if target.ReviewDecisionDegraded {
		platform.Logger(ctx).Warn("decisioninbox: review-decision read was degraded, refusing merge -- could not confirm whether a reviewer requested changes", "repo_full_name", repoFullName, "pr_number", prNumber)
	}
	path.ReviewDecisionRead = !target.ReviewDecisionDegraded
	path.ChangesRequested = target.HasChangesRequested
	path.PlatformAuthored = platformAuthorship(ctx, deps, target.HTMLURL)

	findingCounts, err := countOpenFindings(ctx, deps, repoFullName, prNumber)
	if err != nil {
		return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: count open findings: %w", err)
	}

	record, hasVerdict, err := appreviewverdict.GetLatest(ctx, deps.ReviewVerdict, repoFullName, int32(prNumber))
	if err != nil {
		return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: get latest review verdict: %w", err)
	}

	// The acceptance (§21.1b), read only when honoured: a maintainer+
	// may have authorised proceeding past the waivable criteria for THIS
	// exact verdict. A store error fails closed as err, either way: an
	// acceptance that cannot be confirmed must never read as "applies"
	// nor as "does not apply". Acceptance.Applicable answers "same
	// verdict, no newer attempt (finding F1: a not_assessed attempt posts
	// no verdict row), still not revoked"; a moved base needs no check
	// here, since the base refuses whether or not the acceptance applies.
	var accepted bool
	var acceptanceID string
	var acceptedAt time.Time
	if hasVerdict && honorAcceptance {
		acceptance, acceptanceOK, acceptanceErr := appreviewverdict.GetActiveAcceptance(ctx, deps.ReviewVerdict.Acceptances, repoFullName, int32(prNumber))
		if acceptanceErr != nil {
			return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: get active review verdict acceptance: %w", acceptanceErr)
		}
		if acceptanceOK {
			hasNewerAttempt, newerErr := appreviewverdict.HasNewerReviewAttempt(ctx, deps.ReviewVerdict.Turns, acceptance)
			if newerErr != nil {
				return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: check newer review attempt: %w", newerErr)
			}
			if acceptance.Applicable(record.ID, hasNewerAttempt) {
				accepted = true
				acceptanceID = acceptance.ID
				acceptedAt = acceptance.AcceptedAt
			}
		}
	}

	// The merge gate's own counts (openFindingCounts.fact): an unverified
	// addition blocks merge like any other open finding, a finding resting
	// on what the reviewer could not read holds it for a person, and a
	// dismissed finding the click does not name holds it too, unless the
	// applicable acceptance was recorded after its rebuttal.
	path.OpenFindings = findingCounts.fact(true, named, acceptedAt)

	// The repo's own configured policy (its diff-size threshold, its
	// sensitive-tag list): a read error never falls back to the engine's
	// wider built-in defaults.
	cfg, err := appreviewverdict.LoadEligibilityConfig(ctx, deps.ReviewVerdict, repoFullName)
	if err != nil {
		return RevalidateResult{}, fmt.Errorf("decisioninbox: revalidate for merge: load eligibility config: %w", err)
	}

	// The base branch's required checks at target's head (§21.2's "CI
	// green means the required checks, not the checks that reported"),
	// read live with token -- the person's own on a Merge click, the
	// bot's on the worker -- and evaluated against the checks target's
	// own CI read listed, an App's commit status identified with the same
	// token. The worker hands in one memo per tick, so candidates into
	// the same base share a read; a Merge click hands in none. A failed
	// read is listed as unread (ReasonRequiredChecksUnknown), never as
	// "requires nothing".
	required, requiredErr := readRequiredChecksLive(ctx, deps, sourceControl, memo, requiredChecksSpec(target, token))
	if requiredErr != nil {
		platform.Logger(ctx).Warn("decisioninbox: read base branch's required checks failed -- listed as not read", "error", requiredErr, "repo_full_name", repoFullName, "pr_number", prNumber, "base_ref", target.BaseRef)
	}
	requiredChecks, _ := requiredChecksFact(ctx, required, requiredErr, target, memo.appReads().through(liveAppIDResolver(deps, sourceControl, token)))

	in := headFacts(target, requiredChecks, hasNeedsHuman)
	if hasVerdict {
		in = withRecordedVerdict(in, record)
		if autoapproval.CheckFreshness(in.Freshness()) == autoapproval.ReasonNone {
			live, failure := reviewfreshness.ReadLive(ctx, deps.Timeouts, sourceControl, token, target, record.Context)
			if failure != nil {
				unread, err := freshnessUnreadOnMerge(ctx, failure, repoFullName, prNumber)
				if err != nil {
					return RevalidateResult{}, err
				}
				path.FreshnessUnread = unread
			} else {
				in = withLiveFreshness(in, live)
			}
		}
	}

	assessment := autoapproval.AssessMerge(autoapproval.MergeInput{Eligibility: in, Path: path, Accepted: accepted}, cfg)
	namedDismissed := namedAmong(findingCounts.Dismissed, named)
	// §33.6, as for an exclusion above.
	deps.GuardCount.RecordAndCount(ctx, host, guard.PullRequestSubject(repoFullName, prNumber, target.HeadSHA), guard.CriterionOutcomes(assessment))
	if !assessment.Eligible() {
		return refusal(assessment), nil
	}
	viaAcceptance := assessment.ViaAcceptance()
	if !viaAcceptance {
		acceptanceID = ""
	}
	return RevalidateResult{OK: true, HeadSHA: target.HeadSHA, Assessment: assessment, ViaAcceptance: viaAcceptance, AcceptanceID: acceptanceID, NamedDismissed: namedDismissed}, nil
}

// namedAmong is the hashes of dismissed that named lists, in dismissed's
// order: the dismissed findings a click named, a name matching none left
// out.
func namedAmong(dismissed, named []string) []string {
	if len(named) == 0 {
		return nil
	}
	set := make(map[string]bool, len(named))
	for _, h := range named {
		set[h] = true
	}
	var out []string
	for _, h := range dismissed {
		if set[h] {
			out = append(out, h)
		}
	}
	return out
}

// headFacts is the engine's input as far as target alone answers it:
// the head, its CI, the requirements read for it, the labels, and the
// changed files -- GitHub's own authoritative scalar for the count
// (never len(target.ChangedFiles), capped at one page) and the listing
// for the sensitive paths, known only when the listing was read whole.
// The verdict's half is unset: a pull request with no verdict is listed
// as not assessed.
func headFacts(target ports.OpenPR, requiredChecks autoapproval.RequiredChecks, hasNeedsHuman bool) autoapproval.EligibilityInput {
	return autoapproval.EligibilityInput{
		CurrentHeadSHA:          target.HeadSHA,
		CurrentBaseRef:          target.BaseRef,
		CI:                      ciStateFrom(target.CIConclusion),
		CIConclusionDegraded:    target.CIConclusionDegraded,
		RequiredChecks:          requiredChecks,
		HasNeedsHumanLabel:      hasNeedsHuman,
		ChangedFileCount:        target.ChangedFilesCount,
		TouchedBlastRadius:      autoapproval.ClassifyChangedPaths(target.ChangedFiles),
		TouchedBlastRadiusKnown: !target.ChangedFilesListDegraded,
	}
}

// withRecordedVerdict sets in's verdict half from record, with the
// verdict's recorded base and ancestor chain standing in for the live
// ones (a fast-forward assumed) until withLiveFreshness replaces them:
// CheckFreshness over the result answers every question the live read
// is not needed for -- the head, the base branch, the recorded context,
// the policy version.
func withRecordedVerdict(in autoapproval.EligibilityInput, record reviewverdict.Record) autoapproval.EligibilityInput {
	in.Verdict = record.Verdict
	in.VerdictAssessed = true
	in.VerdictHeadSHA = record.HeadSHA
	in.VerdictBaseRef = record.Context.BaseRef
	in.VerdictBaseSHA = record.Context.BaseSHA
	in.VerdictAncestorChain = record.Context.AncestorChain
	in.VerdictPolicyVersion = record.Context.PolicyVersion
	in.CurrentBaseSHA = record.Context.BaseSHA
	in.CurrentAncestorChain = record.Context.AncestorChain
	in.BaseAdvancedWithoutRewrite = true
	in.AncestorChainAdvancedWithoutRewrite = true
	return in
}

// withLiveFreshness replaces the stand-ins with the live read's facts.
func withLiveFreshness(in autoapproval.EligibilityInput, live reviewfreshness.LiveFacts) autoapproval.EligibilityInput {
	in.CurrentHeadSHA = live.HeadSHA
	in.CurrentBaseRef = live.BaseRef
	in.CurrentBaseSHA = live.BaseSHA
	in.CurrentAncestorChain = live.AncestorChain
	in.BaseAdvancedWithoutRewrite = live.BaseAdvancedWithoutRewrite
	in.AncestorChainAdvancedWithoutRewrite = live.AncestorChainAdvancedWithoutRewrite
	return in
}

// freshnessUnreadOnMerge words a failed live freshness read for the
// Merge click, by the step that failed, and logs it. An unknown step is
// an error: this build would otherwise word it as something it is not.
func freshnessUnreadOnMerge(ctx context.Context, failure *reviewfreshness.Failure, repoFullName string, prNumber int) (autoapproval.Reason, error) {
	logger := platform.Logger(ctx)
	switch failure.Step {
	case reviewfreshness.StepResolveBase:
		logger.Warn("decisioninbox: resolve base branch's live tip failed, refusing merge -- could not confirm the pull request's current base commit", "error", failure.Err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return reasonBaseCommitUnconfirmed, nil
	case reviewfreshness.StepBaseAncestry:
		logger.Warn("decisioninbox: resolve base-advanced-without-rewrite ancestry failed, refusing merge -- could not confirm whether the base's forward movement was safe to tolerate", "error", failure.Err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return reasonBaseAncestryUnconfirmed, nil
	case reviewfreshness.StepAncestorRefUnreadable:
		logger.Warn("decisioninbox: ancestor chain link reported with no ref at all (a degraded stack read), refusing merge -- could not confirm the pull request's current ancestor chain", "repo_full_name", repoFullName, "pr_number", prNumber)
		return reasonAncestorChainUnconfirmed, nil
	case reviewfreshness.StepResolveAncestor:
		logger.Warn("decisioninbox: resolve ancestor chain's own live tip failed, refusing merge -- could not confirm the pull request's current ancestor chain", "error", failure.Err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return reasonAncestorChainUnconfirmed, nil
	case reviewfreshness.StepAncestorAncestry:
		logger.Warn("decisioninbox: resolve ancestor-chain-advanced-without-rewrite ancestry failed, refusing merge -- could not confirm whether the ancestor chain's forward movement was safe to tolerate", "error", failure.Err, "repo_full_name", repoFullName, "pr_number", prNumber)
		return reasonAncestorAncestryUnconfirmed, nil
	default:
		return autoapproval.ReasonNone, fmt.Errorf("decisioninbox: revalidate for merge: live freshness read failed at an unknown step %q: %w", failure.Step, failure.Err)
	}
}
