package workflow

import "github.com/narvidev/narvi/internal/domain/upload"

// This file renders what a step that requires an outcome report
// (StepDefinition.RequiresOutcome, technical plan §36.2) tells its agent:
// how to call the step-outcome tool (POST
// /sessions/{sessionID}/workflow/step-outcome, httpapi's
// PostWorkflowStepOutcome), appended to the step's dispatched prompt by the
// workflow engine; and the one follow-up's prompt, which asks for the report
// alone when the step's turn completed without it.
//
// The endpoint is sandbox-bearer authenticated, like the upload tool, so
// the block carries internal/domain/upload's three placeholders -- the
// control plane's scheme://host, the sandbox's bearer token and its gen --
// which every deployed sandbox-agent already substitutes in any prompt that
// holds them (cmd/sandbox-agent's renderUploadToolPromptText): no image
// rebuild. The session id is a non-secret, server-generated value known at
// render time, so it is baked into the path, as the upload tool's own
// paths are.

// StepOutcomeToolMarker opens every step-outcome tool block
// (RenderStepOutcomeToolBlock), so a reader of a stored prompt can tell a
// mandated step's turn from any other.
const StepOutcomeToolMarker = "This workflow step requires you to report its outcome through the step-outcome tool before your turn ends."

// StepOutcomeReminderMarker opens the step-outcome reminder's prompt
// (RenderStepOutcomeReminderPrompt), so a reader of a stored prompt can
// tell a reminder from the step it follows.
const StepOutcomeReminderMarker = "You completed this workflow step earlier in this session, but its outcome was never reported."

// stepOutcomePath is the step-outcome tool's path for sessionID.
func stepOutcomePath(sessionID string) string {
	return "/sessions/" + sessionID + "/workflow/step-outcome"
}

// RenderStepOutcomeToolBlock is the block the workflow engine appends to the
// dispatched prompt of a step that requires an outcome report, and that its
// reminder carries: the one request that reports the outcome, with the
// closed status vocabulary an edge routes on (StepOutcomeStatus) and what
// each value means, and what happens when no report comes. It opens with
// two newlines, so it appends to any prompt.
func RenderStepOutcomeToolBlock(sessionID string) string {
	return "\n\n" + StepOutcomeToolMarker + " When the step's work is done, send this one authenticated HTTP request, once, as the last thing you do:\n\n" +
		"POST " + upload.BaseURLPlaceholder + stepOutcomePath(sessionID) + "\n" +
		"Authorization: Bearer " + upload.BearerPlaceholder + "\n" +
		"X-Sandbox-Gen: " + upload.GenPlaceholder + "\n" +
		"Content-Type: application/json\n\n" +
		"JSON body:\n" +
		"{\n" +
		"  \"status\": \"" + string(StepOutcomeOK) + "\" | \"" + string(StepOutcomeNeedsFix) + "\" | \"" + string(StepOutcomeBlocked) + "\",\n" +
		"  \"summary\": \"<required: what you did, and what is left>\"\n" +
		"}\n\n" +
		"\"" + string(StepOutcomeOK) + "\" means the step's work is done; \"" + string(StepOutcomeNeedsFix) +
		"\" means it found a problem the workflow should send back to be fixed; \"" + string(StepOutcomeBlocked) +
		"\" means it could not make progress. The summary is what the next step is told. " +
		"A 201 response means the outcome was recorded; a 409 means the step is no longer live, so do not send it again. " +
		"A turn that ends without this report is marked failed, after at most one reminder, and the step is treated as blocked."
}

// RenderStepOutcomeReminderPrompt is the prompt of the one follow-up turn
// that reminds a mandated step's turn which completed without reporting its
// outcome (technical plan §36.2): report that outcome now, alone -- no
// further work on the step, no question to anyone, since nobody answers in
// the session -- and, when the step's work is no longer held (the session's
// earlier conversation did not survive), end without reporting, which the
// backstop then records honestly. The follow-up's report lands on the
// reminded turn's step attempt, which stays live until the follow-up ends.
func RenderStepOutcomeReminderPrompt(sessionID string) string {
	return StepOutcomeReminderMarker + " Report this step's outcome only, now, through the step-outcome tool below, from the work you already did. " +
		"Do not continue the step's work, do not start anything new, and do not ask anyone anything: nobody answers in this session. " +
		"If you no longer hold that work -- this session's earlier conversation is not available to you -- end your turn without reporting anything." +
		RenderStepOutcomeToolBlock(sessionID)
}

// RenderStepOutcomeReminderAddendum is what a verdict reminder carries when
// the reminded review attempt's workflow step also required an outcome
// report and none came (technical plan §36.2: one follow-up asks for both):
// after the verdict, report the step's outcome too, and report neither when
// the review is no longer held.
func RenderStepOutcomeReminderAddendum(sessionID string) string {
	return "\n\nThis review's workflow step also requires an outcome report, and none was sent either. " +
		"Once the verdict is posted, report the step's outcome through the step-outcome tool below. " +
		"If you no longer hold that review, report neither." +
		RenderStepOutcomeToolBlock(sessionID)
}
