// This file (reviewretrigger.go) implements §8.2's ("review sessions",
// §8.2) own manual re-trigger-via-BUTTON surface: POST
// /api/sessions/:id/review/retrigger (§12.2 item 2's own "re-run action"
// on the Code review view). This is the THIRD of §8.2's three manual
// re-trigger surfaces -- see internal/adapters/inbound/github's own doc.go
// for the other two (an @mention comment, and the new label lane) and for
// why all three are equally legitimate, deliberate human commands (§5.1).
//
// Unlike the other two, this handler never creates a brand-new review
// session -- it targets an ALREADY-KNOWN session_id (the URL itself), so
// there is no "first mention on this PR" ambiguity for
// github_pr_sessions' own atomic claim to resolve; this handler never
// touches that claim row at all. What it DOES reuse from §8.2/46's
// own existing machinery: CreateTurnCore (turn.go) with AlwaysQueue --
// the SAME policy coalesce.go's own REUSE branch uses via
// CreateTurnForBot (bot.go) -- so a manual re-review click behaves exactly
// like another @mention on the same PR: it always succeeds, queuing
// alongside whatever else is already Pending/Dispatched/Processing on this
// session, rather than the ordinary REST CreateTurn endpoint's own
// RejectIfOpen 409. A human clicking "re-run review" on a PR that already
// has other review turns in flight should queue behind them, not be told
// to try again later -- the two surfaces (@mention, button) are the same
// kind of command wearing a different UI.

package httpapi

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	appplatformswitch "github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	appreviewtriage "github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// manualRetriggerPromptText is this endpoint's own fixed, deterministically-
// synthesized turn prompt -- a REST button click carries no request body
// at all (this endpoint deliberately never accepts one: any re-run
// phrasing is rendered server-side, never client-supplied, mirroring §5.2's
// "any re-run phrasing a posted verdict recommends ... is rendered
// server-side from the verdict's own typed fields, never generated ... by
// a model" -- the same discipline applied here to a human's own explicit
// button click, which needs no model-generated wording at all). Mirrors
// internal/adapters/inbound/github's own labelRetriggerPromptText constant
// exactly in kind (a plain, fixed string, never model-generated) -- worded
// distinctly only so a maintainer reading turns.prompt later can tell
// which of §8.2's three manual surfaces actually triggered a given
// turn.
// The text lives in reviewcontext, beside the composition every review
// lane shares, so the review bench (§21.5) hashes what is sent.
const manualRetriggerPromptText = reviewcontext.ManualRetriggerPromptText

// RetriggerReview backs POST /api/sessions/{sessionID}/review/retrigger.
// 404 if sessionID doesn't exist; 400 if it exists but was never created
// via a GitHub PR mention (github_pr_sessions has no reverse row for it --
// this action is meaningless for a session with no PR to review); 403 if
// the authenticated caller fails the authz.ActionRetriggerReview check
// (§13.3 row 5: "edit review verdicts; re-trigger reviews; auto-approval
// eligibility config" -- admin/maintainer only, no member own/joined
// carve-out, unlike CreateTurn's own ActionPromptSession gate); otherwise
// 201 with the newly-queued turn, exactly like CreateTurn's own response
// shape.
//
// Audit fix: this endpoint previously authorized against
// authz.ActionPromptSession (the SAME own/joined-aware check CreateTurn's
// REST endpoint applies), which let a plain member re-trigger a review on
// any session they created or joined -- a privilege escalation against
// §13.3's own RBAC matrix, which reserves "re-trigger reviews" for
// admin/maintainer with no member carve-out at all (unlike row 2's
// ordinary prompt/create carve-out). ActionRetriggerReview has no
// allowIfOwned entry (domain/authz/authorize.go), so ownership/
// participation is never consulted here any more -- ownedOrJoined is no
// longer computed at all (it would be silently ignored by Authorize for
// this Action regardless, per Resource's own doc comment on fields an
// Action doesn't consult), avoiding a wasted Postgres participants read on
// every call.
//
// No intentSvc parameter (F1, §23 follow-up fix, review Finding 1):
// this endpoint used to thread the platform's real *intentclassifier.
// Service straight through to CreateTurnCore below, which meant a plan
// sitting in StatusAwaitingApproval on this session made createTurnLocked's
// own plan_followup block (turn.go) classify manualRetriggerPromptText
// (plus review.RenderTurnPrompt's own folded-in diff/stack/verdict-tool
// text once diffFetcher is wired) as if it were a human's own amend-vs-
// answer reply -- but a manual re-review button click is a deterministic
// system command, never a reply to the plan at all; there is no human
// text here for that classifier to legitimately read. CreateTurnCore is
// now always called with a literal nil intentSvc below, which -- per that
// function's own nil-safe contract (turn.go's own doc comment: "a nil
// intentSvc ... skips classification entirely and falls back to the
// pre-existing 'always decline' awaiting-plan gate behavior") -- degrades
// this endpoint to the SAME safe, deterministic "decline while a plan is
// awaiting approval" outcome every pre-existing caller already got, with no
// outbound LLM call spent classifying text that was never a reply to
// begin with (the fail-safe direction §23's own review batch requires:
// "when in doubt, skip classification rather than guess").
// reviewTriageDeps/reviewModelDeep (§26.3) mirror internal/
// adapters/inbound/github's own identical SessionCoalescer.ReviewTriage/
// ReviewModelDeep fields -- see that struct's own doc comment.
// archDecisions/knowledgeRanker (§31.6) mirror reviewTriageDeps/
// reviewModelDeep's own identical "own SessionCoalescer.ReviewTriage/
// ReviewModelDeep fields" cross-reference in spirit, and
// internal/adapters/inbound/github's own identical Config.ArchDecisions/
// KnowledgeRanker fields (handler.go) in shape -- see this function's own
// FetchPriorArchDecisions call site for the full "why".
func RetriggerReview(pool *pgxpool.Pool, sessions *postgres.SessionStore, turns *postgres.TurnStore, plans *postgres.PlanStore, auditLog *postgres.AuditLogStore, registry *sessionactor.Registry, guard *turnguard.Guard, prSessions *postgres.GitHubPRSessionStore, diffFetcher reviewcontext.Fetcher, reviewFindings reviewcontext.FindingsFetcher, falsePositivePatterns reviewcontext.FalsePositivePatternsFetcher, archDecisions reviewcontext.ArchDecisionsFetcher, knowledgeRanker ports.KnowledgeRanker, outbound *platform.GitHubOutboundConfig, switches appplatformswitch.GitHubOutboundSwitch, timeouts platform.Timeouts, reviewTriageDeps appreviewtriage.Deps, reviewModelDeep string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID, ok := parseSessionID(w, r)
		if !ok {
			return
		}
		ctx := platform.WithSessionID(r.Context(), sessionID.String())
		r = r.WithContext(ctx)
		logger := platform.Logger(ctx)

		// Mirrors CreateTurn's own "404 before 403" sequencing (turn.go):
		// fetch the session first so a caller never learns "you can't
		// retrigger this" about a session that doesn't exist at all, THEN
		// render the authz verdict -- but the verdict itself is
		// authz.ActionRetriggerReview, admin/maintainer only (§13.3 row 5),
		// never CreateTurn's own own/joined-aware ActionPromptSession.
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		if _, err := sessions.Get(ctx, sessionID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "session not found")
				return
			}
			logger.Error("httpapi: get session for authorization failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if !authorize(w, r, authz.ActionRetriggerReview, authz.Resource{}) {
			return
		}

		// This action is meaningful ONLY for a session that IS a GitHub PR
		// review session -- the reverse (session_id -> repo/PR) lookup
		// §5.1 ("outbox delivery") already added GitHubPRSessionStore for.
		// pgx.ErrNoRows here means sessionID was never created via a GitHub
		// PR mention/label -- a plain web/Slack/Linear session has no PR to
		// re-review, so this is a genuine 400, not a transient failure.
		prSession, err := prSessions.GetBySessionID(ctx, sessionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusBadRequest, "this session has no associated GitHub pull request to review")
				return
			}
			logger.Error("httpapi: look up github_pr_sessions by session id failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// GitHub outbound, read once for this request (§40.2's amendment):
		// off at runtime reads as outbound nil.
		prCtx, read := review.PreFetchedContext{InputRead: review.InputReadNotFetched}, false
		outboundNow := appplatformswitch.GitHubOutbound(ctx, switches, outbound, platformswitch.SiteReviewRetrigger)
		switch {
		case diffFetcher != nil && outboundNow == nil:
			// GitHub outbound off (§12.5), in the environment or at runtime:
			// no credential to read the pull request as the bot, so no call
			// is made, and the turn takes the path a failed read takes: an
			// empty context whose InputRead says no read was made, which
			// routes the review as an unreadable input (§26.3), and still
			// the verdict tool's instructions, so the review can post what it
			// finds: the sandbox reads the code through the GitHub App's
			// read-only token, which this axis does not touch, and the
			// verdict tool records its findings, which the review readout
			// shows. With no head sha the verdict itself is not stored and
			// nothing reaches GitHub.
			logger.Warn("httpapi: GitHub outbound is off (NARVI_OUTBOUND_ENABLED, or at runtime), re-review runs without pre-fetched review context",
				"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			read = true
		case outboundNow != nil:
			prCtx, read = reviewattempt.Read(ctx, logger, diffFetcher, timeouts, prSession.RepoFullName, prSession.PrNumber, outboundNow.BotToken(), nil)
		}
		attempt := reviewattempt.Composer{
			Findings: reviewFindings, Patterns: falsePositivePatterns, Decisions: archDecisions, Ranker: knowledgeRanker,
			Triage: reviewTriageDeps, DeepModel: reviewModelDeep, Timeouts: timeouts,
		}.Compose(ctx, logger, reviewattempt.Request{RepoFullName: prSession.RepoFullName, PRNumber: prSession.PrNumber, Text: manualRetriggerPromptText, Context: prCtx, Read: read})
		// The head the diff was read at, recorded on this turn alone
		// (turns.review_head_sha), never on the session's shared row.
		var reviewHeadSHA *string
		if prCtx.HeadSHA != "" {
			reviewHeadSHA = &prCtx.HeadSHA
		}

		// AlwaysQueue, NOT CreateTurn's own RejectIfOpen -- see this file's
		// own top doc comment for why a manual re-review click is treated
		// exactly like another @mention on the same PR (coalesce.go's own
		// REUSE branch), never CreateTurn's own single-relaunch-at-a-time
		// REST policy.
		//
		// epistemicCheckDefault: hardcoded false, deliberately never the
		// operator's own platform.Config.EpistemicCheckDefault -- §20's
		// own devil's-advocate preamble (§20) is a BUILDER check ("domain/
		// turn: builder epistemic pre-action check", the Step's own title);
		// a review turn is never a build turn (this function creates
		// review-session turns, with review.RenderTurnPrompt's own
		// verdict-tool-instructions already appended above, an entirely
		// separate concern). Passing the real default here would leak the
		// preamble onto review turns with no code path ever exercising
		// ShouldInjectEpistemicPreamble's own planMode=false branch to stop
		// it (a review-retrigger turn is always planMode=false, never
		// true), so this call site is EXCLUDED at the source rather than
		// relying on some other gate downstream.
		//
		// intentSvc: literal nil, deliberately never a real
		// *intentclassifier.Service -- see this function's own top doc
		// comment ("No intentSvc parameter") for the full "why": a manual
		// re-review click carries no human reply for the plan_followup
		// classifier to legitimately read, so this path always falls open
		// to the safe, deterministic pre-existing "decline while a plan is
		// awaiting approval" behavior instead of guessing from
		// manualRetriggerPromptText/the pre-fetched diff.
		// IsReviewAttempt: true (finding A4) -- a human explicitly clicked
		// "re-run review" on this session; this is always a genuine
		// review attempt, never an ordinary reply.
		//
		// RequestTrigger/RequestText (technical plan §24.9): this lane's
		// own mark and its own fixed sentence, so a click that waits behind
		// another turn and meets a moved pull request when it is dispatched
		// is owed to actorUserID and re-run for the new head, its prompt
		// composed from that sentence again
		// (internal/app/sessionactor's owedreviewrequest.go).
		requestTrigger, requestText := turn.RequestTriggerButton, manualRetriggerPromptText
		created, _, cerr := CreateTurnCore(ctx, pool, sessions, turns, plans, nil, auditLog, registry, guard, sessionID, attempt.Prompt, attempt.ModelID, false, false, actorUserID, AlwaysQueue, CreateTurnOptions{ReviewHeadSHA: reviewHeadSHA, Effort: attempt.Effort, ReviewDepth: &attempt.Depth, ReviewDepthDecision: attempt.DepthDecision, ReviewKnowledgeMode: &attempt.KnowledgeMode, ReviewKnowledgeDecision: attempt.KnowledgeDecision, ReviewVerdictContext: attempt.VerdictContext, ReviewGivenFindings: attempt.GivenFindings, IsReviewAttempt: true, RequestTrigger: &requestTrigger, RequestText: &requestText})
		if cerr != nil {
			logger.Error("httpapi: retrigger review (create turn) failed", "status", cerr.Status, "message", cerr.Message)
			writeCreateTurnError(w, cerr)
			return
		}

		writeJSON(w, http.StatusCreated, restdtos.CreateTurnResponse{
			Id:     created.ID.String(),
			Status: restdtos.CreateTurnResponseStatus(created.Status),
		})
	}
}
