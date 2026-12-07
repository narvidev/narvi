package reviewverdict

import (
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// Record is one review_verdicts row (§21.1) -- an envelope around an
// unmodified review.Verdict value plus the persistence-layer facts that
// package deliberately never carries (doc.go's own "why Record is not
// review.Verdict itself"). Built by internal/app/reviewverdict from a
// freshly-inserted or freshly-read sqlcgen.ReviewVerdict row; never
// constructed with a hand-computed Verdict.Shippable (review.Verdict's
// own CONTRACT, unaffected by this wrapper).
type Record struct {
	// ID is review_verdicts.id -- this row's own immutable, database-
	// assigned identity (migrations/000067_review_verdicts.up.sql: "id
	// UUID PRIMARY KEY DEFAULT gen_random_uuid()"), forwarded verbatim.
	// Added for Acceptance's own use (acceptance.go, "human acceptance
	// of a verdict the engine refuses", §21.1b): Acceptance.VerdictID
	// binds to exactly this value, mirroring AttemptID's own identical
	// "adapter-independent, caller converts at the boundary" contract
	// (§11) -- a plain string, never pgtype.UUID/uuid.UUID. The zero
	// value (an empty string) is what a Record hand-built by a caller
	// that never populated it reads back as -- every real reader
	// (internal/app/reviewverdict.recordFromRow) always sets this from
	// row.ID, which is NOT NULL, so an empty ID here can only mean "this
	// Record did not come from a real review_verdicts row".
	ID           string
	RepoFullName string
	PRNumber     int32
	// HeadSHA is the commit this verdict was produced against -- see
	// migrations/000067_review_verdicts.up.sql's own doc comment for the
	// full "why" and where it comes from.
	HeadSHA string
	Verdict review.Verdict
	// CreatedAt is when this verdict was POSTED (review_verdicts.created_at,
	// Postgres's own now() at INSERT time) -- never re-derived or
	// defaulted by this package (no Clock -- CLAUDE.md/§11); the caller
	// supplies it from the row it already fetched.
	CreatedAt time.Time
	// Digest is §26.1's own merge-readout content (§26.1), persisted
	// alongside Verdict above on the SAME review_verdicts row (migrations/
	// 000077_review_verdicts_digest.up.sql) -- carried here, on Record,
	// rather than on Verdict itself, for the exact same reason HeadSHA/
	// CreatedAt already are: Digest is a persistence-layer fact review.
	// Verdict's own closed seven-field contract never grows to hold
	// (review/doc.go's own design call #4; reviewpost.Digest's own doc
	// comment). The zero value (Digest{}) is what a pre-existing row reads
	// back as -- every field empty/nil, indistinguishable from "requested
	// but the agent reported nothing", by construction (this migration's
	// own doc comment).
	Digest reviewpost.Digest
	// ReviewPath is §26.3's own light/deep routing decision (§26.3),
	// persisted verbatim from the posting turn's own turns.review_depth
	// column (migrations/000081_review_verdicts_review_path.up.sql) --
	// the zero value (empty ReviewDepth("")) is what a pre-existing row
	// reads back as, or a verdict whose own turn never resolved a depth
	// at all, mirroring Digest's own identical "zero value means not yet
	// recorded" precedent immediately above.
	ReviewPath reviewtriage.ReviewDepth
	// CounterReview is §26.4's own structural-enforcement signal
	// (§26.4), persisted verbatim from the posting VerdictInput's own
	// CounterReview field (migrations/000084_review_verdicts_counter_
	// review.up.sql) -- the zero value (review.CounterReviewStatus(""))
	// is what a pre-existing row, or any light-path row (§26.9: this field
	// has no meaning there), reads back as.
	CounterReview review.CounterReviewStatus
	// FactCheck/FactCheckKilled are §26.4's own diff-only fact-check
	// pass outcome (§26.6), persisted verbatim -- unlike CounterReview,
	// schema-required UNCONDITIONALLY at the posting endpoint (both
	// paths), so the zero value here means only "posted before fact-check
	// tracking existed", never "this path never runs fact-check".
	FactCheck       reviewpost.FactCheckStatus
	FactCheckKilled int
	// SecondFactCheck (§26.6's amendment) is the second fact-check run,
	// over what the counter-review added, recorded apart from
	// FactCheck/FactCheckKilled (migrations/000154): the reviewer's report
	// and the server's resolution. The zero value is what a row with
	// nothing to record -- a light-path verdict, a deep one whose
	// counter-review added nothing and reported no second run, or a row
	// posted before the migration -- reads back as.
	SecondFactCheck reviewpost.SecondFactCheck
	// Context (§21.1's amendment) is the rest of what this verdict
	// examined, beyond HeadSHA above -- base ref/sha, ordered ancestor
	// chain, and the eligibility-policy version in effect at fetch time.
	// Context.BaseRef == "" means this row predates the amendment (no
	// context was ever recorded) -- see internal/domain/autoapproval.
	// ComputeEligible's own doc comment for why that reads as UNKNOWN,
	// never as a match.
	Context Context
	// AttemptID (§21.1's amendment) is an identifier distinct from
	// Context above -- the turn that produced this verdict (turns.id),
	// forwarded verbatim from the SAME turns.GetByDispatchedMessageID
	// call HeadSHA itself already depends on (httpapi.PostReviewVerdict --
	// finding F3's own replacement for the session-wide
	// GetProcessingTurnForSession lookup this comment previously named).
	// "Two
	// attempts over identical code share a context; exactly one may
	// publish the current result, which a context alone cannot express."
	// Kept a plain string (never pgtype.UUID/uuid.UUID), mirroring
	// internal/domain/plan.ID/internal/domain/authz.Actor.UserID's own
	// identical "adapter-independent, caller converts at the boundary"
	// precedent (§11: domain has zero external dependencies) -- this
	// field used to be pgtype.UUID directly, which made this package
	// import the Postgres driver (round-10 finding C). The zero value
	// (an empty string) is what a pre-existing row, or any caller that
	// predates this Step, reads back as -- this Step does not itself
	// build the "which attempt publishes" mechanism (§39.3's own
	// atomic-claim idiom is the first real consumer); it only makes the
	// fact recordable.
	AttemptID string
}

// Context is the review-context snapshot (§21.1's amendment) a review
// verdict was actually produced against, beyond HeadSHA -- BaseRef/BaseSHA
// (this PR's own immediate base at context-fetch time, review.
// PreFetchedContext's own identical fields), AncestorChain (review.
// AncestorChainFromStack's own ordered result, forwarded verbatim -- never
// recomputed here), and PolicyVersion (autoapproval.CurrentPolicyVersion
// at fetch time). Marshaled verbatim onto turns.review_verdict_context
// (turn-scoped, exactly like HeadSHA/turns.review_head_sha -- see that
// column's own migration doc comment for the "why" this is scoped to the
// turn and never a per-(repo,PR) column) and forwarded, at verdict-post
// time, onto review_verdicts' own base_ref/base_sha/ancestor_chain/
// policy_version columns.
//
// PreparedEra (§30.8 as amended) is the egress era the turn's prompt was
// prepared in, recorded on the turn only (it is never a review_verdicts
// column): see PreparedEra and PreparedInEra.
type Context struct {
	BaseRef       string                `json:"baseRef"`
	BaseSHA       string                `json:"baseSha"`
	AncestorChain []review.AncestorLink `json:"ancestorChain,omitempty"`
	PolicyVersion int                   `json:"policyVersion"`
	PreparedEra   *PreparedEra          `json:"preparedEra,omitempty"`
}

// PreparedEra is the egress era a review turn's prompt was prepared in
// (§30.8's epoch discipline: stamp the decision when it is taken). The
// already-answered block -- the part of the prompt that tells the reviewer
// what not to report again -- reads the pull request's findings with the
// repository's live era in one statement, and the era it read is stamped
// here, on the turn's review_verdict_context.
type PreparedEra struct {
	// LiveSince is the repository's promotion (repo_settings.
	// live_egress_promoted_at) the block was fenced with; nil when the
	// repository was in shadow then, so the block listed shadow findings.
	LiveSince *time.Time `json:"liveSince,omitempty"`
}

// PreparedInEra reports whether a review attempt was prepared in the live
// era that began at liveSince (the zero time: the repository is not live
// now, so no attempt is). With a stamp, the attempt's prompt must have
// been fenced with that very promotion: a prompt prepared in shadow, or
// before a demotion and the re-promotion since, may have told the reviewer
// not to report again a finding the live era does not count, so its
// verdict is recorded and delivered as shadow (§30.8), and the first live
// verdict comes from an attempt prepared live. Without one -- a turn whose
// prompt read no finding row, whose read failed, or that predates the
// stamp -- the attempt counts as prepared live when its turn was created at
// or after the promotion. Pure: every input is a recorded fact.
func PreparedInEra(c Context, turnCreatedAt, liveSince time.Time) bool {
	if liveSince.IsZero() {
		return false
	}
	if c.PreparedEra != nil {
		return c.PreparedEra.LiveSince != nil && c.PreparedEra.LiveSince.Equal(liveSince)
	}
	return !turnCreatedAt.Before(liveSince)
}
