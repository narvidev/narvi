package opencode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// assertEndNamesPrompt: a turn's end names the prompt it ends in
// promptMessageId (contracts 1.42.0, technical plan §6.1), beside an id of
// its own, never the prompt's.
func assertEndNamesPrompt(t *testing.T, end sandboxws.ExecutionComplete, prompt string) {
	t.Helper()
	if end.PromptMessageId == nil {
		t.Fatalf("execution_complete %+v names no prompt, want promptMessageId %q", end, prompt)
	}
	if *end.PromptMessageId != prompt {
		t.Errorf("execution_complete.promptMessageId = %q, want %q", *end.PromptMessageId, prompt)
	}
	if end.MessageId == "" || end.MessageId == prompt {
		t.Errorf("execution_complete.messageId = %q, want an id of its own, not the prompt's %q", end.MessageId, prompt)
	}
}

// TestFinalize_EndNamesThePromptItEnds: every end of a turn passes through
// finalize, and names the prompt it ends whatever its outcome, the end of a
// turn whose open sub-task finalize drains included.
func TestFinalize_EndNamesThePromptItEnds(t *testing.T) {
	failed := "opencode: APIError"
	canceled := turn.LegacyInterruptionReason
	for _, tc := range []struct {
		name    string
		out     turnOutcome
		subTask bool
	}{
		{name: "completed", out: turnOutcome{Outcome: sandboxws.ExecutionCompleteOutcomeCompleted}},
		{name: "failed", out: turnOutcome{Outcome: sandboxws.ExecutionCompleteOutcomeFailed, Reason: &failed}},
		{name: "cancelled", out: turnOutcome{Outcome: sandboxws.ExecutionCompleteOutcomeCancelled, Reason: &canceled}},
		{name: "failed, an open sub-task drained first", out: turnOutcome{Outcome: sandboxws.ExecutionCompleteOutcomeFailed, Reason: &failed}, subTask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newDispatchTestAdapter(t)
			sink, events := spyEventSink(t)
			cmd := sandboxws.Prompt{Type: "prompt", MessageId: "prompt-" + string(tc.out.Outcome), SessionId: "sess-1", Gen: 1}
			ts := newTurnState(cmd, sink)
			a.registerTurn("ses_test", ts)
			if tc.subTask {
				a.dispatchSubtaskStart(ts, subtaskPart{ID: "sub-1", MessageID: "msg-1", Description: "an open subtask"})
			}

			a.finalize(ts, tc.out)

			got := events()
			end := lastExecutionComplete(t, got)
			if end.Outcome != tc.out.Outcome {
				t.Errorf("execution_complete.outcome = %q, want %q", end.Outcome, tc.out.Outcome)
			}
			assertEndNamesPrompt(t, end, cmd.MessageId)
			if tc.subTask {
				if _, ok := got[len(got)-2].Payload.(sandboxws.SubTaskFinish); !ok {
					t.Errorf("before execution_complete: %T, want the drained sub_task_finish", got[len(got)-2].Payload)
				}
			}
		})
	}
}

// TestFinalize_EachTurnEndNamesItsOwnPrompt: a prompt sent again carries a
// new messageId, and the turn it starts ends naming that one, not the
// first's, on the same adapter and conversation.
func TestFinalize_EachTurnEndNamesItsOwnPrompt(t *testing.T) {
	a := newDispatchTestAdapter(t)
	for _, prompt := range []string{"prompt-first", "prompt-sent-again"} {
		sink, events := spyEventSink(t)
		ts := newTurnState(sandboxws.Prompt{Type: "prompt", MessageId: prompt, SessionId: "sess-1", Gen: 2, Text: "the same text"}, sink)
		a.registerTurn("ses_test", ts)
		a.finalize(ts, turnOutcome{Outcome: sandboxws.ExecutionCompleteOutcomeCompleted})
		assertEndNamesPrompt(t, lastExecutionComplete(t, events()), prompt)
	}
}

// TestTranslateExecutionComplete_PromptMessageId: the key is set only on
// the turn's own end, and only to a prompt id there is: a sub-task lane's
// end and a prompt without a messageId leave it out of the frame entirely.
func TestTranslateExecutionComplete_PromptMessageId(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		messageID string
		subTaskID string
		want      *string
	}{
		{name: "the turn's own end", messageID: "m1", want: strPtr("m1")},
		{name: "a sub-task lane's end", messageID: "m1", subTaskID: "prt_sub1"},
		{name: "a prompt without a messageId", messageID: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := sandboxws.Prompt{Type: "prompt", MessageId: tc.messageID, SessionId: testSessionID, Gen: 1}
			end := translateExecutionComplete(cmd, turnOutcome{Outcome: sandboxws.ExecutionCompleteOutcomeCompleted}, tc.subTaskID)
			data, err := json.Marshal(end)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if tc.want == nil {
				if end.PromptMessageId != nil || strings.Contains(string(data), `"promptMessageId"`) {
					t.Errorf("execution_complete marshals as %s, want no promptMessageId", data)
				}
				return
			}
			if end.PromptMessageId == nil || *end.PromptMessageId != *tc.want {
				t.Errorf("execution_complete marshals as %s, want promptMessageId %q", data, *tc.want)
			}
		})
	}
}

// TestStartTurn_CompletedEndNamesThePrompt: a turn StartTurn runs to
// completion against the fake engine ends naming the prompt it was given,
// through the same path a live turn's session.idle takes.
func TestStartTurn_CompletedEndNamesThePrompt(t *testing.T) {
	f := newFakeOpenCodeServer(t)
	a := New(f.URL(), testSSEInactivityTimeout, testReconnectInterval, testRequestTimeout, testSummarizeTimeout, testTransientRetryBackoff, testRuntimeVersion, testSandboxID)
	t.Cleanup(a.Close)

	connCtx, connCancel := context.WithTimeout(context.Background(), testWait)
	defer connCancel()
	if err := a.Connected(connCtx); err != nil {
		t.Fatalf("Connected() error = %v", err)
	}
	waitForConnNumber(t, f, 1)

	collector := &eventCollector{}
	cmd := sandboxws.Prompt{Type: "prompt", MessageId: "prompt-completed", SessionId: "sess-prompt-id", Gen: 1, Text: "name the prompt this turn ends"}
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	var group errgroup.Group
	group.Go(func() error {
		_, err := a.StartTurn(ctx, cmd, collector.sink, nil)
		return err
	})

	waitForTurnDispatched(t, f, a, "ses_fake")
	f.broadcast(plainAssistantMessageUpdated(t, "ses_fake", "msg_1"))
	f.broadcast(assistantTextPart(t, "ses_fake", "msg_1", "prt_1", "done"))
	f.broadcast(sessionIdleLine(t, "ses_fake"))

	if err := group.Wait(); err != nil {
		t.Fatalf("StartTurn() error = %v", err)
	}
	end := lastExecutionComplete(t, collector.snapshot())
	if end.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Errorf("execution_complete.outcome = %q, want completed", end.Outcome)
	}
	assertEndNamesPrompt(t, end, cmd.MessageId)
}
