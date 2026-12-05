// This file (interruption.go) is the session actor's half of technical plan
// §35.4: a sandbox that stops under a turn -- it reached the end of its
// lifetime, or its provider stopped it -- interrupts the turn, and never
// ends it. The decisions are the pure readers in internal/domain/turn
// (ReadAgentEnd, AttributeInterruption, DecideSilentInterruption); this
// file reads what they decide on and writes what they decide.
//
// # Three sources, one handling
//
// An agent's execution_complete is read, in handleSandboxEvent's
// transaction and behind its gen fence, before it is stored
// (readInterruptedEnd): the typed key decides when it is present, and an
// older agent's cancellation text, compared whole, when it is not. A gen
// declared dead at its terminal grace while the turn ran on it, past its
// recorded deadline, is the third source (recordSilentInterruption). Each
// records the interruption on the turn -- the gen, the database's now(),
// and the reason the gen's persisted deadline gives -- at most once per
// gen (MarkTurnInterrupted), and writes one neutral warning.
//
// # What the turn gets
//
// The turn stays processing: no transition, no terminal event, no
// completion, no plan, no workflow advance, no outbox row, no push and no
// post-turn snapshot. The interrupted end is acknowledged but never
// stored, and never reaches completeProcessingTurn. A gen still live when
// its end is read is retired in the same transaction (retireLiveGen): its
// pending snapshot is forgotten, the dispatch timer is set due now, and
// after the commit it is sent `shutdown` and its provider object is
// stopped. The next evaluation restores or respawns the session under a
// new gen through every gate a claim passes, and the gen's ready re-sends
// the same turn there (tryPlanReenqueue), with a new messageId and the
// interrupted-turn context ahead of its prompt (BuildPromptPayload),
// within the turn_deadline of its first dispatch.
//
// # One notice for the lost context
//
// The warning says the turn was interrupted and is sent again, and that
// the attempt's changes may not be carried over. It is a continuity
// warning (recordContinuityWarning): stored, sent to open pages after the
// commit, never posted to a channel. Like a retirement's own notice
// (noticeRetiredLoss), once it is stored it marks the stopped gen with the
// cause turn_interrupted, so a fresh spawn that replaces it is marked --
// its first prompt carries the recap -- and announces nothing more; a
// restore clears the mark. A gen whose own fresh-lineage mark is still
// pending keeps it, and the next claim carries it.

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// turnInterruptedMessageIDPrefix keys the interruption's warning:
// turn_interrupted:{turn id}:{gen}, the gen the turn was interrupted on.
const turnInterruptedMessageIDPrefix = "turn_interrupted:"

// turnInterruptedMessageID is the interruption warning's messageId for the
// turn id interrupted on gen.
func turnInterruptedMessageID(id pgtype.UUID, gen int32) string {
	return turnInterruptedMessageIDPrefix + id.String() + ":" + strconv.Itoa(int(gen))
}

// interruptionNote is an interruption a transaction recorded, logged,
// counted and finished once it has committed (finishInterruption).
type interruptionNote struct {
	turnID pgtype.UUID
	gen    int32
	source turn.InterruptionSource
	reason turn.InterruptionReason
	// kind is the typed key's value; "" for any other source.
	kind string
	// retired is the gen the transaction retired, nil when it was already
	// dead.
	retired *retiredGen
	// outcome, agentReason and diagnostic are what the agent's end said,
	// "" and nil for a silent loss.
	outcome     string
	agentReason string
	diagnostic  any
}

// readInterruptedEnd reads an execution_complete of row's live gen, raw,
// in handleSandboxEvent's transaction, before it is stored. handled is
// true when the end reports an interruption (turn.ReadAgentEnd): the
// caller then acknowledges the frame without storing it, and the turn
// gets none of an end's effects. note is the interruption it recorded,
// nil when there was nothing to record: no turn in flight on this gen, or
// this gen's interruption already recorded (a redelivery, or a silent
// loss of the same gen read first). handled is false for a frame that
// does not decode, a completion, a sub-task's end, a turn a person's stop
// flagged and every other end of the turn's own: the ordinary path stores
// and handles it, as before.
func (a *Actor) readInterruptedEnd(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox, raw json.RawMessage) (handled bool, note *interruptionNote, err error) {
	evt, err := decodeExecutionComplete(raw)
	if err != nil {
		return false, nil, nil
	}
	turns, err := a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID)
	if err != nil {
		return false, nil, fmt.Errorf("sessionactor: list turns: %w", err)
	}
	processing, inFlight := findProcessingTurn(turns)
	end := turn.AgentEnd{
		Outcome:       string(evt.Outcome),
		Reason:        evt.Reason,
		SubTask:       evt.SubTaskId != nil,
		StopRequested: inFlight && processing.StopRequestedAt.Valid,
	}
	if key, ok := reportedInterruption(raw); ok {
		end.Interruption = &key
	}
	reading := turn.ReadAgentEnd(end)
	if reading.KeyOnCompletion {
		a.logger.Warn("sessionactor: a completed execution_complete carries an interruption; read as the turn's completion",
			"gen", row.Gen, "interruption", *end.Interruption)
	}
	if !reading.Interrupted {
		return false, nil, nil
	}
	if !inFlight || !ranOnGen([]*int32{processing.DispatchedSandboxGen}, int(row.Gen)) ||
		(processing.InterruptedGen != nil && *processing.InterruptedGen == row.Gen) {
		a.logger.Info("sessionactor: an interrupted execution_complete acknowledged, not stored: no turn in flight on its gen, or its interruption is already recorded",
			"gen", row.Gen, "source", string(reading.Source), "outcome", string(evt.Outcome), "reason", stringOrEmpty(evt.Reason))
		return true, nil, nil
	}
	note, err = a.recordInterruption(ctx, tx, row, processing, reading.Source)
	if err != nil || note == nil {
		return true, nil, err
	}
	note.kind, note.outcome, note.agentReason, note.diagnostic = reading.Kind, string(evt.Outcome), stringOrEmpty(evt.Reason), evt.Diagnostic
	return true, note, nil
}

// recordInterruption records, in tx, that processing -- the turn in flight
// on row's live gen -- was interrupted by that gen's stop, reported from
// source: the reason is attributed from the gen's persisted deadline, on
// the database's clock (turn.AttributeInterruption), and markInterrupted
// writes it. A gen still live is retired in the same transaction.
func (a *Actor) recordInterruption(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox, processing sqlcgen.Turn, source turn.InterruptionSource) (*interruptionNote, error) {
	runway, err := a.stores.sandbox.WithTx(tx).Runway(ctx, a.sessionID)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: read the sandbox's runway for an interruption: %w", err)
	}
	reason := turn.AttributeInterruption(runway.DeadlineKnown, time.Duration(runway.RunwayNanos))
	return a.markInterrupted(ctx, tx, row, processing, source, reason)
}

// markInterrupted writes an interruption of processing on row's gen, in
// tx: the turn's record (MarkTurnInterrupted), the warning, and for a gen
// still live, its retirement -- live to suspect to stopped, its pending
// snapshot forgotten, the dispatch timer due now. Returns nil when the
// turn's record wrote nothing: the turn is no longer processing on that
// gen, or that gen's interruption is already recorded.
func (a *Actor) markInterrupted(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox, processing sqlcgen.Turn, source turn.InterruptionSource, reason turn.InterruptionReason) (*interruptionNote, error) {
	wrote, err := a.stores.turn.WithTx(tx).MarkInterrupted(ctx, processing.ID, row.Gen, string(reason))
	if err != nil {
		return nil, fmt.Errorf("sessionactor: record the turn's interruption: %w", err)
	}
	if !wrote {
		return nil, nil
	}
	note := &interruptionNote{turnID: processing.ID, gen: row.Gen, source: source, reason: reason}
	if err := a.noticeInterruption(ctx, tx, row, processing.ID, reason); err != nil {
		return nil, err
	}
	status := sandbox.State(row.Status)
	if sandbox.IsDeadSandboxStatus(status) || status == sandbox.StatePending {
		return note, nil
	}
	if status == sandbox.StateSnapshotting || row.PendingSnapshotMessageID != nil {
		// The gen is stopping: a snapshot it was taking cannot finish, and
		// its report, should one come, matches nothing.
		if _, err := a.stores.sandbox.WithTx(tx).UpdatePendingSnapshotMessageID(ctx, sqlcgen.UpdateSandboxPendingSnapshotMessageIDParams{
			SessionID: a.sessionID, PendingSnapshotMessageID: nil,
		}); err != nil {
			return nil, fmt.Errorf("sessionactor: forget an interrupted gen's snapshot in progress: %w", err)
		}
	}
	if note.retired, err = a.retireLiveGen(ctx, tx, row); err != nil {
		return nil, err
	}
	if err := a.armDispatchNow(ctx, tx); err != nil {
		return nil, err
	}
	return note, nil
}

// noticeInterruption writes, in tx, the interruption's one warning at
// row's gen, under turn_interrupted:{turn}:{gen}, which the event store
// dedupes on: a continuity warning (recordContinuityWarning), since the
// attempt's changes may not be carried over. Once it is stored, the gen is
// marked with the cause turn_interrupted, as a retirement's own notice
// marks the gen it retires (noticeRetiredLoss), so a fresh spawn that
// replaces it carries the recap and writes no second notice. A gen whose
// own fresh-lineage mark is still pending keeps it: that loss was
// announced, and the next claim carries the mark.
func (a *Actor) noticeInterruption(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox, turnID pgtype.UUID, reason turn.InterruptionReason) error {
	inserted, err := a.recordContinuityWarning(ctx, tx, int(row.Gen), turnInterruptedMessageID(turnID, row.Gen), turn.InterruptionWarning(reason))
	if err != nil {
		return err
	}
	if !inserted || freshLineagePending(row) {
		return nil
	}
	if err := a.stores.sandbox.WithTx(tx).MarkFreshLineageRetired(ctx, a.sessionID, row.Gen, string(sandbox.LineageCauseTurnInterrupted)); err != nil {
		return fmt.Errorf("sessionactor: mark the interrupted gen's lost context: %w", err)
	}
	return nil
}

// silentLoss is what handleTerminalGraceTimer's transaction found of the
// turn in flight on the gen it declared dead, counted and finished once it
// has committed.
type silentLoss struct {
	// lost is true when a processing turn ran on the gen.
	lost bool
	// deadline labels the gen's recorded deadline: passed, ahead or
	// unknown (turn.DecideSilentInterruption).
	deadline string
	// note is the interruption recorded, nil when none was.
	note *interruptionNote
}

// recordSilentInterruption decides, in the transaction that declared row's
// gen dead at its terminal grace (row as written there), whether the turn
// in flight was interrupted (turn.DecideSilentInterruption): only a turn
// that ran on the gen, no stop flagged, not yet interrupted there, past
// the gen's known deadline. A loss before the deadline stays ordinary turn
// recovery -- no warning, no context -- and is only counted.
func (a *Actor) recordSilentInterruption(ctx context.Context, tx pgx.Tx, row sqlcgen.Sandbox) (silentLoss, error) {
	turns, err := a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID)
	if err != nil {
		return silentLoss{}, fmt.Errorf("sessionactor: list turns: %w", err)
	}
	processing, inFlight := findProcessingTurn(turns)
	if !inFlight || !ranOnGen([]*int32{processing.DispatchedSandboxGen}, int(row.Gen)) {
		return silentLoss{}, nil
	}
	runway, err := a.stores.sandbox.WithTx(tx).Runway(ctx, a.sessionID)
	if err != nil {
		return silentLoss{}, fmt.Errorf("sessionactor: read the sandbox's runway at its grace: %w", err)
	}
	record, deadline := turn.DecideSilentInterruption(turn.SilentLossFacts{
		OnGen:                   true,
		StopRequested:           processing.StopRequestedAt.Valid,
		AlreadyInterruptedOnGen: processing.InterruptedGen != nil && *processing.InterruptedGen == row.Gen,
		DeadlineKnown:           runway.DeadlineKnown,
		Runway:                  time.Duration(runway.RunwayNanos),
	})
	loss := silentLoss{lost: true, deadline: deadline}
	if !record {
		return loss, nil
	}
	reason := turn.AttributeInterruption(runway.DeadlineKnown, time.Duration(runway.RunwayNanos))
	if loss.note, err = a.markInterrupted(ctx, tx, row, processing, turn.InterruptionSourceSilent, reason); err != nil {
		return silentLoss{}, err
	}
	return loss, nil
}

// finishInterruption acts on an interruption once its transaction has
// committed: a gen it retired is sent `shutdown`, fenced with its gen, and
// its provider object is stopped -- best effort, the reconciler reaping
// whatever neither reaches -- and no snapshot is attempted, the sandbox
// being already stopping. Then it is logged at INFO and counted.
func (a *Actor) finishInterruption(ctx context.Context, note *interruptionNote) {
	if note.retired != nil {
		a.sendShutdown(note.retired.gen)
		a.stopSandboxOfRetiredGen(ctx, *note.retired)
	}
	a.logger.Info("sessionactor: turn interrupted: its sandbox gen stopped under it; the turn stays processing and is sent again, as the same turn, to the gen that replaces it",
		"turn_id", note.turnID.String(), "gen", note.gen, "source", string(note.source), "reason", string(note.reason),
		"interruption", note.kind, "retired_inline", note.retired != nil,
		"agent_outcome", note.outcome, "agent_reason", note.agentReason, "agent_diagnostic", note.diagnostic)
	a.recordTurnInterruption(ctx, note.source, note.reason)
}

// recordTurnInterruption counts one turn_interruption_total.
func (a *Actor) recordTurnInterruption(ctx context.Context, source turn.InterruptionSource, reason turn.InterruptionReason) {
	if a.opsMetrics.turnInterruption == nil {
		return
	}
	a.opsMetrics.turnInterruption.Add(ctx, 1, metric.WithAttributes(
		attribute.String("source", string(source)), attribute.String("reason", string(reason))))
}

// recordTurnSandboxLost counts one turn_sandbox_lost_total.
func (a *Actor) recordTurnSandboxLost(ctx context.Context, deadline string) {
	if a.opsMetrics.turnSandboxLost == nil {
		return
	}
	a.opsMetrics.turnSandboxLost.Add(ctx, 1, metric.WithAttributes(attribute.String("deadline", deadline)))
}

// resendPromptPayload builds the prompt payload of a turn sent again --
// tryPlanReenqueue's re-send to a new gen and a receipt re-send to the
// same one -- through BuildPromptPayload, with the interrupted-turn
// context when target was interrupted. The context is never the reason a
// prompt is refused: when the frame with it would exceed sandboxRow's
// prompt bound (promptFrameBound) and the frame without it would not, the
// turn is sent without it, logged at WARN. Both re-sends decide against
// the same bound from the same row, so a receipt re-send rebuilds the same
// bytes.
func (a *Actor) resendPromptPayload(sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn, messageID string, receiptRequested bool) (json.RawMessage, error) {
	payload, err := BuildPromptPayload(a.sessionID.String(), sessionRow, sandboxRow, target, messageID, receiptRequested)
	if err != nil || target.InterruptedGen == nil {
		return payload, err
	}
	bound := promptFrameBound(sandboxRow)
	if len(payload) <= bound {
		return payload, nil
	}
	without := target
	without.InterruptedGen = nil
	smaller, err := BuildPromptPayload(a.sessionID.String(), sessionRow, sandboxRow, without, messageID, receiptRequested)
	if err != nil || len(smaller) > bound {
		return payload, err
	}
	a.logger.Warn("sessionactor: an interrupted turn is sent again without its interrupted-turn context: the prompt with it would exceed the gen's prompt bound",
		"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "with_context_bytes", len(payload), "without_bytes", len(smaller), "bound_bytes", bound)
	return smaller, nil
}
