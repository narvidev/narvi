// This file (artifactend.go) applies technical plan §36's broken-contract
// backstop at a turn's end: turn.DecideArtifactEnd's one decision, read and
// applied inside completeProcessingTurn's transaction, before the turn's
// status is written. Everything downstream -- the session status, the
// workflow engine, the outbox notification, the automation reconciler --
// reads only the recorded trigger this returns and the turn row, so a
// broken contract is one signal every reader shares.
//
// # Evidence, read best effort
//
// The evidence is read inside a savepoint: a read that fails rolls back to
// it, and the turn ends exactly as the agent reported, counted unreadable
// -- a backstop that cannot answer never invents a failure (§36.2). The
// turn a verdict is attributed to (the turn itself, or for a follow-up the
// turn it reminds) is read under a row lock the verdict endpoint's stamp
// also takes, so a verdict being recorded either committed before the read
// or waits for this decision; so is the workflow step attempt the turn is
// attributed to, under the lock the step-outcome tool's write takes. Other
// turns of the session are read from the list completeProcessingTurn took
// under the session's row lock, which every turn insert on the session
// takes too: a person's turn queued while this runs is seen, or waits.
//
// # The one reminder
//
// A whole review attempt that completed with no verdict, or a turn of a
// workflow step that requires an outcome report and completed without one,
// gets one follow-up turn in the same session, inserted here, in the
// terminal transaction: it asks for what is missing alone -- the verdict
// (review.RenderVerdictReminderPrompt), the step's report
// (workflow.RenderStepOutcomeReminderPrompt), or both in one turn -- is no
// review attempt, carries no head, context or trigger, and what it posts is
// the reminded turn's: the verdict endpoint attributes its verdict to the
// reminded turn, and its step report lands on the reminded turn's step
// attempt, which the workflow engine leaves running while the follow-up is
// open (workflowengine.OnTurnCompleted) and finishes when it ends. The
// reminded turn stays completed, and its not-assessed emission waits until
// the follow-up settles (outboxenqueue.go). The session guard is asked first
// (technical plan §40.1); a refusal, or a follow-up that cannot be inserted
// (the evidence itself was read and is known), applies the backstop
// instead. A follow-up that also ends without what it was asked for is
// backstopped.
//
// # Never reconciled
//
// Nothing writes the turn's status or missing_artifact after the terminal
// commit (SetMissingArtifact writes only a processing turn). A verdict that
// arrives later is stamped and recorded as data by the endpoint.

package sessionactor

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/turnguard"
	domainautonomy "github.com/narvidev/narvi/internal/domain/autonomy"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/domain/workflow"
)

// The outcome label values of turn_artifact_end_total.
const (
	// artifactOutcomeReminded: a follow-up turn was created.
	artifactOutcomeReminded = "reminded"
	// artifactOutcomeBackstopped: a follow-up ended without what it was
	// asked for, and was failed.
	artifactOutcomeBackstopped = "backstopped"
	// artifactOutcomeReminderDropped: a turn owed a reminder, something
	// dropped it -- another open turn, a stop, the freeze, the session
	// guard, an insert that failed -- and the turn was failed.
	artifactOutcomeReminderDropped = "reminder_dropped"
	// artifactOutcomeAnswered: the mandated artifact, or a narrowed
	// request's answer, was posted.
	artifactOutcomeAnswered = "answered"
	// artifactOutcomeNoAnswer: a narrowed request ended without an answer.
	artifactOutcomeNoAnswer = "no_answer"
	// artifactOutcomeUnreadable: the evidence could not be read; the turn
	// ended as the agent reported.
	artifactOutcomeUnreadable = "unreadable"
)

// artifactContractUnknown is the contract label of an unreadable
// evidence read, which never learned the turn's contract.
const artifactContractUnknown = "unknown"

// artifactEnd is decideArtifactEnd's answer to completeProcessingTurn.
type artifactEnd struct {
	// recordedTrig is the trigger the turn's status, the workflow engine,
	// the notification and the accounting follow: TriggerFail for a
	// backstop, the agent's own trigger otherwise.
	recordedTrig turn.Trigger
	// missing is what turns.missing_artifact now records, "" for nothing.
	missing turn.Artifact
	// followUp is the reminder inserted in this transaction, nil for none.
	followUp *sqlcgen.Turn
	// note is logged and counted once the transaction has committed; nil
	// when nothing was decided.
	note *artifactEndNote
}

// artifactEndNote is one decision, logged at INFO and counted on
// turn_artifact_end_total once its transaction has committed.
type artifactEndNote struct {
	turnID        pgtype.UUID
	correlationID *string
	contract      string
	outcome       string
	// dropped says why a reminder was dropped, "" otherwise.
	dropped string
	// followUpID is the reminder's id when one was created.
	followUpID pgtype.UUID
}

// decideArtifactEnd decides and applies processing's end against its
// mandated artifacts (technical plan §36.2), inside tx and before its
// status is written. agentTrig is the agent's own end; turns is the
// session's turn list completeProcessingTurn read under the session's row
// lock; gen is the sandbox's current gen, for the warning. An error is a
// write that failed in tx, which rolls back the whole end for redelivery,
// as every other write of completeProcessingTurn does; a read that failed
// is never an error here.
func (a *Actor) decideArtifactEnd(ctx context.Context, tx pgx.Tx, processing sqlcgen.Turn, turns []sqlcgen.Turn, agentTrig turn.Trigger, gen int) (artifactEnd, error) {
	end := artifactEnd{recordedTrig: agentTrig}
	if agentTrig != turn.TriggerComplete {
		return end, nil
	}

	evidence, applies, err := a.readArtifactEvidence(ctx, tx, processing, turns)
	if err != nil {
		a.logger.Warn("sessionactor: broken-contract backstop: evidence unreadable; the turn ends as its agent reported",
			"turn_id", processing.ID.String(), "error", err)
		end.note = &artifactEndNote{turnID: processing.ID, correlationID: processing.CorrelationID, contract: artifactContractUnknown, outcome: artifactOutcomeUnreadable}
		return end, nil
	}
	if !applies {
		return end, nil
	}

	decision := turn.DecideArtifactEnd(evidence)
	note := &artifactEndNote{turnID: processing.ID, correlationID: processing.CorrelationID, contract: artifactContract(evidence, decision)}

	switch decision.Kind {
	case turn.ArtifactNone:
		if artifactAnswered(evidence) {
			note.outcome = artifactOutcomeAnswered
			end.note = note
		}
		return end, nil

	case turn.ArtifactNoAnswer:
		if err := a.recordMissingArtifact(ctx, tx, processing.ID, turn.ArtifactAnswer, gen); err != nil {
			return end, err
		}
		if err := a.replyNoAnswer(ctx, tx, decision); err != nil {
			return end, err
		}
		end.missing = turn.ArtifactAnswer
		note.outcome = artifactOutcomeNoAnswer
		end.note = note
		return end, nil

	case turn.ArtifactRemind:
		followUp, dropped, err := a.insertArtifactReminder(ctx, tx, processing, decision.Missing)
		if err != nil {
			return end, err
		}
		if dropped == "" {
			// A narrowed turn reminded for its step's outcome stays
			// completed and records the answer it ended without; its
			// follow-up asks for the report alone and records its own miss.
			if recorded := decision.Recorded(); recorded != "" {
				if err := a.recordMissingArtifact(ctx, tx, processing.ID, recorded, gen); err != nil {
					return end, err
				}
				end.missing = recorded
			}
			if err := a.replyNoAnswer(ctx, tx, decision); err != nil {
				return end, err
			}
			end.followUp = &followUp
			note.outcome = artifactOutcomeReminded
			note.followUpID = followUp.ID
			end.note = note
			return end, nil
		}
		note.dropped = dropped
		decision.Kind = turn.ArtifactBackstop
	}

	// turn.ArtifactBackstop, decided or fallen back to: the turn is failed
	// for the first mandated artifact missing, and a narrowed turn's
	// requester is still told no answer came.
	missing := decision.Recorded()
	if err := a.recordMissingArtifact(ctx, tx, processing.ID, missing, gen); err != nil {
		return end, err
	}
	if err := a.replyNoAnswer(ctx, tx, decision); err != nil {
		return end, err
	}
	end.recordedTrig = turn.TriggerFail
	end.missing = missing
	note.contract = string(missing)
	note.outcome = artifactOutcomeBackstopped
	if !evidence.IsReminder {
		note.outcome = artifactOutcomeReminderDropped
		switch {
		case note.dropped != "":
			// The session guard, or an insert that failed.
		case evidence.OtherTurnOpen:
			note.dropped = "other_turn_open"
		case evidence.StopStanding:
			note.dropped = "stop_standing"
		case evidence.Frozen:
			// Read only when nothing else would drop the reminder, so the
			// freeze is what skipped it (technical plan §40.2).
			note.dropped = "frozen"
			a.autonomy.RecordSkip(ctx, domainautonomy.SiteArtifactReminder, domainautonomy.SkipFrozen,
				"turn_id", processing.ID.String())
		}
	}
	end.note = note
	return end, nil
}

// artifactContract is the contract label a decision over evidence is
// logged and counted under: the first artifact it found missing (the
// verdict before a step outcome, as turns.missing_artifact records), or,
// with nothing missing, the answer for a narrowed request, the verdict for
// a whole review attempt, the step outcome for a mandated step.
func artifactContract(evidence turn.ArtifactEvidence, decision turn.ArtifactDecision) string {
	switch {
	case len(decision.Missing) > 0:
		return string(decision.Missing[0])
	case evidence.Narrowed:
		return string(turn.ArtifactAnswer)
	case evidence.ReviewSession && evidence.WholeAttempt:
		return string(turn.ArtifactVerdict)
	case evidence.StepMandated:
		return string(turn.ArtifactStepOutcome)
	}
	return string(turn.ArtifactVerdict)
}

// artifactAnswered reports whether evidence shows a mandated artifact, or a
// narrowed request's answer, posted: a decision of nothing worth counting
// as answered.
func artifactAnswered(evidence turn.ArtifactEvidence) bool {
	verdict := evidence.ReviewSession && (evidence.WholeAttempt || evidence.Narrowed) && evidence.VerdictPosted
	step := evidence.StepMandated && evidence.StepOutcomePosted
	return verdict || step
}

// artifactReminderPrompt is the prompt of the one follow-up that asks for
// what missing lists (technical plan §36.2): the verdict alone, at the
// reminded attempt's depth (review.RenderVerdictReminderPrompt); the step
// outcome alone (workflow.RenderStepOutcomeReminderPrompt); or, when both
// are missing, one follow-up asking for both -- the verdict first, then the
// step's report.
func artifactReminderPrompt(missing []turn.Artifact, deep bool, sessionID string) string {
	verdict, step := false, false
	for _, m := range missing {
		switch m {
		case turn.ArtifactVerdict:
			verdict = true
		case turn.ArtifactStepOutcome:
			step = true
		}
	}
	switch {
	case verdict && step:
		return review.RenderVerdictReminderPrompt(deep) + workflow.RenderStepOutcomeReminderAddendum(sessionID)
	case step:
		return workflow.RenderStepOutcomeReminderPrompt(sessionID)
	default:
		return review.RenderVerdictReminderPrompt(deep)
	}
}

// readArtifactEvidence reads, inside a savepoint of tx, what
// turn.DecideArtifactEnd needs of processing (technical plan §36.3).
// applies is false for a turn no mandate this release knows applies to --
// outside a pull request's review session, and attributed to no running
// workflow step attempt whose step requires an outcome report: nothing else
// is read. The step attempt is the one the turn is attributed to (its own,
// or for a follow-up the reminded turn's), read under a row lock the
// step-outcome tool's write also takes, so a report being posted either
// committed before the read or waits for this decision. Any read that
// fails, or a reminded turn that is gone or in another session (a missing
// correlator), rolls back to the savepoint and is returned as an error,
// which the caller reads as unreadable evidence. The autonomy freeze
// (§40.2) is read only for a turn the rest of the evidence would remind,
// inside the same savepoint; a read of it that failed is a skip, counted,
// and the evidence unreadable.
func (a *Actor) readArtifactEvidence(ctx context.Context, tx pgx.Tx, processing sqlcgen.Turn, turns []sqlcgen.Turn) (evidence turn.ArtifactEvidence, applies bool, err error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return turn.ArtifactEvidence{}, false, fmt.Errorf("begin the evidence savepoint: %w", err)
	}
	defer func() {
		if err != nil {
			_ = sp.Rollback(ctx)
		}
	}()

	inReview := false
	if a.stores.githubPRSession != nil {
		inReview, err = a.isReviewSession(ctx, a.stores.githubPRSession.WithTx(sp))
		if err != nil {
			return turn.ArtifactEvidence{}, false, err
		}
	}
	stepMandated, stepPosted := false, false
	if a.stores.workflow != nil {
		step, serr := a.stores.workflow.WithTx(sp).GetLiveStepRunEvidenceForTurn(ctx, processing.ID)
		switch {
		case serr == nil:
			stepMandated, stepPosted = step.RequiresOutcome, step.OutcomeStatus != nil
		case errors.Is(serr, pgx.ErrNoRows):
			// No running attempt is attributed to the turn: no step mandate.
		default:
			err = fmt.Errorf("read the workflow step attempt the turn is attributed to: %w", serr)
			return turn.ArtifactEvidence{}, false, err
		}
	}
	if !inReview && !stepMandated {
		return turn.ArtifactEvidence{}, false, sp.Commit(ctx)
	}

	attributedID := processing.ID
	if processing.ReminderOf.Valid {
		attributedID = processing.ReminderOf
	}
	attributed, err := a.stores.turn.WithTx(sp).GetForNoKeyUpdate(ctx, attributedID)
	if err != nil {
		return turn.ArtifactEvidence{}, false, fmt.Errorf("read the turn its artifact is attributed to: %w", err)
	}
	if attributed.SessionID != a.sessionID {
		return turn.ArtifactEvidence{}, false, errors.New("the reminded turn belongs to another session")
	}
	sessionRow, err := a.stores.session.WithTx(sp).Get(ctx, a.sessionID)
	if err != nil {
		return turn.ArtifactEvidence{}, false, fmt.Errorf("read the session: %w", err)
	}

	otherOpen := false
	for _, t := range turns {
		if t.ID != processing.ID && !turn.IsTerminal(turn.State(t.Status)) {
			otherOpen = true
			break
		}
	}
	evidence = turn.ArtifactEvidence{
		AgentCompleted:    true,
		Readable:          true,
		ReviewSession:     inReview,
		WholeAttempt:      attributed.IsReviewAttempt,
		Narrowed:          turn.IsNarrowedRequest(narrowedRequestFacts(processing, inReview)),
		VerdictPosted:     attributed.VerdictPostedAt.Valid,
		StepMandated:      stepMandated,
		StepOutcomePosted: stepPosted,
		IsReminder:        processing.ReminderOf.Valid,
		OtherTurnOpen:     otherOpen,
		StopStanding:      sessionRow.StopRequestedAt.Valid || processing.StopRequestedAt.Valid,
	}

	if turn.DecideArtifactEnd(evidence).Kind == turn.ArtifactRemind && a.autonomy != nil {
		frozen, ferr := a.autonomy.FrozenTx(ctx, sp)
		if ferr != nil {
			a.autonomy.RecordSkip(ctx, domainautonomy.SiteArtifactReminder, domainautonomy.SkipFreezeUnreadable,
				"turn_id", processing.ID.String())
			err = ferr
			return turn.ArtifactEvidence{}, false, err
		}
		evidence.Frozen = frozen
	}
	return evidence, true, sp.Commit(ctx)
}

// narrowedRequestFacts are t's columns as turn.IsNarrowedRequest and
// turn.IsCompositionPass read them; inReview is whether its session is a
// pull request's review session.
func narrowedRequestFacts(t sqlcgen.Turn, inReview bool) turn.NarrowedRequestFacts {
	prompt := ""
	if t.Prompt != nil {
		prompt = *t.Prompt
	}
	return turn.NarrowedRequestFacts{
		ReviewSession:     inReview,
		IsReviewAttempt:   t.IsReviewAttempt,
		HasReviewHead:     t.ReviewHeadSha != nil && *t.ReviewHeadSha != "",
		HasRequestTrigger: t.RequestTrigger != nil,
		IsReminder:        t.ReminderOf.Valid,
		CompositionPass:   review.PromptIsCompositionReview(prompt),
	}
}

// insertArtifactReminder creates the one follow-up turn that reminds
// reminded, a turn that completed without the artifacts missing lists -- a
// whole review attempt's verdict, its workflow step's outcome report, or
// both -- inside a savepoint of tx (technical plan §36.2). The session guard (§40.1)
// admits it first, origin automatic: a refusal is recorded as the guard
// records one -- the crossing's warning, and its notice when new -- and the
// reminder dropped. A guard read or an insert that failed rolls back to the
// savepoint and drops it too. dropped names why, "" when the follow-up was
// created. An error is only a savepoint that could not be begun or
// released, which leaves tx unusable.
func (a *Actor) insertArtifactReminder(ctx context.Context, tx pgx.Tx, reminded sqlcgen.Turn, missing []turn.Artifact) (followUp sqlcgen.Turn, dropped string, err error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return sqlcgen.Turn{}, "", fmt.Errorf("sessionactor: begin the reminder savepoint: %w", err)
	}
	// A warning the guard appended before a later statement failed rolls
	// back with the savepoint, so it is never broadcast either.
	queued := len(a.pendingBroadcast)
	rollback := func(reason string, cause error) (sqlcgen.Turn, string, error) {
		a.logger.Warn("sessionactor: broken-contract backstop: the reminder could not be created; the turn is failed instead",
			"turn_id", reminded.ID.String(), "reason", reason, "error", cause)
		if rerr := sp.Rollback(ctx); rerr != nil {
			return sqlcgen.Turn{}, "", fmt.Errorf("sessionactor: roll back the reminder savepoint: %w", rerr)
		}
		a.pendingBroadcast = a.pendingBroadcast[:queued]
		return sqlcgen.Turn{}, reason, nil
	}

	admission, refusal, err := a.admitAutomaticTurn(ctx, sp, turnguard.StageArtifactReminder)
	if err != nil {
		return rollback("guard_unreadable", err)
	}
	if refusal != nil {
		if err := sp.Commit(ctx); err != nil {
			return sqlcgen.Turn{}, "", fmt.Errorf("sessionactor: release the reminder savepoint: %w", err)
		}
		return sqlcgen.Turn{}, string(refusal.Reason), nil
	}

	deep := reminded.ReviewDepth != nil && *reminded.ReviewDepth == string(reviewtriage.DepthDeep)
	prompt := artifactReminderPrompt(missing, deep, a.sessionID.String())
	// The reminder runs what the reminded turn chose. A model and an effort
	// the model router wrote onto it (router_applied, technical plan §50.5)
	// are its pick, no one's choice: the reminder names neither, and the
	// round that gates it writes the pick again only while it still applies
	// (applyRouterPick), so a flip out of enforcing reaches it too and its
	// record never reads the pick as a person's choice.
	modelID, effort := reminded.ModelID, reminded.Effort
	if routerApplied(reminded) {
		modelID, effort = nil, nil
	}
	followUp, err = a.stores.turn.WithTx(sp).CreateAndArmDispatch(ctx, sqlcgen.CreateTurnParams{
		SessionID:     a.sessionID,
		Status:        sqlcgen.TurnStatusPending,
		Prompt:        &prompt,
		ModelID:       modelID,
		Effort:        effort,
		CorrelationID: reminded.CorrelationID,
		ReminderOf:    reminded.ID,
	}, admission)
	if err != nil {
		return rollback("insert_failed", err)
	}
	if err := sp.Commit(ctx); err != nil {
		return sqlcgen.Turn{}, "", fmt.Errorf("sessionactor: release the reminder savepoint: %w", err)
	}
	return followUp, "", nil
}

// replyNoAnswer tells a narrowed request's requester that no answer was
// produced (enqueueNoAnswerReply) when decision says the turn ended without
// one -- whatever else was decided: nothing else missing, or a step outcome
// reminded or backstopped too (technical plan §36.2). Sent here, once, in
// the transaction that ends the narrowed turn: a redelivered end finds no
// processing turn, and the follow-up that reminds it is never narrowed, so
// its end sends nothing.
func (a *Actor) replyNoAnswer(ctx context.Context, tx pgx.Tx, decision turn.ArtifactDecision) error {
	if !decision.Unanswered {
		return nil
	}
	return a.enqueueNoAnswerReply(ctx, tx)
}

// recordMissingArtifact writes the artifact turnID ended without, while it
// is still processing, and records the session's one warning for it
// (turn.MissingArtifactWarning), both in tx.
func (a *Actor) recordMissingArtifact(ctx context.Context, tx pgx.Tx, turnID pgtype.UUID, artifact turn.Artifact, gen int) error {
	if _, err := a.stores.turn.WithTx(tx).SetMissingArtifact(ctx, turnID, string(artifact)); err != nil {
		return fmt.Errorf("sessionactor: record the turn's missing artifact: %w", err)
	}
	return a.recordSessionWarning(ctx, tx, gen, turn.MissingArtifactWarning(artifact))
}

// finishArtifactEnd logs and counts note once its transaction has
// committed.
func (a *Actor) finishArtifactEnd(ctx context.Context, note *artifactEndNote) {
	attrs := []any{"turn_id", note.turnID.String(), "contract", note.contract, "decision", note.outcome}
	if note.correlationID != nil {
		attrs = append(attrs, "correlation_id", *note.correlationID)
	}
	if note.dropped != "" {
		attrs = append(attrs, "dropped", note.dropped)
	}
	if note.followUpID.Valid {
		attrs = append(attrs, "follow_up_turn_id", note.followUpID.String())
	}
	a.logger.Info("sessionactor: broken-contract backstop: a turn's end was decided against its mandated artifact", attrs...)
	if a.opsMetrics.artifactEnd == nil {
		return
	}
	a.opsMetrics.artifactEnd.Add(ctx, 1, metric.WithAttributes(
		attribute.String("contract", note.contract),
		attribute.String("outcome", note.outcome),
	))
}
