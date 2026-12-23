// This file (decisioninbox.go) backs §16's own two REST endpoints
// ("decision inbox: read model + API", §16): GET /api/decision-inbox (the
// read model, ListDecisionInbox below) and POST /api/decision-inbox/merge
// (§16.2's own Merge endpoint, MergePullRequest below) -- the ONLY
// state-changing action this Step introduces, and the one place its own
// "read model, not new state" scope (aggregate.go's own doc comment)
// does not apply, since merging is inherently an action against GitHub,
// not a Postgres write.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// maxAcceptReviewVerdictJustificationChars bounds
// AcceptReviewVerdictRequest.Justification's own free-text length (T8,
// round 4, adversarial review). Measured in runes (utf8.RuneCountInString),
// never bytes, so a multi-byte-character justification is not penalized
// for its ENCODING rather than its actual length. Chosen well above
// web/src/session/textSafety.ts's own MAX_FIELD_CHARS (500, the
// DISPLAY-side truncation DecisionInboxView.tsx's own <T> component
// applies) -- deliberately NOT the same number: storage validity and
// render cost are two different concerns, and a legitimate justification
// must never be silently clipped in Postgres just because the unrelated
// display layer truncates longer. Still four orders of magnitude below
// maxRequestBodyBytes' own 1 MiB whole-request cap (helpers.go), which
// was, before this fix, the ONLY limit this field had.
const maxAcceptReviewVerdictJustificationChars = 4000

// ListDecisionInbox backs GET /api/decision-inbox (§16.2/§16.3 -- Phase 5
// half: read model + endpoints). No authz.Authorize gate: this is a
// personalized READ of the caller's own pending decisions, the same
// "everyone, including viewer, read-only" posture §13.3 row 1 already
// grants view_sessions/view_analytics -- a viewer sees their own queue,
// just without the ability to act on any row that isn't already denied
// them by MergePullRequest's own RBAC check below. needs_attention rows
// are included only for an admin actor (§16.1's own parenthetical) --
// enforced inside decisioninbox.Build itself, never filtered here.
func ListDecisionInbox(deps decisioninbox.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		authUser, ok := platform.UserFromContext(ctx)
		if !ok {
			logger.Error("httpapi: no authenticated user in context (route not mounted behind auth.Middleware?)")
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		result, err := decisioninbox.Build(ctx, deps, actorUserID, authz.Role(authUser.Role), time.Now())
		if err != nil {
			logger.Error("httpapi: build decision inbox failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		writeJSON(w, http.StatusOK, decisionInboxResultToDTO(result))
	}
}

// decisionInboxResultToDTO converts the app-layer decisioninbox.Result
// into its REST wire shape (contracts/rest/v1/dtos.schema.json). A pure,
// side-effect-free mapping -- every field here already exists on result;
// this function invents nothing.
func decisionInboxResultToDTO(result decisioninbox.Result) restdtos.ListDecisionInboxResponse {
	items := make([]restdtos.DecisionInboxItem, len(result.Items))
	for i, it := range result.Items {
		items[i] = decisionInboxItemToDTO(it)
	}

	// heldWorkflowAdvances is never null on the wire: an empty list when
	// nothing is held (the contract's array, required).
	held := make([]restdtos.DecisionInboxHeldWorkflowAdvance, len(result.HeldWorkflowAdvances))
	for i, h := range result.HeldWorkflowAdvances {
		held[i] = restdtos.DecisionInboxHeldWorkflowAdvance{
			WorkflowRunId: h.WorkflowRunID,
			SessionId:     h.SessionID,
			SessionTitle:  h.SessionTitle,
			WorkflowName:  h.WorkflowName,
			HeldAt:        h.HeldAt,
		}
	}

	resp := restdtos.ListDecisionInboxResponse{
		Items:                     items,
		ScmAsOf:                   result.SCMAsOf,
		ScmFetchFailed:            result.SCMFetchFailed,
		RequiredChecksNotRead:     result.RequiredChecksNotRead,
		DecisionLatencySampleSize: result.DecisionLatencySampleSize,
		DecisionLatencyComputed:   result.DecisionLatencyComputed,
		// The freeze's banner (§40.2) says what GET /api/autonomy says, in
		// the same shape.
		AutonomyFreeze:            autonomyFreezeDTO(result.AutonomyFreeze),
		AutonomyFreezeUnread:      result.AutonomyFreezeUnread,
		HeldWorkflowAdvances:      held,
		HeldWorkflowAdvancesTotal: result.HeldWorkflowAdvancesTotal,
	}
	if result.DecisionLatencyComputed {
		seconds := result.DecisionLatencyMedian.Seconds()
		resp.DecisionLatencyMedianSeconds = &seconds
	}
	return resp
}

// mergeCriteriaToDTO maps a merge assessment's entries onto the wire's
// MergeCriterion, in the assessment's order: a fresh slice, never nil, so
// a pull request with nothing unmet carries [] rather than no key.
// subject is null except for a required check, which it names.
func mergeCriteriaToDTO(unmet []autoapproval.UnmetCriterion) restdtos.DecisionInboxItemUnmetCriteria {
	out := make(restdtos.DecisionInboxItemUnmetCriteria, len(unmet))
	for i, u := range unmet {
		out[i] = restdtos.MergeCriterion{
			Criterion: restdtos.MergeCriterionCriterion(u.Criterion),
			Kind:      restdtos.MergeCriterionKind(u.Kind),
			Reason:    string(u.Reason),
			Waived:    u.Waived,
		}
		if u.Subject != "" {
			subject := u.Subject
			out[i].Subject = &subject
		}
	}
	return out
}

// mergeRefusalBody is the 409 of POST /api/decision-inbox/merge when the
// merge criteria refuse the pull request: writeError's error text, which
// names every unmet criterion, and the entries themselves under
// unmetCriteria (contracts 1.52.0, MergeCriterion). Like the session
// guard's reason key, an error body is outside the contracts'
// compatibility policy; the element type is graded through the inbox row.
type mergeRefusalBody struct {
	Error         string                                  `json:"error"`
	UnmetCriteria restdtos.DecisionInboxItemUnmetCriteria `json:"unmetCriteria"`
}

func decisionInboxItemToDTO(it decisioninbox.Item) restdtos.DecisionInboxItem {
	dto := restdtos.DecisionInboxItem{
		Kind:           restdtos.DecisionInboxItemKind(it.Kind),
		Title:          it.Title,
		EnteredQueueAt: it.EnteredQueueAt,
		AgeSeconds:     int(it.AgeSeconds),
		Stale:          it.Stale,
		HeldByFreeze:   it.HeldByFreeze,
	}

	if it.RepoFullName != "" {
		dto.RepoFullName = &it.RepoFullName
	}
	if it.PRNumber != 0 {
		n := it.PRNumber
		dto.PrNumber = &n
	}
	if it.HTMLURL != "" {
		dto.HtmlUrl = &it.HTMLURL
	}
	if it.HeadSHA != "" {
		dto.HeadSha = &it.HeadSHA
	}
	if it.Provenance != nil {
		dto.ProvenanceKind = &restdtos.DecisionInboxItemProvenanceKind{Value: string(it.Provenance.Kind)}
		if it.Provenance.RepoFullName != "" {
			dto.ProvenanceRepoFullName = &it.Provenance.RepoFullName
		}
		if it.Provenance.Pattern != "" {
			dto.ProvenancePattern = &it.Provenance.Pattern
		}

		// ciGreen/findings/isHandoff/hasApprovingReview/hasChangesRequested
		// are PR-shaped fields, gated on "is this row a PR at all"
		// (it.Provenance is set unconditionally by buildPROpenItem for
		// EVERY PR row) -- deliberately NOT on Kind: Kind alone cannot
		// distinguish a handoff PR
		// (KindAwaitingApproval, Provenance non-nil) from an ordinary
		// plan-approval row (KindAwaitingApproval, Provenance nil), so the
		// previous Kind==ready_to_merge/needs_review gate silently nulled
		// isHandoff for the ONE row kind that field exists to identify.
		ciGreen := it.CIGreen
		dto.CiGreen = &ciGreen
		// findings renders null, never it.Findings' own internal
		// fail-closed sentinel value, whenever the count itself could not
		// be determined -- see
		// Item.FindingsUnknown's own doc comment: that sentinel exists
		// ONLY to fail the eligibility computation closed, and must never
		// be presented on the wire as an honest, real findings count.
		//
		// unverifiedAdditions (§26.6's amendment) rides with findings: the
		// counter-review additions the server could not count as checked,
		// shown apart from it, null whenever findings is. So does
		// couldNotReadFindings (§26.1): the findings a person decides,
		// never in findings.
		if !it.FindingsUnknown {
			findings := it.Findings
			dto.Findings = &findings
			unverifiedAdditions := it.UnverifiedAdditions
			dto.UnverifiedAdditions = &unverifiedAdditions
			couldNotReadFindings := it.CouldNotReadFindings
			dto.CouldNotReadFindings = &couldNotReadFindings
		}
		isHandoff := it.IsHandoff
		dto.IsHandoff = &isHandoff
		hasApprovingReview := it.HasApprovingReview
		dto.HasApprovingReview = &hasApprovingReview
		hasChangesRequested := it.HasChangesRequested
		dto.HasChangesRequested = &hasChangesRequested
		// mergeableIfRequiredChecksPass (§21.2) is set for every PR-shaped
		// row, like hasChangesRequested: with GitHub outbound off, it is the
		// field a client offers Merge on when the row's base requirements
		// are the one thing the inbox did not read
		// (Item.MergeableIfRequiredChecksPass).
		mergeableIfRequiredChecksPass := it.MergeableIfRequiredChecksPass
		dto.MergeableIfRequiredChecksPass = &mergeableIfRequiredChecksPass
		// dismissedFindings/dismissedMergeable (§26.1): the dismissed
		// findings a Merge click names through its confirmation, null on a
		// row with none.
		if len(it.DismissedFindings) > 0 {
			dismissed := make(restdtos.DecisionInboxItemDismissedFindings, 0, len(it.DismissedFindings))
			for _, d := range it.DismissedFindings {
				dismissed = append(dismissed, dismissedFindingToDTO(d))
			}
			dto.DismissedFindings = &dismissed
			dismissedMergeable := it.DismissedMergeable
			dto.DismissedMergeable = &dismissedMergeable
		}
		// unmetCriteria (§21.2) is set for every PR-shaped row, the
		// handoff and release-cut rows included: the row's one merge
		// assessment (Item.UnmetCriteria), [] exactly when the row is
		// ready_to_merge, never left absent on a pull request.
		unmetCriteria := mergeCriteriaToDTO(it.UnmetCriteria)
		dto.UnmetCriteria = &unmetCriteria

		// verdictId (finding F3, adversarial review) renders whenever this
		// PR has a posted review verdict of record -- the id a client
		// names back on AcceptReviewVerdictRequest.VerdictId so
		// accept-verdict can refuse a mismatch instead of silently binding
		// to whatever verdict happens to be latest at request time.
		if it.VerdictID != "" {
			dto.VerdictId = &it.VerdictID
		}

		// acceptanceId/acceptanceJustification/acceptedAt/acceptedBy
		// (§21.1b) render only when an active, applicable acceptance
		// actually exists for this row -- gated on it.AcceptanceID being
		// non-empty (finding F3b, adversarial review, corrected: a
		// previous version of this gate was `it.AcceptanceJustification !=
		// ""`, which only happened to be equivalent to "an acceptance
		// exists" because AcceptReviewVerdict's own justification is
		// REQUIRED, non-empty input -- a fact this rendering gate had no
		// business depending on, and that nothing here pinned: a required
		// check living entirely in a DIFFERENT file, decisioninbox.go's
		// own AcceptReviewVerdict handler, could be relaxed or deleted
		// without this gate ever failing to compile or obviously breaking
		// -- see that check's own doc comment for the mutation-tested
		// proof). AcceptanceID is the field aggregate.go's own
		// buildPROpenItem sets UNCONDITIONALLY alongside the other three
		// under the identical Applicable/acceptanceContextStillFresh
		// gate (Item.AcceptanceID's own doc comment), so it is the
		// existence signal that is actually true by CONSTRUCTION, not by
		// coincidence. acceptanceId (finding F11 of an earlier round,
		// adversarial review) is the id a client names back on
		// RevokeReviewVerdictAcceptanceRequest.Id. acceptedBy (finding F6,
		// adversarial review) is the missing "by whom" this row's own
		// justification/acceptedAt never named.
		if it.AcceptanceID != "" {
			dto.AcceptanceId = &it.AcceptanceID
			dto.AcceptanceJustification = &it.AcceptanceJustification
			acceptedAt := it.AcceptedAt
			dto.AcceptedAt = &acceptedAt
			if it.AcceptedByUserID != "" {
				dto.AcceptedBy = &it.AcceptedByUserID
			}

			// acceptanceMergeable/acceptanceMergeBlockedReason (round 3,
			// finding R1, adversarial review): rendered under the SAME gate
			// as the rest of this acceptance's own display data --
			// Item.AcceptanceMergeable's own doc comment. The client used to
			// gate its Merge button on acceptanceId's own presence alone
			// (hasAcceptedOverride), which says nothing about whether this
			// acceptance actually unblocks a Merge click right now -- this
			// is the server's own answer to that question, computed by the
			// SAME real eligibility engine RevalidateForMerge re-checks at
			// click time.
			acceptanceMergeable := it.AcceptanceMergeable
			dto.AcceptanceMergeable = &acceptanceMergeable
			if !it.AcceptanceMergeable && it.AcceptanceMergeBlockedReason != "" {
				dto.AcceptanceMergeBlockedReason = &it.AcceptanceMergeBlockedReason
			}
		}

		// isRelease is set unconditionally, exactly like isHandoff above --
		// the field a client checks to render this row's own distinct
		// "release" shape. manifestFindingsCount/aggregateReviewTriggered
		// render ONLY when isRelease is true: an ordinary PR row has no
		// manifest check at all, and rendering a fabricated 0 there would
		// be indistinguishable from a genuine, computed "zero findings"
		// release-cut result. manifestCoveragePartial rides the same gate:
		// it qualifies manifestFindingsCount, so it is meaningless
		// wherever that count is absent.
		isRelease := it.IsRelease
		dto.IsRelease = &isRelease
		if it.IsRelease {
			manifestFindingsCount := it.ManifestFindingsCount
			dto.ManifestFindingsCount = &manifestFindingsCount
			aggregateReviewTriggered := it.AggregateReviewTriggered
			dto.AggregateReviewTriggered = &aggregateReviewTriggered
			manifestCoveragePartial := it.ManifestCoveragePartial
			dto.ManifestCoveragePartial = &manifestCoveragePartial

			// compositionReviewed/compositionDecision (confirmed-major
			// fix): rendered ONLY when isRelease is true, mirroring
			// manifestFindingsCount immediately above -- compositionDecision
			// stays entirely absent from the wire (never a fabricated
			// "pending") unless the composition pass has actually
			// completed (it.CompositionReviewed), so a client can never
			// mistake "not yet reviewed" for a real, still-open decision.
			compositionReviewed := it.CompositionReviewed
			dto.CompositionReviewed = &compositionReviewed
			if it.CompositionReviewed {
				dto.CompositionDecision = &restdtos.DecisionInboxItemCompositionDecision{Value: it.CompositionDecision}
			}
		}
	}
	if it.RiskLabel != "" {
		dto.RiskLabel = &it.RiskLabel
	}

	if it.PlanID != "" {
		dto.PlanId = &it.PlanID
	}
	// planCutKept/planCutTotal: a plan whose text is a frame the
	// sandbox-agent cut (technical plan §6.1), which the approval refuses
	// (ErrPlanCut) -- set together, null for a whole plan.
	if it.PlanCut != nil {
		kept, total := it.PlanCut.Kept, it.PlanCut.Total
		dto.PlanCutKept = &kept
		dto.PlanCutTotal = &total
	}
	if it.SessionID != "" {
		dto.SessionId = &it.SessionID
	}
	if it.FailureReason != "" {
		dto.FailureReason = &it.FailureReason
	}
	if it.AutomationID != "" {
		dto.AutomationId = &it.AutomationID
	}
	if it.ArtifactSummary != "" {
		dto.ArtifactSummary = &it.ArtifactSummary
	}
	// heldModelId/heldReason: a held automation's row (technical plan
	// §45.3), null on every other.
	if it.HeldModelID != "" {
		dto.HeldModelId = &it.HeldModelID
	}
	if it.HeldReason != "" {
		dto.HeldReason = &it.HeldReason
	}
	if it.OutboxID != "" {
		dto.OutboxId = &it.OutboxID
	}
	if it.OutboxKind != "" {
		dto.OutboxKind = &it.OutboxKind
	}
	if it.LastError != "" {
		dto.LastError = &it.LastError
	}

	return dto
}

// dismissedFindingToDTO converts one dismissed finding for the Merge
// confirmation; an empty text, user or name is null on the wire.
func dismissedFindingToDTO(d decisioninbox.DismissedFinding) restdtos.DismissedFinding {
	out := restdtos.DismissedFinding{IdentityHash: d.IdentityHash, FilePath: d.FilePath, Description: d.Description}
	if d.RebuttalText != "" {
		text := d.RebuttalText
		out.RebuttalText = &text
	}
	if d.RebuttedBy != "" {
		by := d.RebuttedBy
		out.RebuttedBy = &by
		if d.RebuttedByName != "" {
			name := d.RebuttedByName
			out.RebuttedByName = &name
		}
	}
	return out
}

// maxNamedDismissedFindings bounds MergePullRequestRequest.dismissedFindings:
// the schema names the bound, and the handler answers 400 above it.
const maxNamedDismissedFindings = 1000

// identityHashShape is a finding's identity hash
// (reviewpost.ComputeFindingIdentity): a sha256 in lowercase hex.
var identityHashShape = regexp.MustCompile(`^[0-9a-f]{64}$`)

// MergePullRequest backs POST /api/decision-inbox/merge (§16.2's own
// Merge endpoint; mockups.html decision 33: "Auto-approved still means
// human-merged... The Merge button re-validates CI, approval state, and
// RBAC server-side at click time; the rendered queue is never trusted as
// authority"). Sequence: decode + validate the request, a CHEAP role-only
// authz pre-check (below), resolve the caller's
// own decrypted GitHub token, LIVE-revalidate (decisioninbox.
// RevalidateForMerge -- never the cache), THEN the SAME authz.Authorize
// call AGAIN -- now authoritative (ActionMergePR, OwnedOrJoined=true --
// only ever legitimately true once revalidation itself has confirmed the
// PR is currently assigned to this actor), THEN call SourceControl.
// MergePR, THEN record the audit log. Any step failing stops the
// sequence -- an already-succeeded GitHub merge is never undone by a
// later step's own failure (only the audit-log write, which is
// best-effort and logged, not retried or rolled back, mirroring this
// codebase's own "the merge already happened, a logging failure must
// never claim otherwise" discipline).
//
// The "approval state" mockups.html's own decision 33 says this endpoint
// re-validates is SPECIFICALLY GitHub's own
// HasChangesRequested fact, enforced inside RevalidateForMerge -- a hard
// block, since nobody should one-click merge a PR a human explicitly
// requested changes on. It is NOT GitHub's own HasApprovingReview: §16.1
// defines ready_to_merge's own "approved" as auto-approval BY THE
// DETERMINISTIC ELIGIBILITY ENGINE (RevalidateForMerge's own
// ComputeAutoApprovalEligible re-check), never a human GitHub review --
// requiring one here on top of that would silently redefine what
// "auto-approved" means for exactly the population this endpoint exists
// to fast-path. HasApprovingReview is surfaced to the actor as a plain
// display field instead (decisioninbox.Item.HasApprovingReview).
func MergePullRequest(deps decisioninbox.Deps, sourceControl ports.SourceControl, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		if sourceControl == nil {
			logger.Error("httpapi: merge pull request: no SourceControl configured")
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		authUser, ok := platform.UserFromContext(ctx)
		if !ok {
			logger.Error("httpapi: no authenticated user in context (route not mounted behind auth.Middleware?)")
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var req restdtos.MergePullRequestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}
		if req.RepoFullName == "" || req.PrNumber <= 0 {
			writeError(w, http.StatusBadRequest, "repoFullName and a positive prNumber are required")
			return
		}
		owner, repo, ok := reposource.SplitFullName(req.RepoFullName)
		if !ok {
			writeError(w, http.StatusBadRequest, "repoFullName must be shaped owner/repo")
			return
		}
		// §26.1: the dismissed findings this click names, after a person
		// confirmed merging past each; nil names none. Each is an identity
		// hash, a name repeated counts once.
		var namedDismissed []string
		if req.DismissedFindings != nil {
			if len(*req.DismissedFindings) > maxNamedDismissedFindings {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("dismissedFindings names at most %d findings", maxNamedDismissedFindings))
				return
			}
			seen := make(map[string]bool, len(*req.DismissedFindings))
			for _, h := range *req.DismissedFindings {
				if !identityHashShape.MatchString(h) {
					writeError(w, http.StatusBadRequest, "dismissedFindings names each finding by its identity hash: 64 lowercase hex characters")
					return
				}
				if !seen[h] {
					seen[h] = true
					namedDismissed = append(namedDismissed, h)
				}
			}
		}

		// Cheap, role-only authz PRE-CHECK --
		// short-circuits a viewer (denied ActionMergePR unconditionally,
		// regardless of OwnedOrJoined -- see authz.Authorize's own
		// matrix, internal/domain/authz/authorize.go) at ZERO I/O, before
		// ever paying for the expensive live SCM re-validation below (up
		// to ~250 GitHub calls under a 3-minute budget, §16.2). Passing
		// OwnedOrJoined=true here is NOT a claim that ownership is
		// already confirmed -- it cannot be, this early -- it is a
		// deliberately PERMISSIVE assumption for a role-only admit/reject
		// test: a role this check rejects (a viewer) would ALSO be
		// rejected by the real, ownership-confirmed check below, so this
		// can never produce a false ALLOW; a role it admits (member,
		// maintainer, admin) still goes on to the authoritative check
		// below, unchanged, once revalidation has actually confirmed
		// assignment. This preserves the documented "OwnedOrJoined is
		// only ever legitimately true once revalidation has confirmed
		// it" property for a MEMBER specifically (action.go's own
		// ActionMergePR doc comment) -- this pre-check does not weaken or
		// replace that, it only ever grants a cheap EARLY rejection to a
		// role the real check would reject anyway.
		actor := authz.Actor{UserID: actorUserID.String(), Role: authz.Role(authUser.Role)}
		if err := authz.Authorize(actor, authz.ActionMergePR, authz.Resource{OwnedOrJoined: true}); err != nil {
			if errors.Is(err, authz.ErrForbidden) {
				writeError(w, http.StatusForbidden, "not authorized to perform this action")
				return
			}
			logger.Error("httpapi: authz.Authorize failed", "error", err, "action", string(authz.ActionMergePR))
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// pgx.ErrNoRows (no linked GitHub identity) is an expected, common
		// outcome -- never logged as an error, mirroring ApplySuggestion's
		// own identical "no usable git credential" 403 (reviewfindings.go).
		identity, err := deps.Identities.GetByUserAndProvider(ctx, actorUserID, sqlcgen.IdentityProviderGithub)
		if err != nil || identity.AccessTokenEncrypted == nil {
			writeError(w, http.StatusForbidden, "no usable git credential for this action")
			return
		}
		plaintextToken, err := platform.DecryptToken(deps.TokenEncryptionKey, identity.AccessTokenEncrypted)
		if err != nil {
			logger.Error("httpapi: decrypt actor's access token failed", "error", err)
			writeError(w, http.StatusForbidden, "no usable git credential for this action")
			return
		}
		// Never logged, here or anywhere it might propagate to -- mirrors
		// scmcredentials.go/reviewfindings.go's own identical discipline.
		token := string(plaintextToken)

		revalidateCtx, cancel := context.WithTimeout(ctx, deps.Timeouts.GitHubListOpenPRsForUserTimeout)
		revalidated, err := decisioninbox.RevalidateForMergeNaming(revalidateCtx, deps, sourceControl, identity.ExternalID, req.RepoFullName, req.PrNumber, token, namedDismissed)
		cancel()
		if err != nil {
			logger.Error("httpapi: revalidate pull request for merge failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !revalidated.OK {
			// The refusal names every unmet criterion
			// (decisioninbox.RevalidateResult.Reason) and, when the merge
			// criteria refused, lists them beside the text. A pull request
			// no longer open or assigned was never assessed: a plain 409.
			if len(revalidated.Assessment.Unmet) > 0 {
				writeJSON(w, http.StatusConflict, mergeRefusalBody{Error: revalidated.Reason, UnmetCriteria: mergeCriteriaToDTO(revalidated.Assessment.Unmet)})
				return
			}
			writeError(w, http.StatusConflict, revalidated.Reason)
			return
		}
		headSHA, viaAcceptance, acceptanceID := revalidated.HeadSHA, revalidated.ViaAcceptance, revalidated.AcceptanceID

		// RBAC -- a DEFENSIVE re-assertion, NOT where a member's own PR
		// ownership is actually enforced (second
		// round, correcting this comment: the previous text here claimed
		// this call's own OwnedOrJoined "becomes true, FOR REAL, once live
		// revalidation has itself confirmed" assignment, and called this
		// "the gate a member's own verdict genuinely depends on" -- both
		// provably false as written: Resource{OwnedOrJoined: true} is the
		// exact same hardcoded literal `true` the pre-check above already
		// passed for the SAME actor/action, and authz.Authorize is pure,
		// so this call can never produce a DIFFERENT verdict than the
		// pre-check already did moments earlier -- its own failure branch
		// is provably unreachable given that. No auth bypass results
		// (every role's verdict is still correct), but a maintainer
		// reading the previous comment could reasonably delete this call
		// believing revalidation's OWN confirmed-assignment fact flows
		// into it, which it does not.
		//
		// The REAL enforcement that this PR is genuinely assigned to THIS
		// actor already happened above, inside RevalidateForMerge: it
		// looks the PR up in sourceControl.ListOpenPRsForUser scoped to
		// the actor's OWN decrypted GitHub identity, and returns
		// a refusal (a 409, this handler never reaches here) when
		// the PR is not in that actor's own assigned/requested-reviewer
		// list. This call is kept anyway as defense in depth for a future
		// edit that threads a REAL, per-call OwnedOrJoined value through
		// here -- do not delete it believing it is dead code with no
		// purpose; it is only ever dead given THIS file's CURRENT
		// all-literal-true design, not because the RBAC gate itself is
		// unnecessary.
		if err := authz.Authorize(actor, authz.ActionMergePR, authz.Resource{OwnedOrJoined: true}); err != nil {
			if errors.Is(err, authz.ErrForbidden) {
				writeError(w, http.StatusForbidden, "not authorized to perform this action")
				return
			}
			logger.Error("httpapi: authz.Authorize failed", "error", err, "action", string(authz.ActionMergePR))
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		mergeCtx, cancel := context.WithTimeout(ctx, deps.Timeouts.GitHubMergePRTimeout)
		mergeSHA, err := sourceControl.MergePR(mergeCtx, ports.MergePRSpec{
			Owner: owner, Repo: repo, Number: req.PrNumber, HeadSHA: headSHA, Token: token,
		})
		cancel()
		if errors.Is(err, ports.ErrShadowSuppressed) {
			// §30.7: recorded, not merged. The operator clicked Merge and
			// the platform did not merge, which is neither an error nor a
			// success and must not be presented as either -- a 500 would
			// tell them something broke, and a 200 would tell them the
			// pull request is merged when it is open.
			//
			// Its own audit action, and deliberately no RecordConfirmed:
			// this path is one of the two producers feeding the
			// contradiction-rate metric, and a confirmation the world
			// never saw would corrupt the instrument that justifies
			// arming auto-merge for real.
			if auditErr := auditlog.Record(ctx, auditLog, actorUserID, "shadow.would_have_merged", "pull_request", fmt.Sprintf("%s/%s#%d", owner, repo, req.PrNumber), map[string]any{
				"repo_full_name": owner + "/" + repo,
				"pr_number":      req.PrNumber,
				"head_sha":       headSHA,
			}); auditErr != nil {
				logger.Error("httpapi: record audit log for suppressed merge failed", "error", auditErr)
			}
			// Merged stays FALSE, which is the whole point: the response
			// says what is true. §30.6 requires a synthetic result to be
			// impossible to mistake for a real one, and "Merged: true"
			// with no SHA would be exactly that mistake.
			writeJSON(w, http.StatusOK, restdtos.MergePullRequestResponse{
				Merged:         false,
				MergeCommitSha: "",
				Message:        "Recorded, not merged: this repository's outgoing changes are suppressed on this deployment.",
			})
			return
		}
		if err != nil {
			var mergeErr *ports.MergePRError
			if errors.As(err, &mergeErr) {
				switch mergeErr.Status {
				case http.StatusMethodNotAllowed:
					writeError(w, http.StatusConflict, "GitHub reports this pull request is not currently mergeable")
				case http.StatusConflict:
					writeError(w, http.StatusConflict, "this pull request changed since it was last checked -- please retry")
				default:
					logger.Error("httpapi: merge pr failed", "error", err)
					writeError(w, http.StatusBadGateway, "merge failed")
				}
				return
			}
			logger.Error("httpapi: merge pr failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// This is the human 1-click merge-completion path §21.2 stage 2's
		// own contradiction-rate
		// metric names as ONE of its two 'confirmed' producers ("the
		// engine's own judgment stood") -- outcomes.go's own
		// RecordConfirmed doc comment, and migration 000070's own doc
		// comment, both ALREADY documented this call as existing here;
		// it did not, until this fix. Before this fix, RecordConfirmed's
		// ONLY real caller was the ARMED auto-merge worker
		// (internal/app/automerge/worker.go) -- so during the ENTIRE
		// toggle-off calibration window (the exact period this metric
		// exists to inform, §21.2: "an admin arms the auto-merge toggle
		// only once this data justifies it"), only 'overridden' rows
		// were EVER written, pinning the contradiction rate at 100% or
		// "not yet computed" for every repo that had not yet armed
		// auto-merge -- exactly the repos this metric is supposed to
		// help an admin decide FOR. Best-effort, mirroring
		// automerge.Worker.mergeCandidate's own identical placement
		// (after the merge succeeds, before the audit-log write): a
		// failure here must never claim the already-succeeded GitHub
		// merge failed.
		//
		// viaAcceptance (finding F1, adversarial review) is
		// RevalidateForMerge's own report of whether THIS merge only
		// happened because an applicable acceptance waived the engine's
		// own refusal -- gates which outcome is recorded, never
		// RecordConfirmed unconditionally: a merge the engine itself
		// refused, and a human's acceptance let proceed, is not evidence
		// the engine's judgment stood, and recording it as 'confirmed'
		// would mechanically drive the contradiction rate down with
		// every such merge -- the exact harm §21.1b names.
		if viaAcceptance {
			appreviewverdict.RecordAcceptedOverride(ctx, deps.ReviewVerdict, req.RepoFullName, int32(req.PrNumber), headSHA)
		} else {
			appreviewverdict.RecordConfirmed(ctx, deps.ReviewVerdict, req.RepoFullName, int32(req.PrNumber), headSHA)
		}

		auditDetail := map[string]any{
			"repo_full_name":   req.RepoFullName,
			"pr_number":        req.PrNumber,
			"merge_commit_sha": mergeSHA,
		}
		// acceptance_id/via_acceptance (finding F1, adversarial review):
		// the merge_pr audit row carries the SAME acceptance fact just
		// used to pick an outcome above, so an operator reading the audit
		// log can see, without a join, that this merge proceeded only
		// because a human waived the engine's own refusal -- absent
		// entirely (never a fabricated false/"") when viaAcceptance is
		// false, mirroring this codebase's own "omit, don't null-pad"
		// convention for a fact that plainly does not apply.
		if viaAcceptance {
			auditDetail["via_acceptance"] = true
			auditDetail["acceptance_id"] = acceptanceID
		}
		// §26.1: the dismissed findings the person named merging past --
		// the names that matched one the revalidation read, never a name
		// matching none -- absent when the click named none of them.
		if len(revalidated.NamedDismissed) > 0 {
			auditDetail["dismissed_findings"] = revalidated.NamedDismissed
		}
		if err := auditlog.Record(ctx, auditLog, actorUserID, "merge_pr", "pull_request", fmt.Sprintf("%s#%d", req.RepoFullName, req.PrNumber), auditDetail); err != nil {
			// The merge already succeeded on GitHub -- a logging failure
			// here must never claim otherwise to the caller (mirrors
			// §17.5's own "the merge already happened" posture for the
			// system-initiated sentinel-fix merge's audit write).
			logger.Error("httpapi: record audit log for merge pr failed", "error", err)
		}

		writeJSON(w, http.StatusOK, restdtos.MergePullRequestResponse{
			Merged:         true,
			MergeCommitSha: mergeSHA,
			Message:        "Pull request merged",
		})
	}
}

// AcceptReviewVerdict backs POST /api/decision-inbox/accept-verdict
// ("human acceptance of a verdict the engine refuses", §21.1b) -- an
// AUTHORISATION, never an override (that section's own words). Gated on
// authz.ActionAcceptReviewVerdict (maintainer+, the SAME row as
// ActionEditReviewVerdict/ActionConfigureAutoApprove -- action.go's own
// doc comment). Binds a new review_verdict_acceptances row to the
// review_verdicts row the caller NAMES via req.VerdictId (finding F3,
// adversarial review -- CORRECTED: an earlier version of this endpoint
// resolved (repoFullName, prNumber)'s own CURRENT latest verdict
// server-side, with the caller never supplying a verdict id at all --
// which let a maintainer authorise a DIFFERENT verdict than the one they
// actually read, if a new attempt posted between their read and this
// request. §21.1b's own contract is "binds to ONE verdict, one attempt
// and one context" -- only the client that read that verdict can name
// it, so this endpoint now requires VerdictId and refuses (409) on a
// mismatch against (repoFullName, prNumber)'s own current latest
// verdict, the SAME "never trust the client-rendered queue as authority"
// discipline MergePullRequest's own re-validation-at-click already
// applies, §16.2/§5.2). This endpoint does NOT itself re-run the live
// eligibility engine (never a live SCM call): it only records the
// authorisation. Whether it actually unblocks a merge is decided, fresh,
// by autoapproval.ComputeEligibleWithAcceptance the next time a Merge is
// attempted (RevalidateForMerge/RevalidateForAutoMerge, revalidate.go)
// -- this handler never re-implements that decision, "never a second
// authority" (CLAUDE.md).
//
// pool (finding F2, adversarial review) is this handler's own new
// dependency: the supersede-then-insert pair appreviewverdict.Accept
// performs must commit or roll back TOGETHER, so this handler now owns
// the transaction boundary itself -- mirrors UpdateMemberRole's own
// identical "handler takes pool directly, begins/defer-rollback/commits"
// shape (members.go) -- and passes deps.ReviewVerdict.Acceptances.
// WithTx(tx) down to Accept, never the bare pool-scoped store. The audit
// log write(s) below now ALSO run inside this SAME transaction
// (auditLog.WithTx(tx), never the bare pool-scoped auditLog this handler
// used to call straight through) -- mirrors auditlog.Record's own
// doc comment ("written in the same transaction as the change") and
// corrects this handler's own previous violation of it: a failure
// writing the audit row now aborts the whole accept (rollback), never a
// logged-and-ignored best-effort write that could leave the acceptance
// committed with no audit trail at all.
func AcceptReviewVerdict(pool *pgxpool.Pool, deps decisioninbox.Deps, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		if deps.ReviewVerdict.Acceptances == nil {
			logger.Error("httpapi: accept review verdict: no ReviewVerdictAcceptanceStore configured")
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if !authorize(w, r, authz.ActionAcceptReviewVerdict, authz.Resource{}) {
			return
		}

		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var req restdtos.AcceptReviewVerdictRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}
		if req.RepoFullName == "" || req.PrNumber <= 0 {
			writeError(w, http.StatusBadRequest, "repoFullName and a positive prNumber are required")
			return
		}
		// verdictId (finding F3, adversarial review) is REQUIRED: §21.1b's
		// own contract is "binds to ONE verdict", and only the client that
		// actually read that verdict can name it -- a server that
		// resolves "current latest" on its own, with no verdict named by
		// the caller, can silently accept a DIFFERENT verdict than the one
		// a maintainer read, if a new attempt posted between their read
		// and this request.
		if strings.TrimSpace(req.VerdictId) == "" {
			writeError(w, http.StatusBadRequest, "verdictId is required")
			return
		}
		justification := strings.TrimSpace(req.Justification)
		if justification == "" {
			writeError(w, http.StatusBadRequest, "justification is required")
			return
		}
		// T8 (round 4, adversarial review): before this bound existed, the
		// ONLY limit on this human-authored, untrusted free-text field was
		// maxRequestBodyBytes' own 1 MiB whole-request cap (helpers.go) --
		// four orders of magnitude past anything a genuine justification
		// needs, and unrelated to it (that cap bounds the WHOLE JSON body,
		// not this one field). A typed 400, mirroring every other
		// validation failure in this handler (verdictId/justification
		// required, above), rather than silently accepting and storing an
		// unbounded value the TEXT column and this endpoint's own
		// TrimSpace call placed no ceiling on.
		if n := utf8.RuneCountInString(justification); n > maxAcceptReviewVerdictJustificationChars {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("justification exceeds the maximum length of %d characters (got %d)", maxAcceptReviewVerdictJustificationChars, n))
			return
		}

		record, hasVerdict, err := appreviewverdict.GetLatest(ctx, deps.ReviewVerdict, req.RepoFullName, int32(req.PrNumber))
		if err != nil {
			logger.Error("httpapi: accept review verdict: get latest review verdict failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !hasVerdict {
			writeError(w, http.StatusConflict, "this pull request has no review verdict of record")
			return
		}
		// A mismatch (finding F3, adversarial review) means a new attempt
		// posted a fresh verdict since the caller last read this PR --
		// refuse rather than silently binding to whatever is latest now,
		// the SAME "the rendered queue is never trusted as authority"
		// discipline MergePullRequest's own re-validation-at-click already
		// applies (§16.2/§5.2): the caller is about to authorise code it
		// never actually saw.
		if record.ID != req.VerdictId {
			writeError(w, http.StatusConflict, "this pull request's review verdict has changed since it was read -- refresh and try again")
			return
		}

		// reason is a best-effort, NO-I/O classification of which of the
		// two waivable eligibility criteria (autoapproval.
		// ComputeEligibleWithAcceptance's own doc comment) this
		// acceptance most likely addresses -- display/audit only, never
		// itself re-checked (reviewverdict.Acceptance.Reason's own doc
		// comment): ComputeEligibleWithAcceptance, at merge time,
		// re-derives eligibility LIVE from the pull request's CURRENT
		// facts and is the sole authority for whether this acceptance
		// actually unblocks anything -- a wrong guess here changes no
		// outcome, only what a human reading the audit trail sees. A
		// verdict already Shippable==auto can only be refused, among the
		// WAIVABLE criteria, by the diff-size threshold or by an open
		// finding resting on what the reviewer could not read (§26.1,
		// autoapproval.CriterionCouldNotReadFindings) -- every other
		// criterion this endpoint could name is mandatory and never
		// waived at all -- so ReasonDiffTooLarge is the best guess this
		// no-I/O classification can make in that case, possibly the
		// wrong one of the two; Shippable != auto is unambiguous.
		reason := autoapproval.ReasonDiffTooLarge
		if record.Verdict.Shippable != review.ShippableAuto {
			reason = autoapproval.ReasonNotShippableAuto
		}

		var verdictID pgtype.UUID
		if err := verdictID.Scan(record.ID); err != nil {
			logger.Error("httpapi: accept review verdict: parse verdict id failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		var attemptID pgtype.UUID
		if record.AttemptID != "" {
			if err := attemptID.Scan(record.AttemptID); err != nil {
				logger.Error("httpapi: accept review verdict: parse attempt id failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: accept review verdict: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		acceptance, superseded, err := appreviewverdict.Accept(ctx, deps.ReviewVerdict.Acceptances.WithTx(tx), appreviewverdict.AcceptInput{
			RepoFullName:  req.RepoFullName,
			PRNumber:      int32(req.PrNumber),
			VerdictID:     verdictID,
			AttemptID:     attemptID,
			HeadSHA:       record.HeadSHA,
			Context:       record.Context,
			Reason:        string(reason),
			Justification: justification,
			AcceptedBy:    actorUserID,
		})
		if err != nil {
			logger.Error("httpapi: accept review verdict failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// review_verdict.accept_supersedes_prior (finding F4, adversarial
		// review): a DISTINCT audit row per superseded acceptance, naming
		// its own id, recorded BEFORE review_verdict.accept below and in
		// the SAME transaction -- so the audit log itself, not just this
		// row's own revocation_reason column, records "this specific prior
		// acceptance was superseded by this specific new one", never
		// leaving it to simply vanish from the trail the way a bare
		// review_verdict.accept entry (naming only the NEW acceptance)
		// used to.
		//
		// resourceId is prior.ID (round 3, finding R6, adversarial review,
		// corrected: the previous version of this call filed this row
		// under the NEW acceptance's own id, with the superseded id only
		// inside detail_json) -- asymmetric with an explicit revoke
		// (RevokeReviewVerdictAcceptance, above), which files ITS OWN audit
		// row under the id of the acceptance it revoked. An audit lookup
		// keyed on the SUPERSEDED acceptance's own id therefore showed no
		// trace it had ever been revoked -- this row is the ONE record
		// that a superseded acceptance was revoked at all, so it must be
		// findable from that acceptance's own id, exactly like an explicit
		// revoke already is. superseding_acceptance_id (renamed from the
		// prior superseded_* detail shape, now redundant with resourceId)
		// is what still lets a reader starting from the NEW acceptance's
		// own id find what it superseded.
		for _, prior := range superseded {
			if err := auditlog.Record(ctx, auditLog.WithTx(tx), actorUserID, "review_verdict.accept_supersedes_prior", "review_verdict_acceptance", prior.ID, map[string]any{
				"repo_full_name":            req.RepoFullName,
				"pr_number":                 req.PrNumber,
				"verdict_id":                prior.VerdictID,
				"justification":             prior.Justification,
				"accepted_by":               prior.AcceptedByUserID,
				"superseding_acceptance_id": acceptance.ID,
				"superseding_verdict_id":    acceptance.VerdictID,
			}); err != nil {
				logger.Error("httpapi: record review_verdict.accept_supersedes_prior audit log failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}

		if err := auditlog.Record(ctx, auditLog.WithTx(tx), actorUserID, "review_verdict.accept", "review_verdict_acceptance", acceptance.ID, map[string]any{
			"repo_full_name": req.RepoFullName,
			"pr_number":      req.PrNumber,
			"verdict_id":     acceptance.VerdictID,
			"reason":         acceptance.Reason,
			"justification":  acceptance.Justification,
		}); err != nil {
			logger.Error("httpapi: record review_verdict.accept audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: accept review verdict: commit tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		writeJSON(w, http.StatusCreated, reviewVerdictAcceptanceToDTO(acceptance))
	}
}

// RevokeReviewVerdictAcceptance backs POST
// /api/decision-inbox/revoke-verdict-acceptance -- §21.1b's own
// "auditable revocation". Gated on the SAME authz.ActionAcceptReviewVerdict
// action as AcceptReviewVerdict above -- action.go's own doc comment
// explains why revocation is deliberately never a stricter role than
// acceptance.
//
// pool (round 3, finding R3, adversarial review) is this handler's own
// new dependency, mirroring AcceptReviewVerdict's own identical fix one
// function up: the revoke write and its own audit log entry now commit or
// roll back TOGETHER, inside a transaction this handler owns. Before this
// fix, the revoke UPDATE committed on the bare pool FIRST, and the audit
// write ran afterward, best-effort, on the bare auditLog -- a failure
// there was logged and swallowed, and the handler still returned 200: a
// revocation could succeed with literally no record of it ever happening.
// §21.1b requires auditable revocation, and auditlog.Record's own doc
// comment is explicit the audit row is "transactionally bound to the
// change it describes... not best-effort" -- the previous version of
// this handler was the one remaining violation of that contract in this
// file (AcceptReviewVerdict's own supersede/accept audit writes were
// already fixed to the identical shape). The hazard here was never a
// torn write (a single UPDATE has no partial-failure mode of its own) --
// it is that "revoked, but unrecorded" is indistinguishable from "never
// revoked" to anyone auditing this table later.
func RevokeReviewVerdictAcceptance(pool *pgxpool.Pool, deps decisioninbox.Deps, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		if deps.ReviewVerdict.Acceptances == nil {
			logger.Error("httpapi: revoke review verdict acceptance: no ReviewVerdictAcceptanceStore configured")
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if !authorize(w, r, authz.ActionAcceptReviewVerdict, authz.Resource{}) {
			return
		}

		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var req restdtos.RevokeReviewVerdictAcceptanceRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}
		if req.RepoFullName == "" || req.Id == "" {
			writeError(w, http.StatusBadRequest, "repoFullName and id are required")
			return
		}
		var id pgtype.UUID
		if err := id.Scan(req.Id); err != nil {
			writeError(w, http.StatusBadRequest, "malformed acceptance id")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: revoke review verdict acceptance: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		acceptance, ok, err := appreviewverdict.RevokeAcceptance(ctx, deps.ReviewVerdict.Acceptances.WithTx(tx), id, actorUserID, req.RepoFullName)
		if err != nil {
			logger.Error("httpapi: revoke review verdict acceptance failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !ok {
			// Guarded UPDATE's own WHERE revoked_at IS NULL clause
			// rejected this write -- distinguish "never existed in this
			// repo" (404) from "exists in this repo but already revoked"
			// (409) with a follow-up read, mirroring
			// RetireFalsePositivePattern's own identical discipline
			// (falsepositivepatterns.go). Read inside the SAME transaction
			// (WithTx(tx)) -- no state changed on this path, so the deferred
			// Rollback above simply discards an empty transaction either
			// way, but reading through a different connection than the
			// failed UPDATE just used would be an unforced inconsistency.
			_, getOK, getErr := appreviewverdict.GetAcceptance(ctx, deps.ReviewVerdict.Acceptances.WithTx(tx), id, req.RepoFullName)
			if getErr != nil {
				logger.Error("httpapi: get review verdict acceptance after failed revoke failed", "error", getErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if !getOK {
				writeError(w, http.StatusNotFound, "no review verdict acceptance with this id")
				return
			}
			writeError(w, http.StatusConflict, "this acceptance is already revoked")
			return
		}

		// The audit write now runs INSIDE the same transaction as the
		// revoke UPDATE above, and its failure aborts the whole revocation
		// (rollback, 500) rather than being logged and ignored -- see this
		// function's own doc comment for the full "why" (finding R3,
		// adversarial review).
		if err := auditlog.Record(ctx, auditLog.WithTx(tx), actorUserID, "review_verdict.revoke_acceptance", "review_verdict_acceptance", acceptance.ID, map[string]any{
			"repo_full_name": acceptance.RepoFullName,
			"pr_number":      acceptance.PRNumber,
			"verdict_id":     acceptance.VerdictID,
		}); err != nil {
			logger.Error("httpapi: record review_verdict.revoke_acceptance audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: revoke review verdict acceptance: commit tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		writeJSON(w, http.StatusOK, reviewVerdictAcceptanceToDTO(acceptance))
	}
}

// reviewVerdictAcceptanceToDTO converts the pure reviewverdict.Acceptance
// shape into its REST wire shape (contracts/rest/v1/dtos.schema.json's
// own ReviewVerdictAcceptance) -- a pure, side-effect-free mapping,
// mirroring decisionInboxItemToDTO's own identical role above.
func reviewVerdictAcceptanceToDTO(a reviewverdict.Acceptance) restdtos.ReviewVerdictAcceptance {
	dto := restdtos.ReviewVerdictAcceptance{
		Id:            a.ID,
		RepoFullName:  a.RepoFullName,
		PrNumber:      int(a.PRNumber),
		VerdictId:     a.VerdictID,
		HeadSha:       a.HeadSHA,
		Reason:        a.Reason,
		Justification: a.Justification,
		AcceptedBy:    a.AcceptedByUserID,
		AcceptedAt:    a.AcceptedAt,
	}
	if a.AttemptID != "" {
		attemptID := a.AttemptID
		dto.AttemptId = &attemptID
	}
	if a.RevokedAt != nil {
		revokedAt := *a.RevokedAt
		dto.RevokedAt = &revokedAt
		if a.RevokedByUserID != "" {
			revokedBy := a.RevokedByUserID
			dto.RevokedBy = &revokedBy
		}
		// revocationReason (finding F4, adversarial review): "explicit" vs
		// "superseded" -- the fact that distinguishes a maintainer+'s own
		// deliberate revoke click from a fresh accept's own automatic
		// supersession, which used to write the IDENTICAL revokedAt/
		// revokedBy shape either way.
		if a.RevocationReason != "" {
			revocationReason := a.RevocationReason
			dto.RevocationReason = &revocationReason
		}
	}
	return dto
}
