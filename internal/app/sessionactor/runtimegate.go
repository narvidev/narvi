package sessionactor

// This file implements the session actor's half of technical plan §45.3's
// rule that a turn runs on the runtime its session names
// (docs/DECISIONS.md). A session's runtime
// is resolved once, at its creation (sessions.agent_runtime), and reaches
// the sandbox as SESSION_CONFIG.agentRuntime; but an agent built before
// that key ignores it and runs OpenCode, so what the session asked for
// proves nothing. Every ready states the runtime its agent actually built
// (ready.runtimeName), recorded per gen by the gen's first ready
// (sandboxes.ready_runtime_name, ready_runtime_name_gen); a ready that
// states none is an agent that predates the statement, which runs
// OpenCode, and is never recorded as anything else. A turn is sent only to
// a gen whose agent runs its session's runtime (applyRuntimeGate,
// turn.DecideRuntimeGate):
//
//   - a gen that runs another runtime, with a snapshot, is retired and the
//     snapshot cleared, so the next gen boots fresh from the sandbox image
//     rather than restoring the old agent;
//   - a fresh gen that runs another runtime has its turn refused, naming
//     the remedy: rebuild the sandbox image. It is never retired: a fresh
//     spawn would boot the same image;
//   - a pi session's turn waits for a gen that has sent no ready yet: its
//     ready evaluates the turn again, and the dispatch timer, armed
//     ControlPlanePushReadyRecheckInterval ahead, looks again if none
//     comes. An OpenCode session is never held, so a deployment that
//     leaves NARVI_AGENT_RUNTIME_DEFAULT unset dispatches exactly as
//     before.
//
// The turn records the runtime it was dispatched to, and the version this
// binary pins for it, in the write that dispatches it (turnRuntime).

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// sessionAgentRuntime is the runtime sessionRow names
// (sessions.agent_runtime, NOT NULL since migrations/000192; 000191 wrote
// OpenCode, the runtime it ran on, into every session created before the
// column).
func sessionAgentRuntime(sessionRow sqlcgen.Session) agentruntime.Name {
	return agentruntime.Name(sessionRow.AgentRuntime)
}

// statedRuntime is the runtime row's live gen's agent stated in its ready,
// "" when it stated none or has sent no ready: a name recorded for another
// gen counts for nothing.
func statedRuntime(row sqlcgen.Sandbox) agentruntime.Name {
	if row.ReadyRuntimeNameGen == nil || *row.ReadyRuntimeNameGen != row.Gen || row.ReadyRuntimeName == nil {
		return ""
	}
	return agentruntime.Name(*row.ReadyRuntimeName)
}

// runtimeCapabilities is name's declaration as this deployment offers it
// (RegistryOptions.RuntimeOffer), which is the table's in production; for
// a runtime the deployment does not offer -- a pi session created while pi
// was offered, its default model unset since -- the table's
// (agentruntime.Declared), nothing for a runtime this release does not
// know.
func (a *Actor) runtimeCapabilities(name agentruntime.Name) agentruntime.Capabilities {
	if offered, ok := a.runtimeOffer.Lookup(name); ok {
		return offered.Capabilities
	}
	have, _ := agentruntime.Declared(name)
	return have
}

// piDefaultModel is the deployment's pi default model
// (NARVI_PI_DEFAULT_MODEL), as the runtime offer knows it: "" while pi is
// not offered.
func (a *Actor) piDefaultModel() string {
	return a.runtimeOffer.EffectiveModel(agentruntime.Pi, "")
}

// sessionConfigAgentRuntime is SESSION_CONFIG.agentRuntime for
// sessionRow: absent for an OpenCode session, as every document before the
// key, so an OpenCode session's SESSION_CONFIG is unchanged; for a pi
// session, its name and the deployment's pi default model, which
// refuseIfRuntimeUnconfigured has already required of the spawn.
func (a *Actor) sessionConfigAgentRuntime(sessionRow sqlcgen.Session) *sessionconfig.SessionConfigAgentRuntime {
	if sessionAgentRuntime(sessionRow) != agentruntime.Pi {
		return nil
	}
	out := &sessionconfig.SessionConfigAgentRuntime{Name: sessionconfig.SessionConfigAgentRuntimeNamePi}
	if model := a.piDefaultModel(); model != "" {
		out.DefaultModel = &model
	}
	return out
}

// refuseIfRuntimeUnconfigured refuses the spawn or restore of a pi
// session while this deployment configures no pi default model
// (NARVI_PI_DEFAULT_MODEL): its agent would refuse to boot without one
// (docs/DECISIONS.md), so the spawn would only
// fail inside the sandbox, again and again. A session created as pi keeps
// pi when the deployment's default later moves back to OpenCode and the
// model is unset with it; such a session's turns end here, the variable
// named. tryPlanSpawn hands the refusal to endTurnsOnSpawnRefusal, as it
// does every spawn refusal.
func (a *Actor) refuseIfRuntimeUnconfigured(sessionRow sqlcgen.Session) error {
	if sessionAgentRuntime(sessionRow) != agentruntime.Pi || a.piDefaultModel() != "" {
		return nil
	}
	a.logger.Error("sessionactor: refusing to spawn: the session runs on pi and this deployment configures no NARVI_PI_DEFAULT_MODEL",
		"session_id", a.sessionID.String())
	return &spawnRefusal{
		reason: "this session runs on pi, and this deployment sets no NARVI_PI_DEFAULT_MODEL, which a pi sandbox needs to boot",
		warning: "This session's open turns were ended: it runs on pi, and this deployment sets no NARVI_PI_DEFAULT_MODEL, " +
			"which a pi sandbox needs to boot. An admin can set it to a model pi's catalogue lists; then send the turn again.",
	}
}

// pinnedRuntimeVersion is the version this control plane's binary pins
// for name (technical plan §45.3, §46.4): piruntime.Pin().PiVersion for
// pi, the configured NARVI_OPENCODE_RUNTIME_VERSION for OpenCode, never a
// version a sandbox reports. nil for a runtime this release does not
// know. A pin that does not parse, which platform.Load refuses at boot, is
// returned as an error, and the evaluation is retried.
func (a *Actor) pinnedRuntimeVersion(name agentruntime.Name) (*string, error) {
	switch name {
	case agentruntime.OpenCode:
		v := a.openCodeRuntimeVersion
		if v == "" {
			v = platform.DefaultOpenCodeRuntimeVersion()
		}
		return &v, nil
	case agentruntime.Pi:
		pin, err := piruntime.Pin()
		if err != nil {
			return nil, fmt.Errorf("sessionactor: read pi's pinned version: %w", err)
		}
		v := pin.PiVersion
		return &v, nil
	default:
		return nil, nil
	}
}

// turnRuntime is what the write that dispatches a turn of sessionRow
// records of its runtime (turns.runtime_name, runtime_version): the
// session's runtime and the version this binary pins for it. Set once:
// UpdateTurnStatus keeps a value already there.
func (a *Actor) turnRuntime(sessionRow sqlcgen.Session) (name, version *string, err error) {
	runtime := sessionAgentRuntime(sessionRow)
	version, err = a.pinnedRuntimeVersion(runtime)
	if err != nil {
		return nil, nil, err
	}
	n := string(runtime)
	return &n, version, nil
}

// applyRuntimeGate decides, inside the dispatch evaluation's transaction,
// whether target -- the turn about to be sent to sandboxRow's live gen,
// pending, or processing and re-sent after a gen change -- may be sent
// there, as far as which runtime runs it goes, and acts on
// turn.DecideRuntimeGate's answer. See this file's top comment. An
// OpenCode session is sent as before, without a read.
func (a *Actor) applyRuntimeGate(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, turns []sqlcgen.Turn, target sqlcgen.Turn, now time.Time) (reviewCheckoutResult, error) {
	facts := turn.RuntimeGateFacts{
		Session:       sessionAgentRuntime(sessionRow),
		AwaitingReady: genAwaitingReady(sandboxRow),
		Stated:        statedRuntime(sandboxRow),
		HasSnapshot:   sandboxRow.SnapshotID != nil && *sandboxRow.SnapshotID != "",
	}
	action := turn.DecideRuntimeGate(facts)
	switch action {
	case turn.RuntimeProceed:
		// A probe turn of a model added in Settings goes only to a gen that
		// declares it to pi through the models file (probegate.go).
		return a.applyModelsFileGate(ctx, tx, sessionRow, sandboxRow, turns, target, now)

	case turn.RuntimeWait:
		if err := a.stores.timer.WithTx(tx).ArmDispatchAfter(ctx, a.sessionID, a.timeouts.ControlPlanePushReadyRecheckInterval); err != nil {
			return reviewCheckoutResult{}, fmt.Errorf("sessionactor: runtime gate: arm the dispatch timer: %w", err)
		}
		a.logger.Debug("sessionactor: runtime gate: the turn waits for its sandbox gen's ready",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "runtime", string(facts.Session))
		return reviewCheckoutResult{decision: reviewCheckoutHold}, nil

	case turn.RuntimeRetireGen:
		retired, err := a.retireGenClearingSnapshot(ctx, tx, sandboxRow, sandbox.LineageCauseRuntimeRetired, func(snapshotID string) string {
			return runtimeRetirementWarning(facts, snapshotID)
		})
		if err != nil {
			return reviewCheckoutResult{}, err
		}
		if err := a.forgetRetiredGensSnapshot(ctx, tx, sandboxRow); err != nil {
			return reviewCheckoutResult{}, err
		}
		if err := a.armDispatchNow(ctx, tx); err != nil {
			return reviewCheckoutResult{}, err
		}
		a.logger.Warn("sessionactor: runtime gate: the sandbox gen is retired and its snapshot cleared, so the next gen boots fresh: its agent runs another runtime than its session's",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "provider_id", retired.providerID,
			"runtime", string(facts.Session), "agent_runtime", string(facts.Ran()))
		return reviewCheckoutResult{
			decision: reviewCheckoutHold,
			plan:     &dispatchPlan{turnID: target.ID, sessionRow: sessionRow, checkoutRetire: retired},
		}, nil

	case turn.RuntimeRefuse:
		refusal := runtimeRefusal(facts)
		if turn.State(target.Status) != turn.StatePending {
			a.logger.Warn("sessionactor: runtime gate: a turn re-sent to a new gen is failed: its agent runs another runtime than its session's",
				"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "runtime", string(facts.Session), "agent_runtime", string(facts.Ran()))
			return reviewCheckoutResult{
				decision: reviewCheckoutFailForward,
				plan: &dispatchPlan{turnID: target.ID, sessionRow: sessionRow, checkoutFailure: &dispatchFailure{
					reason: refusal.reason, warning: refusal.warning, notAssessed: refusal.notAssessed, refused: true,
				}},
			}, nil
		}
		if err := a.refusePendingTurn(ctx, tx, sessionRow, turns, target, refusal, int(sandboxRow.Gen), now); err != nil {
			return reviewCheckoutResult{}, err
		}
		a.logger.Warn("sessionactor: runtime gate: the turn is refused: its sandbox's agent runs another runtime than its session's",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "runtime", string(facts.Session), "agent_runtime", string(facts.Ran()))
		return reviewCheckoutResult{decision: reviewCheckoutEnded}, nil

	default:
		return reviewCheckoutResult{}, fmt.Errorf("sessionactor: runtime gate: unhandled gate action %s", action)
	}
}

// runtimeAgentDescription names what f's gen runs, for a refusal or a
// warning: the runtime its agent stated, or an agent too old to state one.
func runtimeAgentDescription(f turn.RuntimeGateFacts) string {
	if f.Stated == "" {
		return "an agent too old to state its runtime, which runs `opencode`"
	}
	return "an agent that runs `" + string(f.Stated) + "`"
}

// runtimeRefusal is the texts of a turn the gate refuses. A review
// session's turn closes its check as not assessed, as any refusal of a
// review's turn does, with no reason of its own: its runtime is the
// session's, whatever the gen runs.
func runtimeRefusal(f turn.RuntimeGateFacts) reviewCheckoutRefusalText {
	return reviewCheckoutRefusalText{
		reason: "this session runs on `" + string(f.Session) + "`, but its sandbox runs " + runtimeAgentDescription(f),
		warning: "This turn was not run: this session runs on `" + string(f.Session) + "`, but its sandbox runs " + runtimeAgentDescription(f) +
			". Rebuild the sandbox image so it carries a current agent, then ask again.",
	}
}

// runtimeRetirementWarning is the session warning of a snapshot,
// snapshotID, the gate discards with a gen whose agent runs another
// runtime than its session's.
func runtimeRetirementWarning(f turn.RuntimeGateFacts, snapshotID string) string {
	return "This session's sandbox was stopped and its last snapshot, " + snapshotID + ", discarded: this session runs on `" +
		string(f.Session) + "`, but the sandbox runs " + runtimeAgentDescription(f) + ", and a restore of the snapshot would bring " +
		"that agent back. A fresh sandbox is starting from the repository. Work that was not pushed, and the agent's own " +
		"conversation, are not in the new sandbox."
}
