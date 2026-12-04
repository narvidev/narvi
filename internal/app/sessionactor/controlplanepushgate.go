package sessionactor

// This file implements the session actor's half of technical plan §30.4's
// rule that no sandbox holds a write-capable repository credential. The
// scm-credentials endpoint serves every sandbox the read-only installation
// token, so a completed turn's branch reaches the code host only through
// the control plane's push endpoint, which only an agent whose ready
// advertised capabilities.controlPlanePush pushes to
// (ControlPlanePushCapable). A turn of a session whose completed turns
// push is therefore sent only to such a gen (applyControlPlanePushGate,
// turn.DecideControlPlanePushGate):
//
//   - a gen without the capability, with a snapshot, is retired and the
//     snapshot cleared, so the next gen boots fresh from the sandbox image
//     rather than restoring the old agent;
//   - a fresh gen without it has its turn refused, naming the remedy:
//     rebuild the sandbox image. It is never retired: a fresh spawn would
//     boot the same image;
//   - a gen that has sent no ready yet is waited for: its ready evaluates
//     the turn again, and the dispatch timer, armed
//     ControlPlanePushReadyRecheckInterval ahead, looks again if none
//     comes.
//
// A review session, a session that resolves shadow and one with no repo
// naming a branch push nothing, so they are never held. A snapshot of an
// agent older than protocol 1.31.0 is refused before its restore
// (sandbox.MinRestorableAgentProtocol); one of unknown provenance restores
// and then meets this gate. completeProcessingTurn keeps a last guard: a
// live push to a gen without the capability -- one whose session was
// promoted to live after the gate passed it -- sends nothing and records a
// warning naming the remedy.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// applyControlPlanePushGate decides, inside the dispatch evaluation's
// transaction, whether target -- the turn about to be sent to sandboxRow's
// live gen, pending, or processing and re-sent after a gen change -- may
// be sent there, as far as pushing its branch goes, and acts on
// turn.DecideControlPlanePushGate's answer. See this file's top comment.
// A session with no repo naming a branch is sent as before without a read.
// A read that fails fails the evaluation, which is retried: a turn is
// never sent on a guess.
func (a *Actor) applyControlPlanePushGate(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, turns []sqlcgen.Turn, target sqlcgen.Turn, now time.Time) (reviewCheckoutResult, error) {
	notNeeded := reviewCheckoutResult{decision: reviewCheckoutNotNeeded}
	repos, err := reposFromJSON(sessionRow.Repos)
	if err != nil {
		return reviewCheckoutResult{}, fmt.Errorf("sessionactor: control-plane push: read the session's repos: %w", err)
	}
	if !anyRepoHasExplicitBranch(repos) {
		return notNeeded, nil
	}
	review := false
	if a.stores.githubPRSession != nil {
		review, err = a.isReviewSession(ctx, a.stores.githubPRSession.WithTx(tx))
		if err != nil {
			return reviewCheckoutResult{}, fmt.Errorf("sessionactor: control-plane push: %w", err)
		}
	}

	action := turn.DecideControlPlanePushGate(turn.ControlPlanePushGateFacts{
		Review:        review,
		Shadow:        !review && a.stores.outbox.WithTx(tx).ResolveEffectiveMode(ctx, a.sessionID),
		PushesABranch: true,
		AwaitingReady: genAwaitingReady(sandboxRow),
		GenCapable:    ControlPlanePushCapable(sandboxRow),
		HasSnapshot:   sandboxRow.SnapshotID != nil && *sandboxRow.SnapshotID != "",
	})
	switch action {
	case turn.ControlPlanePushProceed:
		return notNeeded, nil

	case turn.ControlPlanePushWait:
		if err := a.stores.timer.WithTx(tx).ArmDispatchAfter(ctx, a.sessionID, a.timeouts.ControlPlanePushReadyRecheckInterval); err != nil {
			return reviewCheckoutResult{}, fmt.Errorf("sessionactor: control-plane push: arm the dispatch timer: %w", err)
		}
		a.logger.Debug("sessionactor: control-plane push: the turn waits for its sandbox gen's ready",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen)
		return reviewCheckoutResult{decision: reviewCheckoutHold}, nil

	case turn.ControlPlanePushRetireGen:
		retired, err := a.retireGenClearingSnapshot(ctx, tx, sandboxRow, sandbox.LineageCausePushRetired, controlPlanePushRetirementWarning)
		if err != nil {
			return reviewCheckoutResult{}, err
		}
		if err := a.forgetRetiredGensSnapshot(ctx, tx, sandboxRow); err != nil {
			return reviewCheckoutResult{}, err
		}
		if err := a.armDispatchNow(ctx, tx); err != nil {
			return reviewCheckoutResult{}, err
		}
		a.logger.Warn("sessionactor: control-plane push: the sandbox gen is retired and its snapshot cleared, so the next gen boots fresh: its agent cannot push through the control plane",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "provider_id", retired.providerID)
		return reviewCheckoutResult{
			decision: reviewCheckoutHold,
			plan:     &dispatchPlan{turnID: target.ID, sessionRow: sessionRow, checkoutRetire: retired},
		}, nil

	case turn.ControlPlanePushRefuse:
		refusal := controlPlanePushRefusal()
		if turn.State(target.Status) != turn.StatePending {
			a.logger.Warn("sessionactor: control-plane push: a turn re-sent to a new gen is failed: its agent cannot push through the control plane",
				"turn_id", target.ID.String(), "gen", sandboxRow.Gen)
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
		a.logger.Warn("sessionactor: control-plane push: the turn is refused: its sandbox's agent cannot push through the control plane",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen)
		return reviewCheckoutResult{decision: reviewCheckoutEnded}, nil

	default:
		return reviewCheckoutResult{}, fmt.Errorf("sessionactor: control-plane push: unhandled gate action %s", action)
	}
}

// controlPlanePushRefusal is the texts of a turn the gate refuses. A
// review session is never refused by it, so it closes no check.
func controlPlanePushRefusal() reviewCheckoutRefusalText {
	return reviewCheckoutRefusalText{
		reason: "the sandbox's agent cannot push the session's branch through the control plane, which every push now goes through",
		warning: "This turn was not run: its sandbox's agent is too old to push this session's branch through the control plane, " +
			"which every push now goes through. Rebuild the sandbox image so it carries a current agent, then ask again.",
	}
}

// controlPlanePushRetirementWarning is the session warning of a snapshot,
// snapshotID, the gate discards with a gen whose agent cannot push through
// the control plane.
func controlPlanePushRetirementWarning(snapshotID string) string {
	return "This session's sandbox was stopped and its last snapshot, " + snapshotID + ", discarded: the sandbox's agent is too old " +
		"to push this session's branch through the control plane, which every push now goes through, and a restore of the snapshot " +
		"would bring that agent back. A fresh sandbox is starting from the repository. Work that was not pushed, and the agent's own " +
		"conversation, are not in the new sandbox."
}

// controlPlanePushBlockedWarning is the session warning of a completed
// turn whose live push completeProcessingTurn does not send: the gen's
// agent cannot push through the control plane.
const controlPlanePushBlockedWarning = "This turn's push was not sent: this session's sandbox runs an agent too old to push its branch " +
	"through the control plane, which every push now goes through. Nothing was pushed, and the changes stay in this session's sandbox. " +
	"Rebuild the sandbox image so it carries a current agent."
