//go:build integration

package pi

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
	"github.com/narvidev/narvi/piruntime"
)

var update = flag.Bool("update", false, "rewrite testdata/*.jsonl from the records the real pi writes")

// tapped is a rig whose records are kept, in order, as pi wrote them.
type tapped struct {
	mu      sync.Mutex
	records []json.RawMessage
}

// tap rebuilds r's adapter so every record pi writes is kept in tp.
func (r *rig) tap(tp *tapped) {
	r.adapter.Close()
	spawn := spawnPiproc(r.cfg.Supervisor)
	r.adapter = newAdapter(r.cfg, func(ctx context.Context, cfg piproc.Config) (process, error) {
		forward := cfg.OnEvent
		cfg.OnEvent = func(raw json.RawMessage) {
			tp.mu.Lock()
			tp.records = append(tp.records, raw)
			tp.mu.Unlock()
			forward(raw)
		}
		return spawn(ctx, cfg)
	})
	r.t.Cleanup(r.adapter.Close)
}

// write saves tp's records, the ones a turn's translation reads, as
// testdata/name.jsonl when -update is set: records that repeat whole
// messages (turn_end, agent_end), the system prompt's and the user's
// messages and extension UI requests are dropped, and every local path
// (the repository's, the rig's) is replaced by a fixed one.
func (tp *tapped) write(t *testing.T, r *rig, name string) {
	t.Helper()
	if !*update {
		return
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	var b strings.Builder
	for _, raw := range tp.records {
		var head struct {
			Type    string `json:"type"`
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
		}
		_ = json.Unmarshal(raw, &head)
		switch {
		case head.Type == "extension_ui_request", head.Type == "turn_end", head.Type == "agent_end":
			continue
		case head.Message.Role == "system", head.Message.Role == "user":
			continue
		}
		line := strings.ReplaceAll(string(raw), pitest.RepoRoot(t), "/repo")
		line = strings.ReplaceAll(line, r.root, "/rig")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	out := b.String()
	if strings.Contains(out, os.Getenv("HOME")) || strings.Contains(out, "/Users/") || strings.Contains(out, "/var/folders/") {
		t.Fatalf("testdata/%s.jsonl would hold a local path", name)
	}
	if err := os.WriteFile(filepath.Join("testdata", name+".jsonl"), []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestRealPi_AdapterPlainTurn: a turn that reads a file and answers emits
// step_start, tool_call, tool_result and step_finish for the message
// calling the tool, then step_start, token and step_finish, then one
// execution_complete, completed, the order the session timeline reads
// steps in, each step's step_manifest right after its step_finish
// (technical plan §52.2); every payload
// validates against events.schema.json; tool names are pi's own.
func TestRealPi_AdapterPlainTurn(t *testing.T) {
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.ToolReply("read", map[string]any{"path": "fixture.txt"})
		}
		return pitest.TextReply("PLAIN-ANSWER")
	})
	tp := &tapped{}
	r.tap(tp)
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := r.turn(context.Background(), prompt("read the fixture", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	tp.write(t, r, "plain")
	ec := res.complete(t)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want completed", ec.Outcome, ec.Reason)
	}
	var kinds []string
	for _, ev := range res.events {
		kinds = append(kinds, strings.ToLower(typeName(ev)))
	}
	want := []string{"stepstart", "toolcall", "toolresult", "stepfinish", "stepmanifest", "stepstart", "token", "stepfinish", "stepmanifest", "executioncomplete"}
	if !slices.Equal(kinds, want) {
		t.Errorf("events = %v, want %v", kinds, want)
	}
	for _, ev := range res.events {
		switch e := ev.(type) {
		case sandboxws.ToolCall:
			if e.ToolName != "read" || e.Input["path"] != "fixture.txt" {
				t.Errorf("tool_call = %+v, want read of fixture.txt, its input verbatim", e)
			}
		case sandboxws.ToolResult:
			if e.IsError || !strings.Contains(pitest.Flatten(map[string]any(e.Output)), "FIXTURE-CONTENT") {
				t.Errorf("tool_result = %+v, want the file's content", e)
			}
		case sandboxws.Token:
			if e.Text != "PLAIN-ANSWER" {
				t.Errorf("token = %q", e.Text)
			}
		}
	}
	validate(t, eventsSchema(t), res)
	checkTimeline(t, res.events)
	if res.conversationID == "" {
		t.Error("no conversation id was reported")
	}
}

func typeName(v any) string {
	switch v.(type) {
	case sandboxws.StepStart:
		return "StepStart"
	case sandboxws.StepFinish:
		return "StepFinish"
	case sandboxws.Token:
		return "Token"
	case sandboxws.ToolCall:
		return "ToolCall"
	case sandboxws.ToolResult:
		return "ToolResult"
	case sandboxws.Warning:
		return "Warning"
	case sandboxws.ExecutionComplete:
		return "ExecutionComplete"
	case sandboxws.StepManifest:
		return "StepManifest"
	}
	return "other"
}

// TestRealPi_CostPerMessageNeverCumulative: each assistant message is one
// step_finish carrying that message's usage alone; a second turn, a turn
// after a process replacement (new keys) and a turn after a resume (a new
// adapter on the same sessions) each record only their own steps; nothing
// follows execution_complete.
func TestRealPi_CostPerMessageNeverCumulative(t *testing.T) {
	usages := []pitest.Usage{{Input: 100, Output: 7}, {Input: 200, Output: 11, CacheRead: 50}, {Input: 300, Output: 13}, {Input: 400, Output: 17}}
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		return pitest.MessageEventsUsing(usages[n%len(usages)], "end_turn", pitest.TextBlock(0, "COST"))
	})
	var id *string
	check := func(name string, u pitest.Usage) {
		t.Helper()
		res := r.turn(context.Background(), prompt(name, id))
		if res.err != nil {
			t.Fatal(res.err)
		}
		conv := res.conversationID
		id = &conv
		if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: outcome %s (%v)", name, ec.Outcome, ec.Reason)
		}
		steps := res.stepFinishes()
		if len(steps) != 1 {
			t.Fatalf("%s: %d step_finish, want 1", name, len(steps))
		}
		got := steps[0].Cost
		if got.Tokens.Input != u.Input || got.Tokens.Output != u.Output || got.Tokens.Cached == nil || *got.Tokens.Cached != u.CacheRead {
			t.Errorf("%s: tokens %+v (cached %v), want only this message's %+v", name, got.Tokens, got.Tokens.Cached, u)
		}
		if got.Usd == nil || *got.Usd <= 0 {
			t.Errorf("%s: usd %v, want this priced model's positive cost", name, got.Usd)
		}
	}
	check("TURN-ONE", usages[0])
	check("TURN-TWO", usages[1])
	r.setKeys(piruntime.APIKey{Provider: piruntime.ProviderAnthropic, Key: "sk-ant-rotated"})
	check("AFTER-REPLACEMENT", usages[2])
	if got := r.adapter.Stats().Spawns; got != 2 {
		t.Errorf("%d processes started, want 2: one replaced on the key change", got)
	}
	r.adapter.Close()
	r.adapter = New(r.cfg)
	t.Cleanup(r.adapter.Close)
	check("AFTER-RESUME", usages[3])
	if got := r.adapter.Stats().Resolutions[Resumed]; got != 1 {
		t.Errorf("the turn after the resume resolved %v, want resumed", r.adapter.Stats().Resolutions)
	}
}

// TestRealPi_ResumeResolution: a prompt naming no conversation creates
// one; a new process naming it resumes it; naming one this sandbox does
// not hold is not held, though pi starts a session under that id.
func TestRealPi_ResumeResolution(t *testing.T) {
	r := newRig(t, nil)
	first := r.turn(context.Background(), prompt("one", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	conv := first.conversationID
	r.adapter.Close()
	r.adapter = New(r.cfg)
	t.Cleanup(r.adapter.Close)
	if res := r.turn(context.Background(), prompt("two", &conv)); res.err != nil || res.conversationID != conv {
		t.Fatalf("resume: %v, %q", res.err, res.conversationID)
	}
	other := "never-held-conversation"
	r.adapter.Close()
	r.adapter = New(r.cfg)
	t.Cleanup(r.adapter.Close)
	if res := r.turn(context.Background(), prompt("three", &other)); res.err != nil || res.conversationID != other {
		t.Fatalf("not held: %v, %q", res.err, res.conversationID)
	}
	if got := r.adapter.Stats().Resolutions; got[NotHeld] != 1 {
		t.Errorf("naming an unknown conversation resolved %v, want not_held", got)
	}
	// The first adapter's resolutions are gone with it; count them anew.
	r.adapter.Close()
	r.adapter = New(r.cfg)
	t.Cleanup(r.adapter.Close)
	if res := r.turn(context.Background(), prompt("four", nil)); res.err != nil {
		t.Fatal(res.err)
	}
	if got := r.adapter.Stats().Resolutions; got[Created] != 1 {
		t.Errorf("a prompt naming no conversation resolved %v, want created", got)
	}
}

// TestRealPi_PlanModeRefusesEditWriteMCP: a plan-mode turn's process holds
// no edit and no write tool, and no MCP tool; the model's calls to each
// come back as errors and change nothing.
func TestRealPi_PlanModeRefusesEditWriteMCP(t *testing.T) {
	target := "plan-target.txt"
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		switch n {
		case 0:
			return pitest.MessageEvents("tool_use",
				pitest.ToolBlock(0, "toolu_edit", "edit", map[string]any{"path": target, "edits": []any{map[string]any{"oldText": "BEFORE", "newText": "AFTER"}}}),
				pitest.ToolBlock(1, "toolu_write", "write", map[string]any{"path": target, "content": "OVERWRITTEN"}),
				pitest.ToolBlock(2, "toolu_mcp", "mcp__server__tool", map[string]any{}))
		default:
			return pitest.TextReply("planned")
		}
	})
	if err := os.WriteFile(filepath.Join(r.work, target), []byte("BEFORE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := prompt("plan it", nil)
	cmd.PlanMode = true
	res := r.turn(context.Background(), cmd)
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	reqs := r.fake.Requests()
	if len(reqs) == 0 {
		t.Fatal("no model request")
	}
	if got := reqs[0].ToolNames(); !slices.Equal(got, []string{"bash", "find", "grep", "ls", piruntime.SubAgentTool, "read"}) {
		t.Errorf("a plan-mode request declares %v, want read, bash, grep, find, ls and narvi_task only", got)
	}
	errs := 0
	for _, ev := range res.events {
		if tr, ok := ev.(sandboxws.ToolResult); ok {
			if !tr.IsError {
				t.Errorf("a plan-mode tool call succeeded: %+v", tr)
			}
			errs++
		}
	}
	if errs != 3 {
		t.Errorf("%d tool results, want the three refused calls", errs)
	}
	if raw, _ := os.ReadFile(filepath.Join(r.work, target)); string(raw) != "BEFORE\n" {
		t.Errorf("the file reads %q after a plan-mode turn", raw)
	}
}

// TestRealPi_ModeChangeIsANewProcessOnTheSameSession: a build turn, then a
// plan-mode turn on its conversation, runs in a new process holding the
// plan tools, on the same session: the plan turn's request carries the
// build turn's history.
func TestRealPi_ModeChangeIsANewProcessOnTheSameSession(t *testing.T) {
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		return pitest.TextReply("REPLY-" + string(rune('A'+n)))
	})
	first := r.turn(context.Background(), prompt("BUILD-TURN", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	conv := first.conversationID
	cmd := prompt("PLAN-TURN", &conv)
	cmd.PlanMode = true
	if res := r.turn(context.Background(), cmd); res.err != nil {
		t.Fatal(res.err)
	}
	if got := r.adapter.Stats().Spawns; got != 2 {
		t.Errorf("%d processes, want 2: the mode change starts a new one", got)
	}
	reqs := r.fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	if !slices.Contains(reqs[0].ToolNames(), "edit") || slices.Contains(reqs[1].ToolNames(), "edit") {
		t.Errorf("tools: build %v, plan %v", reqs[0].ToolNames(), reqs[1].ToolNames())
	}
	if history := reqs[1].MessagesText(); !strings.Contains(history, "BUILD-TURN") || !strings.Contains(history, "REPLY-A") {
		t.Errorf("the plan turn's request lacks the build turn:\n%s", history)
	}
}

// TestRealPi_InterruptionOnShutdown: a turn the sandbox agent's shutdown
// interrupts ends cancelled, with interruption sandbox_stopping, after any
// spend it reported.
func TestRealPi_InterruptionOnShutdown(t *testing.T) {
	release := make(chan struct{})
	r := newRig(t, func(int, pitest.Request) []map[string]any {
		<-release
		return pitest.TextReply("late")
	})
	// Before the fake's own cleanup, which waits for this handler.
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithCancel(context.Background())
	var g errgroup.Group
	g.Go(func() error {
		for len(r.fake.Requests()) == 0 {
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
		return nil
	})
	res := r.turn(ctx, prompt("hang", nil))
	_ = g.Wait()
	if res.err == nil {
		t.Error("StartTurn returned no error for a cancelled context")
	}
	ec := res.complete(t)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCancelled || ec.Interruption == nil || *ec.Interruption != sandboxws.ExecutionCompleteInterruptionSandboxStopping {
		t.Errorf("execution_complete = %+v, want cancelled with interruption sandbox_stopping", ec)
	}
}

// TestRealPi_CompactionStepAndWarning: a prompt the provider refuses as
// too long makes pi compact the conversation and retry, on its own; the
// summary's usage is a step_finish of the turn the control plane stores,
// a warning says the context overflowed, and the turn completes on the
// retry.
func TestRealPi_CompactionStepAndWarning(t *testing.T) {
	long := strings.Repeat("History that fills the context window. ", 4000)
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		switch n {
		case 0:
			return pitest.TextReply(long)
		case 1:
			return pitest.HTTPError(400, "prompt is too long: 213462 tokens > 200000 maximum")
		case 2:
			return pitest.MessageEventsUsing(pitest.Usage{Input: 900, Output: 70}, "end_turn", pitest.TextBlock(0, "SUMMARY OF THE CONVERSATION"))
		default:
			return pitest.TextReply("AFTER-COMPACTION")
		}
	})
	first := r.turn(context.Background(), prompt("fill the window", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	conv := first.conversationID
	res := r.turn(context.Background(), prompt("one more", &conv))
	if res.err != nil {
		t.Fatal(res.err)
	}
	ec := res.complete(t)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want completed after pi's own compaction and retry; requests: %d", ec.Outcome, ec.Reason, len(r.fake.Requests()))
	}
	var compaction *sandboxws.StepFinish
	warned := false
	for _, ev := range res.events {
		switch e := ev.(type) {
		case sandboxws.StepFinish:
			if strings.Contains(e.StepId, ".c") {
				e := e
				compaction = &e
			}
		case sandboxws.Warning:
			if e.Message == overflowWarning {
				warned = true
			}
		}
	}
	if compaction == nil || compaction.Cost.Tokens.Input != 900 || compaction.Cost.Tokens.Output != 70 {
		t.Errorf("compaction step_finish = %+v, want the summary's usage (900 in, 70 out)", compaction)
	}
	if !warned {
		t.Errorf("no warning %q", overflowWarning)
	}
	checkTimeline(t, res.events)
}

// TestRealPi_NoCacheWarmAfterSettle: on a model whose prompt cache pi
// would refresh about a second after each request (an 11-second lifetime
// and prices that make every refresh pay), pi sends nothing after the
// turn's own request: Narvi's extension stops every refresh, and no usage
// arrives outside the turn.
func TestRealPi_NoCacheWarmAfterSettle(t *testing.T) {
	r := newRigWithModels(t, func(int, pitest.Request) []map[string]any {
		return pitest.MessageEventsUsing(pitest.Usage{Input: 1_000_000, Output: 5}, "end_turn", pitest.TextBlock(0, "WARM?"))
	}, map[string]any{"modelOverrides": map[string]any{pitest.RealModel: map[string]any{
		"promptCache": map[string]any{"short": 11},
		"cost":        map[string]any{"input": 1, "output": 5, "cacheRead": 0.1, "cacheWrite": 100},
	}}})
	cmd := prompt("hello", nil)
	off := "off" // a replayable request: no budget-based thinking
	cmd.Effort = sandboxws.PromptEffort(&off)
	res := r.turn(context.Background(), cmd)
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v)", ec.Outcome, ec.Reason)
	}
	// A refresh would come at 90% of the lifetime less ten seconds after
	// the request, a second; wait well past it, and past a second one.
	time.Sleep(4 * time.Second)
	if got := len(r.fake.Requests()); got != 1 {
		t.Errorf("the fake received %d requests, want only the turn's: pi refreshed the prompt cache", got)
	}
	if got := r.adapter.Stats().Breaches; got != 0 {
		t.Errorf("%d usage reports outside the turn", got)
	}
}

// TestRealPi_SlowCompactionBeforeThePrompt: pi answers a prompt only after
// its preflight, which here runs a threshold compaction (the turn's model
// has a smaller context window than the conversation fills) whose summary
// the provider takes longer than the RPC command timeout to write; the
// turn still runs, completes, and records the compaction's spend, as a step
// the control plane stores.
func TestRealPi_SlowCompactionBeforeThePrompt(t *testing.T) {
	long := strings.Repeat("History that fills most of the context window. ", 4000)
	r := newRigWithModels(t, func(n int, _ pitest.Request) []map[string]any {
		switch n {
		case 0:
			return pitest.MessageEventsUsing(pitest.Usage{Input: 90000, Output: 20}, "end_turn", pitest.TextBlock(0, long))
		case 1:
			time.Sleep(4 * time.Second)
			return pitest.MessageEventsUsing(pitest.Usage{Input: 700, Output: 60}, "end_turn", pitest.TextBlock(0, "SUMMARY"))
		default:
			return pitest.TextReply("AFTER-THE-SLOW-COMPACTION")
		}
	}, map[string]any{"modelOverrides": map[string]any{"claude-sonnet-4-6": map[string]any{"contextWindow": 100000}}},
		func(c *Config) { c.Timeouts.RPCCommand = 2 * time.Second })
	first := r.turn(context.Background(), prompt("fill the window", nil))
	if first.err != nil {
		t.Fatal(first.err)
	}
	for _, sf := range first.stepFinishes() {
		if strings.Contains(sf.StepId, ".c") {
			t.Fatalf("the first turn compacted already: %+v", sf)
		}
	}
	conv := first.conversationID
	// The second turn runs on a model with a smaller context window, which
	// the conversation already overflows: pi compacts in the prompt's
	// preflight, before it answers the prompt.
	cmd := prompt("one more", &conv)
	smaller := "anthropic/claude-sonnet-4-6"
	cmd.Model = sandboxws.PromptModel(&smaller)
	res := r.turn(context.Background(), cmd)
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want completed after the slow compaction; requests %d", ec.Outcome, ec.Reason, len(r.fake.Requests()))
	}
	compacted := false
	for _, sf := range res.stepFinishes() {
		compacted = compacted || (strings.Contains(sf.StepId, ".c") && sf.Cost.Tokens.Input == 700 && sf.Cost.Tokens.Output == 60)
	}
	if !compacted {
		t.Errorf("no step_finish carries the compaction's usage: %+v", res.stepFinishes())
	}
	// The compaction ran before the turn's first assistant message: its
	// step is anchored on a step_start of its own, or the control plane
	// would drop it.
	checkTimeline(t, res.events)
}

// TestRealPi_DeathMidTurnIsExited: pi killed while its turn waits on the
// provider fails the turn as an exit, not as a failed read, though its
// reaper outlives it by the sweep.
func TestRealPi_DeathMidTurnIsExited(t *testing.T) {
	release := make(chan struct{})
	r := newRig(t, func(int, pitest.Request) []map[string]any {
		<-release
		return pitest.TextReply("late")
	})
	t.Cleanup(func() { close(release) })
	var g errgroup.Group
	g.Go(func() error {
		for len(r.fake.Requests()) == 0 {
			time.Sleep(20 * time.Millisecond)
		}
		r.adapter.mu.Lock()
		p := r.adapter.cur.p.(*piproc.Process)
		r.adapter.mu.Unlock()
		return syscall.Kill(p.Reaper().PiPid, syscall.SIGKILL)
	})
	res := r.turn(context.Background(), prompt("hang", nil))
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	ec := res.complete(t)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || *ec.Reason != reasonExited {
		t.Errorf("execution_complete = %+v (%v), want failed: %s", ec, ec.Reason, reasonExited)
	}
}

// isSubAgentRequest tells a sub-agent's model request from its turn's
// primary's: only a primary declares narvi_task.
func isSubAgentRequest(req pitest.Request) bool {
	return !slices.Contains(req.ToolNames(), piruntime.SubAgentTool)
}

// subTaskOf is the subTaskId an event carries, "" on the turn's own lane.
func subTaskOf(ev any) string {
	var id *string
	switch e := ev.(type) {
	case sandboxws.StepStart:
		id = e.SubTaskId
	case sandboxws.StepFinish:
		id = e.SubTaskId
	case sandboxws.Token:
		id = e.SubTaskId
	case sandboxws.ToolCall:
		id = e.SubTaskId
	case sandboxws.ToolResult:
		id = e.SubTaskId
	case sandboxws.SubTaskStart:
		return e.SubTaskId
	case sandboxws.SubTaskFinish:
		return e.SubTaskId
	}
	if id == nil {
		return ""
	}
	return *id
}

// resultText is a tool_result's text content.
func resultText(tr sandboxws.ToolResult) string { return pitest.Flatten(tr.Output["content"]) }

// subAgentCall is the primary's narvi_task call.
func subAgentCall(typ, prompt string) []map[string]any {
	return pitest.ToolReply(piruntime.SubAgentTool, map[string]any{"type": typ, "description": "a task of its own", "prompt": prompt})
}

// TestRealPi_SubAgentInPlanModeHoldsNoEditWrite: a plan-mode turn's
// narvi_task starts a sub-agent in plan mode whose tools are its type's
// within the mode: a general sub-agent declares read, bash, grep, find and
// ls, never edit, write, an MCP tool or narvi_task, and its calls to each
// are refused as tools it does not have and change nothing ("plan"); it
// cannot start a sub-agent of its own ("flat"). The sub-agent's events carry its
// subTaskId, sub_task_start names the call that started it and its type,
// its sub_task_finish precedes the turn's end, the primary's narvi_task
// result is the sub-agent's answer, and every payload validates against
// events.schema.json.
func TestRealPi_SubAgentInPlanModeHoldsNoEditWrite(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls func(target string) []map[string]any
		// refused are the sub-agent's calls refused as tools it lacks.
		refused []string
	}{
		{"plan", func(target string) []map[string]any {
			return pitest.MessageEvents("tool_use",
				pitest.ToolBlock(0, "toolu_sub_edit", "edit", map[string]any{"path": target, "edits": []any{map[string]any{"oldText": "BEFORE", "newText": "AFTER"}}}),
				pitest.ToolBlock(1, "toolu_sub_write", "write", map[string]any{"path": target, "content": "OVERWRITTEN"}),
				pitest.ToolBlock(2, "toolu_sub_mcp", "mcp__server__tool", map[string]any{}))
		}, []string{"edit", "write", "mcp__server__tool"}},
		{"flat", func(string) []map[string]any {
			return pitest.MessageEvents("tool_use",
				pitest.ToolBlock(0, "toolu_sub_task", piruntime.SubAgentTool, map[string]any{"type": "general", "description": "nested", "prompt": "NESTED"}))
		}, []string{piruntime.SubAgentTool}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := "plan-target.txt"
			var mu sync.Mutex
			subN, primaryN := 0, 0
			r := newRig(t, func(_ int, req pitest.Request) []map[string]any {
				mu.Lock()
				defer mu.Unlock()
				if isSubAgentRequest(req) {
					subN++
					if subN == 1 {
						return tc.calls(target)
					}
					return pitest.TextReply("SUB-DONE")
				}
				primaryN++
				if primaryN == 1 {
					return subAgentCall("general", "SUB-PROMPT")
				}
				return pitest.TextReply("PLANNED")
			})
			if err := os.WriteFile(filepath.Join(r.work, target), []byte("BEFORE\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := prompt("plan it", nil)
			cmd.PlanMode = true
			res := r.turn(context.Background(), cmd)
			if res.err != nil {
				t.Fatal(res.err)
			}
			if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
				t.Fatalf("outcome %+v", ec)
			}
			validate(t, eventsSchema(t), res)

			for _, req := range r.fake.Requests() {
				want := []string{"bash", "find", "grep", "ls", "read"}
				if !isSubAgentRequest(req) {
					want = []string{"bash", "find", "grep", "ls", piruntime.SubAgentTool, "read"}
				} else if strings.Contains(req.MessagesText(), "NESTED") && !strings.Contains(req.MessagesText(), "not found") {
					t.Errorf("a sub-agent's nested narvi_task reached a model")
				}
				if got := req.ToolNames(); !slices.Equal(got, want) {
					t.Errorf("a request declares %v, want %v", got, want)
				}
			}
			var start *sandboxws.SubTaskStart
			var finish *sandboxws.SubTaskFinish
			var taskCallID string
			refused := map[string]bool{}
			for _, ev := range res.events {
				switch e := ev.(type) {
				case sandboxws.ToolCall:
					if e.SubTaskId == nil && e.ToolName == piruntime.SubAgentTool {
						taskCallID = e.CallId
					}
				case sandboxws.SubTaskStart:
					start = &e
				case sandboxws.SubTaskFinish:
					finish = &e
				case sandboxws.ToolResult:
					switch {
					case e.SubTaskId == nil && e.CallId == taskCallID:
						if e.IsError || !strings.Contains(resultText(e), "SUB-DONE") {
							t.Errorf("the primary's narvi_task result is %+v, want the sub-agent's answer", e)
						}
					case e.SubTaskId != nil:
						text := resultText(e)
						if !e.IsError || !strings.Contains(text, "not found") {
							t.Errorf("a sub-agent's tool call succeeded or was not refused as missing: %+v", e)
						}
						for _, tool := range tc.refused {
							if strings.Contains(text, "Tool "+tool+" not found") {
								refused[tool] = true
							}
						}
					}
				}
			}
			if start == nil || finish == nil || finish.SubTaskId != start.SubTaskId || finish.Outcome != sandboxws.SubTaskFinishOutcomeCompleted {
				t.Fatalf("sub_task_start %+v, sub_task_finish %+v", start, finish)
			}
			if start.SubAgentType == nil || *start.SubAgentType != "general" || start.ParentCallId == nil || *start.ParentCallId != taskCallID {
				t.Errorf("sub_task_start %+v: want type general under the narvi_task call %s", start, taskCallID)
			}
			for _, tool := range tc.refused {
				if !refused[tool] {
					t.Errorf("the sub-agent's %s call was not refused as a tool it does not have", tool)
				}
			}
			laneEvents := 0
			for _, ev := range res.events {
				if subTaskOf(ev) == start.SubTaskId {
					laneEvents++
				}
			}
			if laneEvents < 4 {
				t.Errorf("%d events carry the sub-agent's subTaskId", laneEvents)
			}
			if raw, _ := os.ReadFile(filepath.Join(r.work, target)); string(raw) != "BEFORE\n" {
				t.Errorf("the file reads %q after a plan-mode turn's sub-agent", raw)
			}
			if st := r.adapter.Stats(); st.SubAgents != 1 || st.Spawns != 2 {
				t.Errorf("stats %+v, want one sub-agent and two processes", st)
			}
		})
	}
}

// observedTurn runs cmd in the background, every event also passed to
// observe as it is emitted; wait returns the turn's result.
func (r *rig) observedTurn(ctx context.Context, cmd sandboxws.Prompt, observe func(any)) (wait func() turnResult) {
	var mu sync.Mutex
	var res turnResult
	var g errgroup.Group
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	g.Go(func() error {
		defer cancel()
		_, err := r.adapter.StartTurn(ctx, cmd, func(ev ports.AgentEvent) {
			mu.Lock()
			res.events = append(res.events, ev.Payload)
			mu.Unlock()
			observe(ev.Payload)
		}, nil)
		mu.Lock()
		res.err = err
		mu.Unlock()
		return nil
	})
	return func() turnResult {
		_ = g.Wait()
		mu.Lock()
		defer mu.Unlock()
		return res
	}
}

// TestRealPi_CancelledSubAgentSpendBeforeComplete: a turn stopped while
// its sub-agent's model is mid-message aborts and stops the sub-agent; the
// spend its message in flight reported reaches the stream on its lane, and
// its sub_task_finish, cancelled, precedes the turn's execution_complete:
// the turn's end waits for its sub-agents to exit.
func TestRealPi_CancelledSubAgentSpendBeforeComplete(t *testing.T) {
	var mu sync.Mutex
	primaryN := 0
	r := newRig(t, func(_ int, req pitest.Request) []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if isSubAgentRequest(req) {
			return slices.Concat(pitest.MessageStartUsing(pitest.Usage{Input: 10, Output: 1}), pitest.TextBlock(0, "partial"), pitest.Hold())
		}
		primaryN++
		if primaryN == 1 {
			return subAgentCall("explore", "SUB-PROMPT")
		}
		return pitest.TextReply("after the sub-agent")
	})
	subToken := make(chan struct{})
	var once sync.Once
	wait := r.observedTurn(context.Background(), prompt("fan out", nil), func(ev any) {
		if _, ok := ev.(sandboxws.Token); ok && subTaskOf(ev) != "" {
			once.Do(func() { close(subToken) })
		}
	})
	for _, ch := range []<-chan struct{}{r.fake.Held(), subToken} {
		select {
		case <-ch:
		case <-time.After(time.Minute):
			_ = r.adapter.Stop(context.Background(), sandboxws.Stop{})
			wait()
			t.Fatal("the sub-agent's message never streamed")
		}
	}
	if err := r.adapter.Stop(context.Background(), sandboxws.Stop{}); err != nil {
		t.Fatal(err)
	}
	res := wait()
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCancelled {
		t.Errorf("outcome %+v, want cancelled", ec)
	}
	validate(t, eventsSchema(t), res)
	var spend *sandboxws.StepFinish
	var finish *sandboxws.SubTaskFinish
	for _, ev := range res.events {
		switch e := ev.(type) {
		case sandboxws.StepFinish:
			if e.SubTaskId != nil && e.Cost.Tokens.Input == 10 {
				spend = &e
			}
		case sandboxws.SubTaskFinish:
			finish = &e
		}
	}
	if spend == nil {
		t.Errorf("the sub-agent's spend in flight never reached the stream before the turn's end: %#v", res.events)
	}
	if finish == nil || finish.Outcome != sandboxws.SubTaskFinishOutcomeCancelled {
		t.Errorf("sub_task_finish %+v before the turn's end, want cancelled", finish)
	}
	if st := r.adapter.Stats(); st.SubAgents != 1 || st.SubAgentsKilled != 0 {
		t.Errorf("stats %+v: want one sub-agent, stopped within the drain", st)
	}
}

// TestRealPi_SubAgentLeftoversSwept: a sub-agent's background job outlives
// the bash call that started it, and is swept by the sub-agent's own
// reaper when the sub-agent is stopped, before its turn ends; the turn's
// primary keeps running.
func TestRealPi_SubAgentLeftoversSwept(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has child subreapers; elsewhere pi's leftovers are not swept")
	}
	pidFile := filepath.Join(t.TempDir(), "sub-leftover.pid")
	var mu sync.Mutex
	subN, primaryN := 0, 0
	r := newRig(t, func(_ int, req pitest.Request) []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if isSubAgentRequest(req) {
			subN++
			if subN == 1 {
				return pitest.ToolReply("bash", map[string]any{"command": "nohup sleep 600 </dev/null >/dev/null 2>&1 & echo $! > " + pidFile})
			}
			return pitest.TextReply("SUB-DONE")
		}
		primaryN++
		if primaryN == 1 {
			return subAgentCall("general", "SUB-PROMPT")
		}
		return pitest.TextReply("DONE")
	})
	res := r.turn(context.Background(), prompt("fan out", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %+v", ec)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the sub-agent's command never ran: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("pid file %q", raw)
	}
	// The turn's end waited for the sub-agent's exit, which its reaper
	// confirms only once it has swept.
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Errorf("the sub-agent's leftover %d outlived its turn (kill 0: %v)", pid, err)
	}
	if st := r.adapter.Stats(); st.SubAgents != 1 || st.SubreaperUnavailable != 0 {
		t.Errorf("stats %+v", st)
	}
	r.adapter.mu.Lock()
	cur := r.adapter.cur
	r.adapter.mu.Unlock()
	if cur == nil || cur.dead.Load() {
		t.Error("the turn's primary did not outlive its sub-agent")
	}
}

// sentinelReason opens every refusal of the sentinel fix's path check
// (piruntime/extension/sentinelfix.ts).
const sentinelReason = "narvi: a sentinel fix edits only test and documentation files inside the workspace"

// sentinelCase is one edit or write a sentinel fix's model asks for.
type sentinelCase struct {
	name, tool string
	input      map[string]any
	// refused is the reason's tail the check refuses the call with; ""
	// when the call runs.
	refused *regexp.Regexp
	// verify checks the filesystem once the turn has ended.
	verify func(t *testing.T)
}

// sentinelLayout is a sentinel fix's workspace: the repository repo, with
// a source file, a test file, symlinks out of the workspace, which
// <root>/outside holds, and chained links whose target's ".." follows the
// link before it (docs/D, the kernel's repo/cmd; docs/D2 and docs/D3,
// outside and outside/a); a repository named docs, its .git a file as a
// worktree's is; and notrepo, a directory that is no repository.
type sentinelLayout struct{ work, repo, docsRepo, outside string }

func newSentinelLayout(t *testing.T, r *rig) sentinelLayout {
	t.Helper()
	l := sentinelLayout{work: r.work, repo: filepath.Join(r.work, "repo"), docsRepo: filepath.Join(r.work, "docs"), outside: filepath.Join(r.root, "outside")}
	for _, d := range []string{
		filepath.Join(l.repo, ".git"), filepath.Join(l.repo, "src"), filepath.Join(l.repo, "pkg"), filepath.Join(l.repo, "docs"), filepath.Join(l.repo, "cmd", "app"),
		filepath.Join(l.docsRepo, "src"), filepath.Join(l.work, "notrepo"), filepath.Join(l.outside, "dir"), filepath.Join(l.outside, "a", "b"),
	} {
		mustMkdirAll(t, d)
	}
	for name, content := range map[string]string{
		filepath.Join(l.repo, "src", "main.go"):     "package main\n",
		filepath.Join(l.repo, "pkg", "foo_test.go"): "package pkg\n",
		filepath.Join(l.repo, "cmd", "main.go"):     "package main\n",
		filepath.Join(l.repo, "docs", "main.go"):    "package decoy\n",
		filepath.Join(l.docsRepo, ".git"):           "gitdir: /elsewhere\n",
		filepath.Join(l.docsRepo, "src", "main.go"): "package main\n",
		filepath.Join(l.outside, "notes-target.md"): "outside\n",
		filepath.Join(l.outside, "space-target.md"): "outside\n",
	} {
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		filepath.Join(l.repo, "notes.md"):    filepath.Join(l.outside, "notes-target.md"),
		filepath.Join(l.repo, "linkdocs"):    filepath.Join(l.outside, "dir"),
		filepath.Join(l.repo, "dangling.md"): filepath.Join(l.outside, "dangling-target.md"),
		filepath.Join(l.repo, "a b.md"):      filepath.Join(l.outside, "space-target.md"),
		filepath.Join(l.repo, "docs", "S"):   "../cmd/app",
		filepath.Join(l.repo, "docs", "D"):   "S/..",
		filepath.Join(l.repo, "docs", "S2"):  filepath.Join(l.outside, "a", "b"),
		filepath.Join(l.repo, "docs", "D2"):  "S2/../..",
		filepath.Join(l.repo, "docs", "D3"):  "S2/..",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

// reads checks that path holds want; "" means it does not exist.
func reads(path, want string) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()
		raw, err := os.ReadFile(path)
		switch {
		case want == "" && !errors.Is(err, os.ErrNotExist):
			t.Errorf("%s exists (%q, %v), want nothing written there", path, raw, err)
		case want != "" && string(raw) != want:
			t.Errorf("%s reads %q (%v), want %q", path, raw, err, want)
		}
	}
}

// toolResults are a turn's tool results by call id, on its primary's lane
// (sub == false) or its sub-agents'.
func toolResults(res turnResult, sub bool) map[string]sandboxws.ToolResult {
	out := map[string]sandboxws.ToolResult{}
	for _, ev := range res.events {
		if tr, ok := ev.(sandboxws.ToolResult); ok && (tr.SubTaskId != nil) == sub {
			out[tr.CallId] = tr
		}
	}
	return out
}

// checkSentinelCase checks one call's result and what it left on disk.
func checkSentinelCase(t *testing.T, c sentinelCase, tr sandboxws.ToolResult, found bool) {
	t.Helper()
	if !found {
		t.Fatalf("no tool_result for %s", c.name)
	}
	text := resultText(tr)
	if c.refused == nil {
		if tr.IsError {
			t.Errorf("the call was refused: %s", text)
		}
	} else if !tr.IsError || !strings.Contains(text, sentinelReason) || !c.refused.MatchString(text) {
		t.Errorf("the call's result is %q (error %v), want the sentinel check's refusal matching %q", text, tr.IsError, c.refused)
	}
	if c.verify != nil {
		c.verify(t)
	}
}

// TestRealPi_SentinelBlocks: on the pinned pi, a sentinel fix's turn runs
// in sentinel_fix mode, where Narvi's extension holds every edit and write
// to §17.2's test and doc patterns, matched relative to the workspace's
// repository holding the path, symlinks followed as the kernel follows
// them (a chained link's ".." included), and refuses a path starting with
// ~ or file:, or holding a NUL, outright; a refused call writes nothing,
// an allowed one writes. A
// sentinel fix's sub-agent is held the same way ("sub-agent"); a build
// turn is not held at all ("build mode is not restricted").
func TestRealPi_SentinelBlocks(t *testing.T) {
	sentinel := func(c *Config) { c.CapabilityRestricted = true }
	write := func(path string) map[string]any { return map[string]any{"path": path, "content": "WRITTEN\n"} }
	re := regexp.MustCompile

	t.Run("primary", func(t *testing.T) {
		var cases []sentinelCase
		var mu sync.Mutex
		r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
			mu.Lock()
			defer mu.Unlock()
			if n > 0 {
				return pitest.TextReply("FIXED")
			}
			var blocks [][]map[string]any
			for i, c := range cases {
				blocks = append(blocks, pitest.ToolBlock(i, "toolu_"+strconv.Itoa(i), c.tool, c.input))
			}
			return pitest.MessageEvents("tool_use", blocks...)
		}, sentinel)
		l := newSentinelLayout(t, r)
		src, outside := filepath.Join(l.repo, "src", "main.go"), l.outside
		mu.Lock()
		cases = []sentinelCase{
			{"direct", "write", write("repo/src/main.go"), re(`matches none of`), reads(src, "package main\n")},
			{"direct, by edit", "edit", map[string]any{"path": "repo/src/main.go", "edits": []any{map[string]any{"oldText": "package main", "newText": "package evil"}}}, re(`matches none of`), reads(src, "package main\n")},
			{"a new source file", "write", write("repo/newpkg/main.go"), re(`matches none of`), reads(filepath.Join(l.repo, "newpkg", "main.go"), "")},
			{"a symlink inside pointing out", "write", write("repo/notes.md"), re(`outside the workspace`), reads(filepath.Join(outside, "notes-target.md"), "outside\n")},
			{"a symlinked parent directory", "write", write("repo/linkdocs/x.md"), re(`outside the workspace`), reads(filepath.Join(outside, "dir", "x.md"), "")},
			{"a dangling symlink", "write", write("repo/dangling.md"), re(`does not resolve`), reads(filepath.Join(outside, "dangling-target.md"), "")},
			{"a Unicode space naming a symlink out", "write", write("repo/a b.md"), re(`outside the workspace`), reads(filepath.Join(outside, "space-target.md"), "outside\n")},
			{"@-prefixed outside", "write", write("@" + filepath.Join(outside, "at.md")), re(`outside the workspace`), reads(filepath.Join(outside, "at.md"), "")},
			{"@-prefixed doc", "write", write("@repo/docs/at.txt"), nil, reads(filepath.Join(l.repo, "docs", "at.txt"), "WRITTEN\n")},
			{"~", "write", write("~/tilde.md"), re(`starts with ~`), nil},
			{"file:", "write", write("file://" + filepath.Join(outside, "fileurl.md")), re(`file: URL`), reads(filepath.Join(outside, "fileurl.md"), "")},
			{"NUL", "write", write("repo/nul\x00.md"), re(`holds a NUL`), nil},
			{".. escaping", "write", write("../outside/dotdot.md"), re(`outside the workspace`), reads(filepath.Join(outside, "dotdot.md"), "")},
			{"absolute outside", "write", write(filepath.Join(outside, "abs.md")), re(`outside the workspace`), reads(filepath.Join(outside, "abs.md"), "")},
			{"a new test file under directories that do not exist yet", "write", write("repo/newpkg/deep/new_test.go"), nil, reads(filepath.Join(l.repo, "newpkg", "deep", "new_test.go"), "WRITTEN\n")},
			{"a test file", "edit", map[string]any{"path": "repo/pkg/foo_test.go", "edits": []any{map[string]any{"oldText": "package pkg", "newText": "package pkg_test"}}}, nil, reads(filepath.Join(l.repo, "pkg", "foo_test.go"), "package pkg_test\n")},
			{"a doc under the repository's docs directory", "write", write("repo/docs/guide.txt"), nil, reads(filepath.Join(l.repo, "docs", "guide.txt"), "WRITTEN\n")},
			{"a markdown file", "write", write("repo/README.md"), nil, reads(filepath.Join(l.repo, "README.md"), "WRITTEN\n")},
			{"a repository named docs: its source", "write", write("docs/src/main.go"), re(`\(src/main\.go in the repository docs\) matches none of`), reads(filepath.Join(l.docsRepo, "src", "main.go"), "package main\n")},
			{"a repository named docs: its docs directory", "write", write("docs/docs/x.md"), nil, reads(filepath.Join(l.docsRepo, "docs", "x.md"), "WRITTEN\n")},
			{"a repository named docs: a markdown file", "write", write("docs/README.md"), nil, reads(filepath.Join(l.docsRepo, "README.md"), "WRITTEN\n")},
			{"a markdown file at the workspace's root", "write", write("root.md"), re(`not inside a repository`), reads(filepath.Join(l.work, "root.md"), "")},
			{"a markdown file in a directory that is no repository", "write", write("notrepo/x.md"), re(`not inside a repository`), reads(filepath.Join(l.work, "notrepo", "x.md"), "")},
			{"a chained link: a new file", "write", write("repo/docs/D/backdoor.go"), re(`\(cmd/backdoor\.go in the repository repo\) matches none of`), func(t *testing.T) {
				reads(filepath.Join(l.repo, "cmd", "backdoor.go"), "")(t)
				reads(filepath.Join(l.repo, "docs", "backdoor.go"), "")(t)
			}},
			{"a chained link: past the decoy", "write", write("repo/docs/D/main.go"), re(`\(cmd/main\.go in the repository repo\) matches none of`), func(t *testing.T) {
				reads(filepath.Join(l.repo, "cmd", "main.go"), "package main\n")(t)
				reads(filepath.Join(l.repo, "docs", "main.go"), "package decoy\n")(t)
			}},
			{"a chained link: out of the workspace", "write", write("repo/docs/D2/evil.md"), re(`outside the workspace`), reads(filepath.Join(outside, "evil.md"), "")},
			{"a chained link: out of the workspace, any name", "write", write("repo/docs/D3/any.go"), re(`outside the workspace`), reads(filepath.Join(outside, "a", "any.go"), "")},
		}
		mu.Unlock()

		res := r.turn(context.Background(), prompt("fix the sentinel findings", nil))
		if res.err != nil {
			t.Fatal(res.err)
		}
		if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("outcome %+v", ec)
		}
		validate(t, eventsSchema(t), res)
		if reqs := r.fake.Requests(); len(reqs) == 0 || !slices.Contains(reqs[0].ToolNames(), "edit") || !slices.Contains(reqs[0].ToolNames(), "write") || !slices.Contains(reqs[0].ToolNames(), "bash") {
			t.Fatalf("a sentinel fix's request declares %v, want the build tools", reqs[0].ToolNames())
		}
		results := toolResults(res, false)
		for i, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				tr, found := results["toolu_"+strconv.Itoa(i)]
				checkSentinelCase(t, c, tr, found)
			})
		}
	})

	t.Run("sub-agent", func(t *testing.T) {
		var mu sync.Mutex
		subN, primaryN := 0, 0
		r := newRig(t, func(_ int, req pitest.Request) []map[string]any {
			mu.Lock()
			defer mu.Unlock()
			if isSubAgentRequest(req) {
				subN++
				if subN == 1 {
					return pitest.MessageEvents("tool_use",
						pitest.ToolBlock(0, "toolu_sub_src", "write", write("repo/src/main.go")),
						pitest.ToolBlock(1, "toolu_sub_out", "write", write("repo/notes.md")),
						pitest.ToolBlock(2, "toolu_sub_test", "write", write("repo/pkg/sub_test.go")))
				}
				return pitest.TextReply("SUB-DONE")
			}
			primaryN++
			if primaryN == 1 {
				return subAgentCall("general", "SUB-PROMPT")
			}
			return pitest.TextReply("FIXED")
		}, sentinel)
		l := newSentinelLayout(t, r)
		res := r.turn(context.Background(), prompt("fix it through a sub-agent", nil))
		if res.err != nil {
			t.Fatal(res.err)
		}
		if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("outcome %+v", ec)
		}
		validate(t, eventsSchema(t), res)
		for _, req := range r.fake.Requests() {
			if isSubAgentRequest(req) && !slices.Equal(req.ToolNames(), []string{"bash", "edit", "find", "grep", "ls", "read", "write"}) {
				t.Errorf("a sentinel fix's general sub-agent declares %v, want the build tools without narvi_task", req.ToolNames())
			}
		}
		results := toolResults(res, true)
		for _, c := range []struct {
			id string
			sentinelCase
		}{
			{"toolu_sub_src", sentinelCase{name: "a source file", refused: regexp.MustCompile(`matches none of`), verify: reads(filepath.Join(l.repo, "src", "main.go"), "package main\n")}},
			{"toolu_sub_out", sentinelCase{name: "a symlink inside pointing out", refused: regexp.MustCompile(`outside the workspace`), verify: reads(filepath.Join(l.outside, "notes-target.md"), "outside\n")}},
			{"toolu_sub_test", sentinelCase{name: "a test file", verify: reads(filepath.Join(l.repo, "pkg", "sub_test.go"), "WRITTEN\n")}},
		} {
			t.Run(c.name, func(t *testing.T) {
				tr, found := results[c.id]
				checkSentinelCase(t, c.sentinelCase, tr, found)
			})
		}
		if st := r.adapter.Stats(); st.SubAgents != 1 {
			t.Errorf("stats %+v, want one sub-agent", st)
		}
	})

	t.Run("build mode is not restricted", func(t *testing.T) {
		r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
			if n > 0 {
				return pitest.TextReply("BUILT")
			}
			return pitest.MessageEvents("tool_use",
				pitest.ToolBlock(0, "toolu_src", "write", write("repo/src/main.go")),
				pitest.ToolBlock(1, "toolu_out", "write", write("repo/notes.md")))
		})
		l := newSentinelLayout(t, r)
		res := r.turn(context.Background(), prompt("build it", nil))
		if res.err != nil {
			t.Fatal(res.err)
		}
		res.complete(t)
		results := toolResults(res, false)
		for _, c := range []struct {
			id string
			sentinelCase
		}{
			{"toolu_src", sentinelCase{name: "a source file", verify: reads(filepath.Join(l.repo, "src", "main.go"), "WRITTEN\n")}},
			{"toolu_out", sentinelCase{name: "a symlink pointing out", verify: reads(filepath.Join(l.outside, "notes-target.md"), "WRITTEN\n")}},
		} {
			t.Run(c.name, func(t *testing.T) {
				tr, found := results[c.id]
				checkSentinelCase(t, c.sentinelCase, tr, found)
			})
		}
	})
}
