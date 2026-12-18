package pi

import (
	"strings"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
)

// The fixed reasons a failed or cancelled turn carries. A provider's own
// text travels only in the diagnostic, capped.
const (
	reasonProviderError = "pi: the provider ended the turn with an error"
	reasonNoOutput      = "pi: the turn produced no output"
	reasonExited        = "pi: the agent process exited during the turn"
	reasonStreamEnded   = "pi: reading the agent process's output failed while it ran; it was stopped"
	reasonStopped       = "pi: the turn was stopped"
	reasonShutdown      = "pi: the sandbox is stopping"
	reasonQueued        = "pi: the prompt was queued behind another run instead of starting"
	reasonHandled       = "pi: the prompt was handled by an extension instead of the model"
	// reasonLastText is a sub-agent that settled but whose last text pi
	// did not give: its answer is lost, so it did not complete.
	reasonLastText = "pi: the sub-agent settled but its last text could not be read"
)

// maxDiagnosticMessage caps the provider message a diagnostic carries.
const maxDiagnosticMessage = 2000

// outcome is how a turn ended.
type outcome struct {
	result       sandboxws.ExecutionCompleteOutcome
	reason       string
	interruption bool
	diagnostic   *sandboxws.ExecutionCompleteDiagnostic
	// refusal is pi's refusal of the turn's model or effort (technical plan §45.3).
	refusal *sandboxws.ExecutionCompleteRefusal
}

// settleOutcome is a settled turn's outcome (decision 11): aborted is
// cancelled; a final failed retry or a last assistant message that ended
// in error is failed, with its allowlisted diagnostic; a turn that
// produced no text and no tool call is failed; anything else completed.
func (ts *turnState) settleOutcome(aborted bool, runtimeVersion, sandboxID string) outcome {
	switch {
	case aborted:
		return outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped}
	case ts.retryFailed || ts.last.StopReason == "error":
		msg := ts.last.ErrorMessage
		if ts.retryFailed && ts.retryError != "" {
			msg = ts.retryError
		}
		return outcome{
			result:     sandboxws.ExecutionCompleteOutcomeFailed,
			reason:     reasonProviderError,
			diagnostic: diagnostic(ts.last, msg, runtimeVersion, sandboxID),
		}
	case !ts.hasOutput:
		return outcome{result: sandboxws.ExecutionCompleteOutcomeFailed, reason: reasonNoOutput}
	default:
		return outcome{result: sandboxws.ExecutionCompleteOutcomeCompleted}
	}
}

// diagnostic is §7.3's allowlisted diagnostic of a provider failure: the
// provider's message, capped; the provider and model, and the model the
// provider answered as; the provider's response id; the pinned runtime
// version and the sandbox. Never a request or response body, never a
// header.
func diagnostic(m message, msg, runtimeVersion, sandboxID string) *sandboxws.ExecutionCompleteDiagnostic {
	model := ""
	if m.Provider != "" || m.Model != "" {
		model = m.Provider + "/" + m.Model
		if m.ResponseModel != "" && m.ResponseModel != m.Model {
			model += " (" + m.ResponseModel + ")"
		}
	}
	return &sandboxws.ExecutionCompleteDiagnostic{
		Message:           nonEmpty(capText(msg, maxDiagnosticMessage)),
		Model:             nonEmpty(model),
		ProviderRequestId: nonEmpty(m.ResponseID),
		RuntimeVersion:    nonEmpty(runtimeVersion),
		SandboxId:         nonEmpty(sandboxID),
	}
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// finalize ends the turn once: its sub-agents drained first (every one
// exited, or killed at the drain's bound, its spend recorded), then a
// step still held for its tools released, the text of an assistant
// message that never ended sent whole and its spend recorded unpriced
// (decision 18), the extra steps still waiting filed, then the one
// execution_complete. It reports whether this call ended the turn. A
// sub-agent's lane ends the same way, with its sub_task_finish, sent only
// after its sub_task_start, in place of an execution_complete.
//
// A message that never ended and never reported usage has no spend to
// record: its step stays unfinished, so the extra steps waiting are not
// filed under its id, where they would close it (fileExtraSteps).
func (ts *turnState) finalize(out outcome) bool {
	if ts.parent == nil && ts.drain != nil && !ts.isFinalized() {
		// Before the turn's lock: a sub-agent's events take it.
		ts.drain(ts)
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.finalized {
		return false
	}
	ts.releaseHeld()
	if ts.cur != nil {
		// A part the turn's end cut short (an abort) is sent whole once,
		// so no text is lost (token).
		ts.flushTexts()
		if ts.cur.lastUsage != nil {
			cost := stepCost(*ts.cur.lastUsage, ts.provider, ts.model, true, ts.models)
			ts.spend(cost)
			ts.stepFinish(ts.cur.id, ts.cur.id+".s", cost)
		} else {
			ts.lastID = ""
		}
		ts.cur = nil
	}
	ts.fileExtraSteps()
	if ts.parent != nil {
		if ts.announced {
			messageID := uuid.NewString()
			ts.emit(sandboxws.SubTaskFinish{
				Type: "sub_task_finish", MessageId: messageID, SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen,
				AckId: "sub_task_finish:" + messageID, SubTaskId: ts.subTaskID, Outcome: subTaskOutcome(out.result),
			})
		}
		ts.out = out
		ts.finalized = true
		close(ts.done)
		return true
	}
	// The end names the prompt it ends (contracts 1.42.0): its own id is
	// minted here, so nothing else in it says which turn it ends.
	messageID := uuid.NewString()
	ec := sandboxws.ExecutionComplete{
		Type: "execution_complete", MessageId: messageID, SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen,
		AckId: "execution_complete:" + messageID, Outcome: out.result, Diagnostic: out.diagnostic,
		PromptMessageId: nonEmpty(ts.cmd.MessageId), Refusal: out.refusal,
	}
	if out.reason != "" {
		reason := out.reason
		ec.Reason = &reason
	}
	if out.interruption {
		interruption := sandboxws.ExecutionCompleteInterruptionSandboxStopping
		ec.Interruption = &interruption
	}
	ts.emit(ec)
	ts.finalized = true
	close(ts.done)
	return true
}

// recorded is a sub-agent lane's outcome, the one its sub_task_finish
// carries, once finalized.
func (ts *turnState) recorded() outcome {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.out
}

// subTaskOutcome is a sub-agent's outcome on its sub_task_finish, the
// turn's taxonomy (§7.1).
func subTaskOutcome(o sandboxws.ExecutionCompleteOutcome) sandboxws.SubTaskFinishOutcome {
	switch o {
	case sandboxws.ExecutionCompleteOutcomeCompleted:
		return sandboxws.SubTaskFinishOutcomeCompleted
	case sandboxws.ExecutionCompleteOutcomeCancelled:
		return sandboxws.SubTaskFinishOutcomeCancelled
	default:
		return sandboxws.SubTaskFinishOutcomeFailed
	}
}

// failed is a failed outcome with reason.
func failed(reason string) outcome {
	return outcome{result: sandboxws.ExecutionCompleteOutcomeFailed, reason: strings.TrimSpace(reason)}
}
