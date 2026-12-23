package reviewverdict

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/egressmode"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// Insert appends one review_verdicts row for (repoFullName, prNumber),
// forwarding verdict/headSHA verbatim -- §21.1: "pure storage, never
// re-parsing anything out of posted comment text". store is taken
// directly (already WithTx'd by the caller when a transaction is in
// play, e.g. httpapi.PostReviewVerdict's own existing tx) rather than
// this package opening its own -- mirrors reviewFindings.WithTx(tx)'s own
// identical calling convention at that SAME call site, so this insert
// commits atomically alongside the findings upserts and outbox write
// already happening there.
//
// headSHA == "" is refused outright (never inserted as an empty string)
// -- see migrations/000067_review_verdicts.up.sql's own doc comment for
// why a verdict with no known head SHA must not exist in this table at
// all, rather than existing with a value the auto-approval eligibility
// engine's own stale-verdict guard could never honestly evaluate.
//
// digest (§26.1, extended by §26.2) is forwarded
// verbatim onto the SAME row's own seven digest_* columns (migrations/
// 000077_review_verdicts_digest.up.sql,
// 000078_review_verdicts_description_adequacy.up.sql) -- digest.Summary/
// DescriptionAdequacy/AdequacyExplanation are expected non-empty/in-enum
// by the time this function is called in production
// (reviewpost.ValidateVerdictInput's own ErrEmptyDigestSummary/
// ErrInvalidDescriptionAdequacy/ErrEmptyAdequacyExplanation already
// rejected a malformed one before BuildVerdict ever ran), but this
// function does not itself re-validate that -- exactly like it does not
// re-validate verdict's own fields, trusting its one caller
// (httpapi.PostReviewVerdict) to have already done so.
//
// digest is NOT, however, forwarded byte-for-byte: reviewpost.
// SanitizeDigest (hardening the write path against the
// class PR #188 closed on the read path) runs FIRST, over a local copy --
// see that function's own doc comment (reviewpost/sanitize.go) for the
// full "why the write path too" reasoning. Every model-authored free-text
// digest field (Summary/StackRisks/UnverifiedLimits/AdequacyExplanation/
// ProposedBody/ContestedPoints/each ArchDecision's own three fields) has
// every literal secret-substitution placeholder token stripped and every
// '<'/'>' HTML-entity-escaped before any of the marshaling/persistence
// below ever sees it -- so the row this function writes can never carry a
// placeholder token, whatever future read path re-injects a stored digest
// into a later prompt (none does today). This does NOT double-escape the
// SAME verdict's already-posted GitHub comment: RenderVerdictComment
// (httpapi.PostReviewVerdict's own earlier call, reviewverdict.go) renders
// the ORIGINAL, unsanitized in-memory digest -- Digest is passed by VALUE
// into both this function and RenderVerdictComment, so this function's own
// local sanitized copy is never visible to that already-completed
// rendering. See reviewpost.SanitizeDigest's own doc comment for the full
// "no double-escaping, verified not assumed" argument.
// reviewPath (§26.3) is the posting turn's own turns.
// review_depth, forwarded verbatim -- empty ("", reviewtriage.ReviewDepth
// zero value) is a legitimate, common value (a verdict whose own turn
// never resolved a depth, or a caller that predates this Step), persisted
// as a genuine SQL NULL, never the literal string "" (nonEmptyStringPtr
// below).
//
// counterReview/factCheck/factCheckKilled (§26.4/§26.6) are
// forwarded verbatim from the SAME already-validated VerdictInput this
// verdict/digest were themselves built from -- counterReview's own empty
// value (light path, §26.9) persists as NULL via nonEmptyStringPtr
// exactly like reviewPath's own identical degradation; factCheck is
// UNCONDITIONALLY non-empty by the time this function is called in
// production (reviewpost.ValidateVerdictInput's own ErrInvalidFactCheck
// already rejected anything else before BuildVerdict ever ran), but this
// function does not itself re-validate that, exactly like it does not
// re-validate any other field. factCheckKilled persists as a genuine SQL
// NULL only when this function is never reached by a real caller at all
// (there is no "unset" VerdictInput.FactCheckKilled distinct from 0 --
// factCheckKilledPtr below always returns a non-nil pointer).
//
// repoSettings/platformShadow (§30.8) resolve this row's OWN epoch stamp
// (suppressed_in_shadow, migrations/
// 000105_review_verdicts_shadow_epoch.up.sql) via egressmode.Resolve --
// the SAME single authority postgres.OutboxStore.Create already uses for
// the outbox's own identical stamp -- computed here, at this table's one
// INSERT, rather than trusted from any caller-supplied value: a verdict
// is written once, synchronously, so (unlike the outbox's own async
// retries) there is no delivery-time recheck to pair this stamp with --
// see migrations/000105's own doc comment for why that asymmetry is
// safe. The exclusion this stamp feeds lives entirely in the read
// queries (GetLatestNonShadowReviewVerdict, ListLatestAutoApprovedInRepo,
// ListNonShadowReviewVerdictsInWindow) -- §30.8: "never call-site
// checks".
//
// archDecisionTags/archDecisionRoots (§31.6) are forwarded verbatim onto
// this row's own arch_decision_tags/arch_decision_roots columns
// (migrations/000113) -- the caller has already read them off THIS
// verdict's own turn (turns.review_depth_decision's own ArchDecisionTags/
// ArchDecisionRoots, computed once at turn-creation time via
// autoapproval.ClassifyChangedPaths/ClassifyChangedRoots over that
// turn's own ChangedPaths). This function does no classification of its
// own -- exactly like it forwards reviewPath/counterReview/factCheck
// verbatim rather than re-deriving any of them.
//
// knowledgeMode/knowledgeInfluenced (§31.2/§31.7's own mode buffer and
// G5) mirror reviewPath's own identical "forwarded verbatim from this
// verdict's own posting turn" shape, one column further:
// knowledgeMode is turns.review_knowledge_mode (migrations/000114),
// persisted as review_verdicts.knowledge_mode (migrations/000115) --
// empty forwards as a genuine SQL NULL via nonEmptyStringPtr below,
// exactly like reviewPath's own identical degradation.
// knowledgeInfluenced is NOT forwarded from a turn column directly: the
// caller has already derived it (knowledge.InjectedRecord, unmarshalled
// from that SAME turn's turns.review_knowledge_decision, migrations/
// 000116) as "this record carries at least one injected id" --
// review_verdicts.knowledge_influenced (migrations/000117) is NOT NULL
// DEFAULT false, so a caller that has no turn to read (this function's
// own zero value) safely persists false, never an ambiguous NULL.
// verdictContext/attemptID (§21.1's amendment) forward the rest of what
// this verdict examined, beyond headSHA above -- verdictContext is the
// posting turn's own turns.review_verdict_context, already unmarshaled
// by the caller (httpapi.PostReviewVerdict) into reviewverdict.Context;
// attemptID is that SAME turn's own id. Both forward verbatim onto this
// row's own base_ref/base_sha/ancestor_chain/policy_version/attempt_id
// columns (migrations/000130_review_verdicts_context.up.sql) -- this
// function does no resolution of its own, mirroring reviewPath/
// counterReview/factCheck's own identical "caller already resolved it,
// this function only persists" contract. verdictContext.BaseRef == ""
// (the zero value, or a caller whose own turn predates the amendment)
// persists base_ref/base_sha as genuine SQL NULL via nonEmptyStringPtr
// below -- never the empty string -- so internal/domain/autoapproval.
// ComputeEligible reads it back as UNKNOWN, exactly like a pre-migration
// row.
//
// secondFactCheck (§26.6's amendment) is reviewpost.BuildSecondFactCheck's
// result for the posting VerdictInput: the second fact-check run, over
// what the counter-review added, persisted onto its own three columns
// (migrations/000154) and never folded into factCheck/factCheckKilled,
// which stay the first run's. Its zero value persists three NULLs --
// nothing to record.
//
// counterReviewRecord (§45.2, §26.4) is the posting gen's own record of
// its counter-reviewer, CounterReviewRecordForGen's result, persisted
// verbatim onto counter_review_pin/counter_reviewer_model (migrations/
// 000196); its zero value persists two NULLs, "not recorded".
//
// header (§26.1 item 1) is what the posted comment's header shows beside
// the class, persisted onto why_line/shippable_blockers (migrations/000203)
// -- see Header for what is stored and why a stored class and its stored
// blockers cannot disagree. Its zero value persists two NULLs, "not
// recorded".
//
// kind (§21.1b, §21.5) is the verdict's kind, reviewverdict.KindOf of the
// turn the verdict is attributed to, persisted onto review_verdicts.kind
// (migrations/000207); empty persists NULL, "recorded before the column".
//
// opts carries what is recorded beyond the parameters above (InsertOptions);
// only the first is read, and none records nothing more.
func Insert(ctx context.Context, store *postgres.ReviewVerdictStore, repoSettings *postgres.RepoSettingsStore, platformShadow bool, repoFullName string, prNumber int32, headSHA string, sessionID pgtype.UUID, verdict review.Verdict, digest reviewpost.Digest, reviewPath reviewtriage.ReviewDepth, counterReview review.CounterReviewStatus, factCheck reviewpost.FactCheckStatus, factCheckKilled int, secondFactCheck reviewpost.SecondFactCheck, archDecisionTags, archDecisionRoots []string, knowledgeMode string, knowledgeInfluenced bool, verdictContext reviewverdict.Context, attemptID pgtype.UUID, counterReviewRecord reviewverdict.CounterReviewRecord, header Header, kind reviewverdict.Kind, opts ...InsertOptions) (reviewverdict.Record, error) {
	var opt InsertOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	if headSHA == "" {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: insert: refusing to persist a verdict with no known head sha for %s#%d", repoFullName, prNumber)
	}
	// counter_review stores the reviewer's own report (§26.1).
	// review.CounterReviewUncorroborated is the server's finding about
	// that report, resolved by reviewpost.BuildVerdict and rejected from
	// every payload by reviewpost.ValidateVerdictInput; this is the one
	// writer of the column, so it refuses the value too, and no caller
	// can store the server's finding as though the reviewer had said it.
	if counterReview == review.CounterReviewUncorroborated {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: insert: refusing to persist the server-only counter-review state %q as the reviewer's report for %s#%d", counterReview, repoFullName, prNumber)
	}

	whyLine, blockersJSON, err := header.columns(verdict.Shippable)
	if err != nil {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: insert: %w for %s#%d", err, repoFullName, prNumber)
	}

	suppressedInShadow := egressmode.Resolve(ctx, egressmode.Deps{
		RepoSettings:   repoSettings,
		PlatformShadow: platformShadow,
	}, repoFullName).Suppressed()

	// hardening: sanitize a LOCAL copy of digest before anything
	// below marshals or persists it -- see this function's own doc comment
	// (above) and reviewpost.SanitizeDigest's own doc comment for the full
	// "why" and the "no double-escaping" argument. digest (the parameter)
	// is intentionally never reassigned in place beyond this one line --
	// everything below reads only this new, sanitized value.
	digest = reviewpost.SanitizeDigest(digest)

	blastRadiusJSON, err := marshalTags(verdict.BlastRadius)
	if err != nil {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: insert: marshal blast radius: %w", err)
	}

	archDecisionsJSON, err := marshalArchDecisions(digest.ArchDecisions)
	if err != nil {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: insert: marshal digest arch decisions: %w", err)
	}

	// Marshalled through marshalStrings, never json.Marshal directly: a
	// nil slice marshals to "null", which the gate's own containment
	// operator cannot match and which is indistinguishable from a decode
	// failure. marshalStrings' copy through make gives an honestly empty
	// "[]" instead, so a verdict with no tags is reachable by the
	// selector's recency fallback and by nothing else.
	archDecisionTagsJSON, err := marshalStrings(archDecisionTags)
	if err != nil {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: marshal arch decision tags: %w", err)
	}
	archDecisionRootsJSON, err := marshalStrings(archDecisionRoots)
	if err != nil {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: marshal arch decision roots: %w", err)
	}

	ancestorChainJSON, err := marshalAncestorChain(verdictContext.AncestorChain)
	if err != nil {
		return reviewverdict.Record{}, fmt.Errorf("reviewverdict: marshal ancestor chain: %w", err)
	}

	row, err := store.Insert(ctx, sqlcgen.InsertReviewVerdictParams{
		RepoFullName:              repoFullName,
		PrNumber:                  prNumber,
		HeadSha:                   headSHA,
		RiskLevel:                 string(verdict.RiskLevel),
		Premise:                   string(verdict.Premise),
		BlastRadius:               blastRadiusJSON,
		FilesChanged:              int32(verdict.FilesChanged),
		TestsCoverage:             string(verdict.TestsCoverage),
		DocsDrift:                 string(verdict.DocsDrift),
		ProposedShippable:         string(verdict.ProposedShippable),
		Shippable:                 string(verdict.Shippable),
		SessionID:                 sessionID,
		DigestSummary:             nonEmptyStringPtr(digest.Summary),
		DigestArchDecisions:       archDecisionsJSON,
		DigestStackRisks:          nonEmptyStringPtr(digest.StackRisks),
		DigestUnverifiedLimits:    nonEmptyStringPtr(digest.UnverifiedLimits),
		DigestDescriptionAdequacy: nonEmptyStringPtr(string(digest.DescriptionAdequacy)),
		DigestAdequacyExplanation: nonEmptyStringPtr(digest.AdequacyExplanation),
		DigestProposedBody:        nonEmptyStringPtr(digest.ProposedBody),
		ReviewPath:                nonEmptyStringPtr(string(reviewPath)),
		CounterReview:             nonEmptyStringPtr(string(counterReview)),
		FactCheck:                 nonEmptyStringPtr(string(factCheck)),
		FactCheckKilled:           factCheckKilledPtr(factCheckKilled),
		DigestContestedPoints:     nonEmptyStringPtr(digest.ContestedPoints),
		SuppressedInShadow:        suppressedInShadow,
		ArchDecisionTags:          archDecisionTagsJSON,
		ArchDecisionRoots:         archDecisionRootsJSON,
		KnowledgeMode:             nonEmptyStringPtr(knowledgeMode),
		KnowledgeInfluenced:       knowledgeInfluenced,
		BaseRef:                   nonEmptyStringPtr(verdictContext.BaseRef),
		BaseSha:                   nonEmptyStringPtr(verdictContext.BaseSHA),
		AncestorChain:             ancestorChainJSON,
		PolicyVersion:             int32(verdictContext.PolicyVersion),
		AttemptID:                 attemptID,
		AdditionsFactCheck:        nonEmptyStringPtr(string(secondFactCheck.Reported)),
		AdditionsFactCheckKilled:  additionsFactCheckKilledPtr(secondFactCheck),
		AdditionsCheck:            nonEmptyStringPtr(string(secondFactCheck.Resolved)),
		// §26.2 as amended: risk_level above stores the verdict's derived risk
		// (verdict.RiskLevel, BuildVerdict's ShippableAssessment.Risk) and
		// this column the reviewer's own (verdict.ReportedRiskLevel). A
		// Verdict built without it stores NULL, which reads back as
		// risk_level (reportedRiskLevelFromRow).
		ReportedRiskLevel: nonEmptyStringPtr(string(verdict.ReportedRiskLevel)),
		// §45.2: the posting gen's record of its counter-reviewer, NULL
		// for "not recorded" (CounterReviewRecordForGen).
		CounterReviewPin:     nonEmptyStringPtr(string(counterReviewRecord.Pin)),
		CounterReviewerModel: nonEmptyStringPtr(counterReviewRecord.Model),
		// §26.1 item 1: the header beside the class, from header's one
		// assessment (Header.columns); two NULLs when not recorded.
		WhyLine:           whyLine,
		ShippableBlockers: blockersJSON,
		// §21.5: the verdict's kind, NULL when the caller names none.
		Kind: nonEmptyStringPtr(string(kind)),
		// §26.6, §21.5: the primary fact-check run read from the trace,
		// NULL when not measured. Recorded only.
		FactCheckCorroborated: opt.FactCheckCorroborated,
	})
	if err != nil {
		return reviewverdict.Record{}, err
	}
	return recordFromRow(row), nil
}

// InsertOptions is what Insert records beyond its parameters, a trailing
// options value so that a measure the verdict endpoint adds needs no change
// at Insert's many other call sites, which record none of it. Its zero
// value records nothing more.
type InsertOptions struct {
	// FactCheckCorroborated (§26.6, §21.5) is reviewverdict.FactCheckInTrace
	// of the posting turn's trace, persisted onto
	// review_verdicts.fact_check_corroborated (migrations/000210): nil,
	// NULL, when the reviewer reported the run skipped or the trace could
	// not show it. A measurement only: nothing that decides reads it.
	FactCheckCorroborated *bool
}

// nonEmptyStringPtr returns nil for an empty string, or a pointer to s
// otherwise -- so an unset/blank digest field is stored as a real SQL
// NULL (migrations/000077's own "not yet computed" convention), never the
// empty string "", which this table's own reader (digestFromRow,
// convert.go) would otherwise be unable to distinguish from a genuinely
// empty-but-present value.
func nonEmptyStringPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// factCheckKilledPtr converts n into sqlcgen.InsertReviewVerdictParams.
// FactCheckKilled's own *int32 column shape -- ALWAYS a non-nil pointer
// (unlike nonEmptyStringPtr above): there is no "unset" FactCheckKilled
// value distinct from 0 (reviewpost.VerdictInput.FactCheckKilled is a
// plain int, always present on every VerdictInput, validated non-negative
// by ValidateVerdictInput before this function is ever called in
// production) -- a real, non-NULL 0 in review_verdicts.fact_check_killed
// therefore always means "a real INSERT recorded zero kills" (fact_check
// == 'skipped', or a 'done' pass that happened to remove nothing), never
// "no value was ever recorded" -- that latter case is what a genuine SQL
// NULL (a pre-existing row, this column simply not existing yet) means
// instead.
func factCheckKilledPtr(n int) *int32 {
	v := int32(n)
	return &v
}

// additionsFactCheckKilledPtr is review_verdicts.additions_fact_check_killed
// for c: the count the reviewer reported for the second run, or NULL when
// it reported no second run -- unlike factCheckKilledPtr above, the second
// run is optional, so "no run reported" and "a run that killed nothing"
// are kept apart.
func additionsFactCheckKilledPtr(c reviewpost.SecondFactCheck) *int32 {
	if c.Reported == "" {
		return nil
	}
	v := int32(c.ReportedKilled)
	return &v
}

// CounterReviewRecordForGen is what sandbox records of its counter-reviewer
// (technical plan §45.2, migrations/000195) when that record is gen's own:
// gen is the gen that posts the verdict, the one its bearer token was
// checked against. A record of another gen -- an earlier gen's, left by a
// spawn of a binary that records nothing, or none at all -- is "not
// recorded", the zero value, never another gen's answer.
func CounterReviewRecordForGen(sandbox sqlcgen.Sandbox, gen int32) reviewverdict.CounterReviewRecord {
	if sandbox.CounterReviewPinGen == nil || *sandbox.CounterReviewPinGen != gen {
		return reviewverdict.CounterReviewRecord{}
	}
	return counterReviewRecord(sandbox.CounterReviewPin, sandbox.CounterReviewerModel)
}

// CounterReviewRecordForVerdict is the counter-reviewer a verdict names: the
// one the gen that ran the review was told of. attributed is the turn the
// verdict is attributed to, the reminded review's for a follow-up, and its
// own record (turns.counter_review_pin, migrations/000222) is that gen's
// while it names the gen the turn was sent to; a follow-up may run on a
// later gen, told of another. A turn with no such record, one sent before
// turns kept any or by a previous binary, leaves the posting gen's
// (CounterReviewRecordForGen), as before.
func CounterReviewRecordForVerdict(attributed sqlcgen.Turn, sandbox sqlcgen.Sandbox, postingGen int32) reviewverdict.CounterReviewRecord {
	if told, sent := attributed.CounterReviewGen, attributed.DispatchedSandboxGen; told != nil && sent != nil && *told == *sent {
		return counterReviewRecord(attributed.CounterReviewPin, attributed.CounterReviewerModel)
	}
	return CounterReviewRecordForGen(sandbox, postingGen)
}

// counterReviewRecord is the record two nullable columns hold.
func counterReviewRecord(pin, model *string) reviewverdict.CounterReviewRecord {
	var record reviewverdict.CounterReviewRecord
	if pin != nil {
		record.Pin = review.CounterReviewPin(*pin)
	}
	if model != nil {
		record.Model = *model
	}
	return record
}

// Header is what a verdict's header shows beside its class (§26.1 item 1),
// as the verdict endpoint hands it to Insert: the reviewer's why-line, and
// the ShippableAssessment that computed the class -- the same two values
// the posted comment renders (reviewpost.RenderVerdictComment's summary and
// shippable).
//
// Insert stores the assessment's blockers, never a list built elsewhere,
// and refuses an assessment whose class is not the class it stores
// (verdict.Shippable), so a stored class and its stored blockers come from
// one computation and cannot disagree: no blockers exactly when the class
// is auto. The why-line is stored as reviewpost.SanitizeWhyLine gives it.
//
// The zero value is "not recorded" and stores two NULLs, what a verdict
// stored before migrations/000203 reads back as. A why-line with no
// assessment is refused: the two are written together or not at all.
type Header struct {
	// WhyLine is PostReviewVerdictRequest.summary, as the reviewer wrote it.
	WhyLine string
	// Assessment is the ShippableAssessment review.ComputeShippable
	// returned for this verdict (reviewpost.BuildVerdict's second result).
	Assessment review.ShippableAssessment
}

// errHeaderWithoutAssessment and errHeaderClassDisagrees are Insert's
// refusals of a Header that would store a why-line or blockers the stored
// class does not come with.
var (
	errHeaderWithoutAssessment = errors.New("refusing to persist a why-line without the assessment that computed the class")
	errHeaderClassDisagrees    = errors.New("refusing to persist blockers computed for a different class than the one stored")
)

// columns returns h's why_line and shippable_blockers values for a row
// whose stored class is class: two NULLs for the zero Header, and an error
// when h would store a why-line without blockers or blockers whose
// assessment computed another class.
func (h Header) columns(class review.Shippable) (*string, []byte, error) {
	assessed := h.Assessment.Class()
	if assessed == "" {
		if h.WhyLine != "" {
			return nil, nil, errHeaderWithoutAssessment
		}
		return nil, nil, nil
	}
	if assessed != class {
		return nil, nil, fmt.Errorf("%w: the assessment computed %q, the verdict stores %q", errHeaderClassDisagrees, assessed, class)
	}
	blockers, err := marshalBlockers(h.Assessment.Blockers())
	if err != nil {
		return nil, nil, fmt.Errorf("marshal shippable blockers: %w", err)
	}
	whyLine := reviewpost.SanitizeWhyLine(h.WhyLine)
	return &whyLine, blockers, nil
}
