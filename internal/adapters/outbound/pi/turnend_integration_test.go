//go:build integration

package pi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// A turn on pi ends on pi's own completion, agent_settled, or fails as pi
// exits; neither silence nor output already written ever ends one (this
// package's doc comment). These tests hold that on the pinned pi.

// silence is longer than every wait of the adapter that shortWaits bounds.
const silence = 5 * time.Second

// shortWaits brings the bound of every command sent to pi, the one wait
// the adapter makes while a turn runs, well under silence.
func shortWaits(c *Config) { c.Timeouts.RPCCommand = 2 * time.Second }

// TestRealPi_SilentToolEndsNoTurn: a command that writes nothing for
// longer than any of the adapter's waits is a running tool, not a finished
// turn: the turn completes only once the command has ended, with its
// output, and the model answers it.
func TestRealPi_SilentToolEndsNoTurn(t *testing.T) {
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.MessageEvents("tool_use",
				pitest.TextBlock(0, "I am running the tests."),
				pitest.ToolBlock(1, "toolu_quiet", "bash", map[string]any{"command": "sleep 5; echo THE-TESTS-PASS"}))
		}
		return pitest.TextReply("The tests pass.")
	}, shortWaits)
	started := time.Now()
	res := r.turn(context.Background(), prompt("run the tests", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want completed", ec.Outcome, derefString(ec.Reason))
	}
	if took := time.Since(started); took < silence {
		t.Errorf("the turn ended after %s, before its command did", took)
	}
	var results []string
	for _, ev := range res.events {
		if tr, ok := ev.(sandboxws.ToolResult); ok {
			results = append(results, resultText(tr))
		}
	}
	if len(results) != 1 || !strings.Contains(results[0], "THE-TESTS-PASS") {
		t.Errorf("tool results %q, want the command's output", results)
	}
	if n := len(r.fake.Requests()); n != 2 {
		t.Errorf("%d model requests, want 2: the call, then the answer to its result", n)
	}
}

// TestRealPi_SlowReplyIsNotCut: a reply that streams for longer than any
// of the adapter's waits, each silence between its pieces longer than them
// too, reaches the control plane whole, and its turn completes.
func TestRealPi_SlowReplyIsNotCut(t *testing.T) {
	delta := func(text string) []map[string]any {
		return []map[string]any{{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}}}
	}
	block := pitest.TextBlock(0, "FIRST ")
	last := len(block) - 1
	slow := slices.Concat(block[:last], pitest.Pause(silence/2), delta("SECOND "), pitest.Pause(silence/2), delta("THIRD"), block[last:])
	r := newRig(t, func(int, pitest.Request) []map[string]any { return pitest.MessageEvents("end_turn", slow) }, shortWaits)
	started := time.Now()
	res := r.turn(context.Background(), prompt("answer slowly", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want completed", ec.Outcome, derefString(ec.Reason))
	}
	if took := time.Since(started); took < silence {
		t.Fatalf("the reply took %s, want it to stream for at least %s", took, silence)
	}
	text := ""
	for _, ev := range res.events {
		if tok, ok := ev.(sandboxws.Token); ok {
			text = tok.Text
		}
	}
	if text != "FIRST SECOND THIRD" {
		t.Errorf("the reply's last text is %q, want it whole", text)
	}
	if n := len(r.fake.Requests()); n != 1 {
		t.Errorf("%d model requests, want 1: the slow reply asked once", n)
	}
}

// TestRealPi_OutputWrittenIsNoCompletion: a turn that has written text and
// whose tool still runs when pi exits is failed as an exit, never
// completed on what it had written.
func TestRealPi_OutputWrittenIsNoCompletion(t *testing.T) {
	r := newRig(t, func(int, pitest.Request) []map[string]any {
		return pitest.MessageEvents("tool_use",
			pitest.TextBlock(0, "Everything is done."),
			pitest.ToolBlock(1, "toolu_long", "bash", map[string]any{"command": "echo $$ > started.tmp; mv started.tmp started; exec sleep 600"}))
	})
	var g errgroup.Group
	g.Go(func() error {
		for {
			if raw, err := os.ReadFile(filepath.Join(r.work, "started")); err == nil {
				if tool, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
					// pi's reaper sweeps it on Linux alone.
					t.Cleanup(func() { _ = syscall.Kill(tool, syscall.SIGKILL) })
				}
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		r.adapter.mu.Lock()
		p := r.adapter.cur.p.(*piproc.Process)
		r.adapter.mu.Unlock()
		return syscall.Kill(p.Reaper().PiPid, syscall.SIGKILL)
	})
	res := r.turn(context.Background(), prompt("do it all", nil))
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	wrote := slices.ContainsFunc(res.events, func(ev any) bool {
		tok, ok := ev.(sandboxws.Token)
		return ok && tok.Text == "Everything is done."
	})
	if !wrote {
		t.Fatalf("the turn wrote no text before pi exited: %#v", res.events)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || derefString(ec.Reason) != reasonExited {
		t.Errorf("execution_complete %s (%v), want failed: %s", ec.Outcome, derefString(ec.Reason), reasonExited)
	}
}
