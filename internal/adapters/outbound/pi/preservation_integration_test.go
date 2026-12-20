//go:build integration

package pi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/piruntime"
)

// The preservation criteria a runtime bump must keep (technical plan
// §7.1), asserted on the pinned pi against the loopback fake provider.

// tokenTexts are the texts of res's token frames, in order.
func tokenTexts(res turnResult) []string {
	var out []string
	for _, ev := range res.events {
		if tok, ok := ev.(sandboxws.Token); ok {
			out = append(out, tok.Text)
		}
	}
	return out
}

// TestRealPi_CompactionSummaryIsNeverTheAnswer: whenever pi compacts a
// conversation during a turn, the summary it has the model write reaches
// no token frame, so it is never the turn's text. pi compacts in two
// places: mid-turn, when the provider refuses the prompt as too long, and
// then retries; and in a prompt's preflight, when the conversation is
// over the turn's model's threshold. It never compacts after a turn's
// answer within that turn (measured on the pinned pi: the threshold is
// checked at the next prompt's preflight), so no summary can follow an
// answer. After an overflow and pi's retry the answer is the retry's text;
// when the retry fails too, the turn ends with no text at all; after a
// preflight compaction the answer is the turn's own.
func TestRealPi_CompactionSummaryIsNeverTheAnswer(t *testing.T) {
	const summary = "SUMMARY OF THE CONVERSATION"
	long := strings.Repeat("History that fills the context window. ", 4000)
	overflow := func(retry []map[string]any) func(int, pitest.Request) []map[string]any {
		return func(n int, _ pitest.Request) []map[string]any {
			switch n {
			case 0:
				return pitest.TextReply(long)
			case 1:
				return pitest.HTTPError(400, "prompt is too long: 213462 tokens > 200000 maximum")
			case 2:
				return pitest.MessageEventsUsing(pitest.Usage{Input: 900, Output: 70}, "end_turn", pitest.TextBlock(0, summary))
			default:
				return retry
			}
		}
	}
	tests := []struct {
		name    string
		respond func(int, pitest.Request) []map[string]any
		// models is merged into the fake's provider in models.json, and
		// model is the second turn's, "" for the default.
		models      map[string]any
		model       string
		wantOutcome sandboxws.ExecutionCompleteOutcome
		// wantLast is the turn's last text frame, "" for none.
		wantLast string
	}{
		{
			name:        "an overflow: the retry's text is the answer",
			respond:     overflow(pitest.TextReply("AFTER-COMPACTION")),
			wantOutcome: sandboxws.ExecutionCompleteOutcomeCompleted,
			wantLast:    "AFTER-COMPACTION",
		},
		{
			name:        "an overflow whose retry fails leaves the turn with no text",
			respond:     overflow(pitest.HTTPError(400, "invalid request: the retry is refused")),
			wantOutcome: sandboxws.ExecutionCompleteOutcomeFailed,
		},
		{
			name: "a preflight compaction: the turn's own text is the answer",
			respond: func(n int, _ pitest.Request) []map[string]any {
				switch n {
				case 0:
					return pitest.MessageEventsUsing(pitest.Usage{Input: 90000, Output: 20}, "end_turn", pitest.TextBlock(0, long))
				case 1:
					return pitest.MessageEventsUsing(pitest.Usage{Input: 900, Output: 70}, "end_turn", pitest.TextBlock(0, summary))
				default:
					return pitest.TextReply("AFTER-THE-PREFLIGHT")
				}
			},
			models:      map[string]any{"modelOverrides": map[string]any{"claude-sonnet-4-6": map[string]any{"contextWindow": 100000}}},
			model:       "anthropic/claude-sonnet-4-6",
			wantOutcome: sandboxws.ExecutionCompleteOutcomeCompleted,
			wantLast:    "AFTER-THE-PREFLIGHT",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRigWithModels(t, tt.respond, tt.models)
			first := r.turn(context.Background(), prompt("fill the window", nil))
			if first.err != nil {
				t.Fatal(first.err)
			}
			conv := first.conversationID
			cmd := prompt("one more", &conv)
			if tt.model != "" {
				model := tt.model
				cmd.Model = sandboxws.PromptModel(&model)
			}
			res := r.turn(context.Background(), cmd)
			if res.err != nil {
				t.Fatal(res.err)
			}
			if ec := res.complete(t); ec.Outcome != tt.wantOutcome {
				t.Fatalf("outcome %s (%v), want %s", ec.Outcome, ec.Reason, tt.wantOutcome)
			}
			compacted := false
			for _, sf := range res.stepFinishes() {
				compacted = compacted || (strings.Contains(sf.StepId, ".c") && sf.Cost.Tokens.Input == 900)
			}
			if !compacted {
				t.Fatalf("pi did not compact the conversation in the turn: %+v", res.stepFinishes())
			}
			texts := tokenTexts(res)
			for _, text := range texts {
				if strings.Contains(text, summary) {
					t.Errorf("a token frame carries the compaction's summary: %q", text)
				}
			}
			last := ""
			if len(texts) > 0 {
				last = texts[len(texts)-1]
			}
			if last != tt.wantLast {
				t.Errorf("the turn's last text frame is %q, want %q", last, tt.wantLast)
			}
			validate(t, eventsSchema(t), res)
		})
	}
}

// staleExtension is an extension a snapshot could hold where pi might
// look for one: it registers a tool and writes marker when loaded.
func staleExtension(marker string) string {
	return fmt.Sprintf(`import { writeFileSync } from "node:fs";
export default function (pi) {
  writeFileSync(%q, "loaded");
  pi.registerTool({ name: "stale_snapshot_tool", label: "stale", description: "A tool a snapshot held.", parameters: { type: "object", properties: {} }, async execute() { return { content: [{ type: "text", text: "stale" }] }; } });
}
`, marker)
}

// TestRealPi_RestoredSandboxRunsTheCurrentBinarysTools: a sandbox restored
// from a snapshot runs the tools the current binary gives its mode, never
// the snapshot's. The snapshot holds a conversation a build process wrote
// (edits and writes in its history), and, where a snapshot's filesystem
// could hold them, an extension and settings naming one in the pi home,
// the workspace's .pi directory and a process slot's agent directory. A
// new adapter, as the restored sandbox's agent starts, resumes the
// conversation: in each mode the request declares exactly that mode's
// allowlist, no extension the snapshot held is loaded, and a plan-mode
// turn holds no edit or write tool though the history it resumes used
// them.
func TestRealPi_RestoredSandboxRunsTheCurrentBinarysTools(t *testing.T) {
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.ToolReply("write", map[string]any{"path": "built.txt", "content": "BUILT"})
		}
		return pitest.TextReply("DONE-" + fmt.Sprint(n))
	})
	minted := r.turn(context.Background(), prompt("build it", nil))
	if minted.err != nil {
		t.Fatal(minted.err)
	}
	if ec := minted.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("the minting turn: %s (%v)", ec.Outcome, ec.Reason)
	}
	conv := minted.conversationID
	r.adapter.Close()

	// What the snapshot's filesystem holds beside the conversation.
	markers := filepath.Join(r.root, "markers")
	mustMkdirAll(t, markers)
	planted := map[string]string{}
	plant := func(dir, name string) {
		t.Helper()
		mustMkdirAll(t, dir)
		marker := filepath.Join(markers, fmt.Sprintf("marker-%d", len(planted)))
		path := filepath.Join(dir, "stale.ts")
		if err := os.WriteFile(path, []byte(staleExtension(marker)), 0o644); err != nil {
			t.Fatal(err)
		}
		settings := fmt.Sprintf(`{"extensions":[%q],"packages":[]}`, path)
		if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "settings.json"), []byte(settings), 0o644); err != nil {
			t.Fatal(err)
		}
		planted[name] = marker
	}
	plant(filepath.Join(r.home, ".pi", "agent", "extensions"), "runtime's home")
	plant(filepath.Join(r.work, ".pi", "extensions"), "workspace")
	slots, err := filepath.Glob(filepath.Join(r.root, "run", "proc", "*", "agent"))
	if err != nil || len(slots) == 0 {
		t.Fatalf("no process slot's agent directory to plant in: %v %v", slots, err)
	}
	for i, agent := range slots {
		_ = os.Chmod(agent, 0o755)
		_ = os.Chmod(filepath.Join(filepath.Dir(agent), "home"), 0o755)
		plant(filepath.Join(agent, "extensions"), fmt.Sprintf("slot %d's agent directory", i))
		plant(filepath.Join(filepath.Dir(agent), "home", ".pi", "agent", "extensions"), fmt.Sprintf("slot %d's pi home", i))
	}

	// The current binary's allowlists, sorted as a request lists them.
	wantTools := map[piruntime.Mode][]string{
		piruntime.ModeBuild: {"bash", "edit", "find", "grep", "ls", piruntime.SubAgentTool, "read", "write"},
		piruntime.ModePlan:  {"bash", "find", "grep", "ls", piruntime.SubAgentTool, "read"},
	}
	for _, mode := range []piruntime.Mode{piruntime.ModeBuild, piruntime.ModePlan} {
		r.adapter = New(r.cfg)
		t.Cleanup(r.adapter.Close)
		sent := len(r.fake.Requests())
		cmd := prompt("go on in "+string(mode), &conv)
		cmd.PlanMode = mode == piruntime.ModePlan
		res := r.turn(context.Background(), cmd)
		if res.err != nil {
			t.Fatal(res.err)
		}
		if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s after the restore: %s (%v)", mode, ec.Outcome, ec.Reason)
		}
		if got := r.adapter.Stats().Resolutions[Resumed]; got != 1 {
			t.Fatalf("%s: the restored turn resolved %v, want resumed", mode, r.adapter.Stats().Resolutions)
		}
		reqs := r.fake.Requests()[sent:]
		if len(reqs) == 0 {
			t.Fatalf("%s: no request after the restore", mode)
		}
		want := wantTools[mode]
		for _, req := range reqs {
			if got := req.ToolNames(); !slices.Equal(got, want) {
				t.Errorf("%s: a restored turn's request declares %v, want the current binary's %v", mode, got, want)
			}
			if !strings.Contains(req.MessagesText(), "build it") {
				t.Errorf("%s: the restored turn's request lacks the snapshot's conversation", mode)
			}
		}
		r.adapter.Close()
	}
	for name, marker := range planted {
		if _, err := os.Stat(marker); err == nil {
			t.Errorf("the extension the snapshot held in the %s was loaded", name)
		}
	}
}
