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
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	appplatformswitch "github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	appreviewtriage "github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/review"
	domainreviewtriage "github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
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

		// blocks collects the context blocks prepended to the base text,
		// composed once, below, by reviewcontext.ComposeReviewTurnPrompt
		// (or PrependReviewBlocks when no review context was fetched).
		var blocks reviewcontext.ReviewPromptBlocks
		// (§22.3): prepend this repo's own currently-active
		// learned false-positive patterns BEFORE the already-answered
		// facts below -- "injected into every review pass, first pass and
		// re-review alike": a manual re-trigger is exactly a re-review
		// pass. Independent of diffFetcher (a review turn can still carry
		// the advisory block even with no diff fetcher wired).
		// advisory is hoisted to this outer scope so the §31.2 token-gauge
		// call below (alongside the arch-decisions fetch) can see both
		// this block and archBlock together.
		var advisory string
		if falsePositivePatterns != nil {
			advisory = reviewcontext.FetchFalsePositivePatterns(ctx, logger, falsePositivePatterns, prSession.RepoFullName)
			blocks.Advisory = advisory
		}
		// (§22.1)/(§22.1.2 retirement, this Step): prepend
		// this PR's own already-answered facts (open+rebutted
		// review_findings) BEFORE calling RenderTurnPrompt -- prepended
		// to, never replacing, the prose fallback above. This call is
		// DELIBERATELY placed AFTER prCtx is resolved below (moved by
		// this Step; it used to sit here, immediately after the
		// false-positive-patterns block above) so it can pass
		// prCtx.ChangedPaths through to FetchAlreadyAnswered for §22.1.2's
		// own out-of-diff retirement check -- see that function's own doc
		// comment for why reordering it after the diff fetch changes
		// nothing about correctness (neither read depends on the other)
		// while still producing byte-for-byte the SAME final prompt text
		// order as before this Step: the "prompt = X + prompt" prepend
		// idiom used throughout this handler means the LAST block
		// prepended ends up FIRST in the rendered prompt, so moving this
		// call later in EXECUTION order, while keeping it the LAST
		// prepend before RenderTurnPrompt, preserves its own existing
		// FIRST position in the text exactly.
		// reviewHeadSHA is
		// captured here and threaded into CreateTurnCore below via
		// CreateTurnOptions.ReviewHeadSHA -- persisted onto THIS turn's
		// own row (turns.review_head_sha, set once at creation), never
		// written to a shared, mutable per-(repo,PR) column a LATER,
		// unrelated turn's own context-fetch could overwrite (the
		// previous github_pr_sessions.pending_head_sha design this fix
		// replaces -- see migrations/000072_turns_review_head_sha.up.sql's
		// own doc comment for the full "why").
		// prCtx (§26.3) is hoisted to this outer scope -- the
		// WHOLE struct is needed further down to compute this manual
		// re-trigger's own light/deep triage decision, mirroring
		// internal/adapters/inbound/github's own identical hoist
		// (handler.go). A nil diffFetcher, GitHub outbound off, or a
		// repo_full_name that fails to split leaves prCtx empty but for
		// InputRead, which says no read was made (review.
		// InputReadNotFetched): the depth decision routes that as an
		// unreadable input, never as a small change (§26.3).
		// havePrCtx (D2's own fix) tracks whether prCtx below went through
		// the review-context path -- a real Fetch call, or GitHub outbound
		// being off, which takes that path's own degraded outcome -- exactly
		// the SAME condition that used to gate the (now-moved)
		// RenderTurnPrompt call inline, preserved here so a nil diffFetcher
		// or a repo_full_name that fails to split keeps degrading
		// identically to before this fix: no RenderTurnPrompt call at all,
		// prompt stays the plain fixed text with no diff/verdict-tool-
		// instructions block appended.
		var reviewHeadSHA *string
		prCtx := review.PreFetchedContext{InputRead: review.InputReadNotFetched}
		havePrCtx := false
		// GitHub outbound, read once for this request (§40.2's amendment):
		// off at runtime reads as outbound nil.
		outboundNow := appplatformswitch.GitHubOutbound(ctx, switches, outbound, platformswitch.SiteReviewRetrigger)
		switch {
		case diffFetcher == nil:
			// No fetcher configured: the prompt stays the plain fixed text.
		case outboundNow == nil:
			// GitHub outbound off (§12.5), in the environment or at
			// runtime: no credential to read the pull
			// request as the bot, so no call is made, and the turn takes the
			// SAME degraded path a failed live read takes -- an empty
			// context whose InputRead says no read was made, so the depth
			// decision routes it as an unreadable input (§26.3), havePrCtx
			// set -- not the plain text of a nil diffFetcher.
			// RenderTurnPrompt then still adds the verdict tool's
			// instructions, so the review can post what
			// it finds: the sandbox reads the code through the GitHub App's
			// read-only token, which this axis does not touch, and the
			// verdict tool records its findings (review_findings), which the
			// review readout shows. With no head sha the verdict itself is
			// not stored and nothing reaches GitHub. It is also what the
			// actor's automatic re-review does with outbound off.
			logger.Warn("httpapi: GitHub outbound is off (NARVI_OUTBOUND_ENABLED, or at runtime), re-review runs without pre-fetched review context",
				"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			havePrCtx = true
		default:
			if owner, repo, ok := reposource.SplitFullName(prSession.RepoFullName); ok {
				prCtx = reviewcontext.Fetch(ctx, logger, diffFetcher, timeouts, owner, repo, prSession.PrNumber, outboundNow.BotToken(), nil)
				havePrCtx = true
				if prCtx.HeadSHA != "" {
					reviewHeadSHA = &prCtx.HeadSHA
				}
			} else {
				logger.Warn("httpapi: could not split repo_full_name into owner/repo, skipping pre-fetched review context",
					"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			}
		}

		// (§31.6): see internal/adapters/inbound/github/handler.go's
		// own identical addition for the full "why this carrier, computed
		// once, reused for both the fetch below and the write-time stamp
		// further down" reasoning.
		archTags := autoapproval.ClassifyChangedPaths(prCtx.ChangedPaths)
		archTagStrings := autoapproval.TagStrings(archTags)
		archRoots := autoapproval.ClassifyChangedRoots(prCtx.ChangedPaths)

		// (§31.6 item 1): see handler.go's own identical addition for
		// the full "why placed here, why this order" reasoning -- this
		// manual re-trigger lane's own prCtx-dependent prepend, placed
		// FIRST among them (before the already-answered block below),
		// still entirely before RenderTurnPrompt.
		knowledgeMode := knowledge.ModeA
		var knowledgeDecisionJSON []byte
		var archBlock string
		if archDecisions != nil {
			var injected knowledge.InjectedRecord
			archBlock, injected = reviewcontext.FetchPriorArchDecisions(ctx, logger, archDecisions, knowledgeRanker, timeouts, knowledge.Query{
				RepoFullName: prSession.RepoFullName,
				Tags:         archTagStrings,
				Roots:        archRoots,
				ChangedPaths: prCtx.ChangedPaths,
				Title:        prCtx.Title,
				PRNumber:     prSession.PrNumber,
			})
			blocks.PriorDecisions = archBlock
			if recJSON, marshalErr := json.Marshal(injected); marshalErr != nil {
				logger.Warn("httpapi: marshal knowledge injected-ids record failed, turn will carry review_knowledge_mode but no review_knowledge_decision", "error", marshalErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else {
				knowledgeDecisionJSON = recJSON
			}
		}
		// (§31.2's own "instrumented trigger"): the token gauge, mirrors
		// handler.go's own identical call site.
		reviewcontext.RecordKnowledgeBlockTokens(ctx, advisory, archBlock)

		// (§26.3): the depth decision, computed from prCtx above.
		// Adversarial-review fix D2 ("deep-path digest requirement
		// contradicts the prompt the agent actually receives"): this MUST
		// run, and be floored (D1, immediately below), BEFORE
		// review.RenderTurnPrompt is called -- prCtx.DeepPath (set right
		// below) is the ONE fact that makes RenderTurnPrompt's own
		// verdictToolInstructions tell the agent the truth about whether
		// digest.archDecisions/stackRisks/unverifiedLimits are REQUIRED
		// for THIS turn. Getting this ordering wrong (as this handler used
		// to: rendering the prompt first, computing/flooring the depth
		// only afterward) is exactly what let an agent be told "requested,
		// not required" on a turn the server was about to persist -- and
		// later validate -- as deep.
		//
		// D1 (adversarial-review fix, "re-review depth floor applied at
		// only 1 of 3 lanes"): this handler used to feed the FRESH,
		// unfloored triageDecision.Depth straight through, never applying
		// §24's re-review floor (domainreviewtriage.Floor) at all -- a
		// single unfloored light re-review through this lane would
		// silently erase the floor's own guarantee for every OTHER lane
		// reading review_verdicts.review_path back (readReviewRetriggerState,
		// internal/app/sessionactor/reviewretrigger.go). ComputeDecision's
		// own third return value (priorReviewDepth) is the SAME
		// review_verdicts.GetLatest read that function already performs
		// for its "prior high verdict" signal -- no second query.
		//
		// This handler always targets an ALREADY-EXISTING session/PR (this
		// file's own top doc comment: "this handler never creates a
		// brand-new review session"), so Floor is applied unconditionally
		// here -- unlike coalesce.go's own WINNER branch, there is no
		// "brand-new session, nothing to floor against" case to skip it
		// for.
		//
		// D9 (adversarial-review fix): the SAME
		// ReasonAlwaysLightConfig guard internal/app/sessionactor/
		// reviewretrigger.go now applies -- an explicit admin
		// reviewDepth.mode=always_light override must outrank this
		// history-based floor here too, for the identical reason (see
		// domainreviewtriage.Floor's own doc comment, depth.go).
		triageDecision, triageConfig, priorReviewDepth := appreviewtriage.ComputeDecision(ctx, reviewTriageDeps, prSession.RepoFullName, prSession.PrNumber, prCtx)
		triageProvenance := appreviewtriage.ResolveProvenance(ctx, reviewTriageDeps, prSession.RepoFullName, prSession.PrNumber)
		flooredDepth := triageDecision.Depth
		if triageDecision.Reason != domainreviewtriage.ReasonAlwaysLightConfig {
			flooredDepth = domainreviewtriage.Floor(triageDecision.Depth, priorReviewDepth)
		}
		// DeepPath, the cost budget (§26.7) and the safety margin, set by
		// the one helper every lane shares: the SAME triageConfig
		// ComputeDecision already resolved, above -- no second
		// repo_settings read -- and flooredDepth, so a re-review floored
		// deep by §24's "once deep, stays deep" rule gets the deep-path
		// ceiling, never the fresh (possibly light) decision's.
		prCtx = reviewcontext.ApplyReviewDepth(prCtx, triageConfig, flooredDepth)
		// (§22.1)/(§22.1.2 retirement): see this
		// function's own earlier comment (where this block used to sit,
		// right after the false-positive-patterns block) for why it moved
		// here -- prCtx.ChangedPaths is only known now, after the diff
		// fetch above, and §22.1.2's retirement check needs it. Its place
		// in the text is the composition's, not this fetch's.
		// givenFindings (§22.1.2's amendment): the identities the block
		// lists, recorded on the turn inserted below, so its verdict is
		// matched against what it was given; empty when no block is
		// fetched.
		givenFindings := []string{}
		if reviewFindings != nil {
			blocks.AlreadyAnswered, givenFindings = reviewcontext.FetchAlreadyAnswered(ctx, logger, reviewFindings, prSession.RepoFullName, prSession.PrNumber, prCtx.ChangedPaths, prCtx.DiffTruncated)
		}
		prompt := reviewcontext.PrependReviewBlocks(blocks, manualRetriggerPromptText)
		if havePrCtx {
			prompt = reviewcontext.ComposeReviewTurnPrompt(blocks, manualRetriggerPromptText, prCtx)
		}
		reviewDepthStr := string(flooredDepth)
		triageModelID, triageEffort := domainreviewtriage.ModelAndEffort(flooredDepth, reviewModelDeep)
		// D4 (nice-to-have adversarial-review fix): a deep-routed turn
		// whose deep-tier model override is inert (platform.Config.
		// ReviewModelDeep, an OPTIONAL env var, was never configured for
		// this deployment) gets ONLY the forced-high-effort half of
		// "deep = frontier tier + high effort" -- the model-tier half
		// silently does nothing. This is not a bug (ModelAndEffort's own
		// doc comment: the turn simply inherits today's default model),
		// but an operator otherwise has no signal that this is happening
		// at all.
		if flooredDepth == domainreviewtriage.DepthDeep && reviewModelDeep == "" {
			logger.Info("httpapi: review routed deep but no deep-tier model configured (NARVI_REVIEW_MODEL_DEEP unset), dispatching with the default model at forced high effort", "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
		}
		// (§31.6): archTagStrings/archRoots, computed once above --
		// see internal/adapters/inbound/github/handler.go's own identical
		// addition for the full "why this carrier" reasoning.
		triageRecordJSON, triageRecordErr := json.Marshal(domainreviewtriage.NewDecisionRecord(triageDecision, triageConfig, flooredDepth, triageProvenance, triageModelID, triageEffort, prCtx.ChangedFilesCount, prCtx.Diff == "", prCtx.DiffTruncated, archTagStrings, archRoots))
		if triageRecordErr != nil {
			logger.Warn("httpapi: marshal review-depth decision record failed, turn will carry review_depth but no review_depth_decision", "error", triageRecordErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			triageRecordJSON = nil
		}

		// reviewVerdictContextJSON (§21.1's amendment) mirrors
		// triageRecordJSON's own identical "marshal once here, forward
		// verbatim" shape -- see internal/adapters/inbound/github/
		// handler.go's own identical addition for the full "why".
		reviewVerdictContextJSON, verdictContextErr := json.Marshal(reviewverdict.Context{
			BaseRef:       prCtx.BaseRef,
			BaseSHA:       prCtx.BaseSHA,
			AncestorChain: prCtx.AncestorChain,
			PolicyVersion: prCtx.PolicyVersion,
		})
		if verdictContextErr != nil {
			logger.Warn("httpapi: marshal review verdict context failed, turn will carry review_head_sha but no review_verdict_context", "error", verdictContextErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			reviewVerdictContextJSON = nil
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
		created, _, cerr := CreateTurnCore(ctx, pool, sessions, turns, plans, nil, auditLog, registry, guard, sessionID, prompt, triageModelID, false, false, actorUserID, AlwaysQueue, CreateTurnOptions{ReviewHeadSHA: reviewHeadSHA, Effort: triageEffort, ReviewDepth: &reviewDepthStr, ReviewDepthDecision: triageRecordJSON, ReviewKnowledgeMode: &knowledgeMode, ReviewKnowledgeDecision: knowledgeDecisionJSON, ReviewVerdictContext: reviewVerdictContextJSON, ReviewGivenFindings: givenFindings, IsReviewAttempt: true, RequestTrigger: &requestTrigger, RequestText: &requestText})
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
