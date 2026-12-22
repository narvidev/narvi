// This file (stepcost.go) implements §25.15's own "cost does need
// persistence" half: handleSandboxEvent's own "step_finish" case
// (sandboxevent.go), called from INSIDE that function's own transact,
// AFTER appendRawEvent has already persisted the raw event verbatim
// (that file's own top comment: "persist ALWAYS, for every recognized
// event type"). A decode failure here therefore never needs to
// retroactively touch that persisted row -- mirroring recordBootTiming's
// own identical decode-failure handling (boottiming.go): warn, record
// nothing, never return an error that would roll back the WHOLE
// transact.
//
// §25.15 is explicit about what this is NOT: it is not, and must never
// become, internal/adapters/outbound/opencode's own adapter-local
// turnState.spentUSD accumulator (§7.1/§26.7) -- that lives and dies
// with one sandbox-agent process's own in-memory turn state, answers one
// sandbox-local question, and is never read from here. This file sums
// the SAME wire signal (step_finish.cost.usd) into an independent,
// Postgres-durable running total for a different, control-plane-visible
// purpose: turns.cost_usd (migration 000098), joined into a workflow
// step's own cost via workflow_step_runs.turn_id (queries/workflows.sql,
// ListWorkflowStepRunsForRun) exactly as turns.model_id already is for a
// step's model.
//
// What a step's cost means is one rule, turn.ClassifyStepCost, applied
// here on the wire event for every runtime and every lane (a sub-task's
// step_finish is the same event with a subTaskId): a priced figure is
// added as above; a step with tokens and a cost of zero or none -- what a
// model with no price here reports, OpenCode as zero and pi as none -- is
// recorded as unpriced (RecordTurnUnpricedStep), never as $0, and never
// touches turns.cost_usd. A turn's first unpriced step also tells a capped
// session, once, that part of its spend is outside its cap
// (turnguard.Bound.NoteUnpricedSpend).

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// recordStepFinishCost records this step_finish event's cost on whichever
// turn is currently processing for this session, as turn.ClassifyStepCost
// reads it: a priced step's cost.usd is added onto the turn's running
// total -- see RecordTurnStepCost's own generated doc comment
// (sqlcgen/turns.sql.go) for why that is one statement, and
// migrations/000099_turn_step_costs.up.sql for why it is idempotent on
// the step id -- and an unpriced step is recorded as unpriced on the same
// key (RecordTurnUnpricedStep, migrations/000197_turn_unpriced_steps).
//
// The wire's own reconnect-resend buffer (§6.1: "buffers (1000 events,
// evict oldest non-critical) and re-sends on reconnect") can replay an
// already-processed step_finish verbatim, so the write MUST be idempotent
// or a forced reconnect inflates the bill. The key for that is
// step_finish.stepId (§6.1), which is one per step.
//
// It is deliberately NOT the `inserted` flag appendRawEvent returns, which
// this function used to gate on. That flag answers "was this event's row
// new to the events table" -- a different question. Until a step_finish
// had a storage key of its own it was false for every step_finish ever
// sent: step_start and step_finish are two parts of the same assistant
// message and carry that message's id (translate.go: the token event is the
// sole part-derived event that uses its own part id), so step_start always
// claimed the row first, and gated that way no production step_finish
// reached the cost write at all. A step_finish is now stored under a key
// derived from its stepId (toolevent.go), but only while its turn is live,
// and the cost write keeps its own key, the stepId, so that whether the
// event's row is stored and whether its money is counted stay two answers
// to two questions.
func (a *Actor) recordStepFinishCost(ctx context.Context, tx pgx.Tx, raw json.RawMessage) error {
	var evt sandboxws.StepFinish
	if err := json.Unmarshal(raw, &evt); err != nil {
		// Defensive, not fatal -- mirrors recordBootTiming/
		// completeProcessingTurn's own identical decode-failure handling:
		// wshub's own read loop only peeks a small, permissive envelope
		// struct before ever constructing this SandboxEvent (dispatch.go),
		// so a genuinely malformed-per-schema step_finish CAN reach this
		// point in production. Returning an error here would roll back
		// this function's own caller's WHOLE transact, including the raw
		// event this same transact already persisted moments ago.
		a.logger.Warn("sessionactor: step_finish failed schema decode; persisted verbatim, recording no cost",
			"error", err)
		return nil
	}

	usd := (*float64)(evt.Cost.Usd)
	pricing := turn.ClassifyStepCost(evt.Cost.Tokens.Input, evt.Cost.Tokens.Output, usd)
	if usd != nil && *usd < 0 {
		// §6.1's usd has no minimum, so a negative figure is malformed
		// rather than impossible. It is never added: that would take money
		// off the turn. With tokens the step is unpriced; without, nothing.
		a.logger.Warn("sessionactor: step_finish carries a negative cost; never added to the turn",
			"step_id", evt.StepId, "usd", *usd, "recorded_as", pricing.String())
	}
	if pricing == turn.StepNothing {
		// No tokens and no figure (§6.1: cost.usd is OPTIONAL/nullable on
		// the wire): nothing was spent that anything could record. This
		// never touches turns.cost_usd: that column stays NULL until a REAL
		// figure (even a genuine $0.00 for a step that counted no tokens)
		// has arrived, so "no cost yet" never renders as "free" (§25.15).
		return nil
	}

	if evt.StepId == "" {
		// §6.1 makes stepId required on step_finish, so an empty one is a
		// malformed event, not a shape this code should quietly absorb.
		// Without it there is no key to be idempotent on, and counting
		// money that a reconnect could count again is the worse of the two
		// errors -- so this drops the figure and says so.
		a.logger.Warn("sessionactor: step_finish carries no stepId; cost not recorded (no idempotency key)",
			"recorded_as", pricing.String())
		return nil
	}

	if pricing == turn.StepUnpriced {
		// Tokens with a cost of zero or none: recorded as unpriced, never
		// as $0, and turns.cost_usd is not touched -- a turn whose every
		// step is unpriced keeps it NULL, and the session guard's priced
		// sum is not told this step was free.
		recorded, err := a.stores.turn.WithTx(tx).RecordUnpricedStep(ctx, a.sessionID, evt.StepId)
		if err != nil {
			return fmt.Errorf("sessionactor: record unpriced step: %w", err)
		}
		if recorded > 0 {
			// The record that claimed the step: counted once it commits,
			// never again for a replay, which records nothing.
			runtime, _, err := a.processingTurnSpendFacts(ctx, tx)
			if err != nil {
				return err
			}
			a.oweUnpricedStep(runtime)
		}
		switch recorded {
		case 0:
			// A replay of a step already recorded, priced or not, or no
			// turn processing -- the same two ordinary cases as below.
			a.logger.Debug("sessionactor: unpriced step not recorded; already recorded or no turn processing",
				"step_id", evt.StepId)
		case 1:
			// The turn's first unpriced step: the earliest moment part of
			// the session's spend is outside its cap. A capped session is
			// told so, once, in this transaction (technical plan §40.1's
			// fourth item); one with no cap is not, and is told at its next
			// dispatch if it gains one (turnguard.Bound.Admit). A later
			// unpriced step of the same turn reads nothing more.
			if err := a.sessionGuard(tx).NoteUnpricedSpend(ctx, a.sessionID); err != nil {
				return fmt.Errorf("sessionactor: tell the session its unpriced spend is outside its cap: %w", err)
			}
		}
		return nil
	}

	affected, err := a.stores.turn.WithTx(tx).RecordStepCostUSD(ctx, a.sessionID, evt.StepId, *usd)
	if err != nil {
		return fmt.Errorf("sessionactor: record step cost: %w", err)
	}
	if affected > 0 {
		// The record that claimed the step: its cost is counted on
		// turn_spend_usd_total once it commits, and a replay, which records
		// nothing, adds nothing there either (technical plan §51.3).
		runtime, model, err := a.processingTurnSpendFacts(ctx, tx)
		if err != nil {
			return err
		}
		a.oweTurnSpend(*usd, runtime, model)
	}
	if affected == 0 {
		// Either this stepId was already counted (a reconnect replay --
		// the intended, healthy path) or the session has no turn in
		// processing. Both are ordinary; neither is worth an error, and
		// the two are not worth distinguishing, because the response to
		// each is the same: do not add the money again.
		a.logger.Debug("sessionactor: step_finish cost not applied; already counted or no turn processing",
			"step_id", evt.StepId)
	}
	return nil
}

// processingTurnSpendFacts reads, inside tx, the runtime and the model of
// the turn a step's cost was just recorded on: the session's one
// processing turn, whose row that record locked. The model is the one the
// control plane knows the turn ran on (agentruntime.Offer.EffectiveModel:
// the turn's own, or its runtime's default). An error is a read that
// failed, which has already doomed tx.
func (a *Actor) processingTurnSpendFacts(ctx context.Context, tx pgx.Tx) (runtime *string, model string, err error) {
	row, err := a.stores.turn.WithTx(tx).GetProcessingTurnForSession(ctx, a.sessionID)
	if err != nil {
		return nil, "", fmt.Errorf("sessionactor: read the turn a step's cost was recorded on: %w", err)
	}
	return row.RuntimeName, a.runtimeOffer.EffectiveModel(agentruntime.Name(stringOrEmpty(row.RuntimeName)), stringOrEmpty(row.ModelID)), nil
}
