package pi

import (
	"context"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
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

// TestStartTurn_EachTurnEndNamesItsOwnPrompt: a prompt sent again carries
// a new messageId, and the turn it starts ends naming that one, not the
// first's, on the same process and conversation.
func TestStartTurn_EachTurnEndNamesItsOwnPrompt(t *testing.T) {
	r := newFakeRig(t, okScript)
	conversation := "conv-1"
	for _, prompt := range []string{"prompt-first", "prompt-sent-again"} {
		cmd := turnCmd(&conversation)
		cmd.MessageId = prompt
		events, _, err := r.run(context.Background(), t, cmd)
		if err != nil {
			t.Fatal(err)
		}
		end := lastComplete(t, events)
		if end.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Errorf("%s: execution_complete = %+v, want completed", prompt, end)
		}
		assertEndNamesPrompt(t, end, prompt)
	}
	if got := len(r.procs()); got != 1 {
		t.Errorf("%d processes, want the one both turns ran on", got)
	}
}
