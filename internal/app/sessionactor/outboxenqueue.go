// This file (outboxenqueue.go) implements §5.1's ("outbox delivery",
// §5.1) own enqueue-side half: writing exactly one outbox row for a
// non-'web'-origin session's turn completion, in the SAME transaction as
// the turn's own terminal state write -- §5.1's own explicit requirement:
// "Outbox pattern for every outbound side effect... written in the same tx
// as the state change".
//
// TWO call sites, one per way a turn can reach a terminal state, both
// calling right after persisting that state change and before their own
// transact returns:
//
//   - pushpr.go's completeProcessingTurn -- a REAL execution_complete
//     event arrived from the sandbox (complete/fail/cancel alike).
//   - timerfired.go's handleTurnDeadlineTimer -- turn_deadline expired
//     with no such event ever arriving (turn.TriggerTimeout). Added later
//     than the first: §5.1 wired only the real-event path, leaving a
//     timed-out turn on a Slack/Linear-origin session silent on its
//     originating channel.
//
// The DELIVERY side (claiming these rows, calling the right
// ports.Notifier, retrying with backoff, dead-lettering) is
// internal/app/outboxworker's own job -- this file's only responsibility
// is deciding WHETHER a turn completion needs a notification at all
// (sessions.spawn_source == 'web' -> never), and if so, WHICH channel to
// route it to and what payload to enqueue for that channel's own
// ports.Notifier implementation to later consume.
//
// §8.2 ("server-side verdict", §8.2/§5.2) amendment: sessions.
// spawn_source == 'github' now ALSO enqueues nothing via this generic
// path -- a github-origin session is always a review session
// (github_pr_sessions, the only mechanism that ever creates
// one), and §8.2 forbids a review session's turn completion from
// reaching the PR as an ordinary, untyped comment: the verdict-posting
// tool (internal/adapters/inbound/httpapi/reviewverdict.go) is now the
// ONLY sanctioned path. See that switch case's own doc comment, below,
// for the full "why".

package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/linearapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/adapters/outbound/slackapi"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/framecut"
	plandomain "github.com/narvidev/narvi/internal/domain/plan"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// planApprovalLinearText builds the Linear plan-approval-request
// AgentActivity body -- the plan's own rendered content (planContentText)
// followed by the EXACT approve/reject keyword instructions handlePrompted
// itself parses against (plandomain.ApproveKeywords/RejectKeywords), so the
// instructions shown here can never drift out of sync with what is
// actually accepted (this file's own doc comment on plandomain.
// ApproveKeywords explains why both live off that one shared list).
//
// a follow-up fix (§8.1) addition: also names
// plandomain.RevisePrefix -- BEFORE this fix, Linear (a chat-only surface,
// with no "Request changes" button the way Slack's Block Kit message has)
// gave a user no way to request changes at all beyond an ordinary reply,
// which used to dispatch as an unapproved build turn (the exact hole this
// fix closes). Now that a revise:-prefixed reply is a real, deterministic
// "request changes" path (webhook.go's own handlePrompted), this
// instruction is what makes it actually discoverable.
//
// cut is the plan's cut report (plandomain.Final.Cut, §6.1): for a plan
// whose text the sandbox-agent cut on its way here, the notice says so,
// with framecut.Reason, and offers no approve keyword -- an approval would
// be refused (httpapi.ErrPlanCut) -- pointing to RevisePrefix, the way to a
// shorter plan, and the reject keywords instead. A reply with an approve
// keyword is still answered, with the same reason.
func planApprovalLinearText(version int32, content string, cut *framecut.Cut) string {
	if cut != nil {
		return fmt.Sprintf(
			"Plan v%d is ready for review:\n\n%s\n\n%s Start your reply with %q to request changes, or reply %s to reject it.",
			version, content,
			framecut.Reason(cut),
			plandomain.RevisePrefix,
			strings.Join(plandomain.RejectKeywords, "/"),
		)
	}
	return fmt.Sprintf(
		"Plan v%d is ready for review:\n\n%s\n\nReply %s to approve and build it, %s to reject it, or start your reply with %q to request changes.",
		version, content,
		strings.Join(plandomain.ApproveKeywords, "/"),
		strings.Join(plandomain.RejectKeywords, "/"),
		plandomain.RevisePrefix,
	)
}

// outcomeText builds the short, human-readable outcome message every
// outbox notification payload carries as its own "what happened" line --
// deliberately simple (no PR URL/richer changelog): the PR itself, when
// one is opened, is created AFTER this SAME transact commits
// (createPRBestEffort, pushpr.go's own post-commit best-effort step), so
// its URL is not yet known at the point this function runs, inside the
// turn-completion transaction. A future Step could enrich a GitHub-origin
// notification with the real PR URL once one exists (e.g. a second,
// later outbox row, or updating this one's own payload post-commit) --
// not built here, named honestly as a follow-up rather than blocking this
// Step's own core "eventually delivered, no loss" guarantee on it.
//
// missing is the mandated artifact the turn ended without
// (turns.missing_artifact, technical plan §36.2): a turn failed for it
// says which contract it broke rather than the bare failure reason, so a
// requester reads why a turn that did its work was still failed.
func outcomeText(trig turn.Trigger, failureReason turn.FailureReason, missing turn.Artifact) string {
	if trig == turn.TriggerFail {
		switch missing {
		case turn.ArtifactVerdict:
			return "Turn failed: it ended without posting the review verdict it was asked for."
		case turn.ArtifactStepOutcome:
			return "Turn failed: it ended without reporting the outcome its workflow step requires."
		}
	}
	switch trig {
	case turn.TriggerComplete:
		return "Turn completed successfully."
	case turn.TriggerCancel:
		return "Turn was cancelled."
	case turn.TriggerFail, turn.TriggerTimeout, turn.TriggerAbandon:
		// TriggerAbandon (a turn refused before it ever started,
		// credentialgate.go) failed too, and reads "never_started".
		// TriggerTimeout shares this arm deliberately. It is the
		// CONTROL-PLANE-INTERNAL failure trigger -- turn_deadline expiring
		// with no terminal event ever arriving (handleTurnDeadlineTimer,
		// timerfired.go) -- and lands in the exact same turn.StateFailed as
		// TriggerFail's own agent-reported failure. Letting it fall through
		// to the generic default below would tell a Slack/Linear user "Turn
		// finished." for a turn that actually FAILED. The two remain
		// distinguishable in the rendered text via failureReason, which
		// turn.DeriveFailureReason maps to "timeout" here and "failed" for
		// TriggerFail -- exactly the distinction domain/turn's own trigger
		// vocabulary exists to preserve (see TriggerTimeout's own doc
		// comment: "so a genuine agent failure and a deadline expiry are
		// never confused").
		if failureReason != "" {
			return fmt.Sprintf("Turn failed (%s).", failureReason)
		}
		return "Turn failed."
	default:
		return "Turn finished."
	}
}

// enqueueOutboxNotification decides whether sessionRow's turn completion
// (trig/failureReason, already-validated by its caller -- see this file's
// own top comment for both) needs an outbound notification at all, and if
// so, writes exactly one outbox row for it, inside tx. sessionRow is the
// SAME row the caller already fetched (a.stores.session.WithTx(tx).Get)
// moments ago -- passed in rather than re-fetched here, so this function
// never issues a redundant second SELECT of the same row inside the same
// transaction. A 'web'- or 'mcp'-origin session (sqlcgen.
// SessionSpawnSourceWeb, sqlcgen.SessionSpawnSourceMcp) enqueues NOTHING
// and logs nothing -- there is no external channel to notify: the browser
// re-reads the session, and an MCP client polls its status or waits on it
// (technical plan §43.20). A bot-origin session whose own reverse-lookup
// row is missing (pgx.ErrNoRows from the matching GetBySessionID call --
// should be unreachable in practice, since every bot-origin session is
// created BY that same ingress path writing its own claim row first, but
// defensive against any future gap) also enqueues nothing, logged as a
// warning, never a hard failure of the whole turn completion.
//
// §8.1 ("plan mode, cross-channel", §8.1/§13.3) update: plan is the
// SAME (possibly nil) plan row recordPlanIfNeeded (planrecord.go) just
// returned, moments earlier in completeProcessingTurn's own sequencing --
// non-nil iff processing was a plan_mode=true turn that just genuinely
// completed. When non-nil AND the session is Slack- or Linear-origin, this
// function enqueues the RICHER plan-approval-request notification (plan
// steps/scope, real Slack buttons / Linear text-verdict instructions)
// INSTEAD of the generic outcomeText message above -- web needs neither
// (this Step's own explicit scope note: the web UI, whenever it exists,
// just re-reads the plan's own status) and GitHub keeps today's existing
// generic behavior unchanged (GitHub plan-mode verdicts are explicitly out
// of this Step's own scope).
func (a *Actor) enqueueOutboxNotification(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, trig turn.Trigger, failureReason turn.FailureReason, processing sqlcgen.Turn, plan *sqlcgen.Plan, notAssessed reviewcheck.NotAssessedReason) error {
	if sessionRow.SpawnSource == sqlcgen.SessionSpawnSourceWeb || sessionRow.SpawnSource == sqlcgen.SessionSpawnSourceMcp {
		return nil
	}

	text := outcomeText(trig, failureReason, missingArtifact(processing))
	success := trig == turn.TriggerComplete

	var kind ports.NotificationKind
	var payload any

	switch sessionRow.SpawnSource {
	case sqlcgen.SessionSpawnSourceSlack:
		row, err := a.stores.slackThreadSession.WithTx(tx).GetBySessionID(ctx, a.sessionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				a.logger.Warn("sessionactor: enqueue outbox notification: slack-origin session has no slack_thread_sessions row; skipping")
				return nil
			}
			return fmt.Errorf("sessionactor: enqueue outbox notification: get slack thread session: %w", err)
		}
		if plan != nil {
			kind = ports.NotificationKindSlackPlanApproval
			final := a.planContentText(ctx, processing)
			payload = slackapi.PlanApprovalPayload{
				PlanID:    plan.ID.String(),
				SessionID: a.sessionID.String(),
				ChannelID: row.ChannelID,
				ThreadTS:  row.ThreadTs,
				Version:   int(plan.Version),
				// Stripped for the human reading it -- the machine block is
				// noise in a Slack message (plandomain.StripStructureBlock).
				Text: plandomain.StripStructureBlock(final.Text),
				// A cut plan's message offers no Approve
				// (slackapi.PostPlanApprovalMessage).
				Cut: final.Cut,
			}
		} else {
			kind = ports.NotificationKindSlack
			payload = slackapi.Payload{ChannelID: row.ChannelID, ThreadTS: row.ThreadTs, Text: text}
		}

	case sqlcgen.SessionSpawnSourceGithub:
		// §8.2 ("server-side verdict", §8.2/§5.2) RAW-COMMENT BLOCKING:
		// a github-origin session is, by construction, a review session --
		// github_pr_sessions (§8.2) is the ONLY mechanism that ever
		// creates one (internal/adapters/inbound/github/doc.go). Before
		// this Step, EVERY turn completion on such a session posted this
		// generic, system-synthesized outcomeText string ("Turn completed
		// successfully."/"Turn failed (...).") as a raw GitHub issue
		// comment -- completely independent of whatever the agent itself
		// actually said, and with no way for a caller to distinguish it
		// from a genuine, typed review verdict. That is exactly the
		// "ordinary issue comment [that] bypass[es] the [verdict-posting]
		// tool" this Step forbids inside a review session: the verdict-
		// posting tool (internal/adapters/inbound/httpapi/
		// reviewverdict.go) is now the ONLY sanctioned way a review
		// session's output reaches the pull request as a comment or
		// formal review. This branch therefore enqueues NOTHING further
		// on THIS path's own generic outcome-text mechanism -- whatever
		// needs to reach the PR as a comment/formal review does so only
		// via a real verdict-posting-tool call, scoped and validated
		// there, never here.
		//
		// The review's own GitHub-native result surface (§8.2/§21.1/
		// §21.1b): this turn just reached a terminal state
		// (complete/fail/cancel/timeout, trig above) -- decision 1, "a
		// review that did not complete publishes action_required",
		// applies UNCONDITIONALLY of trig: even a turn that completed
		// SUCCESSFULLY (TriggerComplete) but never called the
		// verdict-posting tool is, from the check's own point of view, a
		// review that did not complete. reviewcheck.PhaseTerminalAssessed
		// is enqueued separately, at the ONE place a real verdict is
		// actually posted (httpapi.PostReviewVerdict, in the SAME
		// transaction as that verdict's own review_verdicts insert) --
		// never here, since this function runs whether or not that
		// happened. So the ONLY decision left here is: did THIS attempt
		// already get its Terminal-Assessed emission from that other
		// path? ExistsForAttempt answers exactly that, scoped to
		// processing.ID (this turn), never to the PR as a whole -- a
		// PRIOR attempt's own verdict must never suppress THIS attempt's
		// own not-assessed emission (the identical per-attempt scoping
		// §21.1b requires of the publisher itself).
		//
		// processing.IsReviewAttempt (finding A4, migrations/
		// 000133_turns_is_review_attempt.up.sql) gates this UNCONDITIONALLY
		// of trig -- "a review that did not complete" only means something
		// for a turn that was actually attempting a review in the first
		// place. Before this gate, an ORDINARY follow-up @mention on an
		// already-reviewed PR ("what does finding 3 mean?") reached this
		// exact branch, never called the verdict-posting tool (it was
		// never asked to), and so unconditionally published
		// PhaseTerminalNotAssessed for its own (newer) attempt --
		// §21.1b's "a newer attempt always wins" rule then let that
		// emission overwrite the real review turn's already-published
		// PhaseTerminalAssessed/success, flipping a successfully reviewed
		// PR's check back to "Review not completed" for no reason visible
		// on the PR itself. See that migration's own doc comment for the
		// full enumeration of which turn-creation paths set
		// IsReviewAttempt true.
		//
		// Technical plan §36.2's reminder and backstop. A follow-up asking
		// for a review's verdict is no review attempt and emits nothing of
		// its own: when it settles -- however it ends -- it releases the
		// reminded attempt's not-assessed emission, which waited for it
		// (releaseRemindedNotAssessed). A narrowed request is no review
		// attempt and emits nothing here: its no-answer reply, when owed,
		// was enqueued by the decision that ended it (artifactend.go's
		// replyNoAnswer), whatever else that decision recorded. A review
		// attempt with an open follow-up emits nothing yet; one failed for
		// its missing verdict says so (no_verdict).
		if processing.ReminderOf.Valid {
			return a.releaseRemindedNotAssessed(ctx, tx, processing, notAssessed)
		}
		if !processing.IsReviewAttempt {
			return nil
		}
		reminded, err := a.stores.turn.WithTx(tx).HasOpenReminder(ctx, processing.ID)
		if err != nil {
			return fmt.Errorf("sessionactor: enqueue outbox notification: read the attempt's open reminder: %w", err)
		}
		if reminded {
			return nil
		}
		if missingArtifact(processing) == turn.ArtifactVerdict {
			notAssessed = reviewcheck.NotAssessedNoVerdict
		}
		if err := a.enqueueReviewCheckNotAssessed(ctx, tx, processing, notAssessed); err != nil {
			return err
		}
		return nil

	case sqlcgen.SessionSpawnSourceLinear:
		row, err := a.stores.linearAgentSession.WithTx(tx).GetBySessionID(ctx, a.sessionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				a.logger.Warn("sessionactor: enqueue outbox notification: linear-origin session has no linear_agent_sessions row; skipping")
				return nil
			}
			return fmt.Errorf("sessionactor: enqueue outbox notification: get linear agent session: %w", err)
		}
		kind = ports.NotificationKindLinear
		if plan != nil {
			final := a.planContentText(ctx, processing)
			payload = linearapi.Payload{
				AgentSessionID: row.AgentSessionID,
				OrganizationID: row.OrganizationID,
				Text:           planApprovalLinearText(plan.Version, plandomain.StripStructureBlock(final.Text), final.Cut),
				Success:        true,
			}
		} else {
			payload = linearapi.Payload{AgentSessionID: row.AgentSessionID, OrganizationID: row.OrganizationID, Text: text, Success: success}
		}

	default:
		// A source this binary has no channel for. Session.spawnSource is
		// an open enum (contracts/manifest.json's openEnums), so a newer
		// migration can add a value that an older binary, still serving
		// during a rolling deploy, reads here. With no channel to notify,
		// nothing is enqueued; the source is logged so the gap shows.
		a.logger.Warn("sessionactor: enqueue outbox notification: unrecognized spawn_source; skipping",
			"spawn_source", string(sessionRow.SpawnSource))
		return nil
	}

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("sessionactor: enqueue outbox notification: marshal payload: %w", err)
	}

	// Correlation ID propagation (Batch 11 audit-fix scope): carries the
	// enclosing request/webhook's own correlation id (platform.
	// CorrelationIDFromContext, minted at ingress -- see internal/platform/
	// correlation.go's own doc comment) through to the enqueued row, so
	// outboxworker.Builder's own attempt() (builder.go) can log it
	// alongside session_id at delivery time -- mirrors
	// internal/app/auditlog.Record's own identical "read from ctx if
	// present, else NULL" convention exactly. A turn completed outside such
	// a context (should be rare for a non-'web'-origin session, which by
	// definition originated from an inbound webhook) simply enqueues a null
	// correlation_id -- no id is ever invented here.
	var correlationID *string
	if id, ok := platform.CorrelationIDFromContext(ctx); ok && id != "" {
		correlationID = &id
	}

	if _, err := a.stores.outbox.WithTx(tx).Create(ctx, sqlcgen.CreateOutboxEntryParams{
		SessionID:     a.sessionID,
		Kind:          string(kind),
		Payload:       rawPayload,
		CorrelationID: correlationID,
	}); err != nil {
		return fmt.Errorf("sessionactor: enqueue outbox notification: create outbox entry: %w", err)
	}
	return nil
}

// missingArtifact is t's turns.missing_artifact (technical plan §36.2), ""
// when nothing is recorded.
func missingArtifact(t sqlcgen.Turn) turn.Artifact {
	if t.MissingArtifact == nil {
		return ""
	}
	return turn.Artifact(*t.MissingArtifact)
}

// releaseRemindedNotAssessed is a follow-up's terminal emission (technical
// plan §36.2): followUp reminded a review attempt to post its verdict, and
// that attempt's not-assessed emission waited for followUp to settle. It
// goes out now, for the reminded attempt, unless a verdict attributed to
// that attempt was recorded (enqueueReviewCheckNotAssessed's own
// ExistsForAttempt check), with no_verdict when followUp was itself failed
// for the verdict, and the follow-up's own refusal reason (notAssessed)
// otherwise. A reminded turn that is gone, or no review attempt, has no
// check to release. Two callers, between them every way a turn ends: the
// GitHub branch of enqueueOutboxNotification, which every terminal write
// but one reaches, and endPendingTurnsIfGuardClosed (sessionguard.go), the
// dispatch-time session guard, which ends queued turns without a
// notification.
func (a *Actor) releaseRemindedNotAssessed(ctx context.Context, tx pgx.Tx, followUp sqlcgen.Turn, notAssessed reviewcheck.NotAssessedReason) error {
	reminded, err := a.stores.turn.WithTx(tx).Get(ctx, followUp.ReminderOf)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			a.logger.Warn("sessionactor: enqueue outbox notification: a follow-up's reminded turn is gone; nothing to release",
				"turn_id", followUp.ID.String())
			return nil
		}
		return fmt.Errorf("sessionactor: enqueue outbox notification: read the reminded turn: %w", err)
	}
	if !reminded.IsReviewAttempt {
		return nil
	}
	if missingArtifact(followUp) == turn.ArtifactVerdict {
		notAssessed = reviewcheck.NotAssessedNoVerdict
	}
	return a.enqueueReviewCheckNotAssessed(ctx, tx, reminded, notAssessed)
}

// noAnswerReplyText is what a narrowed review request's requester is told
// when its turn ended without an answer (technical plan §36.2), followed
// by the re-run guidance.
const noAnswerReplyText = "No answer was produced for this request."

// enqueueNoAnswerReply tells a narrowed request's requester, on the pull
// request, that no answer was produced: one comment through the verdict
// outbox -- the sanctioned way a review session posts anything to its pull
// request (§5.2) -- with no risk level, so no label moves, as the dropped
// owed request's notice does (dropOwedReviewRequest). GitHub outbound's
// switch is honoured by the notifier, as for every verdict row.
func (a *Actor) enqueueNoAnswerReply(ctx context.Context, tx pgx.Tx) error {
	prSession, err := a.stores.githubPRSession.WithTx(tx).GetBySessionID(ctx, a.sessionID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			a.logger.Warn("sessionactor: enqueue outbox notification: a narrowed request's session has no github_pr_sessions row; no reply posted")
			return nil
		}
		return fmt.Errorf("sessionactor: enqueue outbox notification: get github pr session: %w", err)
	}
	owner, repo, ok := reposource.SplitFullName(prSession.RepoFullName)
	if !ok {
		a.logger.Warn("sessionactor: enqueue outbox notification: repo_full_name not in owner/repo shape, no reply posted",
			"repo_full_name", prSession.RepoFullName)
		return nil
	}
	payload, err := json.Marshal(githubapi.VerdictPayload{
		Owner:    owner,
		Repo:     repo,
		PRNumber: int(prSession.PrNumber),
		Event:    string(reviewpost.FormalReviewEventComment),
		Body:     noAnswerReplyText + "\n\n" + reviewpost.RerunGuidance(a.githubBotHandle),
	})
	if err != nil {
		return fmt.Errorf("sessionactor: enqueue outbox notification: marshal the no-answer reply: %w", err)
	}
	if _, err := a.stores.outbox.WithTx(tx).Create(ctx, sqlcgen.CreateOutboxEntryParams{
		SessionID: a.sessionID,
		Kind:      string(ports.NotificationKindGitHubVerdict),
		Payload:   payload,
	}); err != nil {
		return fmt.Errorf("sessionactor: enqueue outbox notification: enqueue the no-answer reply: %w", err)
	}
	return nil
}
