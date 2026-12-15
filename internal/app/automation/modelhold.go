// This file (modelhold.go) is the hold of an automation's launch whose
// model is not active (technical plan §45.3 and §3.5): a launch the
// automation's model cannot serve right now because it is a model added in
// Settings that is not active at this binary's pin -- no probe passed here
// yet, its probe failed, its prices await a second administrator, ... --
// is held, never refused: no run, no failed run, no strike.
//
//   - The hold is read once per invocation, before any target
//     (holdIfModelInactive, from fanOut): the model is the automation's,
//     not a target's. The model read is the one every run would name --
//     the automation's model, or its runtime's default when it names none
//     (agentruntime.Offer.EffectiveModel) -- through the session store's
//     model resolver (postgres.SessionStore.ModelFacts), the one the
//     launch check and the dispatch gate read, at this binary's pin.
//     domainautomation.HoldsLaunch decides: an added model not active
//     holds; anything else goes on to the targets and their launch check,
//     whose refusals stay failed runs and strikes. A runtime the
//     deployment does not offer holds nothing, whatever its model: the
//     launch check refuses it.
//   - A held invocation's claim is given back (ReleaseFanOutClaim, as the
//     freeze gives one back) and the automation's hold is opened
//     (automation_model_holds, at most one open per automation: every held
//     launch of one spell, on any replica, finds the one row), together in
//     one transaction. While it is open, ListDueForFanOut lists none of
//     the automation's invocations and the cron pump claims none of its
//     fires, as for a paused automation.
//   - Each fan-out tick first runs the release pass (releaseModelHolds):
//     every open hold's model is read again, as the automation names it
//     now; one that reads active resolves its hold, and the tick's claim
//     then lists the held invocations again, oldest first. One still not
//     active keeps its hold, its model and reason kept current.
//   - A read of the model that fails holds the invocation with no hold
//     row (its claim given back, read again next tick), as a freeze that
//     cannot be read holds: never a verdict, never a strike.
//
// Residual: a model that turns inactive between this read and the run's
// first dispatch is refused by the launch check or at the dispatch gate,
// a failed run and a strike. The window is one fan-out.

package automation

import (
	"context"
	"log/slog"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domainautomation "github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/internal/platform"
)

// automationModel is the model every run of automationRow names on its
// first turn: its own, "" for the runtime's default.
func automationModel(automationRow sqlcgen.Automation) string {
	if automationRow.ModelID == nil {
		return ""
	}
	return *automationRow.ModelID
}

// readLaunchHold reads, through the session store's model resolver at
// this binary's pin, the model every run of an automation on runtime
// naming model ("" for the runtime's default) would run on, and whether
// it holds the launch (domainautomation.HoldsLaunch). A read that fails is
// returned, never taken as a verdict.
func (e *Engine) readLaunchHold(ctx context.Context, runtime, model string) (domainautomation.ModelHold, bool, error) {
	name := agentruntime.Name(runtime)
	offer := e.sessions.RuntimeOffer()
	if _, offered := offer.Lookup(name); !offered {
		// A runtime this deployment does not offer, or this release does
		// not know, holds nothing: the launch check refuses it, a failed
		// run and a strike, whatever its model.
		return domainautomation.ModelHold{}, false, nil
	}
	facts, err := e.sessions.ModelFacts(ctx, name, offer.EffectiveModel(name, model))
	if err != nil {
		return domainautomation.ModelHold{}, false, err
	}
	hold, held := domainautomation.HoldsLaunch(facts)
	return hold, held, nil
}

// holdIfModelInactive is the hold's read for one claimed invocation of
// automationRow, before any of its targets (this file's top comment). It
// reports whether the invocation was held -- its claim given back, and the
// automation's hold opened unless the read failed -- in which case the
// caller fans out nothing.
func (e *Engine) holdIfModelInactive(ctx context.Context, logger *slog.Logger, inv sqlcgen.AutomationInvocation, automationRow sqlcgen.Automation) bool {
	hold, held, err := e.readLaunchHold(ctx, automationRow.AgentRuntime, automationModel(automationRow))
	if err != nil {
		logger.Error("automation: reading the automation's model failed; the invocation's claim is given back and its model is read again next tick",
			"error", err, "runtime", automationRow.AgentRuntime, "model_id", automationModel(automationRow))
		e.giveBackClaim(ctx, logger, inv)
		return true
	}
	if !held {
		return false
	}

	opened, err := e.openHold(ctx, inv, hold)
	if err != nil {
		logger.Error("automation: opening the automation's model hold failed; the invocation's claim is given back alone, and its model is read again next tick",
			"error", err, "model_id", hold.Model, "reason", hold.Reason)
		e.giveBackClaim(ctx, logger, inv)
		return true
	}
	logger.Info("automation: invocation held: the automation's model is not active, so no run is launched and no strike counted; it fans out once the model is active again",
		"model_id", hold.Model, "reason", hold.Reason, "spell_opened", opened)
	return true
}

// openHold opens the automation's hold on hold.Model and gives inv's claim
// back, in one transaction, and reports whether this opened the spell
// (false when the automation's hold was already open). A claim the
// compare-and-swap does not find -- claimed again, closed, or with a run
// -- is left as it is, logged.
func (e *Engine) openHold(ctx context.Context, inv sqlcgen.AutomationInvocation, hold domainautomation.ModelHold) (bool, error) {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	opened, err := e.automations.WithTx(tx).OpenModelHold(ctx, inv.AutomationID, hold.Model, hold.Reason, e.sessions.ModelResolver().Pin)
	if err != nil {
		return false, err
	}
	released, err := e.invocations.WithTx(tx).ReleaseFanOutClaim(ctx, inv.ID, inv.FannedOutAt)
	if err != nil {
		return false, err
	}
	if !released {
		platform.Logger(ctx).Warn("automation: fan-out claim the model hold held was not given back: claimed again, closed, or a run exists",
			"automation_invocation_id", inv.ID.String())
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return opened, nil
}

// giveBackClaim gives inv's fan-out claim back with no hold opened, so it
// is listed again next tick: the fallback when the model could not be read
// or the hold could not be written.
func (e *Engine) giveBackClaim(ctx context.Context, logger *slog.Logger, inv sqlcgen.AutomationInvocation) {
	released, err := e.invocations.ReleaseFanOutClaim(ctx, inv.ID, inv.FannedOutAt)
	switch {
	case err != nil:
		logger.Error("automation: give back a fan-out claim the model hold held failed; the invocation stays claimed and unfanned", "error", err)
	case !released:
		logger.Warn("automation: fan-out claim the model hold held was not given back: claimed again, closed, or a run exists")
	}
}

// releaseModelHolds is the release pass, run first in each fan-out tick
// (this file's top comment): every open hold's model is read again, as its
// automation names it now, at this binary's pin; a hold whose model reads
// active is resolved, so the tick's claim lists its invocations again,
// oldest first, and one still not active keeps its hold, its model and
// reason kept current. One hold's failure is logged and leaves it open,
// never stopping the pass; a list that fails is returned.
func (e *Engine) releaseModelHolds(ctx context.Context) error {
	holds, err := e.automations.ListOpenModelHoldsForRelease(ctx)
	if err != nil {
		return err
	}
	for _, h := range holds {
		logger := platform.Logger(ctx).With("automation_id", h.AutomationID.String(), "automation_model_hold_id", h.ID.String())
		model := ""
		if h.AutomationModelID != nil {
			model = *h.AutomationModelID
		}
		hold, held, err := e.readLaunchHold(ctx, h.AutomationRuntime, model)
		if err != nil {
			logger.Error("automation: reading a held automation's model failed; its hold stays open until a read succeeds", "error", err)
			continue
		}
		if held {
			if _, err := e.automations.RefreshModelHold(ctx, h.ID, hold.Model, hold.Reason); err != nil {
				logger.Error("automation: recording a held automation's model and reason failed", "error", err)
			}
			continue
		}
		resolved, err := e.automations.ResolveModelHold(ctx, h.ID)
		if err != nil {
			logger.Error("automation: resolving a model hold failed; it stays open until the next tick", "error", err)
			continue
		}
		if resolved {
			logger.Info("automation: model hold resolved: the automation's model is active again, and its held invocations fan out oldest first",
				"model_id", h.ModelID, "reason", h.Reason)
		}
	}
	return nil
}
