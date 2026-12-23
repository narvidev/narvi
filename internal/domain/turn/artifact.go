package turn

// This file is technical plan §36's one decision for a turn that ends
// without the artifact it was mandated to emit: the broken-contract
// backstop, and the one reminder that precedes it for a missing verdict.
// The session actor gathers the evidence in the transaction that ends the
// turn and applies what DecideArtifactEnd returns (sessionactor's
// artifactend.go); nothing here reads anything.

// Artifact names an artifact a turn can be mandated to emit, or the answer
// a narrowed review request owes: the value of turns.missing_artifact
// (migrations/000185), an open column a later release may add a value to.
type Artifact string

const (
	// ArtifactVerdict is §8.2's verdict, posted through the verdict tool,
	// which a whole review attempt is mandated to emit.
	ArtifactVerdict Artifact = "verdict"
	// ArtifactStepOutcome is §25.6's step outcome, posted through the
	// step-outcome tool, which a step whose definition requires it is
	// mandated to emit.
	ArtifactStepOutcome Artifact = "step_outcome"
	// ArtifactAnswer is the answer a narrowed review request owes its
	// requester. It carries no mandate: a narrowed turn that ends without
	// one records that and fails nothing.
	ArtifactAnswer Artifact = "answer"
)

// ArtifactEvidence is what the session actor reads, in the transaction that
// ends a turn, of the turn and of the turn its artifact is attributed to --
// itself, or for a follow-up the turn it reminds.
type ArtifactEvidence struct {
	// AgentCompleted is true when the agent's own end was a completion. A
	// failed, cancelled or timed-out end is never decided here.
	AgentCompleted bool
	// Readable is false when a read the decision needs failed, or a
	// correlator it needs was missing: the backstop cannot answer.
	Readable bool

	// ReviewSession is true when the turn's session is a pull request's
	// review session.
	ReviewSession bool
	// WholeAttempt is true when the attributed turn is a whole review
	// attempt (turns.is_review_attempt today).
	WholeAttempt bool
	// Narrowed is true when the turn is a narrowed review request
	// (IsNarrowedRequest).
	Narrowed bool
	// VerdictPosted is true when the verdict endpoint recorded a verdict
	// attributed to the attributed turn (turns.verdict_posted_at).
	VerdictPosted bool

	// StepMandated is true when the step run attributed to the turn belongs
	// to a step whose definition requires an outcome report.
	StepMandated bool
	// StepOutcomePosted is true when that step run has an outcome posted.
	StepOutcomePosted bool

	// IsReminder is true when the turn is itself a follow-up
	// (turns.reminder_of set): it is never reminded again.
	IsReminder bool
	// OtherTurnOpen is true when another turn of the session is pending,
	// dispatched or processing: a person's queued turn, or a newer attempt.
	OtherTurnOpen bool
	// StopStanding is true when a person's stop stands on the session, or
	// flagged this turn.
	StopStanding bool
	// Frozen is true when autonomy is frozen (technical plan §40.2).
	Frozen bool
}

// ArtifactDecisionKind is what the session actor does at a turn's end.
type ArtifactDecisionKind string

const (
	// ArtifactNone means the turn ends as the agent reported.
	ArtifactNone ArtifactDecisionKind = "none"
	// ArtifactRemind means the turn ends as the agent reported, and one
	// follow-up turn in the same session asks for what is missing.
	ArtifactRemind ArtifactDecisionKind = "remind"
	// ArtifactBackstop means the turn is failed, with the missing artifact
	// recorded.
	ArtifactBackstop ArtifactDecisionKind = "backstop"
	// ArtifactNoAnswer means a narrowed turn that ended without an answer stays
	// completed, records it, and tells its requester no answer came.
	ArtifactNoAnswer ArtifactDecisionKind = "no_answer"
)

// ArtifactDecision is DecideArtifactEnd's answer.
type ArtifactDecision struct {
	Kind ArtifactDecisionKind
	// Missing lists the mandated artifacts the turn ended without, the
	// verdict first; empty for ArtifactNone and ArtifactNoAnswer.
	Missing []Artifact
	// Unanswered is true when the turn is a narrowed request that completed
	// without an answer: its requester is owed the no-answer reply, once,
	// whatever else is decided -- ArtifactNoAnswer when nothing mandated is
	// missing, but also a reminder or a backstop for a step outcome the turn
	// owed as well. The answer carries no mandate of its own, so it never
	// fails a turn and never delays its reply.
	Unanswered bool
}

// Recorded is what turns.missing_artifact records for d, one value, in
// this precedence: verdict, then step outcome, then answer. A backstopped
// turn is failed for a mandated artifact, so it records the first one
// missing -- the verdict before a step outcome -- and never the answer,
// which carries no mandate (its reply is still owed, Unanswered). A turn
// that stays completed records the answer it ended without: ArtifactNoAnswer,
// and a reminder for a narrowed turn's step outcome, whose follow-up records
// its own miss. Nothing otherwise: a reminded turn that owes no answer ends
// as the agent reported.
func (d ArtifactDecision) Recorded() Artifact {
	switch d.Kind {
	case ArtifactBackstop:
		if len(d.Missing) > 0 {
			return d.Missing[0]
		}
	case ArtifactNoAnswer:
		return ArtifactAnswer
	case ArtifactRemind:
		if d.Unanswered {
			return ArtifactAnswer
		}
	}
	return ""
}

// DecideArtifactEnd decides a turn's end against its mandated artifacts
// (technical plan §36.2), by these rules in order:
//
//  1. An end that is not a completion, or evidence that could not be read,
//     is ArtifactNone: a failed end is already failed, and a backstop that
//     cannot answer never invents a failure.
//  2. The missing artifacts are the mandated ones without evidence: the
//     verdict, when the attributed turn is a whole review attempt in a
//     review session and no verdict was posted for it; the step outcome,
//     when the step is mandated and none was posted.
//  3. With nothing missing, a narrowed turn with no verdict posted is
//     ArtifactNoAnswer, and any other turn ArtifactNone.
//  4. With something missing, the decision is ArtifactBackstop when the
//     turn is itself a reminder, another turn is open, a stop stands, or
//     autonomy is frozen; ArtifactRemind otherwise.
//
// Independently of rules 3 and 4, a narrowed turn with no verdict posted is
// Unanswered: its requester's no-answer reply is owed whether nothing else
// is missing (ArtifactNoAnswer) or a mandated step outcome is too, reminded
// or backstopped.
//
// A session-guard refusal is decided when the follow-up is created, and
// falls back to ArtifactBackstop there, as does a follow-up that could not
// be inserted.
func DecideArtifactEnd(e ArtifactEvidence) ArtifactDecision {
	if !e.AgentCompleted || !e.Readable {
		return ArtifactDecision{Kind: ArtifactNone}
	}
	unanswered := e.Narrowed && !e.VerdictPosted
	var missing []Artifact
	if e.ReviewSession && e.WholeAttempt && !e.VerdictPosted {
		missing = append(missing, ArtifactVerdict)
	}
	if e.StepMandated && !e.StepOutcomePosted {
		missing = append(missing, ArtifactStepOutcome)
	}
	if len(missing) == 0 {
		if unanswered {
			return ArtifactDecision{Kind: ArtifactNoAnswer, Unanswered: true}
		}
		return ArtifactDecision{Kind: ArtifactNone}
	}
	if e.IsReminder || e.OtherTurnOpen || e.StopStanding || e.Frozen {
		return ArtifactDecision{Kind: ArtifactBackstop, Missing: missing, Unanswered: unanswered}
	}
	return ArtifactDecision{Kind: ArtifactRemind, Missing: missing, Unanswered: unanswered}
}

// NarrowedRequestFacts are the turn columns IsNarrowedRequest and
// IsCompositionPass read.
type NarrowedRequestFacts struct {
	// ReviewSession is true when the turn's session is a pull request's
	// review session (a github_pr_sessions row names it).
	ReviewSession bool
	// IsReviewAttempt is turns.is_review_attempt.
	IsReviewAttempt bool
	// HasReviewHead is true when turns.review_head_sha is set.
	HasReviewHead bool
	// HasRequestTrigger is true when turns.request_trigger is set.
	HasRequestTrigger bool
	// IsReminder is true when turns.reminder_of is set.
	IsReminder bool
	// CompositionPass is true when the turn is the release composition
	// review (review.PromptIsCompositionReview over its stored prompt),
	// which runs on the release pull request's review session, records a
	// head, and posts to its own findings tool, never a verdict.
	CompositionPass bool
}

// IsNarrowedRequest reports whether a turn is a narrowed review request:
// a mention on a pull request's review session that already exists, which
// carries its diff's head but is no review attempt, no lane recorded its
// trigger, and it is neither a follow-up nor the release composition pass.
// Such a turn owes its requester an answer and carries no verdict mandate
// (technical plan §36.2). Once a turn records its review kind (§21.1b),
// that column replaces this body.
func IsNarrowedRequest(f NarrowedRequestFacts) bool {
	return f.ReviewSession && !f.IsReviewAttempt && f.HasReviewHead && !f.HasRequestTrigger && !f.IsReminder && !f.CompositionPass
}

// IsCompositionPass reports whether a turn is the release composition pass
// (technical plan §15.3): a turn of a pull request's review session that
// carries its diff's head and the composition prompt, is no review
// attempt, and neither answers a recorded trigger nor follows up on
// another turn. The prompt alone never decides: a person may write
// anything in a turn's text, and a turn taken for this pass is dispatched
// to a runtime that runs no other turn of a review session
// (agentruntime.Needs).
func IsCompositionPass(f NarrowedRequestFacts) bool {
	return f.ReviewSession && !f.IsReviewAttempt && f.HasReviewHead && !f.HasRequestTrigger && !f.IsReminder && f.CompositionPass
}

// MissingArtifactWarning is the persisted session warning a turn records
// when it ended without an artifact (technical plan §36.2): what was missing,
// and what it means for the turn. A value this release does not know reads
// as a broken contract.
func MissingArtifactWarning(artifact Artifact) string {
	switch artifact {
	case ArtifactVerdict:
		return "This turn ended without posting the review verdict it was asked for, so it is marked failed and the review counts as not completed."
	case ArtifactStepOutcome:
		return "This turn ended without reporting the outcome its workflow step requires, so it is marked failed and the step is blocked."
	case ArtifactAnswer:
		return "This turn ended without posting an answer to the request it was asked, so the pull request was told that no answer was produced."
	default:
		return "This turn ended without an artifact it was required to produce, so it is marked failed."
	}
}
