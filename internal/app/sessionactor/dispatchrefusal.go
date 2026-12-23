// This file (dispatchrefusal.go) is the dispatch gate's refusal of a
// pending turn before anything is spawned or sent for it, on what the turn
// and its session say, whatever sandbox runs it. Three checks, in order:
//
//   - the runtime's capabilities (technical plan §45.2, docs/DECISIONS.md):
//     a turn needing a capability its session's
//     runtime does not declare -- agentruntime.Needs over the turn and its
//     session, against the runtime's declaration as the deployment offers
//     it (runtimeCapabilities) -- is refused, the reason
//     naming the runtime and the capability, never run with fewer
//     guarantees; a review's check closes not assessed with
//     runtime_capability. The sandbox's adapter refuses the same turn as a
//     backstop, with the same words.
//   - the runtime's model (technical plan §45.3, modelgate.go): a turn
//     whose effective model its session's runtime cannot run is refused,
//     the model and the runtime named; a review's check closes not
//     assessed with runtime_model.
//   - the personal provider link (technical plan §29.4,
//     credentialgate.go).
//
// Either refusal ends the turn the same way (refuseAtDispatch): failed,
// never_started; its terminal event and a session warning carry the
// reason; a review attempt's check closes not assessed with the
// refusal's own reason; a workflow run the turn belongs to escalates.

package sessionactor

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/workflowengine"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/provenance"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// dispatchRefusal is why the dispatch gate refuses a pending turn: the
// reason its synthetic end carries, the session warning, the review
// check's not-assessed reason, and the log line, with its attributes,
// naming the cause.
type dispatchRefusal struct {
	reason      string
	warning     string
	notAssessed reviewcheck.NotAssessedReason
	log         string
	logAttrs    []any
}

// refuseTurnFunc ends one pending turn as refused. refuseAtDispatch in
// production; a parameter only so a test can have the refusal queue a
// turn of its own and prove the round never refuses that turn.
type refuseTurnFunc func(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, turns []sqlcgen.Turn, target sqlcgen.Turn, refusal dispatchRefusal, gen int, now time.Time) error

// dispatchGateReads is what one round's checks read, each at most once,
// and only when a check needs it: whether the session is a pull request's
// review session, and its provider-credential resolution, which the model
// and personal-link arms share.
type dispatchGateReads struct {
	review      *bool
	credentials credentialReads
}

// refuseAtDispatchPending runs the dispatch gate over the turn planDispatch
// is about to dispatch (pendingID, turn.NextToDispatch's pick), the model
// router's pick written onto it first in enforcing (applyRouterPick),
// refusing it when a check refuses it, then over the next one, until a
// turn passes or none is left. Only turns already pending when the round began are
// candidates: if the next pick is one this round's own refusal queued, the
// round ends with nothing to dispatch, and that turn waits for the next
// round, which gates it like any other. It returns the turns as they stand
// afterwards and the pending turn, if any, that passed.
func (a *Actor) refuseAtDispatchPending(
	ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session,
	turns []sqlcgen.Turn, pendingID pgtype.UUID, hasPending bool, gen int, now time.Time,
	refuse refuseTurnFunc,
) ([]sqlcgen.Turn, pgtype.UUID, bool, error) {
	roundPending := make(map[pgtype.UUID]bool, len(turns))
	for _, t := range turns {
		if turn.State(t.Status) == turn.StatePending {
			roundPending[t.ID] = true
		}
	}

	var reads dispatchGateReads
	for hasPending {
		if !roundPending[pendingID] {
			a.logger.Warn("sessionactor: a turn queued by this round's own refusal is held for the next round",
				"turn_id", pendingID.String())
			return turns, pgtype.UUID{}, false, nil
		}
		target, ok := findTurnByID(turns, pendingID)
		if !ok {
			break
		}
		// Technical plan §50.5: enforcing writes the model router's pick
		// onto the turn first, so the checks below read the routed model
		// (modelrouter.go); the round's turns carry it from here on.
		target, err := a.applyRouterPick(ctx, tx, sessionRow, target, &reads.credentials)
		if err != nil {
			return nil, pgtype.UUID{}, false, err
		}
		replaceTurn(turns, target)
		refusal, refused, err := a.dispatchGateRefusal(ctx, tx, sessionRow, target, &reads)
		if err != nil {
			return nil, pgtype.UUID{}, false, err
		}
		if !refused {
			break
		}
		if err := refuse(ctx, tx, sessionRow, turns, target, refusal, gen, now); err != nil {
			return nil, pgtype.UUID{}, false, err
		}
		delete(roundPending, target.ID)
		if turns, err = a.stores.turn.WithTx(tx).ListForSession(ctx, a.sessionID); err != nil {
			return nil, pgtype.UUID{}, false, fmt.Errorf("sessionactor: list turns: %w", err)
		}
		pendingID, hasPending = turn.NextToDispatch(toQueueEntries(turns))
	}
	return turns, pendingID, hasPending, nil
}

// replaceTurn puts t in place of the turn of turns with its id.
func replaceTurn(turns []sqlcgen.Turn, t sqlcgen.Turn) {
	for i := range turns {
		if turns[i].ID == t.ID {
			turns[i] = t
			return
		}
	}
}

// dispatchGateRefusal runs this file's checks over target, in their
// order, and returns the first refusal. A read that fails is returned,
// never taken as a pass: planDispatch then dispatches nothing this round.
func (a *Actor) dispatchGateRefusal(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn, reads *dispatchGateReads) (dispatchRefusal, bool, error) {
	if refusal, refused, err := a.capabilityRefusal(ctx, tx, sessionRow, target, reads); err != nil || refused {
		return refusal, refused, err
	}
	if refusal, refused, err := a.modelRefusal(ctx, tx, sessionRow, target, &reads.credentials); err != nil || refused {
		return refusal, refused, err
	}
	return a.personalLinkRefusal(ctx, tx, sessionRow, target, &reads.credentials)
}

// capabilityRefusal reports whether target needs a capability its
// session's runtime does not declare (agentruntime.Needs, Missing), and
// the refusal naming the runtime and the first such capability. A runtime
// this release does not know declares nothing. Whether the session is a
// review is read only when the runtime does not declare everything a
// review needs, so an OpenCode session's turn costs no read. Every turn of
// a review session needs what a review does, a person's follow-up
// included, but the release composition pass (turn.IsCompositionPass).
func (a *Actor) capabilityRefusal(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn, reads *dispatchGateReads) (dispatchRefusal, bool, error) {
	runtime := sessionAgentRuntime(sessionRow)
	have := a.runtimeCapabilities(runtime)
	facts := agentruntime.TurnFacts{
		PlanMode:    target.PlanMode,
		SentinelFix: provenance.IsSentinelAutoFix(sessionRow.ProvenanceTag),
	}
	if len(agentruntime.Missing(agentruntime.Needs(agentruntime.TurnFacts{Review: true}), have)) > 0 {
		if reads.review == nil {
			review := false
			if a.stores.githubPRSession != nil {
				var err error
				if review, err = a.isReviewSession(ctx, a.stores.githubPRSession.WithTx(tx)); err != nil {
					return dispatchRefusal{}, false, fmt.Errorf("sessionactor: capability gate: %w", err)
				}
			}
			reads.review = &review
		}
		facts.Review = *reads.review
		facts.CompositionPass = turn.IsCompositionPass(narrowedRequestFacts(target, *reads.review))
	}
	missing := agentruntime.Missing(agentruntime.Needs(facts), have)
	if len(missing) == 0 {
		return dispatchRefusal{}, false, nil
	}
	reason := agentruntime.RefusalMessage(runtime, missing)
	return dispatchRefusal{
		reason:      reason,
		warning:     "This turn was not run: " + reason + ", which the turn needs, and a turn is never run with fewer guarantees than it needs.",
		notAssessed: reviewcheck.NotAssessedRuntimeCapability,
		log:         "sessionactor: turn refused: its session's runtime does not declare a capability it needs",
		logAttrs:    []any{"runtime", string(runtime), "missing", fmt.Sprint(missing), "refusal", string(reviewcheck.NotAssessedRuntimeCapability)},
	}, true, nil
}

// refuseAtDispatch ends target, still pending, as a turn that never
// started: the machine's own Pending -> Failed edge (turn.TriggerAbandon),
// so the session's failure reason is never_started, the existing value for
// a turn given up on before it reached a sandbox. refusal's cause travels
// beside it: at the head of the synthetic terminal event's reason, in a
// session warning (the banner a session shows every warning in, the way
// this package names every other reason it originates), and on a review
// attempt's check. gen is the session's sandbox gen, 0 with no sandbox
// yet; the warning carries it like every other.
func (a *Actor) refuseAtDispatch(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, turns []sqlcgen.Turn, target sqlcgen.Turn, refusal dispatchRefusal, gen int, now time.Time) error {
	from := turn.State(target.Status)
	to, err := turn.Transition(from, turn.TriggerAbandon)
	if err != nil {
		return fmt.Errorf("sessionactor: refuse turn %s: %w", target.ID.String(), err)
	}
	if _, err := a.turnWrites(tx).End(ctx, sqlcgen.UpdateTurnStatusParams{
		ID:          target.ID,
		Status:      sqlcgen.TurnStatus(to),
		CompletedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}, from, turn.TriggerAbandon); err != nil {
		return fmt.Errorf("sessionactor: update turn status: %w", err)
	}

	// Never OnTurnCompleted: it would read the refusal as an implicit
	// "blocked" and follow any blocked edge the step wires, queueing the
	// same refused attempt again (refusal.go's doc comment).
	workflowengine.OnTurnRefused(ctx, a.workflowDeps(tx), sessionRow, target.ID, refusal.reason)

	if turn.RequiresSyntheticExecutionComplete(turn.TriggerAbandon) {
		if err := a.appendEvent(ctx, tx, "execution_complete", syntheticExecutionComplete(target.ID, from, refusal.reason)); err != nil {
			return err
		}
	}
	if err := a.recordSessionWarning(ctx, tx, gen, refusal.warning); err != nil {
		return err
	}

	failureReason, _ := turn.DeriveFailureReason(from, turn.TriggerAbandon)
	if err := a.enqueueOutboxNotification(ctx, tx, sessionRow, turn.TriggerAbandon, failureReason, target, nil, refusal.notAssessed); err != nil {
		return err
	}
	if err := a.persistDerivedSessionStatus(ctx, tx, summariesWithOverride(turns, target.ID, to, failureReason)); err != nil {
		return err
	}
	a.logger.Warn(refusal.log, append([]any{"turn_id", target.ID.String()}, refusal.logAttrs...)...)
	return nil
}
