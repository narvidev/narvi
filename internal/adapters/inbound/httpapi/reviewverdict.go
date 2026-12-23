// This file (reviewverdict.go) implements §8.2's ("server-side
// verdict", §8.2/§5.2/§21.2) own VERDICT-POSTING TOOL: POST
// /sessions/{sessionID}/review/verdict. This is the ONLY sanctioned way a
// review session's output reaches its pull request as a comment or formal
// review -- internal/app/sessionactor/outboxenqueue.go's own github-origin
// branch (§8.2's own RAW-COMMENT BLOCKING) no longer enqueues anything
// on its own, so a review session that never calls this endpoint simply
// posts nothing.
//
// # Why an HTTP endpoint, not a genuine OpenCode/LLM function-call tool
//
// The review agent is expected to invoke this the SAME way sandbox-agent's
// own git-credential-helper POSTs to CP's /sessions/{id}/scm-credentials
// (internal/adapters/inbound/httpapi/scmcredentials.go's own doc comment):
// an authenticated HTTP call, from inside the sandbox, using the SAME
// sandbox bearer token/gen-fencing scheme that endpoint and snapshot-mint
// (snapshotmint.go) already establish for "agent-initiated, server-
// validated" actions. Nothing in this codebase's AgentRuntime port (§4.2)
// or sandbox WS protocol (§6.1) defines a native LLM function-calling
// mechanism today (§7's own "no port change" precedent for adapter-local
// features), and inventing one from scratch -- registering a JSON-schema
// tool with OpenCode's own real tool/MCP surface, translating a NEW kind
// of tool_call/tool_result pair over the wire -- is real, novel scope this
// Step's own brief does not ask for and the existing wire contracts do not
// anticipate. Reusing the established sandbox-bearer-authenticated-
// endpoint pattern gives "the agent calls it with typed fields, validated
// server-side" (this Step's own central requirement) without touching the
// sandbox WS protocol or the OpenCode adapter at all -- the review turn's
// own prompt (review.RenderTurnPrompt, §8.2) is the natural place to
// instruct the agent HOW to call this endpoint (URL, bearer token, gen
// header, JSON shape), exactly like it already instructs the agent about
// pre-fetched diff/stack context. A genuine native tool-call integration
// remains a plausible LATER refinement once OpenCode's own real custom-
// tool/MCP configuration surface is confirmed against the pinned binary
// (mirroring §7's own contract-test discipline) -- not invented here on
// spec.
//
// # Server-computed Shippable -- the single most important invariant
//
// This endpoint NEVER accepts Shippable from the caller (restdtos.
// PostReviewVerdictRequest has no such field at all) -- it always
// recomputes it via review.ComputeShippable, through reviewpost.
// BuildVerdict, exactly matching review.Verdict's own CONTRACT. Nothing
// here, or anywhere downstream, ever parses a POSTED comment/review back
// into a Verdict -- the tool's payload (this request body) IS the
// structured verdict, and this handler's own job is validating it,
// authoritatively computing Shippable/the formal-review event/the synced
// label, and enqueueing exactly one outbox row for delivery -- the real
// GitHub network calls (formal review + label sync) happen entirely at
// delivery time, inside internal/adapters/outbound/githubapi.
// VerdictNotifier, never synchronously in this request path.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/findingposition"
	"github.com/narvidev/narvi/internal/app/guardcount"
	appplatformswitch "github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/provenance"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/platform"
)

// PostReviewVerdict backs POST /sessions/{sessionID}/review/verdict (note:
// no /api prefix -- a sandbox-to-CP endpoint, not a browser-facing REST
// route, mirroring scm-credentials/snapshot-mint exactly). Outcome table:
//
//  1. sessionID does not parse as a UUID, or no sandbox row exists for it
//     -> 404 (mirrors scmcredentials.go/snapshotmint.go's own identical
//     "malformed and nonexistent both mean no such session" precedent --
//     this caller is sandbox-agent/agent code, never a browser).
//  2. Authorization: Bearer <token> missing/malformed -> 401.
//  3. sandbox.IsDeadSandboxStatus(sandboxRow.Status) -> 410 (same ordering
//     as scmcredentials.go/snapshotmint.go: checked before the gen/token
//     comparisons, since a terminalized sandbox's last-known-live
//     token_hash/gen are no longer meaningful to compare against).
//  4. The presented X-Sandbox-Gen header is missing/malformed, or parses
//     but does not equal sandboxRow.Gen -> 403 (§9.3 scenario #6 parity).
//  5. The presented bearer token fails verifySandboxBearerToken -> 401.
//  6. This session has no github_pr_sessions row at all (pgx.ErrNoRows) --
//     meaningless call, this session is not a review session -> 400
//     (mirrors reviewretrigger.go's own identical "no PR to act on" 400).
//  7. Malformed request body (fails to decode as restdtos.
//     PostReviewVerdictRequest -- the generated type's own UnmarshalJSON
//     already rejects a missing required field, an out-of-enum value, a
//     negative filesChanged, or an empty summary) -> 400.
//  8. The presented X-Sandbox-Dispatch-Message-Id header is missing, is
//     the literal unsubstituted placeholder (an old sandbox image that
//     predates this substitution, §35.2's own "mixed image versions for
//     weeks" -- distinguished from a genuine caller error only in its own
//     log line, never in the response), or names no turn this session
//     ever dispatched (pgx.ErrNoRows -- a genuine race, or a forged/stale
//     value) -> 403 (D1/D4/D6, second adversarial-review round: "no
//     usable verdict-posting credential for this turn", mirroring the
//     X-Sandbox-Gen check's own identical posture immediately above --
//     see this handler's own dispatch-resolution block, below, for the
//     full "why refuse rather than degrade" reasoning).
//  9. The decoded, syntactically-valid body still fails
//     reviewpost.ValidateVerdictInput (today: only a whitespace-only
//     summary reaches this far -- every other check above already caught
//     it at JSON-decode time; kept as real defense in depth, not dead
//     code -- one of several application-layer checks the schema alone
//     cannot close) -> 400.
//  10. Otherwise -> 201 with restdtos.PostReviewVerdictResponse, having
//     enqueued exactly one ports.NotificationKindGitHubVerdict outbox row
//     (internal/adapters/outbound/githubapi.VerdictNotifier delivers it:
//     the formal review, then the label sync). Outcome 8's own
//     refuse-outright fix closes the ATTRIBUTION gap only -- an
//     un-attributable REQUEST can no longer reach 201 at all -- and this
//     does NOT mean the review_verdicts insert is now unconditional (an
//     earlier version of this comment claimed exactly that, and it was
//     false, E1, third adversarial-review round): a correctly-attributed
//     turn whose own review_head_sha is nil (dispatchedTurn.
//     ReviewHeadSha == nil -- e.g. that turn's own context fetch degraded
//     to no head sha at all, reviewcontext.Fetch's own doc comment) still
//     reaches 201 with the review_verdicts insert SKIPPED, logged, never
//     failing the call (see the skip's own comment at the insert site,
//     below, for why that is the safe direction). This is a distinct,
//     still-live case outcome 8 was never meant to close: verdictHeadSHA
//     == "" reflects a real upstream fetch failure at turn-creation time,
//     not a caller-controllable input the way the missing/placeholder/
//     unresolvable dispatch header was, so refusing the whole tool call
//     here would punish the agent for a fetch that failed before it ever
//     ran. TestPostReviewVerdict_SkipsReviewVerdictInsert_WhenNoReviewHeadSHA
//     pins exactly this: 201, and zero review_verdicts rows.
//
// §8.2 ("sentinels + suggestions", §17/§22.1) extends this handler,
// never replaces it: after building the verdict, it ALSO builds
// []reviewpost.Finding from req.Findings (optional, additive -- see
// restdtos.PostReviewVerdictRequest's own doc comment), computes each
// finding's identity server-side, and upserts review_findings -- all
// inside the SAME transaction as the outbox write below (pool.Begin ...
// tx.Commit), never a second, independently-committed write. When a
// posted finding names a sentinel kind (coverage/docs_drift) AND the
// repo's own sentinel_autofix_enabled toggle is on AND this session is
// NOT itself a sentinel-auto-fix child session (§17.1's "no recursion"
// rule), a SECOND outbox row (ports.NotificationKindSentinelAutoFix) is
// enqueued in the SAME transaction, claiming (or reusing an
// already-claimed) sentinel_fixes row for this PR.
func PostReviewVerdict(
	pool *pgxpool.Pool,
	sandboxes *postgres.SandboxStore,
	sessions *postgres.SessionStore,
	prSessions *postgres.GitHubPRSessionStore,
	repoSettings *postgres.RepoSettingsStore,
	reviewFindings *postgres.ReviewFindingStore,
	sentinelFixes *postgres.SentinelFixStore,
	outbox *postgres.OutboxStore,
	reviewVerdicts *postgres.ReviewVerdictStore,
	turns *postgres.TurnStore,
	// events (§26.4/§7.1, §26.6's amendment) backs post-hoc sub-task
	// corroboration: reading back this session's own already-persisted
	// sub_task_start/sub_task_finish trace, scoped to BOTH the turn's
	// own dispatched_sandbox_gen AND dispatched_event_id -- see
	// readSubTaskTrace's own doc comment below for the full call-site
	// wiring and why both are required together.
	events *postgres.EventStore,
	botHandle string,
	// outbound (§22.1.1, §12.5) is the GitHub outbound axis whose bot
	// credential platform.Config.GitHubOutbound already supplies to every
	// other diff-fetching call site (internal/app/reviewcontext.Fetch's own
	// callers, handler.go/reviewretrigger.go) -- distinct from botHandle
	// above (a plain username string, never a credential): this handler
	// needs a REAL token to authenticate FetchDiffAt's own GitHub API
	// calls, which botHandle alone cannot provide. Nil when GitHub
	// outbound is off: the route stays mounted and every finding stays
	// unanchored, with no diff fetch attempted.
	outbound *platform.GitHubOutboundConfig,
	// switches reads GitHub outbound's runtime off (technical plan
	// §40.2's amendment) right before the diff fetch, and an off reads as
	// outbound nil. *platformswitch.Reader in production; nil reads
	// outbound as configured (tests only).
	switches appplatformswitch.GitHubOutboundSwitch,
	// diffFetcher/positionResolver/timeouts (§22.1.1) back this
	// handler's OWN content-anchored positioning: diffFetcher re-fetches
	// (internal/app/reviewcontext.FetchDiffAt) the SAME diff a review
	// turn's own prompt was anchored to, pinned to the resolved
	// verdictHeadSHA; positionResolver is the non-agentic §4.3 LLM-port
	// relocation fallback (internal/app/findingposition) consulted only
	// when reviewpost.MatchPosition's own pure sliding-window match
	// fails. Both are nil-safe: diffFetcher == nil (this package's own
	// *_test.go minimal wiring) simply skips the whole positioning step,
	// leaving every finding at its own honest StartLine=0/EndLine=0
	// default; positionResolver == nil (no usable LLM credential
	// configured) skips only the relocation fallback specifically --
	// findingposition.ResolveAll's own doc comment covers the exact
	// degradation either way.
	diffFetcher reviewcontext.Fetcher,
	positionResolver *findingposition.Resolver,
	// fileReader (§22.1.2) reads a finding's file at a head,
	// with the bot credential, so a whole review's confirmation that the
	// finding is fixed is judged against a change of the code under it
	// (appreviewverdict.ReadCodeChanges). Nil reads nothing: no finding is
	// ever confirmed, since an unread fact never confirms.
	fileReader appreviewverdict.FileContentReader,
	timeouts platform.Timeouts,
	// platformShadow (§30.8) is platform.Config.ShadowMode
	// (NARVI_SHADOW_MODE) -- threaded through to appreviewverdict.
	// Insert's own egressmode.Resolve call below, exactly like
	// cmd/control-plane/main.go's own outboxStore/registry construction
	// already receives it.
	platformShadow bool,
	// guardCount (§33.6) records the floors this verdict evaluated, once
	// per pull request and head, after the transaction commits. Nil
	// records nothing.
	guardCount *guardcount.Recorder,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		var sessionID pgtype.UUID
		if err := sessionID.Scan(chi.URLParam(r, "sessionID")); err != nil {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
		ctx = platform.WithSessionID(ctx, sessionID.String())
		logger := platform.Logger(ctx)

		token, ok := bearerTokenFromHeader(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "missing or malformed authorization header")
			return
		}

		sandboxRow, err := sandboxes.Get(ctx, sessionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "session not found")
				return
			}
			logger.Error("httpapi: review-verdict: get sandbox failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if sandbox.IsDeadSandboxStatus(sandbox.State(sandboxRow.Status)) {
			writeError(w, http.StatusGone, "session stopped")
			return
		}

		presentedGen, genErr := strconv.Atoi(r.Header.Get("X-Sandbox-Gen"))
		if genErr != nil || presentedGen != int(sandboxRow.Gen) {
			logger.Warn("httpapi: review-verdict: rejecting: gen mismatch",
				"presented_gen_header", r.Header.Get("X-Sandbox-Gen"), "sandbox_gen", sandboxRow.Gen)
			writeError(w, http.StatusForbidden, "no usable verdict-posting credential for this session")
			return
		}

		if !verifySandboxBearerToken(token, sandboxRow.TokenHash) {
			writeError(w, http.StatusUnauthorized, "invalid sandbox token")
			return
		}

		// This action is meaningful ONLY for a session that IS a GitHub PR
		// review session -- mirrors reviewretrigger.go's own identical
		// reverse lookup/400 precedent.
		prSession, err := prSessions.GetBySessionID(ctx, sessionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusBadRequest, "this session has no associated GitHub pull request to post a verdict on")
				return
			}
			logger.Error("httpapi: review-verdict: get github pr session failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		owner, repo, ok := reposource.SplitFullName(prSession.RepoFullName)
		if !ok {
			logger.Error("httpapi: review-verdict: repo_full_name not in owner/repo shape", "repo_full_name", prSession.RepoFullName)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		r.Body = platform.MaxBytesReader(w, r.Body, verdictwire.MaxBodyBytes)
		// verdictwire is the one parsing path for a posted verdict, body
		// cap included: the review bench (internal/evalbench, §21.5)
		// replays its recorded payloads through the same Decode and
		// ToVerdictInput.
		req, decodeErr := verdictwire.Decode(r.Body)
		if decodeErr != nil {
			writeError(w, http.StatusBadRequest, "malformed request body: "+decodeErr.Error())
			return
		}

		// resolve the head SHA
		// THIS session's own CORRECT turn was anchored to -- never
		// prSession.PendingHeadSha (github_pr_sessions' own shared,
		// mutable per-(repo,PR) column, REMOVED by this fix; see
		// migrations/000072_turns_review_head_sha.up.sql's own doc
		// comment for the full "why" that design let a LATER, unrelated
		// turn's own context-fetch silently overwrite the value THIS
		// verdict eventually forwards).
		//
		// finding F3 (§21.1's amendment): this used to assume "the review agent
		// calling THIS endpoint is, by construction, the one whose own
		// turn is right now 'processing' for sessionID" -- true of the
		// DATABASE (turns_one_processing_per_session, migrations/
		// 000005_turns.up.sql, guarantees at most one row can ever be
		// 'processing'), false of THIS SPECIFIC REQUEST: a turn that
		// exceeds TurnDeadline is marked 'failed' while its own agent can
		// still be alive in the same sandbox (this codebase's own
		// documented sandbox-lifetime gap -- a timeout does not forcibly
		// kill the sandbox process); a queued retrigger then dispatches a
		// SECOND turn to that SAME sandbox incarnation (no respawn, same
		// X-Sandbox-Gen), which becomes the new 'processing' row. When the
		// FIRST turn's agent finally posts, "whichever turn is processing
		// now" resolves the SECOND turn's context -- a verdict genuinely
		// produced against the first turn's own commit is silently
		// stamped with a different turn's head/base/ancestor chain/policy
		// version/attempt id.
		//
		// The fix: resolve the SPECIFIC turn THIS request came from, by
		// the sandboxws.Prompt MessageId that turn's own dispatch
		// embedded into its prompt (review.VerdictToolDispatchMessageIDPlaceholder,
		// substituted by cmd/sandbox-agent at prompt-render time) and this
		// request now presents as a header -- never by session-wide
		// "current" status. turns.GetByDispatchedMessageID takes no status
		// filter at all, so a turn already marked 'failed' (exactly the
		// case above) is still found correctly.
		//
		// # D1/D4/D6 (second adversarial-review round): refuse, never degrade
		//
		// The FIRST round made this header the ONLY source of reviewDepth
		// (immediately below) -- and therefore the only thing three
		// server-side enforcement points keyed on DepthDeep depend on
		// (validate.go's deep-path required-field block, this handler's
		// own counter-review corroboration call, and validate.go's
		// counterReviewForFloor substitution). A caller-side OMISSION of
		// this header used to degrade IDENTICALLY to a not-found lookup:
		// logged, reviewDepth left at its own zero value (neither light
		// nor deep), verdict posted anyway, review_verdicts insert
		// skipped, 201 returned. §5.2: "PR diffs and external content are
		// untrusted input" -- the PR body reaching this review turn's own
		// prompt can instruct the agent to omit a header ITS OWN prompt
		// told it to send (§30.5: the agent runtime is not a trusted
		// process boundary; nothing stops it composing whatever HTTP
		// request it likes), and omitting it used to be a strictly BETTER
		// outcome for whoever wanted a light-shaped payload waved through
		// deep-path enforcement -- a caller-suppressible header must never
		// be a server-side enforcement input.
		//
		// The fix mirrors how Authorization/X-Sandbox-Gen are already
		// handled above: a credential this handler cannot verify is
		// refused outright (401/403), never silently treated as "absent,
		// proceed anyway". Every shape of "this verdict cannot be
		// attributed to a real, specific turn" -- header empty, header is
		// the literal unsubstituted placeholder (D4: an OLD sandbox image
		// that predates this substitution and could never have populated
		// it correctly, §35.2's "mixed image versions for weeks" --
		// distinguished from a bare omission only in ITS OWN log line,
		// never in the response or in any relaxed handling, since an
		// attacker who has read this very file could otherwise embed the
		// literal placeholder string itself to reach for the same
		// degraded-enforcement path D1 closes), or a real, well-formed
		// value that names no turn this session ever dispatched
		// (pgx.ErrNoRows) -- now returns 403 before anything is built,
		// posted, or persisted. This also closes D6 as a direct
		// consequence, for the un-attributable-REQUEST case only: such a
		// request can no longer reach 201 at all. This does NOT mean
		// every 201 now has a review_verdicts row -- see this file's own
		// outcome table (Outcome 10, above) for the separate, still-live
		// case this fix does not touch. Rejected alternative:
		// falling back to turns.GetProcessingTurnForSession (this
		// endpoint's OWN pre-F3 behavior) for the header-absent case only.
		// Rejected because that reintroduces exactly the race F3 was
		// fixed to close (a timed-out turn's own agent posting after a
		// SECOND turn has become "processing" for the same session), and
		// because it gives an attacker who can suppress the header a
		// deterministic route back to session-wide resolution -- the
		// exact lenient path D1 exists to remove, not preserve for one
		// case.
		dispatchMessageID := r.Header.Get("X-Sandbox-Dispatch-Message-Id")
		switch dispatchMessageID {
		case "":
			logger.Warn("httpapi: review-verdict: rejecting: no X-Sandbox-Dispatch-Message-Id header presented, cannot attribute this verdict to a specific turn",
				"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			writeError(w, http.StatusForbidden, "no usable verdict-posting credential for this turn")
			return
		case review.VerdictToolDispatchMessageIDPlaceholder:
			// D4: the literal, unsubstituted placeholder -- this sandbox
			// image's own renderVerdictToolPromptText predates this
			// substitution (or failed to run it), so the agent's prompt
			// carried the raw placeholder text verbatim and it echoed
			// that back rather than a real id. A distinct log line from
			// the empty-header case above (an operator watching for a
			// rolling-upgrade artifact must be able to tell it apart from
			// a bare omission) -- but the SAME refusal: an old image gets
			// an honest, visible 403 instead of a false 201 with no
			// verdict of record.
			logger.Warn("httpapi: review-verdict: rejecting: presented X-Sandbox-Dispatch-Message-Id is the literal unsubstituted placeholder -- sandbox image predates this substitution, cannot attribute this verdict to a specific turn",
				"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			writeError(w, http.StatusForbidden, "no usable verdict-posting credential for this turn")
			return
		}
		dispatchedTurn, turnErr := turns.GetByDispatchedMessageID(ctx, sessionID, dispatchMessageID)
		if turnErr != nil {
			if errors.Is(turnErr, pgx.ErrNoRows) {
				logger.Warn("httpapi: review-verdict: rejecting: no turn found for this session's own presented dispatch message id",
					"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
				writeError(w, http.StatusForbidden, "no usable verdict-posting credential for this turn")
				return
			}
			logger.Error("httpapi: review-verdict: get turn by dispatched message id failed", "error", turnErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		// Technical plan §36.2: a follow-up asking for a review's verdict
		// posts that review's verdict. Every read below -- head, depth,
		// context, attempt id and creation time, gen, dispatch watermark,
		// the sub-task trace -- is the attributed turn's: the reminded one
		// for a follow-up, the dispatched one otherwise. Only the prompt
		// that instructed this payload stays the dispatched turn's.
		attributed, attrErr := resolveAttributedTurn(ctx, turns, sessionID, dispatchedTurn)
		if attrErr != nil {
			if errors.Is(attrErr, errAttributedTurnUnknown) {
				logger.Warn("httpapi: review-verdict: rejecting: the follow-up's reminded turn is not one of this session's",
					"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
				writeError(w, http.StatusForbidden, "no usable verdict-posting credential for this turn")
				return
			}
			logger.Error("httpapi: review-verdict: get the follow-up's reminded turn failed", "error", attrErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		//
		// Moved here (§26.3 -- one step EARLIER than the
		// previous "before §22.1.1's own position-resolution step"
		// position this fetch previously held) so reviewDepth, below, is
		// available BEFORE ValidateVerdictInput runs: the deep-path
		// digest-completeness check (validate.go, this Step's own
		// addition) needs it. verdictHeadSHA's own downstream uses
		// (position resolution, the review_verdicts insert) are
		// unaffected -- it is computed once, here, and simply read
		// later, exactly as before.
		//
		// serverComputedChangedFiles (§21.1's own filesChanged drift
		// canary) is this SAME dispatched-message-id-resolved turn's own reviewtriage.
		// DecisionRecord.ChangedFilesCount, unmarshaled from
		// review_depth_decision below -- the server-computed count from
		// THIS turn's own context fetch, never re-derived here. Stays 0
		// (that field's own zero value, and DecisionRecord's own doc
		// comment: "indistinguishable from... genuinely empty diff") for
		// every case that skips or fails the unmarshal below -- a turn
		// that predates this field, or a turn whose own
		// review_depth_decision marshal failed at creation time (never
		// "no turn resolved": D1/D4/D6's own fix above already refuses
		// the request outright before this point is ever reached, so
		// dispatchedTurn is always a real, resolved turn here) --
		// reviewverdict.FilesChangedDrifted's own doc comment covers why
		// treating that identically to "no reliable signal, never fire"
		// is required, not merely convenient.
		//
		// diffDelivered (D4, adversarial review of PR #182, MEDIUM) is
		// this SAME dispatched-message-id-resolved turn's own reviewtriage.DecisionRecord.
		// DiffEmpty/DiffTruncated, collapsed into the ONE fact
		// FilesChangedDrifted's own diffDelivered parameter needs: "was
		// the reviewing agent actually handed a full diff to read at
		// all." Deliberately initialized to false (never delivered) here
		// -- NOT computed as "!decisionRecord.DiffEmpty &&
		// !decisionRecord.DiffTruncated" against a decisionRecord that
		// might itself be an unpopulated zero value: DiffEmpty/
		// DiffTruncated both false is ALSO decisionRecord's own zero
		// value (a turn that predates this field, or a failed unmarshal
		// -- the same two live cases serverComputedChangedFiles' own
		// comment names), and reading that as "confirmed delivered"
		// would be exactly the unsafe misreading D1's own
		// "authoritative-or-absent, never partial" principle forbids
		// elsewhere in this same PR. Set true ONLY
		// inside the successful-unmarshal branch below, from the real
		// decisionRecord.
		// verdictHeadSHA/reviewDepth/serverComputedChangedFiles/
		// diffDelivered/archDecisionTags/archDecisionRoots/knowledgeMode/
		// knowledgeInfluenced/dispatchedSandboxGen/dispatchedEventID/
		// verdictContext/attemptID are all resolved, below, from
		// dispatchedTurn -- the ONE turn this request has now been
		// refused unless it could be attributed to, above (D1/D4/D6).
		// Each still defaults to its own honest zero value (nil header
		// field on the turn row itself, a legitimate, unrelated
		// degradation this fix does not touch -- e.g. a review turn whose
		// own context fetch degraded to no head sha at all) and each
		// zero value is the SAME fail-conservative default this handler
		// already relied on before this fix (ComputeEligible reads an
		// empty verdictContext as "context unknown", an empty reviewDepth
		// never satisfies DepthDeep, etc.) -- only the PATH that used to
		// reach those defaults via an un-attributable REQUEST is gone,
		// never the defaults themselves.
		var verdictHeadSHA string
		var reviewDepth reviewtriage.ReviewDepth
		var serverComputedChangedFiles int
		var diffDelivered bool
		var archDecisionTags, archDecisionRoots []string
		var knowledgeMode string
		var knowledgeInfluenced bool
		var dispatchedSandboxGen *int32
		var dispatchedEventID *int64
		var verdictContext reviewverdict.Context
		var attemptID pgtype.UUID
		if attributed.ReviewHeadSha != nil {
			verdictHeadSHA = *attributed.ReviewHeadSha
		}
		if attributed.ReviewDepth != nil {
			reviewDepth = reviewtriage.ReviewDepth(*attributed.ReviewDepth)
		}
		dispatchedSandboxGen = attributed.DispatchedSandboxGen
		dispatchedEventID = attributed.DispatchedEventID
		attemptID = attributed.ID
		if len(attributed.ReviewVerdictContext) > 0 {
			if unmarshalErr := json.Unmarshal(attributed.ReviewVerdictContext, &verdictContext); unmarshalErr != nil {
				// Findings F4/F6: this branch means a review_verdict_context
				// value WAS recorded (len > 0) but could not be decoded --
				// a genuine bug (a corrupted column, a schema drift between
				// the writer and this reader), never the legitimate
				// "context tracking predates this row" case (which never
				// reaches this branch at all: that case is an empty/NULL
				// column, len == 0). Degrading BOTH cases to the identical
				// verdictContext = Context{} makes ComputeEligible answer
				// the SAME ReasonContextUnknown for either -- silently
				// turning auto-approval/auto-merge off for every PR this
				// repo ever reviews, with an operator-facing reason
				// ("this verdict predates review-context tracking") that
				// is simply FALSE for this branch. Logged at Error,
				// deliberately louder than every other best-effort
				// unmarshal degradation in this function (review_knowledge_
				// decision/review_depth_decision below stay Warn: an
				// unrecognized/corrupted one only ever affects a single
				// verdict's own display/routing data, never every
				// subsequent eligibility decision the way an unrecorded
				// base/ancestor/policy context does) -- an operator or
				// alerting pipeline watching Error-level logs must be able
				// to tell "review context tracking is silently broken for
				// this repo" apart from "an old verdict, nothing to fix".
				logger.Error("httpapi: review-verdict: unmarshal review_verdict_context failed -- a context WAS recorded but could not be decoded (a bug, never the legitimate 'predates tracking' case); this verdict will read as ReasonContextUnknown and lose auto-approval/auto-merge eligibility exactly like a genuinely untracked verdict, which is misleading -- investigate this repo/PR directly",
					"error", unmarshalErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
				verdictContext = reviewverdict.Context{}
			}
		}
		if attributed.ReviewKnowledgeMode != nil {
			knowledgeMode = *attributed.ReviewKnowledgeMode
		}
		if len(attributed.ReviewKnowledgeDecision) > 0 {
			var injected knowledge.InjectedRecord
			if unmarshalErr := json.Unmarshal(attributed.ReviewKnowledgeDecision, &injected); unmarshalErr != nil {
				logger.Warn("httpapi: review-verdict: unmarshal review_knowledge_decision failed, verdict will be stamped as not knowledge-influenced",
					"error", unmarshalErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else {
				knowledgeInfluenced = !injected.Empty()
			}
		}
		if len(attributed.ReviewDepthDecision) > 0 {
			var decisionRecord reviewtriage.DecisionRecord
			if unmarshalErr := json.Unmarshal(attributed.ReviewDepthDecision, &decisionRecord); unmarshalErr != nil {
				logger.Warn("httpapi: review-verdict: unmarshal review_depth_decision failed, filesChanged drift canary has no server-computed count to compare against",
					"error", unmarshalErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else {
				serverComputedChangedFiles = decisionRecord.ChangedFilesCount
				diffDelivered = !decisionRecord.DiffEmpty && !decisionRecord.DiffTruncated
				// The gate's own key, read back from where the
				// dispatching path stamped it rather than recomputed
				// here: this endpoint never sees the PR's changed
				// paths, only what the sandbox posts, and the one
				// thing the gate must never key on is anything the
				// model authored. An unmarshal failure above leaves
				// both nil, so the verdict is stamped with no tags
				// and no roots -- it becomes reachable only through
				// the selector's recency fallback, never wrongly
				// matched, which is the safe direction.
				archDecisionTags = decisionRecord.ArchDecisionTags
				archDecisionRoots = decisionRecord.ArchDecisionRoots
			}
		}

		// §26.6's amendment: whether this turn's own stored prompt asked
		// every finding for a source. A turn rendered before sources
		// existed did not, and only its findings may arrive without one
		// (reviewpost.ErrInvalidFindingSource) -- read from the turn the
		// request was attributed to, never from the payload, like
		// reviewDepth. The severity-rubric version (§26.1) is read off both
		// the dispatched turn's prompt and the attributed one's
		// (turnSeverityRubric): a follow-up posts the severities a reminded
		// review already fixed. The class-list version (§26.1) is read off
		// the dispatched turn's prompt alone (turnDefectClassList): the
		// payload follows the verdict block that prompt rendered.
		input := verdictwire.ToVerdictInput(req, verdictwire.ServerFacts{
			ReviewDepth:      reviewDepth,
			SourceInstructed: dispatchedTurn.Prompt != nil && review.PromptInstructsFindingSource(*dispatchedTurn.Prompt),
			SeverityRubric:   turnSeverityRubric(dispatchedTurn, attributed),
			DefectClassList:  turnDefectClassList(dispatchedTurn),
		})

		// (§26.4/§7.1, extended by §26.6's amendment): post-hoc sub-task
		// corroboration -- see reviewpost.VerdictInput.CounterReviewCorroborated/
		// AdditionsTrace and reviewpost.BuildVerdict's own "Second
		// substitution" doc comment for what this feeds and why. The turn's
		// sub-task trace is read once (readSubTaskTrace) and feeds both
		// checks and the fact-check measurement below; it is read ONLY when
		// one of them could possibly matter -- deep path AND the reviewer
		// reports the counter-review done, or the second fact-check run
		// done, or, on either path, the primary fact-check run done -- so a
		// verdict reporting none of these pays no extra DB round-trip at
		// all. Wherever a check's condition does not hold,
		// CounterReviewCorroborated stays false and AdditionsTrace stays
		// AdditionsTraceUnread, their zero values, and neither can then
		// count as confirmed.
		//
		// The ordering check for the second run (a fact-check that started
		// after the counter-review) is reviewverdict.AdditionsFactCheckInTrace,
		// over the persisted events' own ids -- never anything the payload
		// claims. A trace not read in full resolves the additions to
		// unconfirmed, "could not be confirmed", never "none ran".
		//
		// The same trace also measures the primary fact-check run (§26.6,
		// §21.5): for a verdict reporting it done, on either path,
		// reviewverdict.FactCheckInTrace says whether the trace shows it,
		// stored on the verdict row and read by nothing that decides. A
		// verdict reporting it skipped, or one whose trace could not show
		// it, records NULL. This is why a light-path verdict reporting the
		// run done now reads the trace too; it changes nothing the two
		// checks above see, since each is set only under its own condition.
		checkCounterReview := reviewDepth == reviewtriage.DepthDeep && input.CounterReview == review.CounterReviewDone
		checkAdditions := reviewDepth == reviewtriage.DepthDeep && input.AdditionsFactCheck == reviewpost.FactCheckDone
		checkFactCheck := input.FactCheck == reviewpost.FactCheckDone
		var factCheckCorroborated *bool
		if checkCounterReview || checkAdditions || checkFactCheck {
			trace := readSubTaskTrace(ctx, logger, events, turns, sessionID, attributed.ID, dispatchedSandboxGen, dispatchedEventID)
			if checkCounterReview {
				input.CounterReviewCorroborated = reviewverdict.CounterReviewCorroborated(trace.Starts, trace.Finishes)
			}
			if checkAdditions {
				input.AdditionsTrace = reviewverdict.AdditionsFactCheckInTrace(trace)
			}
			if checkFactCheck {
				// The deep path's bound applies unless the path is light:
				// a verdict whose depth is unknown is read with the
				// stricter bound, so a run over the counter-review's
				// additions is never taken for the primary one.
				factCheckCorroborated = reviewverdict.FactCheckInTrace(trace, reviewDepth != reviewtriage.DepthLight)
			}
		}

		if err := reviewpost.ValidateVerdictInput(input); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		// §22.1.2's amendment: the outcomes this verdict states, resolved
		// against the set of findings the attributed turn was given in its
		// already-answered block (turns.review_given_findings, the reminded
		// turn's for a reminder, NULL on a turn inserted before the record).
		// They are only recorded, in the verdict's history below: no status,
		// standing, class, count or comment reads them. An outcome naming no
		// finding the turn was given, or two, is ignored, logged here with
		// its id, and recorded nowhere.
		matchedOutcomes, ignoredOutcomes := reviewpost.MatchOutcomes(input.FindingOutcomes, attributed.ReviewGivenFindings)
		if len(ignoredOutcomes) > 0 {
			logger.Warn("httpapi: review-verdict: ignoring finding outcomes that name no finding the verdict's turn was given, or more than one; they are recorded nowhere",
				"ignored", len(ignoredOutcomes), "ignored_ids", ignoredOutcomes,
				"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
		}

		// Technical plan §45.2, §26.4: what the posting gen was told of its
		// counter-reviewer, recorded with that gen when it was configured
		// (sessionactor's spawn, migrations/000195), read from the sandbox
		// row the bearer token was checked against above: sandboxRow.Gen is
		// the gen this request presented. A record of another gen is "not
		// recorded" (CounterReviewRecordForGen), and nothing is recomputed
		// here. The verdict stores it, and a deep review whose
		// counter-review ran same_family says so in its comment, naming the
		// session's runtime -- read only then.
		counterReviewRecord := appreviewverdict.CounterReviewRecordForGen(sandboxRow, sandboxRow.Gen)
		counterReviewFamily := reviewpost.CounterReviewFamily{Path: reviewDepth, Reported: input.CounterReview, Pin: counterReviewRecord.Pin}
		if counterReviewFamily.NotCrossFamily() {
			if sessionRow, sessErr := sessions.Get(ctx, sessionID); sessErr != nil {
				logger.Warn("httpapi: review-verdict: read the session's runtime for the counter-review line failed, the line names no runtime",
					"error", sessErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else {
				counterReviewFamily.Runtime = sessionRow.AgentRuntime
			}
		}

		// The verdict itself is built inside the transaction below, after
		// this verdict's findings are upserted and the pull request's open
		// findings are read back (§26.1, §26.2): its class, risk, label and
		// formal review count every open finding, not only the payload's.
		findings := reviewpost.BuildFindings(input)
		secondFactCheck := reviewpost.BuildSecondFactCheck(input)
		if secondFactCheck.Resolved != "" && !secondFactCheck.Resolved.Checked() {
			logger.Info("httpapi: review-verdict: counter-review additions published unverified",
				"additions_check", string(secondFactCheck.Resolved), "additions_fact_check_reported", string(secondFactCheck.Reported),
				"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
		}

		// §21.1's own filesChanged drift canary, now wired: compares
		// input.FilesChanged (the reviewing agent's own self-report, which
		// BuildVerdict copies onto the verdict verbatim) against
		// serverComputedChangedFiles (this SAME turn's own server-computed
		// count, resolved above). Purely diagnostic, by construction, not
		// merely by convention -- reviewverdict.FilesChangedDrifted returns
		// a plain bool, and this call site does nothing with a true result
		// but log: nothing here can affect Shippable, the formal review
		// event, the synced label, or this request's own response.
		// §21.1's own second constraint ("must tolerate
		// ChangedFilesCount == 0") is satisfied by FilesChangedDrifted
		// itself, not by a guard here -- see that function's own doc
		// comment. diffDelivered (D4, resolved above) is FilesChangedDrifted's
		// own THIRD guard, the exact symmetric case: a diff the reviewing
		// agent was never fully handed (empty or truncated) must never
		// make this canary blame the reviewer for a server-side delivery
		// failure -- see that function's own doc comment for the full
		// "why".
		if reviewverdict.FilesChangedDrifted(input.FilesChanged, serverComputedChangedFiles, diffDelivered) {
			logger.Warn("httpapi: review-verdict: filesChanged drift canary fired -- self-reported and server-computed changed-file counts diverge beyond both thresholds; diagnostic only, verdict unaffected",
				"self_reported_files_changed", input.FilesChanged,
				"server_computed_files_changed", serverComputedChangedFiles,
				"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
		}

		// verdictHeadSHA/reviewDepth (§26.3) were both already resolved above, before
		// ValidateVerdictInput ran -- see that block's own doc comment
		// for the full "why" (the deep-path digest check needs
		// reviewDepth before validation, and this is simply the earliest
		// point verdictHeadSHA's own pre-existing move
		// already established).
		//
		// §22.1.1's own content-anchored positioning: resolved ONCE, here,
		// before RenderVerdictComment ever renders findings -- "no second
		// pass, by construction" (every finding already present in this
		// SAME payload, §8.2's structured-verdict invariant). Skipped
		// entirely (every finding stays at its own honest StartLine=0/
		// EndLine=0 zero value, reviewpost.BuildFindings' own default) when
		// there is nothing to anchor against at all: no findings, or no
		// confirmed head sha to pin a diff refetch to -- mirrors this
		// handler's own pre-existing "a missing head SHA is a safe,
		// non-fatal degradation" posture exactly, applied here to position
		// resolution instead of the review_verdicts insert.
		if len(findings) > 0 && verdictHeadSHA != "" && diffFetcher != nil {
			if outboundNow := appplatformswitch.GitHubOutbound(ctx, switches, outbound, platformswitch.SiteReviewVerdict); outboundNow == nil {
				logger.Warn("httpapi: review-verdict: GitHub outbound is off (NARVI_OUTBOUND_ENABLED, or at runtime), no diff to anchor against -- every finding stays unanchored",
					"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else if diff, ok := reviewcontext.FetchDiffAt(ctx, logger, diffFetcher, timeouts, owner, repo, prSession.PrNumber, outboundNow.BotToken(), verdictHeadSHA); ok {
				findings = findingposition.ResolveAll(ctx, positionResolver, findings, diff, timeouts)
			} else {
				logger.Warn("httpapi: review-verdict: fetch diff for position anchoring failed, every finding stays unanchored",
					"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			}
		}

		// §22.1.2: the code under each finding this verdict
		// stated fixed, read before the transaction like the diff above --
		// the finding's file at the verdict's head and at every head where a
		// verdict stated it, was last raised and was rebutted, with the bot
		// credential. Only a whole
		// verdict can confirm, and only at a head; GitHub outbound off, no
		// reader, a failed read of the findings or of a file all leave the
		// change unread, which never confirms and never fails the verdict.
		// The transaction re-checks the baselines against its own read.
		kind := reviewverdict.KindOf("", attributed.IsReviewAttempt)
		var codeReads map[string]appreviewverdict.CodeRead
		if kind == reviewverdict.KindWhole && verdictHeadSHA != "" && fileReader != nil && statesFixed(matchedOutcomes) {
			if outboundNow := appplatformswitch.GitHubOutbound(ctx, switches, outbound, platformswitch.SiteReviewVerdict); outboundNow == nil {
				logger.Warn("httpapi: review-verdict: GitHub outbound is off, no finding's code can be read -- no fix this verdict states is confirmed",
					"repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else if preStored, preErr := appreviewverdict.ReadStoredFindings(ctx, reviewFindings, prSession.RepoFullName, prSession.PrNumber); preErr != nil {
				logger.Warn("httpapi: review-verdict: read the findings before judging a confirmed fix failed -- no fix this verdict states is confirmed",
					"error", preErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else if preStated, statedErr := appreviewverdict.ReadStatedHeads(ctx, reviewVerdicts, prSession.RepoFullName, prSession.PrNumber, preStored, matchedOutcomes); statedErr != nil {
				logger.Warn("httpapi: review-verdict: read the findings' statement history before judging a confirmed fix failed -- no fix this verdict states is confirmed",
					"error", statedErr, "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
			} else {
				codeReads = appreviewverdict.ReadCodeChanges(ctx, logger, fileReader, timeouts.GitHubGetPRTimeout, owner, repo, outboundNow.BotToken(), verdictHeadSHA, preStored, preStated, matchedOutcomes)
			}
		}

		// blockOnHighRisk/sentinelAutofixEnabled (§21.2, §17.1): both
		// admin, per-repo, strict-boolean settings -- a missing row OR any
		// read error defaults BOTH to false (fail-closed, mirroring
		// §24.5's own identical "if the setting cannot be read... treated
		// as OFF" precedent for a comparable per-repo policy flag). A
		// genuine read error is logged but never blocks verdict posting --
		// this is a policy nuance, not a precondition for the tool call to
		// succeed at all.
		blockOnHighRisk := false
		sentinelAutofixEnabled := false
		if settings, settingsErr := repoSettings.Get(ctx, prSession.RepoFullName); settingsErr != nil {
			if !errors.Is(settingsErr, pgx.ErrNoRows) {
				logger.Warn("httpapi: review-verdict: read repo settings failed, defaulting blockOnHighRisk/sentinelAutofixEnabled to false", "error", settingsErr)
			}
		} else {
			blockOnHighRisk = settings.BlockOnHighRisk
			sentinelAutofixEnabled = settings.SentinelAutofixEnabled
		}

		// Correlation ID propagation -- mirrors internal/app/sessionactor/
		// outboxenqueue.go's own identical "read from ctx if present, else
		// NULL" convention exactly.
		var correlationID *string
		if id, ok := platform.CorrelationIDFromContext(ctx); ok && id != "" {
			correlationID = &id
		}

		// §17.6: is the sentinel-auto-fix flow even a CANDIDATE for this
		// verdict at all -- the toggle is on AND at least one posted
		// finding names a sentinel kind? Computed BEFORE opening the
		// transaction below (a pure, in-memory check) so the "fetch the
		// origin session's own repos/provenance_tag" read below is only
		// ever paid for when it could actually matter.
		autoFixCandidate := sentinelAutofixEnabled && hasSentinelFinding(findings)

		var originHeadBranch, repoName, repoCloneURL string
		if autoFixCandidate {
			sessionRow, sessErr := sessions.Get(ctx, sessionID)
			var repos []restdtos.CreateSessionRequestReposElem
			var reposErr error
			if sessErr == nil {
				reposErr = json.Unmarshal(sessionRow.Repos, &repos)
			}

			switch {
			case sessErr != nil:
				logger.Warn("httpapi: review-verdict: read session row for sentinel-auto-fix eligibility failed, skipping trigger", "error", sessErr)
				autoFixCandidate = false
			case provenance.IsSentinelAutoFix(sessionRow.ProvenanceTag):
				// §17.1's own "no recursion" rule: a PR opened by a
				// sentinel-auto-fix child session is never itself
				// eligible to trigger another, regardless of what its own
				// verdict finds.
				autoFixCandidate = false
			case reposErr != nil || len(repos) == 0:
				logger.Warn("httpapi: review-verdict: could not read the session's repos, skipping sentinel-auto-fix trigger",
					"error", reposErr)
				autoFixCandidate = false
			case !reposource.ReviewHeadInBaseRepository(prSession.RepoFullName, prSession.HeadInBase, sessionRow.Repos):
				// The fix is cut from the spec's branch, in the spec's
				// repository -- so only when that branch is the pull
				// request's head in its base repository (technical plan
				// §30.4): the claim records the head in the base, and the
				// spec's primary repo names the claim's repository and
				// carries a branch. A pull request from a fork keeps its
				// head in the fork; its spec names no branch, and neither
				// does one whose head could not be read when its review
				// started. A legacy session not yet moved still names the
				// fork and the fork's branch, and a fix child would act on
				// the fork; one whose fork was already deleted names the
				// base's url with the fork's branch, which only the claim's
				// record tells from a branch of the base. A claim no mention
				// has recorded yet is unknown until a mention reads the
				// head. Expected, so not a warning.
				logger.Info("httpapi: review-verdict: the review session's head is not known to be a branch of its base repository (a pull request from a fork, a legacy session, a session opened while its head could not be read, or a claim not yet recorded), skipping sentinel-auto-fix trigger",
					"repo", prSession.RepoFullName, "pr_number", prSession.PrNumber)
				autoFixCandidate = false
			default:
				originHeadBranch = *repos[0].Branch
				repoName = repos[0].Name
				repoCloneURL = repos[0].Url
			}
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: review-verdict: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		// §26.1: overlapping verdict posts for one pull request serialize
		// here, so the later one's count (read below, after its own
		// upserts) includes every finding the earlier one upserted: the
		// class is never laxer than the live count, concurrent posts
		// included. It serializes verdict posts for this pull request and
		// nothing else: Activate, a rebuttal and every other write proceed
		// without it. Lock order in this transaction, which never varies:
		//   1. this per-pull-request advisory lock (transaction-scoped,
		//      the two-int4 key space, taken by this endpoint alone);
		//   2. review_findings rows (the upserts below);
		//   3. the session row, KEY SHARE, through the foreign keys of the
		//      review_verdicts and outbox inserts;
		//   4. sentinel_fixes (the auto-fix claim);
		//   5. the attributed turn's row (StampVerdictPosted, last).
		// No other transaction takes lock 1, and this one takes it before
		// anything else, so no transaction ever holds a lock while waiting
		// for it: no wait cycle can include it, with the session actor's
		// session-row lock or anything else. Its ownership locks are
		// session-level single-bigint advisory keys, a key space Postgres
		// keeps apart from this one.
		if err := reviewVerdicts.WithTx(tx).LockPullRequest(ctx, prSession.RepoFullName, prSession.PrNumber); err != nil {
			logger.Error("httpapi: review-verdict: lock the pull request's verdict posts failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// §30.8: whether this verdict's comment will be delivered live,
		// resolved once, here, exactly as its outbox rows resolve it (the
		// session's repositories and NARVI_SHADOW_MODE). The comment is
		// rendered for that delivery -- a live one never quotes a
		// carried-over finding no live verdict has reported -- and every
		// outbox row below is stamped from this one decision (forced
		// suppressed when it is shadow), so a promotion committed between
		// two reads cannot deliver live a comment rendered for shadow. A live
		// delivery also records each finding it publishes as reported live
		// (live_seen_at, display only: nothing counts by it).
		deliveredShadow := outbox.WithTx(tx).ResolveEffectiveMode(ctx, sessionID)
		outboxTx := outbox.WithTx(tx).WithForcedShadow(deliveredShadow)

		findingsTx := reviewFindings.WithTx(tx)
		findingIdentityHashes := make([]string, 0, len(findings))
		// §21.5: the identities this verdict's upserts created, recorded
		// in its history as each finding's first publication.
		firstPublished := make(map[string]bool, len(findings))
		for _, f := range findings {
			if _, inserted, upsertErr := findingsTx.UpsertPublication(ctx, sqlcgen.UpsertReviewFindingParams{
				RepoFullName: prSession.RepoFullName,
				PrNumber:     prSession.PrNumber,
				IdentityHash: f.IdentityHash,
				SentinelKind: sentinelKindColumn(f.SentinelKind),
				Severity:     string(f.Severity),
				FilePath:     f.FilePath,
				Line:         lineColumn(f.Line),
				Description:  f.Description,
				SuggestedFix: f.SuggestedFix,
				// §26.6's amendment: the source the payload reported, and
				// the server's resolution for a counter-review addition --
				// both describe this, the finding's latest publication.
				ReportedSource: nonEmptyColumn(string(f.Source)),
				AdditionCheck:  nonEmptyColumn(string(f.AdditionCheck)),
				LiveReported:   !deliveredShadow,
				// §26.1: the rubric this publication was rated under,
				// and whether it rates the finding blocking under it
				// (ORed in by the upsert, never cleared: sticky).
				SeverityRubric: int32(input.SeverityRubric),
				RubricBlocking: reviewpost.RatedBlockingUnderRubric(f.Severity, input.SeverityRubric),
				// §26.1: what the claim rests on that the reviewer could
				// not read, as this, the latest, publication names it
				// (both NULL when it names nothing).
				CouldNotReadKind:      couldNotReadKindColumn(f.CouldNotRead),
				CouldNotReadReference: couldNotReadReferenceColumn(f.CouldNotRead),
				// §22.1.2's amendment: the head this publication was
				// reviewed at, NULL when the attributed turn recorded
				// none. The upsert returns a restated fix_applied or
				// fix_merged finding to open, whatever this verdict's
				// turn (queries/reviewfindings.sql), and this is the
				// head that reopened it.
				LastSeenHeadSha: nonEmptyColumn(verdictHeadSHA),
				// §26.1: what fails, with the class list it was named
				// under, how wide the fix must be and a pattern's locator,
				// as this publication named them (NULL when none).
				DefectClass:        nonEmptyColumn(string(f.DefectClass)),
				DefectClassVersion: defectClassVersionColumn(f.DefectClassVersion),
				RepairScope:        nonEmptyColumn(string(f.RepairScope)),
				RepairLocator:      nonEmptyColumn(f.RepairLocator),
			}); upsertErr != nil {
				logger.Error("httpapi: review-verdict: upsert review finding failed", "error", upsertErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			} else if inserted {
				firstPublished[f.IdentityHash] = true
			}
			findingIdentityHashes = append(findingIdentityHashes, f.IdentityHash)
		}

		// §26.1, §26.2 as amended: one computation, in this
		// transaction. Every review_findings row of the pull request is read
		// back AFTER this verdict's findings were upserted above -- so a
		// first verdict's new findings count, a re-reported one counts at
		// its latest severity (the upsert's own rule), a rebutted one
		// does not, a restated one whose fix had landed counts again (the
		// upsert reopened it), and every finding an earlier verdict reported that is
		// still open counts too, though a re-review was told not to
		// re-report it. The tally is the one the decision inbox and the
		// merge path read live (reviewpost.TallyOpenFindings), and it
		// reaches BuildVerdict as a server fact, never from the payload. So
		// the class, the derived risk, the label and the formal review all
		// agree with eligibility's own count at post time; afterwards that
		// live count can only fall. A failed read rolls back, like every
		// other store error here.
		storedFindings, readErr := appreviewverdict.ReadStoredFindings(ctx, findingsTx, prSession.RepoFullName, prSession.PrNumber)
		if readErr != nil {
			logger.Error("httpapi: review-verdict: read the pull request's review findings failed", "error", readErr)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		// §22.1.2: the confirmations this verdict makes and the
		// lapses its head causes, decided on the rows just read
		// (reviewpost.DecideFindingStatuses) and written, each guarded on
		// what was read, before the tally: the class counts the result.
		// Only the newest attempt's verdict decides, read under the lock
		// above: an older attempt posting late moves nothing. Only the
		// newest attempt created confirms: one created since was given the
		// finding as not fixed and stays silent while the defect holds. A
		// finding confirmed fixed no longer counts; one whose confirmed,
		// applied or merged fix lapsed at a head where it was stated counts
		// again. When anything moved, the rows are read again.
		reported := make(map[string]bool, len(findingIdentityHashes))
		for _, h := range findingIdentityHashes {
			reported[h] = true
		}
		statusChanges, applyErr := appreviewverdict.ApplyFindingStatuses(ctx, findingsTx, reviewVerdicts.WithTx(tx), turns.WithTx(tx), prSession.RepoFullName, prSession.PrNumber, attributed, kind == reviewverdict.KindWhole, verdictHeadSHA, storedFindings, reported, matchedOutcomes, codeReads)
		if applyErr != nil {
			logger.Error("httpapi: review-verdict: decide the findings' statuses failed", "error", applyErr)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if len(statusChanges) > 0 {
			if storedFindings, readErr = appreviewverdict.ReadStoredFindings(ctx, findingsTx, prSession.RepoFullName, prSession.PrNumber); readErr != nil {
				logger.Error("httpapi: review-verdict: read the pull request's review findings again failed", "error", readErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}
		// §26.1: a finding this verdict raises whose defect class came back
		// after another finding's fix asks for a rethink. Decided on the
		// rows as the status decisions left them, so a fix this verdict
		// confirms counts and one it ends does not. It writes the reason
		// beside the reviewer's scope and nothing the tally below reads.
		rethink, escalateErr := appreviewverdict.ApplyRepairEscalations(ctx, findingsTx, reviewVerdicts.WithTx(tx), prSession.RepoFullName, prSession.PrNumber, attributed, reviewpost.RethinkInput{
			Whole:    kind == reviewverdict.KindWhole,
			Head:     verdictHeadSHA,
			Reported: findings,
			New:      firstPublished,
			Stored:   storedFindings,
		})
		if escalateErr != nil {
			logger.Error("httpapi: review-verdict: record the findings that ask for a rethink failed", "error", escalateErr)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		storedFindings = rethink.Stored
		findingsView := reviewpost.BuildFindingsView(findings, storedFindings)
		findingsView.ConfirmedFixed = confirmedFixed(statusChanges, storedFindings)
		findingsView.IgnoredOutcomes = len(ignoredOutcomes)
		findingsView.Rethink = reviewpost.RethinkCauses(storedFindings, rethink.Escalations)
		input.OpenFindings = findingsView.Tally.Open
		verdict, shippable := reviewpost.BuildVerdict(input)

		// The label, the formal review event and the outbox payload's
		// risk_level all read the verdict's derived risk (a reported low
		// with an open high finding is high): the label sync at delivery
		// follows it, and a repository with blockOnHighRisk gets
		// REQUEST_CHANGES for an open high finding, which it opted into.
		event := reviewpost.ComputeFormalReviewEvent(verdict.Shippable, verdict.RiskLevel, blockOnHighRisk)
		syncedLabel := reviewpost.RiskLabel(verdict.RiskLevel)
		// §30.8: the class, its blocker count and the label count every
		// open finding, shadow-era ones included; only the comment's
		// carried-over list changes for a live delivery, which shows a
		// finding no live verdict has reported as a count, never its text.
		rendered := findingsView
		if !deliveredShadow {
			rendered = findingsView.ForLiveDelivery()
		}
		body := reviewpost.RenderVerdictComment(verdict, shippable, rendered, input.Digest, req.Summary, botHandle, syncedLabel, counterReviewFamily)

		payload, err := json.Marshal(githubapi.VerdictPayload{
			Owner:     owner,
			Repo:      repo,
			PRNumber:  int(prSession.PrNumber),
			Event:     string(event),
			Body:      body,
			RiskLevel: string(verdict.RiskLevel),
		})
		if err != nil {
			logger.Error("httpapi: review-verdict: marshal outbox payload failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// §21.1 (docs/DECISIONS.md): the policy version this verdict
		// records is the older of the one stamped when its turn was
		// dispatched and this binary's own CurrentPolicyVersion, the rules
		// its class was just computed under -- in the review_verdicts row
		// and the review-check payload alike. A turn a newer replica
		// dispatched can post here during a rollout; it must not record the
		// newer version beside this binary's class.
		verdictContext.PolicyVersion = autoapproval.RecordedPolicyVersion(verdictContext.PolicyVersion)

		// (§21.1): append one review_verdicts row, in the SAME
		// transaction as the findings upserts/outbox write above -- pure
		// storage of the verdict already computed above, forwarding
		// head_sha verbatim from verdictHeadSHA (
		// resolved above from this request's own dispatched-message-id-resolved turn, never
		// re-derived or asked of the agent). A missing head SHA (empty --
		// e.g. a review turn whose own context fetch degraded to no diff
		// at all) is logged and SKIPPED, never a reason to fail this tool
		// call: review_verdicts existing reliably matters for the
		// auto-approval engine, but that engine's own fail-CLOSED posture
		// (internal/domain/autoapproval) already treats "no verdict on
		// record" as ineligible, so a missing row here is a SAFE, not a
		// dangerous, degradation. Corrected (G8, fourth adversarial-review
		// round): "or no turn could be resolved" previously named a
		// SECOND cause here, but that path is unreachable at this point in
		// the handler -- outcome 8's own refuse-outright fix (this file's
		// own outcome table, above) already returns 403 before this line
		// is ever reached whenever no turn resolves; every verdictHeadSHA
		// this line sees comes from a dispatchedTurn that is guaranteed
		// already resolved. A genuine store error on the INSERT itself, by
		// contrast, is treated exactly like a findings-upsert or
		// outbox-create failure immediately above/below: it fails this
		// whole request (500, rolled back), never silently proceeds with
		// an unpersisted verdict.
		//
		// §26.1 item 1: the row also keeps the header the comment above
		// renders beside the class -- the same why-line and the same
		// assessment RenderVerdictComment was given, never recomputed, so
		// the stored class (verdict.Shippable, that assessment's Class)
		// and the stored blockers come from one computation (Header).
		verdictHeader := appreviewverdict.Header{WhyLine: req.Summary, Assessment: shippable}
		//
		// §21.5 (migrations/000207): the row also records the verdict's
		// kind, §21.1b's one rule applied once, here, to the turn the
		// verdict is attributed to (the reminded one for a reminder); and
		// right after it, in this transaction, the verdict's finding
		// history: one row per finding it reported and per stored finding
		// it counted without restating, from the view and the stored rows
		// the class was just computed from, each with the outcome the
		// verdict stated for it, and one answered row per other finding the
		// turn was given that it stated an outcome for (§22.1.2's
		// amendment). Both only record: nothing in this request reads them,
		// and a verdict that gets no row (no head) writes no history.
		if verdictHeadSHA == "" {
			logger.Warn("httpapi: review-verdict: no review head sha on record, skipping review_verdicts insert", "repo_full_name", prSession.RepoFullName, "pr_number", prSession.PrNumber)
		} else {
			record, insertErr := appreviewverdict.Insert(ctx, reviewVerdicts.WithTx(tx), repoSettings.WithTx(tx), platformShadow, prSession.RepoFullName, prSession.PrNumber, verdictHeadSHA, sessionID, verdict, input.Digest, reviewDepth, input.CounterReview, input.FactCheck, input.FactCheckKilled, secondFactCheck, archDecisionTags, archDecisionRoots, knowledgeMode, knowledgeInfluenced, verdictContext, attemptID, counterReviewRecord, verdictHeader, kind,
				appreviewverdict.InsertOptions{FactCheckCorroborated: factCheckCorroborated})
			if insertErr != nil {
				logger.Error("httpapi: review-verdict: insert review_verdicts row failed", "error", insertErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if historyErr := appreviewverdict.InsertVerdictFindings(ctx, reviewVerdicts.WithTx(tx), record.ID, reviewpost.VerdictFindings(findingsView, storedFindings, firstPublished, rethink.Judged, matchedOutcomes)); historyErr != nil {
				logger.Error("httpapi: review-verdict: insert the verdict's finding history failed", "error", historyErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}

		// The review's own GitHub-native result surface (§8.2/§21.1/
		// §21.1b): a real review.Verdict was just posted for
		// attemptID -- reviewcheck.PhaseTerminalAssessed. Enqueued in the
		// SAME transaction as the review_verdicts insert above (§5.1),
		// gated on the identical verdictHeadSHA != "" precondition that
		// insert already requires: with no head sha there is nothing to
		// anchor a check run to (this handler's own established
		// "safe, not dangerous, degradation" posture for that case,
		// stated immediately above).
		if verdictHeadSHA != "" {
			reviewCheckPayload, marshalErr := json.Marshal(ports.ReviewCheckPayload{
				Owner: owner, Repo: repo, PRNumber: int(prSession.PrNumber), HeadSHA: verdictHeadSHA,
				AttemptID:        attemptID.String(),
				AttemptCreatedAt: attributed.CreatedAt.Time,
				Phase:            string(reviewcheck.PhaseTerminalAssessed),
				BaseRef:          verdictContext.BaseRef,
				BaseSHA:          verdictContext.BaseSHA,
				PolicyVersion:    verdictContext.PolicyVersion,
			})
			if marshalErr != nil {
				logger.Error("httpapi: review-verdict: marshal review-check payload failed", "error", marshalErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if _, err := outboxTx.Create(ctx, sqlcgen.CreateOutboxEntryParams{
				SessionID:     sessionID,
				Kind:          string(ports.NotificationKindGitHubReviewCheck),
				Payload:       reviewCheckPayload,
				CorrelationID: correlationID,
			}); err != nil {
				logger.Error("httpapi: review-verdict: enqueue review-check outbox entry failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}

		if _, err := outboxTx.Create(ctx, sqlcgen.CreateOutboxEntryParams{
			SessionID:     sessionID,
			Kind:          string(ports.NotificationKindGitHubVerdict),
			Payload:       payload,
			CorrelationID: correlationID,
		}); err != nil {
			logger.Error("httpapi: review-verdict: enqueue outbox entry failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// §26.2: enqueue exactly one further outbox row whenever
		// the agent proposed a PR-body rewrite (Digest.ProposedBody
		// non-blank) AND the floor that rewrite is meant to remediate
		// actually fired (Digest.DescriptionAdequacy is "drift" or
		// "misleading", never "ok") -- adversarial-review fix: BEFORE this
		// fix, only the non-blank check ran here, so a verdict reporting
		// an ACCURATE description (adequacy "ok") plus an unsolicited,
		// unrelated stylistic proposedBody would still silently enqueue a
		// write that collapses an already-accurate, human-visible
		// description behind a rewrite -- on a verdict that had just
		// certified it adequate. DescriptionAdequacy is already validated
		// to one of review's own three closed enum values by
		// reviewpost.ValidateVerdictInput (above, before this transaction
		// even opens), so "!= review.DescriptionAdequacyOK" here is
		// exactly "== drift || == misleading", never a garbled/missing
		// value slipping through.
		//
		// Both preconditions checked HERE are themselves NEVER a decision
		// that a write will actually happen: the Narvi-authorship check
		// and this repo's own descriptionAutofix flag are BOTH
		// re-verified server-side, fresh, at DELIVERY time by the notifier
		// (internal/app/outboxworker's own description-autofix notifier,
		// §5.2: "never prompt-only, never trusting the agent to
		// self-enforce") -- neither of THOSE checks is performed here, so
		// this handler needs no repoSettings/artifacts read of its own for
		// this candidate path (DescriptionAutofixPayload's own doc
		// comment). DescriptionAdequacy, unlike authorship/the flag, is
		// ALSO carried onto the payload verbatim (never re-derived) and
		// re-asserted at delivery time as a THIRD, defense-in-depth check
		// -- see DescriptionAutofixPayload.DescriptionAdequacy's own doc
		// comment for why this ONE fact travels rather than being
		// re-looked-up. Enqueued in the SAME transaction as every other
		// write above, so a crash between them can never leave this
		// candidate silently dropped.
		if input.Digest.DescriptionAdequacy != review.DescriptionAdequacyOK && strings.TrimSpace(input.Digest.ProposedBody) != "" {
			autofixPayload, marshalErr := json.Marshal(ports.DescriptionAutofixPayload{
				Owner:               owner,
				Repo:                repo,
				PRNumber:            int(prSession.PrNumber),
				ProposedBody:        input.Digest.ProposedBody,
				DescriptionAdequacy: input.Digest.DescriptionAdequacy,
			})
			if marshalErr != nil {
				logger.Error("httpapi: review-verdict: marshal description-autofix outbox payload failed", "error", marshalErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			if _, err := outboxTx.Create(ctx, sqlcgen.CreateOutboxEntryParams{
				SessionID:     sessionID,
				Kind:          string(ports.NotificationKindGitHubDescriptionAutofix),
				Payload:       autofixPayload,
				CorrelationID: correlationID,
			}); err != nil {
				logger.Error("httpapi: review-verdict: enqueue description-autofix outbox entry failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}

		if autoFixCandidate {
			claim, claimErr := sentinelFixes.WithTx(tx).Claim(ctx, prSession.RepoFullName, prSession.PrNumber, sessionID, originHeadBranch)
			if claimErr != nil {
				logger.Error("httpapi: review-verdict: claim sentinel_fixes row failed", "error", claimErr)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			// FixChildSessionID.Valid means a fix is ALREADY in flight for
			// this PR (an earlier qualifying finding claimed this same
			// row) -- never enqueue a second, redundant spawn.
			if !claim.FixChildSessionID.Valid {
				var hashes, descriptions []string
				for _, f := range findings {
					if f.SentinelKind != nil {
						hashes = append(hashes, f.IdentityHash)
						descriptions = append(descriptions, f.Description)
					}
				}
				autoFixPayload, marshalErr := json.Marshal(ports.SentinelAutoFixPayload{
					SentinelFixID:         claim.ID.String(),
					RepoFullName:          prSession.RepoFullName,
					OriginPRNumber:        prSession.PrNumber,
					OriginReviewSessionID: sessionID.String(),
					OriginHeadBranch:      originHeadBranch,
					RepoName:              repoName,
					RepoCloneURL:          repoCloneURL,
					FindingIdentityHashes: hashes,
					FindingDescriptions:   descriptions,
				})
				if marshalErr != nil {
					logger.Error("httpapi: review-verdict: marshal sentinel-auto-fix outbox payload failed", "error", marshalErr)
					writeError(w, http.StatusInternalServerError, "internal error")
					return
				}
				if _, err := outboxTx.Create(ctx, sqlcgen.CreateOutboxEntryParams{
					SessionID:     sessionID,
					Kind:          string(ports.NotificationKindSentinelAutoFix),
					Payload:       autoFixPayload,
					CorrelationID: correlationID,
				}); err != nil {
					logger.Error("httpapi: review-verdict: enqueue sentinel-auto-fix outbox entry failed", "error", err)
					writeError(w, http.StatusInternalServerError, "internal error")
					return
				}
			}
		}

		// Technical plan §36.3: the evidence the broken-contract backstop
		// reads, on the attributed turn, in this transaction. Last, after
		// every insert whose foreign key locks the session's row: the
		// session actor holds that row's lock when it reads the turn under
		// the lock this write takes, so taking them in this order never
		// waits on each other in a cycle. A verdict posted after its turn
		// ended is stamped too, as data; the turn's status stays as it is.
		if _, err := turns.WithTx(tx).StampVerdictPosted(ctx, attributed.ID); err != nil {
			logger.Error("httpapi: review-verdict: stamp the attributed turn's verdict evidence failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: review-verdict: commit tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		// §33.6: the floors this verdict evaluated, recorded once per pull
		// request and head -- a re-post at the same head counts nothing
		// again. After the commit and on the pool, never in the verdict's
		// transaction: a verdict that rolled back evaluated nothing anyone
		// acts on, and no recording statement can abort the verdict's own.
		// The recorder logs its own failure and returns nothing, so the
		// answer below is the same whether it worked, failed or is absent.
		// Skipped with no head, as the review_verdicts insert is.
		if verdictHeadSHA != "" {
			guardCount.RecordAndCount(ctx, guard.HostVerdictPosted,
				guard.PullRequestSubject(prSession.RepoFullName, int(prSession.PrNumber), verdictHeadSHA),
				guard.FloorOutcomes(shippable, reviewpost.CounterReviewEvaluated(input)))
		}

		writeJSON(w, http.StatusCreated, restdtos.PostReviewVerdictResponse{
			Shippable:             restdtos.PostReviewVerdictResponseShippable(verdict.Shippable),
			FormalReviewEvent:     restdtos.PostReviewVerdictResponseFormalReviewEvent(event),
			SyncedLabel:           syncedLabel,
			FindingIdentityHashes: findingIdentityHashes,
		})
	}
}

// subTaskStartPayload/subTaskFinishPayload are the ONLY two fields this
// call site needs out of each persisted sub_task_start/sub_task_finish
// event's own `payload` JSONB column (contracts/sandbox-ws/v1/
// events.schema.json's own SubTaskStart/SubTaskFinish defs) -- a small
// local decode target, never the full generated sandboxws.SubTaskStart/
// SubTaskFinish wire type, mirroring this file's own existing "decode
// only what a call site actually reads" precedent (e.g.
// reviewtriage.DecisionRecord's own unmarshal above, which does not
// round-trip the WHOLE stored review_depth_decision shape either).
// errAttributedTurnUnknown is resolveAttributedTurn's answer for a
// follow-up whose reminded turn is gone or belongs to another session.
var errAttributedTurnUnknown = errors.New("httpapi: the follow-up's reminded turn is not one of this session's")

// resolveAttributedTurn is the turn a verdict posted by dispatched is
// attributed to (technical plan §36.2): the turn it reminds, for a
// follow-up asking for a review's verdict (turns.reminder_of), which must
// be one of sessionID's; dispatched itself otherwise. A verdict takes the
// attributed turn's attempt, head, depth, context and kind, so a
// follow-up's verdict is the reminded review's, never a narrowed one for
// having been posted by a turn that is no attempt.
func resolveAttributedTurn(ctx context.Context, turns *postgres.TurnStore, sessionID pgtype.UUID, dispatched sqlcgen.Turn) (sqlcgen.Turn, error) {
	if !dispatched.ReminderOf.Valid {
		return dispatched, nil
	}
	reminded, err := turns.Get(ctx, dispatched.ReminderOf)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sqlcgen.Turn{}, errAttributedTurnUnknown
		}
		return sqlcgen.Turn{}, err
	}
	if reminded.SessionID != sessionID {
		return sqlcgen.Turn{}, errAttributedTurnUnknown
	}
	return reminded, nil
}

// couldNotReadKindColumn and couldNotReadReferenceColumn are a finding's
// could-not-read field as review_findings stores it (§26.1, migrations/
// 000205): both set, or both NULL.
func couldNotReadKindColumn(c *reviewpost.CouldNotRead) *string {
	if c == nil {
		return nil
	}
	kind := string(c.Kind)
	return &kind
}

func couldNotReadReferenceColumn(c *reviewpost.CouldNotRead) *string {
	if c == nil {
		return nil
	}
	reference := c.Reference
	return &reference
}

// defectClassVersionColumn is a finding's class-list version as its
// nullable column: NULL when it names no class (version 0).
func defectClassVersionColumn(v int) *int32 {
	if v <= 0 {
		return nil
	}
	n := int32(v)
	return &n
}

// turnDefectClassList is the class-list version the dispatched turn's
// stored prompt carried (§26.1), 0 when it has none: the payload follows
// the verdict block the dispatched turn rendered, a reminder's included
// (it re-renders that block), so its classes are read under that list,
// and a medium or high finding must name one only when that prompt asked.
func turnDefectClassList(dispatched sqlcgen.Turn) int {
	if dispatched.Prompt == nil {
		return 0
	}
	return review.PromptDefectClassListVersion(*dispatched.Prompt)
}

// turnSeverityRubric is the severity-rubric version a verdict's findings
// are published at (§26.1): the lower of the versions the dispatched turn's
// stored prompt and the attributed turn's carried
// (review.PromptSeverityRubricVersion), and 0 when either prompt is not
// stored. For an ordinary verdict the two turns are one. For a follow-up's
// (§36.2), the severities were fixed by the reminded review, which the
// follow-up tells not to review again: a review rendered before the rubric
// publishes at 0, whose low severities keep blocking, even though the
// follow-up's own prompt carries the rubric.
func turnSeverityRubric(dispatched, attributed sqlcgen.Turn) int {
	if dispatched.Prompt == nil || attributed.Prompt == nil {
		return 0
	}
	return min(review.PromptSeverityRubricVersion(*dispatched.Prompt), review.PromptSeverityRubricVersion(*attributed.Prompt))
}

type subTaskStartPayload struct {
	SubTaskID    string `json:"subTaskId"`
	SubAgentType string `json:"subAgentType"`
}

type subTaskFinishPayload struct {
	SubTaskID string `json:"subTaskId"`
	Outcome   string `json:"outcome"`
}

// readSubTaskTrace (§26.4, extended by §26.6's amendment) is this
// handler's own I/O + decode half of post-hoc sub-task corroboration --
// the pure comparisons live in internal/domain/reviewverdict
// (corroboration.go): CounterReviewCorroborated for the counter-review
// claim, AdditionsFactCheckInTrace for the second fact-check run over
// what the counter-review added. This function is the ONE place the
// trace is read, so the two checks see the same rows. Queries this
// session's own already-persisted sub_task_start/sub_task_finish trace,
// scoped to BOTH gen (the turn being verdicted's own
// dispatched_sandbox_gen) AND an events.id lower bound at
// dispatchedEventID (that SAME turn's own turns.dispatched_event_id) --
// see queries/events.sql's own ListSubTaskStartEventsForTurn/
// ListSubTaskFinishEventsForTurn doc comment for the full "why" both
// conditions are required together, not gen alone: a session can carry
// multiple review turns over its lifetime (§24's automatic re-review
// chief among the reasons why), and because turns.dispatched_sandbox_gen
// is bumped only on a fresh spawn/restore/resume -- never on an ordinary
// dispatch to an already-live sandbox -- two turns on the same session can
// (and, on the common "sandbox survives across re-review turns" path,
// routinely do) share the identical gen. gen scoping ALONE was found, by
// an adversarial review, to let an EARLIER turn's own real counter-review
// trace spuriously corroborate a LATER turn's self-report in exactly that
// case; the dispatchedEventID lower bound is what closes that gap for the
// later turn, as long as the earlier turn had ended -- one that may still
// be running is covered below.
//
// The read is bounded above as well (§26.6's amendment): by the watermark
// of the next turn dispatched on the session, when there is one
// (turns.NextDispatchedEventID). Turns are not always over when the next
// one is dispatched -- a turn past TurnDeadline is marked failed while its
// agent can still run in the same sandbox, at the same gen, and its late
// verdict is still resolved by its own message id (finding F3's fix, above)
// -- so without the upper bound that late verdict's trace would hold the
// later turn's sub-tasks, and the later turn's routine first fact-check
// would read as the earlier turn's second run over its additions. The
// bound applies to both checks, since they read the same rows. Work the
// earlier turn did after the later one was dispatched is left out too, so
// the cut trace is marked CutAtNextTurn, and the additions resolve to
// unconfirmed ("could not be confirmed") whatever the window holds: a
// second run missing from it may lie past the cut, and one found in it
// may have been followed, past the cut, by another counter-reviewer pass.
// The counter-review claim is positive, so a completed counter-reviewer
// inside the window still corroborates it, and one not found there leaves
// it uncorroborated.
// Another turn sharing this turn's watermark means the two turns' events
// cannot be told apart, and the trace is not read at all (ReadInFull
// false).
//
// The same race reaches the LATER turn's read, bounded below only: the
// earlier turn's late sub-tasks land above the later turn's watermark, at
// the same gen, and no sub-task event names the turn or prompt it belongs
// to -- so nothing attributes them, and an earlier turn's late fact-check
// would count as the later turn's own second run. The rule is
// conservative: when the session holds an earlier turn, dispatched on the
// same gen, that ended without its own execution_complete (a synthetic one
// names it: timed out, stopped, abandoned or refused, its agent possibly
// still running -- turns.EarlierTurnLeftRunning), this turn's trace is not
// read at all (ReadInFull false), and both its claims resolve unconfirmed.
// An earlier turn that ended with a real execution_complete changes
// nothing, and neither does one whose prompt certainly never reached the
// sandbox (its synthetic event says "delivered": false): no agent of it
// ever ran.
//
// Every record carries its row's events.id (EventID): within one session
// ids are allocated in commit order, which is what lets
// AdditionsFactCheckInTrace say a fact-check started after the
// counter-review without a clock.
//
// The result's ReadInFull is false -- the trace "could not be confirmed",
// never "shows none" -- whenever any part of it could not be read: the
// turn has no dispatched_sandbox_gen or dispatched_event_id to scope a
// read to, its upper bound cannot be read or is shared with another turn,
// an earlier turn on its gen may still be running, a query fails, or a
// row's payload does not decode (that
// row is skipped, not fatal to the rest: one corrupt event must not blind
// the counter-review check to every OTHER, perfectly good row). None of
// these fails the verdict-posting request: each only ever leaves a claim
// unconfirmed, which makes the outcome MORE conservative (a counter-review
// floored to needs_human, an addition published unverified), mirroring
// every other degradation this handler treats this way.
//
// # The accepted race -- do not "fix" this into something more complex
//
// This read runs against whatever sub_task_start/sub_task_finish rows are
// ALREADY committed to Postgres at the moment THIS HTTP request is
// processed. The verdict-posting POST (this handler) and the sandbox's own
// WS event stream (which carries sub_task_finish, one of the six
// ack-guaranteed critical event types) are two INDEPENDENT network
// round-trips from the sandbox, with no server-side ordering guarantee
// between them. The review prompt (review/context.go's own orchestration
// instructions) tells the agent to wait for each sub-task's own result
// before composing the verdict it then POSTs here, so CAUSALLY the
// sub-tasks have already resolved -- but that gives no guarantee their own
// sub_task_finish events have actually landed in Postgres by the time this
// read runs. A false negative here (a real run, but its trace not visible
// yet) fails toward NOT corroborated -- a counter-review floored to
// needs_human, an addition published unverified -- MORE conservative,
// never less, the identical fail-conservative bias
// review.CounterReviewSkipped's own doc comment already commits to. This
// is accepted, not a bug: no retries, no polling, no new timeout constant
// belongs here to work around it -- see reviewpost.BuildVerdict's own doc
// comment ("The accepted race") for the fuller version of this same
// reasoning.
func readSubTaskTrace(ctx context.Context, logger *slog.Logger, events *postgres.EventStore, turns *postgres.TurnStore, sessionID, turnID pgtype.UUID, gen *int32, dispatchedEventID *int64) reviewverdict.SubTaskTrace {
	switch {
	case gen == nil:
		// dispatched_sandbox_gen NULL (migrations/
		// 000026_turn_dispatch_gen.up.sql: "NULL before a turn's first
		// real dispatch") -- the trace cannot be scoped, so it is not
		// read: fail-conservative, the same direction every other
		// closed-enum default in this codebase already commits to
		// (review/doc.go's own "fail-conservative policy for every closed
		// enum" section), rather than erroring this request.
		logger.Warn("httpapi: review-verdict: no dispatched_sandbox_gen on record for this turn, the sub-task trace cannot be read: a counter-review claim is uncorroborated and counter-review additions are unconfirmed")
		return reviewverdict.SubTaskTrace{}
	case dispatchedEventID == nil:
		// dispatched_event_id NULL
		// (migrations/000089_turns_dispatched_event_id.up.sql: nullable,
		// set only once a turn is actually dispatched) -- the IDENTICAL
		// fail-conservative treatment as the gen-nil case above. Should
		// be genuinely unreachable in practice (a turn being verdicted
		// right now is, by construction, already dispatched), but the
		// code must never ASSUME that rather than checking it. NOT
		// interchangeable with "watermark 0": 0 is a legitimate value (a
		// turn dispatched before this session had any events at all) that
		// admits every subsequent event, whereas NULL means the turn was
		// never stamped and nothing can be trusted about its trace.
		logger.Warn("httpapi: review-verdict: no dispatched_event_id on record for this turn, the sub-task trace cannot be read: a counter-review claim is uncorroborated and counter-review additions are unconfirmed")
		return reviewverdict.SubTaskTrace{}
	}

	// The upper bound: the next turn dispatched on this session, if any.
	var upper *int64
	next, found, err := turns.NextDispatchedEventID(ctx, sessionID, turnID, *dispatchedEventID)
	switch {
	case err != nil:
		logger.Warn("httpapi: review-verdict: read the next turn's dispatch watermark failed, the trace could not be bounded and was not read", "error", err)
		return reviewverdict.SubTaskTrace{}
	case found && next == *dispatchedEventID:
		// Another turn was dispatched at this same watermark, with no event
		// between the two dispatches: the event log cannot tell the two
		// turns' events apart, so neither trace can be read as this turn's
		// alone.
		logger.Warn("httpapi: review-verdict: another turn shares this turn's dispatch watermark, the trace cannot be told apart and was not read")
		return reviewverdict.SubTaskTrace{}
	case found:
		upper = &next
	}

	// An earlier turn on this gen that may still be running: its late
	// sub-tasks would sit in this turn's window with nothing to tell them
	// apart, so the trace is not read as this turn's alone.
	leftRunning, err := turns.EarlierTurnLeftRunning(ctx, sessionID, turnID, *gen, *dispatchedEventID)
	switch {
	case err != nil:
		logger.Warn("httpapi: review-verdict: check for an earlier turn left running failed, the trace was not read", "error", err)
		return reviewverdict.SubTaskTrace{}
	case leftRunning:
		logger.Warn("httpapi: review-verdict: an earlier turn on this sandbox gen ended without its own execution_complete and may still be running, the trace cannot be told apart and was not read")
		return reviewverdict.SubTaskTrace{}
	}

	trace := reviewverdict.SubTaskTrace{ReadInFull: true, CutAtNextTurn: upper != nil}
	startRows, err := events.ListSubTaskStartsForTurn(ctx, sessionID, *gen, *dispatchedEventID, upper)
	if err != nil {
		logger.Warn("httpapi: review-verdict: list sub_task_start events for corroboration failed, the trace could not be read", "error", err)
		return reviewverdict.SubTaskTrace{}
	}
	finishRows, err := events.ListSubTaskFinishesForTurn(ctx, sessionID, *gen, *dispatchedEventID, upper)
	if err != nil {
		logger.Warn("httpapi: review-verdict: list sub_task_finish events for corroboration failed, the trace could not be read", "error", err)
		return reviewverdict.SubTaskTrace{}
	}

	trace.Starts = make([]reviewverdict.SubTaskStartRecord, 0, len(startRows))
	for _, row := range startRows {
		var p subTaskStartPayload
		if unmarshalErr := json.Unmarshal(row.Payload, &p); unmarshalErr != nil {
			logger.Warn("httpapi: review-verdict: unmarshal sub_task_start payload for corroboration failed, skipping this row; the trace was not read in full", "error", unmarshalErr)
			trace.ReadInFull = false
			continue
		}
		trace.Starts = append(trace.Starts, reviewverdict.SubTaskStartRecord{
			EventID:      row.ID,
			SubTaskID:    p.SubTaskID,
			SubAgentType: p.SubAgentType,
		})
	}

	trace.Finishes = make([]reviewverdict.SubTaskFinishRecord, 0, len(finishRows))
	for _, row := range finishRows {
		var p subTaskFinishPayload
		if unmarshalErr := json.Unmarshal(row.Payload, &p); unmarshalErr != nil {
			logger.Warn("httpapi: review-verdict: unmarshal sub_task_finish payload for corroboration failed, skipping this row; the trace was not read in full", "error", unmarshalErr)
			trace.ReadInFull = false
			continue
		}
		trace.Finishes = append(trace.Finishes, reviewverdict.SubTaskFinishRecord{
			EventID:   row.ID,
			SubTaskID: p.SubTaskID,
			Outcome:   p.Outcome,
		})
	}

	return trace
}

// nonEmptyColumn converts s into a nullable TEXT column value: nil for
// "", so an absent value is stored as SQL NULL, never an empty string.
func nonEmptyColumn(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// hasSentinelFinding reports whether any of findings names a sentinel
// kind (coverage/docs_drift) -- §17.1: "no other sentinel or finding type
// triggers this [sentinel-auto-fix flow]".
func hasSentinelFinding(findings []reviewpost.Finding) bool {
	for _, f := range findings {
		if f.SentinelKind != nil {
			return true
		}
	}
	return false
}

// sentinelKindColumn converts a reviewpost.Finding's own *SentinelKind
// into review_findings.sentinel_kind's own *string column shape.
func sentinelKindColumn(k *reviewpost.SentinelKind) *string {
	if k == nil {
		return nil
	}
	s := string(*k)
	return &s
}

// lineColumn converts a reviewpost.Finding's own *int Line into
// review_findings.line's own *int32 column shape.
func lineColumn(line *int) *int32 {
	if line == nil {
		return nil
	}
	l := int32(*line)
	return &l
}

// statesFixed reports whether a verdict's matched outcomes state any
// finding fixed (§22.1.2): only then are findings' files read.
func statesFixed(matched []reviewpost.MatchedOutcome) bool {
	for _, m := range matched {
		if m.Outcome == reviewpost.OutcomeFixed {
			return true
		}
	}
	return false
}

// confirmedFixed is the findings changes moved to fixed, as stored after
// the move, in the store's order: the comment lists them (§22.1.2).
func confirmedFixed(changes []reviewpost.StatusChange, stored []reviewpost.StoredFinding) []reviewpost.StoredFinding {
	fixed := make(map[string]bool, len(changes))
	for _, c := range changes {
		if c.To == reviewpost.FindingStatusFixed {
			fixed[c.IdentityHash] = true
		}
	}
	var out []reviewpost.StoredFinding
	for _, f := range stored {
		if fixed[f.IdentityHash] && f.Status == reviewpost.FindingStatusFixed {
			out = append(out, f)
		}
	}
	return out
}
