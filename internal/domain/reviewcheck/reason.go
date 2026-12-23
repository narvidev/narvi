package reviewcheck

import (
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// NotAssessedReason names why an attempt ended with no verdict, when the
// control plane refused the attempt itself before it ran and so knows why.
// The zero value is the common case: the attempt ran and ended without a
// verdict, for a reason that lives in its session, and the check says only
// that it did not complete (ComputeOutput).
type NotAssessedReason string

const (
	// NotAssessedPersonalLinkOnly means the review's model is available here
	// only through a person's own provider link, which a pull request's
	// review never runs on (technical plan §29.4). The same name as the
	// refused turn's own reason, providercredential.RefusalPersonalLinkOnly.
	NotAssessedPersonalLinkOnly = NotAssessedReason(providercredential.RefusalPersonalLinkOnly)

	// NotAssessedRolloutNotEnrolled means the review was not run because
	// the pull request's repository is not enrolled in this deployment's
	// cohort rollout (technical plan §32.4): its sandbox was not started,
	// or its prompt not sent to a live one, and the attempt ended before
	// it ran.
	NotAssessedRolloutNotEnrolled NotAssessedReason = "rollout_not_enrolled"

	// NotAssessedSubstrateUnsupported means the review's sandbox could not
	// be started because the deployment's sandbox provider cannot give
	// the session's environment what it requires -- Docker, or enforced
	// egress (technical plan §27.5): the spawn was refused and the attempt
	// ended before it ran.
	NotAssessedSubstrateUnsupported NotAssessedReason = "substrate_unsupported"

	// NotAssessedPromptNotDelivered means the review's prompt could not be
	// delivered to its sandbox -- the send failed, or no live connection
	// was there to take it -- so the attempt ended before the review ran.
	NotAssessedPromptNotDelivered NotAssessedReason = "prompt_not_delivered"

	// NotAssessedRepoEntitlementRevoked means the review was not run because
	// an administrator of this deployment revoked new work on the pull
	// request's repository (technical plan §31.4): its sandbox was not
	// started, or its prompt not sent to a live one, and the attempt ended
	// before it ran.
	NotAssessedRepoEntitlementRevoked NotAssessedReason = "repo_entitlement_revoked"

	// NotAssessedReviewCheckoutUnsupported means the review was not run
	// because its sandbox's agent cannot check out the commit the review
	// was asked about (technical plan §21.1): the agent predates the
	// checkout, so the sandbox image needs rebuilding with a current one.
	NotAssessedReviewCheckoutUnsupported NotAssessedReason = "review_checkout_unsupported"

	// NotAssessedReviewCheckoutFailed means the review was not run because
	// its sandbox did not check out the commit the review was asked about
	// within the bound (technical plan §21.1): the sandbox never reported,
	// the pull request's ref could not be fetched or no longer holds that
	// commit, or the checkout kept failing.
	NotAssessedReviewCheckoutFailed NotAssessedReason = "review_checkout_failed"

	// NotAssessedRepoHooksUnsupported means the review was not run because
	// its sandbox's agent cannot boot without the repository's hooks, which
	// a review of a pull request whose head is not in its base repository
	// requires (technical plan §6.4, §27.1): the agent predates that, so the
	// sandbox image needs rebuilding with a current one.
	NotAssessedRepoHooksUnsupported NotAssessedReason = "repo_hooks_unsupported"

	// NotAssessedRuntimeCapability means the review was not run because
	// its session's agent runtime does not declare a capability a review
	// needs (technical plan §45.2, internal/domain/agentruntime): the turn
	// was refused at dispatch, naming the capability and the runtime,
	// rather than run with fewer guarantees.
	NotAssessedRuntimeCapability NotAssessedReason = "runtime_capability"

	// NotAssessedRuntimeModel means the review was not run because its
	// session's agent runtime cannot run the review's model (technical
	// plan §45.3, agentruntime.CheckModel): the runtime's catalogue does not
	// list it, the runtime does not run its provider, or the credential the
	// session resolves for that provider is of a kind the runtime does not
	// accept. The turn was refused at dispatch, naming the model and the
	// runtime, and never run on another model in its place.
	NotAssessedRuntimeModel NotAssessedReason = "runtime_model"

	// NotAssessedNoVerdict means the review ran and completed without
	// posting its verdict, and was then failed for it (technical plan
	// §36.2's backstop): after the one follow-up that asked for the verdict
	// alone also ended without one, or when that follow-up could not be
	// created. Internal: carried in the outbox payload, never a contract
	// value.
	NotAssessedNoVerdict NotAssessedReason = "no_verdict"

	// NotAssessedSpendCap means the review completed without posting its
	// verdict, and the one follow-up that would have asked for it was ended
	// before it ran, because the session had reached its spend cap
	// (technical plan §36.2, §40.1). The same name as the session guard's
	// refusal reason, sessionguard.ReasonSpendCap.
	NotAssessedSpendCap = NotAssessedReason(sessionguard.ReasonSpendCap)

	// NotAssessedNoProgress means the review completed without posting its
	// verdict, and the one follow-up that would have asked for it was ended
	// before it ran, because the session had run its budget of work with no
	// observable progress (technical plan §36.2, §40.3's amendment). The
	// same name as the session guard's refusal reason,
	// sessionguard.ReasonNoProgress.
	NotAssessedNoProgress = NotAssessedReason(sessionguard.ReasonNoProgress)

	// NotAssessedRelayCeiling means the review ended without a verdict
	// because its model calls reached a bound of the model relay on one
	// attempt (technical plan §45.5): what they may cost, or how many there
	// may be. Nothing ends an attempt for it until a review's calls go
	// through the relay.
	NotAssessedRelayCeiling NotAssessedReason = "relay_ceiling"
)

// notAssessedExplanations is the sentence each named reason adds to a
// not-assessed check's summary. A reason absent from it (the zero value,
// or one a newer binary named during a rolling deploy) adds nothing.
var notAssessedExplanations = map[NotAssessedReason]string{
	NotAssessedPersonalLinkOnly: "Its model is available here only through a person's own provider link, " +
		"and a pull request's review never runs on one. An admin can add a deployment credential " +
		"for the model's provider, or the review can use another model.",
	NotAssessedRolloutNotEnrolled: "Its repository is not enrolled in this deployment's rollout, so the review " +
		"was not run. An admin can enroll the repository, then request the review again.",
	NotAssessedSubstrateUnsupported: "The deployment's sandbox provider cannot give this session's environment " +
		"what it requires (Docker, or enforced egress), so no sandbox could be started for it. An admin can " +
		"change the provider or the environment, then request the review again.",
	NotAssessedPromptNotDelivered: "Its prompt could not be delivered to the review's sandbox, so the review " +
		"did not run. Requesting the review again sends it anew.",
	NotAssessedRepoEntitlementRevoked: "An administrator of this deployment revoked new work on its repository, " +
		"so the review was not run. An administrator can restore the repository, then request the review again.",
	NotAssessedReviewCheckoutUnsupported: "The review's sandbox runs an agent too old to check out the commit the review " +
		"was asked about, so the review was not run on another tree. Rebuild the sandbox image so it carries a " +
		"current agent, then request the review again.",
	NotAssessedReviewCheckoutFailed: "The review's sandbox did not check out the commit the review was asked about, " +
		"so the review was not run on another tree. The session names what the sandbox reported; requesting the " +
		"review again checks the commit out anew.",
	NotAssessedRepoHooksUnsupported: "The review's sandbox runs an agent too old to boot without the repository's hooks, " +
		"which a review of a pull request whose head is not in its base repository requires, so the review was not run. " +
		"Rebuild the sandbox image so it carries a current agent, then request the review again.",
	NotAssessedRuntimeCapability: "The review's session runs on an agent runtime that does not declare a capability a review needs, " +
		"so the review was not run with fewer guarantees. The session names the capability; an administrator can set the " +
		"deployment's default runtime to one that declares it.",
	NotAssessedRuntimeModel: "The review's session runs on an agent runtime that cannot run the review's model, " +
		"so the review was not run on another model in its place. The session names the model and the runtime; an administrator " +
		"can choose a model the runtime runs, or give it a credential it accepts for the model's provider, then request the review again.",
	NotAssessedNoVerdict: "The review ran but ended without posting its verdict, so it counts as not completed. " +
		"Requesting the review again runs it anew.",
	NotAssessedSpendCap: "The review ran but ended without posting its verdict, and this session has reached its spend cap, " +
		"so the verdict was not asked for again. An administrator can raise the cap, then request the review again.",
	NotAssessedNoProgress: "The review ran but ended without posting its verdict, and this session has run its budget of work " +
		"with no observable progress, so the verdict was not asked for again. Requesting the review again resumes it.",
	NotAssessedRelayCeiling: "The review stopped before its verdict because its model calls reached the most one review attempt " +
		"may make or spend. Requesting the review again starts a new attempt, with its own limit; a smaller pull request, " +
		"or a cheaper model, leaves more room.",
}

// ComputeOutputWithReason is ComputeOutput, with a not-assessed check's
// summary extended by what reason names -- the caller-side enrichment
// Output's own doc comment allows: it appends, never replaces what
// ComputeOutput decided, and every other Phase ignores reason.
func ComputeOutputWithReason(p Phase, reason NotAssessedReason) Output {
	out := ComputeOutput(p)
	if p != PhaseTerminalNotAssessed {
		return out
	}
	if explanation, ok := notAssessedExplanations[reason]; ok {
		out.Summary += " " + explanation
	}
	return out
}
