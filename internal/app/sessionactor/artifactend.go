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
// or waits for this decision. Other turns of the session are read from the
// list completeProcessingTurn took under the session's row lock, which
// every turn insert on the session takes too: a person's turn queued while
// this runs is seen, or waits.
//
// # The one reminder
//
// A whole review attempt that completed with no verdict gets one follow-up
// turn in the same session, inserted here, in the terminal transaction: it
// asks for the verdict alone (review.RenderVerdictReminderPrompt), is no
// review attempt, carries no head, context or trigger, and its verdict is
// attributed to the reminded turn by the verdict endpoint. The reminded
// turn stays completed, and its not-assessed emission waits until the
// follow-up settles (outboxenqueue.go). The session guard is asked first
// (technical plan §40.1); a refusal, or a follow-up that cannot be inserted
// (the evidence itself was read and is known), applies the backstop
// instead. A follow-up that also ends without the verdict is backstopped.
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

	evidence, inReview, err := a.readArtifactEvidence(ctx, tx, processing, turns)
	if err != nil {
		a.logger.Warn("sessionactor: broken-contract backstop: evidence unreadable; the turn ends as its agent reported",
			"turn_id", processing.ID.String(), "error", err)
		end.note = &artifactEndNote{turnID: processing.ID, correlationID: processing.CorrelationID, contract: artifactContractUnknown, outcome: artifactOutcomeUnreadable}
		return end, nil
	}
	if !inReview {
		return end, nil
	}

	decision := turn.DecideArtifactEnd(evidence)
	contract := string(turn.ArtifactVerdict)
	if evidence.Narrowed {
		contract = string(turn.ArtifactAnswer)
	}
	note := &artifactEndNote{turnID: processing.ID, correlationID: processing.CorrelationID, contract: contract}

	switch decision.Kind {
	case turn.ArtifactNone:
		if (evidence.WholeAttempt || evidence.Narrowed) && evidence.VerdictPosted {
			note.outcome = artifactOutcomeAnswered
			end.note = note
		}
		return end, nil

	case turn.ArtifactNoAnswer:
		if err := a.recordMissingArtifact(ctx, tx, processing.ID, turn.ArtifactAnswer, gen); err != nil {
			return end, err
		}
		end.missing = turn.ArtifactAnswer
		note.outcome = artifactOutcomeNoAnswer
		end.note = note
		return end, nil

	case turn.ArtifactRemind:
		followUp, dropped, err := a.insertArtifactReminder(ctx, tx, processing)
		if err != nil {
			return end, err
		}
		if dropped == "" {
			end.followUp = &followUp
			note.outcome = artifactOutcomeReminded
			note.followUpID = followUp.ID
			end.note = note
			return end, nil
		}
		note.dropped = dropped
		decision.Kind = turn.ArtifactBackstop
	}

	// turn.ArtifactBackstop, decided or fallen back to.
	missing := decision.Recorded()
	if err := a.recordMissingArtifact(ctx, tx, processing.ID, missing, gen); err != nil {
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

// readArtifactEvidence reads, inside a savepoint of tx, what
// turn.DecideArtifactEnd needs of processing (technical plan §36.3). inReview
// is false for a turn outside a pull request's review session, which no
// mandate this release knows applies to: nothing else is read. Any read
// that fails, or a reminded turn that is gone or in another session (a
// missing correlator), rolls back to the savepoint and is returned as an
// error, which the caller reads as unreadable evidence. The autonomy
// freeze (§40.2) is read only for a turn the rest of the evidence would
// remind, inside the same savepoint; a read of it that failed is a skip,
// counted, and the evidence unreadable.
func (a *Actor) readArtifactEvidence(ctx context.Context, tx pgx.Tx, processing sqlcgen.Turn, turns []sqlcgen.Turn) (evidence turn.ArtifactEvidence, inReview bool, err error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return turn.ArtifactEvidence{}, false, fmt.Errorf("begin the evidence savepoint: %w", err)
	}
	defer func() {
		if err != nil {
			_ = sp.Rollback(ctx)
		}
	}()

	if a.stores.githubPRSession != nil {
		inReview, err = a.isReviewSession(ctx, a.stores.githubPRSession.WithTx(sp))
		if err != nil {
			return turn.ArtifactEvidence{}, false, err
		}
	}
	if !inReview {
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
	prompt := ""
	if processing.Prompt != nil {
		prompt = *processing.Prompt
	}
	evidence = turn.ArtifactEvidence{
		AgentCompleted: true,
		Readable:       true,
		ReviewSession:  true,
		WholeAttempt:   attributed.IsReviewAttempt,
		Narrowed: turn.IsNarrowedRequest(turn.NarrowedRequestFacts{
			ReviewSession:     true,
			IsReviewAttempt:   processing.IsReviewAttempt,
			HasReviewHead:     processing.ReviewHeadSha != nil && *processing.ReviewHeadSha != "",
			HasRequestTrigger: processing.RequestTrigger != nil,
			IsReminder:        processing.ReminderOf.Valid,
			CompositionPass:   review.PromptIsCompositionReview(prompt),
		}),
		VerdictPosted: attributed.VerdictPostedAt.Valid,
		IsReminder:    processing.ReminderOf.Valid,
		OtherTurnOpen: otherOpen,
		StopStanding:  sessionRow.StopRequestedAt.Valid || processing.StopRequestedAt.Valid,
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

// insertArtifactReminder creates the one follow-up turn that reminds
// reminded, a whole review attempt that completed with no verdict, inside
// a savepoint of tx (technical plan §36.2). The session guard (§40.1)
// admits it first, origin automatic: a refusal is recorded as the guard
// records one -- the crossing's warning, and its notice when new -- and the
// reminder dropped. A guard read or an insert that failed rolls back to the
// savepoint and drops it too. dropped names why, "" when the follow-up was
// created. An error is only a savepoint that could not be begun or
// released, which leaves tx unusable.
func (a *Actor) insertArtifactReminder(ctx context.Context, tx pgx.Tx, reminded sqlcgen.Turn) (followUp sqlcgen.Turn, dropped string, err error) {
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
	prompt := review.RenderVerdictReminderPrompt(deep)
	followUp, err = a.stores.turn.WithTx(sp).CreateAndArmDispatch(ctx, sqlcgen.CreateTurnParams{
		SessionID:     a.sessionID,
		Status:        sqlcgen.TurnStatusPending,
		Prompt:        &prompt,
		ModelID:       reminded.ModelID,
		Effort:        reminded.Effort,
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
