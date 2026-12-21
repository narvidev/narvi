package pi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/piruntime"
)

// subRequest is a narvi_task request's JSON, as the extension writes it.
func subRequest(callID, typ, description, prompt string) string {
	data, _ := json.Marshal(map[string]string{"callId": callID, "type": typ, "description": description, "prompt": prompt})
	return string(data)
}

// dialogLine is the extension_ui_request narvi_task writes.
func dialogLine(id, placeholder string) string {
	data, _ := json.Marshal(map[string]any{
		"type": "extension_ui_request", "id": id, "method": "input",
		"title": piruntime.SubAgentDialogTitle, "placeholder": placeholder,
	})
	return string(data)
}

// TestValidateRequest: a request is exactly its four fields; its type is
// one of the closed list; its description holds 1 to 200 characters and
// no control character; its prompt 1 to 65536 bytes; its call id is set
// and bounded; and a request over the bound is refused before it is
// decoded.
func TestValidateRequest(t *testing.T) {
	long := func(n int, s string) string { return strings.Repeat(s, n) }
	tests := []struct {
		name        string
		placeholder string
		want        string
	}{
		{"general", subRequest("c1", "general", "look", "do it"), ""},
		{"explore", subRequest("c1", "explore", "look", "do it"), ""},
		{"200 characters of description", subRequest("c1", "explore", long(200, "é"), "do it"), ""},
		{"a prompt of 65536 bytes", subRequest("c1", "explore", "look", long(piruntime.MaxSubAgentPrompt, "x")), ""},
		{"an unknown type", subRequest("c1", "review", "look", "do it"), refuseType},
		{"no type", `{"callId":"c1","description":"look","prompt":"do it"}`, refuseType},
		{"a type differing in case", subRequest("c1", "General", "look", "do it"), refuseType},
		{"201 characters of description", subRequest("c1", "explore", long(201, "é"), "do it"), refuseDescription},
		{"an empty description", subRequest("c1", "explore", "  ", "do it"), refuseDescription},
		{"a description with a line break", subRequest("c1", "explore", "look\nhere", "do it"), refuseDescription},
		{"a prompt one byte over", subRequest("c1", "explore", "look", long(piruntime.MaxSubAgentPrompt+1, "x")), refusePrompt},
		{"an empty prompt", subRequest("c1", "explore", "look", ""), refusePrompt},
		{"no call id", subRequest("", "explore", "look", "do it"), refuseMalformed},
		{"a call id over its bound", subRequest(long(maxCallID+1, "c"), "explore", "look", "do it"), refuseMalformed},
		{"an unknown field", `{"callId":"c1","type":"explore","description":"look","prompt":"do it","tools":["edit"]}`, refuseMalformed},
		{"a second value after the object", subRequest("c1", "explore", "look", "do it") + ` {}`, refuseMalformed},
		{"not JSON", `type=explore`, refuseMalformed},
		{"an array", `["c1","explore","look","do it"]`, refuseMalformed},
		{"null", `null`, refuseMalformed},
		{"oversized", `{"callId":"c1","type":"explore","description":"look","prompt":"` + long(maxSubAgentRequest, "x") + `"}`, refuseOversized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, got := validateRequest(tt.placeholder)
			if got != tt.want {
				t.Errorf("validateRequest = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAdmit: a valid request starts a sub-agent only for a turn in flight
// on the very process that asked, naming a narvi_task call of the turn in
// flight that holds no sub-agent yet, within the bounds: at most AtOnce
// running, at most PerTurn started in the turn.
func TestAdmit(t *testing.T) {
	newTurn := func(bounds piruntime.SubAgentBounds, calls ...string) (*Adapter, *live, *turnState) {
		a := newAdapter(Config{}, nil)
		l := &live{mode: piruntime.ModeBuild}
		ts := newTurnState(testCmd(), (&collector{}).sink, "anthropic", "claude-haiku-4-5")
		ts.bounds, ts.on = bounds, l
		for _, c := range calls {
			ts.taskCalls[c] = &taskCall{messageID: "msg1.p.1"}
		}
		a.turn = ts
		return a, l, ts
	}
	req := func(call string) string { return subRequest(call, "explore", "look", "do it") }

	t.Run("a turn in flight", func(t *testing.T) {
		a, l, ts := newTurn(piruntime.DefaultSubAgentBounds(), "c1")
		sa, reason := a.admit(l, "d1", req("c1"))
		if sa == nil {
			t.Fatalf("refused: %s", reason)
		}
		if sa.parentMessageID != "msg1.p.1" || sa.ts.lane != "s1" || sa.ts.subTaskID != sa.id || sa.ts.parent != ts {
			t.Errorf("sub-agent %+v", sa)
		}
		if again, reason := a.admit(l, "d2", req("c1")); again != nil || reason != refuseCall {
			t.Errorf("a second request for the same call: %v, %q, want refused", again, reason)
		}
	})
	t.Run("no turn in flight", func(t *testing.T) {
		a, l, _ := newTurn(piruntime.DefaultSubAgentBounds(), "c1")
		a.turn = nil
		if sa, reason := a.admit(l, "d1", req("c1")); sa != nil || reason != refuseNoTurn {
			t.Errorf("admit = %v, %q, want %q", sa, reason, refuseNoTurn)
		}
	})
	t.Run("another process than the turn's", func(t *testing.T) {
		a, _, _ := newTurn(piruntime.DefaultSubAgentBounds(), "c1")
		if sa, reason := a.admit(&live{mode: piruntime.ModeBuild}, "d1", req("c1")); sa != nil || reason != refuseNoTurn {
			t.Errorf("admit = %v, %q, want %q", sa, reason, refuseNoTurn)
		}
	})
	for _, end := range []struct {
		name string
		edit func(*turnState)
	}{
		{"a stopped turn", func(ts *turnState) { ts.stopRequested = true }},
		{"a finalized turn", func(ts *turnState) { ts.finalized = true }},
		{"a draining turn", func(ts *turnState) { ts.subClosed = true }},
	} {
		t.Run(end.name, func(t *testing.T) {
			a, l, ts := newTurn(piruntime.DefaultSubAgentBounds(), "c1")
			end.edit(ts)
			if sa, reason := a.admit(l, "d1", req("c1")); sa != nil || reason != refuseNoTurn {
				t.Errorf("admit = %v, %q, want %q", sa, reason, refuseNoTurn)
			}
		})
	}
	t.Run("a call the turn never made", func(t *testing.T) {
		a, l, _ := newTurn(piruntime.DefaultSubAgentBounds(), "c1")
		if sa, reason := a.admit(l, "d1", req("c9")); sa != nil || reason != refuseCall {
			t.Errorf("admit = %v, %q, want %q", sa, reason, refuseCall)
		}
	})
	t.Run("a malformed request", func(t *testing.T) {
		a, l, _ := newTurn(piruntime.DefaultSubAgentBounds(), "c1")
		if sa, reason := a.admit(l, "d1", subRequest("c1", "general", "look", "")); sa != nil || reason != refusePrompt {
			t.Errorf("admit = %v, %q, want %q", sa, reason, refusePrompt)
		}
	})
	t.Run("the bounds", func(t *testing.T) {
		a, l, ts := newTurn(piruntime.SubAgentBounds{AtOnce: 2, PerTurn: 3}, "c1", "c2", "c3", "c4", "c5")
		for _, c := range []string{"c1", "c2"} {
			if sa, reason := a.admit(l, "d-"+c, req(c)); sa == nil {
				t.Fatalf("%s refused: %s", c, reason)
			}
		}
		if sa, reason := a.admit(l, "d-c3", req("c3")); sa != nil || reason != refuseAtOnce(2) {
			t.Fatalf("a third at once: %v, %q, want %q", sa, reason, refuseAtOnce(2))
		}
		ts.subRunning-- // one exited
		if sa, reason := a.admit(l, "d-c3", req("c3")); sa == nil {
			t.Fatalf("c3 refused once one exited: %s", reason)
		}
		ts.subRunning = 0
		if sa, reason := a.admit(l, "d-c4", req("c4")); sa != nil || reason != refusePerTurn(3) {
			t.Fatalf("a fourth in the turn: %v, %q, want %q", sa, reason, refusePerTurn(3))
		}
		if len(ts.subs) != 3 {
			t.Errorf("the turn holds %d sub-agents, want 3", len(ts.subs))
		}
	})
}

// subRig is a fake turn whose primary calls narvi_task once (call c1,
// dialog d1) and whose sub-agent answers SUB.
type subRig struct {
	*fakeRig
	t *testing.T
	// sub plays the sub-agent's run, given its prompt's text.
	sub func(text string) []string
	// afterRequest, when set, runs the primary's part after its request
	// itself, instead of the answer driving it.
	afterRequest bool
	// subEdit edits the sub-agent's fake.
	subEdit func(*fakeProc)
}

const (
	subPromptText = "SUB-PROMPT"
	toolUseEnd    = `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"c1","name":"narvi_task","arguments":{}}],"usage":{"input":5,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":6,"cost":{"total":0.02}}}}`
	taskStart     = `{"type":"tool_execution_start","toolCallId":"c1","toolName":"narvi_task","args":{"type":"explore","description":"look around","prompt":"SUB-PROMPT"}}`
	subEnd        = `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"SUB"}],"usage":{"input":7,"output":3,"cacheRead":0,"cacheWrite":0,"totalTokens":10,"cost":{"total":0.03}}}}`
	// subStreaming is a sub-agent message in flight, its usage reported
	// so far, which never ends.
	subStreaming = `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"wor"},"usage":{"input":9,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":11,"cost":{"total":0.04}}}`
)

// taskEnd is the primary's narvi_task call ending with text.
func taskEnd(text string, isError bool) string {
	data, _ := json.Marshal(map[string]any{
		"type": "tool_execution_end", "toolCallId": "c1", "toolName": "narvi_task",
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}, "isError": isError,
	})
	return string(data)
}

func newSubRig(t *testing.T, opts ...func(*Config)) *subRig {
	t.Helper()
	r := &subRig{t: t, sub: func(string) []string { return []string{assistantStart, subEnd, settled} }}
	opts = append([]func(*Config){func(c *Config) { c.Timeouts.SubAgentDrain = 10 * time.Second }}, opts...)
	r.fakeRig = newFakeRig(t, func(text string) []string {
		if text == subPromptText {
			return r.sub(text)
		}
		return []string{assistantStart, toolUseEnd, taskStart, dialogLine("d1", subRequest("c1", "explore", "look around", subPromptText))}
	}, opts...)
	r.edit = func(f *fakeProc) {
		if f.cfg.OnDialog == nil {
			f.lastText = "SUB-ANSWER"
			if r.subEdit != nil {
				r.subEdit(f)
			}
			return
		}
		f.onAnswer = func(_ string, fields map[string]any) {
			if r.afterRequest {
				return
			}
			text, isError := "cancelled", true
			if v, ok := fields["value"].(string); ok {
				var ans struct {
					OK   bool   `json:"ok"`
					Text string `json:"text"`
				}
				_ = json.Unmarshal([]byte(v), &ans)
				text, isError = ans.Text, !ans.OK
			}
			f.emit(taskEnd(text, isError), assistantStart, assistantEnd, settled)
		}
	}
	return r
}

// primary is the turn's primary fake, and subs its sub-agents'.
func (r *subRig) primary() *fakeProc {
	for _, f := range r.procs() {
		if f.cfg.OnDialog != nil {
			return f
		}
	}
	return nil
}

func (r *subRig) subs() []*fakeProc {
	var out []*fakeProc
	for _, f := range r.procs() {
		if f.cfg.OnDialog == nil {
			out = append(out, f)
		}
	}
	return out
}

// answers are the primary's dialog answers.
func (f *fakeProc) dialogAnswers() []dialogAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.answers)
}

// lanes splits events by lane: "" is the turn's own, any other key a
// sub-agent's subTaskId.
func lanes(events []any) map[string][]any {
	out := map[string][]any{}
	for _, ev := range events {
		lane := ""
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
		}
		if id != nil {
			lane = *id
		}
		out[lane] = append(out[lane], ev)
	}
	return out
}

// indexOf is the index of the first event f matches, -1 for none.
func indexOf(events []any, f func(any) bool) int {
	return slices.IndexFunc(events, f)
}

// TestSubAgent_FansOutWithinTheTurn: a narvi_task request starts a
// sub-agent in the turn's mode, with its type's tools within the mode and
// never narvi_task, on a fresh session, with the turn's model and effort,
// and its dialogs left to be answered cancelled (no handler). Its events
// carry its subTaskId under ids of its own lane, every one stored where
// the control plane anchors it; sub_task_start names its label, parent
// message, parent call and type; at its settle its sub_task_finish, then
// the answer with its last text, then its Stop; its spend is the turn's,
// and every event of it precedes the turn's execution_complete. It runs on
// the primary's credentials: its keys, and the ChatGPT link's token.
func TestSubAgent_FansOutWithinTheTurn(t *testing.T) {
	r := newSubRig(t)
	r.creds = piruntime.Credentials{
		APIKeys: []piruntime.APIKey{{Provider: "anthropic", Key: "k1"}},
		ChatGPT: &piruntime.ChatGPTToken{Access: "t1", Expires: 1767225600000},
	}
	cmd := testCmd()
	cmd.PlanMode = true
	effort := "high"
	cmd.Effort = &effort
	events, _, err := r.run(context.Background(), t, cmd)
	if err != nil {
		t.Fatal(err)
	}
	ec := lastComplete(t, events)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %+v", ec)
	}
	assertEndNamesPrompt(t, ec, cmd.MessageId)
	subs := r.subs()
	if len(subs) != 1 {
		t.Fatalf("%d sub-agents spawned, want 1", len(subs))
	}
	sub, primary := subs[0], r.primary()
	if sub.cfg.Profile.Mode != piruntime.ModePlan || !slices.Equal(sub.cfg.Profile.Tools, []string{"read", "grep", "find", "ls"}) {
		t.Errorf("the sub-agent runs in %s with %v, want plan with explore's tools", sub.cfg.Profile.Mode, sub.cfg.Profile.Tools)
	}
	if slices.Contains(sub.cfg.Profile.Tools, piruntime.SubAgentTool) || sub.cfg.OnDialog != nil {
		t.Error("the sub-agent holds narvi_task, or claims its dialogs")
	}
	if sub.cfg.Profile.SessionID == primary.cfg.Profile.SessionID {
		t.Error("the sub-agent runs on the primary's session")
	}
	if sub.cfg.ChatGPT == nil || *sub.cfg.ChatGPT != *r.creds.ChatGPT || !slices.Equal(sub.cfg.Environment.APIKeys, r.creds.APIKeys) {
		t.Errorf("the sub-agent runs on %v and %v, want the primary's %v and %v", sub.cfg.Environment.APIKeys, sub.cfg.ChatGPT, r.creds.APIKeys, r.creds.ChatGPT)
	}
	if !slices.Contains(sub.calls, "set_model anthropic/claude-haiku-4-5@high") {
		t.Errorf("the sub-agent's calls %v select no turn model and effort", sub.calls)
	}
	if !sub.isStopped() {
		t.Error("the sub-agent was not stopped")
	}

	var start sandboxws.SubTaskStart
	iStart := indexOf(events, func(ev any) bool { s, ok := ev.(sandboxws.SubTaskStart); start = s; return ok })
	iFinish := indexOf(events, func(ev any) bool {
		f, ok := ev.(sandboxws.SubTaskFinish)
		return ok && f.SubTaskId == start.SubTaskId && f.Outcome == sandboxws.SubTaskFinishOutcomeCompleted && f.AckId == "sub_task_finish:"+f.MessageId
	})
	if iStart < 0 || iFinish < iStart {
		t.Fatalf("sub_task_start at %d, its completed sub_task_finish at %d: %#v", iStart, iFinish, events)
	}
	if start.SubTaskId != sub.cfg.Profile.SessionID || start.Label != "look around" || start.ParentMessageId != "msg1.p.1" ||
		start.ParentCallId == nil || *start.ParentCallId != "c1" || start.SubAgentType == nil || *start.SubAgentType != "explore" {
		t.Errorf("sub_task_start %+v", start)
	}
	byLane := lanes(events)
	laneEvents := byLane[start.SubTaskId]
	if len(laneEvents) == 0 {
		t.Fatal("no event carries the sub-agent's subTaskId")
	}
	for _, ev := range laneEvents {
		if s, ok := ev.(sandboxws.StepStart); ok && !strings.HasPrefix(s.MessageId, "msg1.s1.") {
			t.Errorf("the sub-agent's step_start %s is not under its lane's ids", s.MessageId)
		}
	}
	var stored float64
	for _, lane := range byLane {
		stored += checkTimeline(t, lane)
	}
	want := 0.02 + 0.01 + 0.03
	if stored < want-1e-9 || stored > want+1e-9 {
		t.Errorf("the stored rows add up to %v, want the turn's and the sub-agent's %v", stored, want)
	}
	// The answer is the sub-agent's last text, and its tool_result
	// follows the sub-agent's end.
	answers := primary.dialogAnswers()
	if len(answers) != 1 || answers[0].id != "d1" || answers[0].fields["value"] != `{"ok":true,"text":"SUB-ANSWER"}` {
		t.Fatalf("answers %+v", answers)
	}
	iResult := indexOf(events, func(ev any) bool { res, ok := ev.(sandboxws.ToolResult); return ok && res.CallId == "c1" })
	if iResult < iFinish {
		t.Errorf("the narvi_task result (%d) precedes the sub-agent's sub_task_finish (%d)", iResult, iFinish)
	}
	if st := r.adapter.Stats(); st.SubAgents != 1 || st.SubAgentRefusals != 0 || st.SubAgentsKilled != 0 {
		t.Errorf("stats %+v", st)
	}
}

// TestSubAgent_ModelRefusedFailsOnlyTheRequest: a sub-agent whose model is
// refused never announces itself; the request is answered failed and the
// turn goes on to complete.
func TestSubAgent_ModelRefusedFailsOnlyTheRequest(t *testing.T) {
	r := newSubRig(t)
	r.subEdit = func(f *fakeProc) { f.setModelErr = &piproc.RPCError{Command: "set_model", Message: "no"} }
	events, _, err := r.run(context.Background(), t, testCmd())
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %+v", ec)
	}
	for _, ev := range events {
		switch ev.(type) {
		case sandboxws.SubTaskStart, sandboxws.SubTaskFinish:
			t.Errorf("a sub-agent whose model was refused sent %T", ev)
		}
	}
	answers := r.primary().dialogAnswers()
	if len(answers) != 1 || answers[0].fields["value"] != `{"ok":false,"text":"narvi_task: the sub-agent's model anthropic/claude-haiku-4-5 at effort `+piDefaultLevel(t, "anthropic/claude-haiku-4-5")+` was refused"}` {
		t.Errorf("answers %+v", answers)
	}
	if subs := r.subs(); len(subs) != 1 || !subs[0].isStopped() {
		t.Error("the sub-agent whose model was refused was not stopped")
	}
}

// TestSubAgent_StoppedWhenItsCallEnds: a narvi_task call that ends while
// its sub-agent runs (the turn aborted the call) stops the sub-agent at
// once, before the turn goes on, never only at the turn's end; the spend
// its message in flight reported is recorded unpriced, and its
// sub_task_finish, cancelled, precedes the turn's execution_complete.
func TestSubAgent_StoppedWhenItsCallEnds(t *testing.T) {
	r := newSubRig(t)
	r.afterRequest = true
	streaming := make(chan struct{})
	var once sync.Once
	r.sub = func(string) []string {
		once.Do(func() { close(streaming) })
		return []string{assistantStart, subStreaming}
	}
	var g errgroup.Group
	var events []any
	g.Go(func() error {
		var err error
		events, _, err = r.run(context.Background(), t, testCmd())
		return err
	})
	select {
	case <-streaming:
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-agent never started")
	}
	primary := r.primary()
	primary.emit(taskEnd("cancelled", true))
	deadline := time.Now().Add(5 * time.Second)
	for len(r.subs()) == 0 || !r.subs()[0].isStopped() {
		if time.Now().After(deadline) {
			primary.emit(assistantStart, assistantEnd, settled)
			_ = g.Wait()
			t.Fatal("the sub-agent was not stopped when its call ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
	primary.emit(assistantStart, assistantEnd, settled)
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	lastComplete(t, events)
	var unpriced *sandboxws.StepFinish
	for _, ev := range events {
		if sf, ok := ev.(sandboxws.StepFinish); ok && sf.SubTaskId != nil {
			unpriced = &sf
		}
	}
	if unpriced == nil || unpriced.Cost.Usd != nil || unpriced.Cost.Tokens.Input != 9 || unpriced.Cost.Tokens.Output != 2 {
		t.Errorf("the sub-agent's spend in flight is %+v, want 9 in, 2 out, unpriced", unpriced)
	}
	if indexOf(events, func(ev any) bool {
		f, ok := ev.(sandboxws.SubTaskFinish)
		return ok && f.Outcome == sandboxws.SubTaskFinishOutcomeCancelled
	}) < 0 {
		t.Errorf("no cancelled sub_task_finish: %#v", events)
	}
}

// TestSubAgent_DrainBound: a turn's end waits for its sub-agents to exit
// up to the drain's bound; one whose reaper does not exit by then is
// killed, its lane ended cancelled with the spend it reported (unpriced,
// its message never ended), all before the turn's execution_complete.
func TestSubAgent_DrainBound(t *testing.T) {
	const drain = 300 * time.Millisecond
	r := newSubRig(t, func(c *Config) { c.Timeouts.SubAgentDrain = drain })
	r.afterRequest = true
	streaming := make(chan struct{})
	var once sync.Once
	r.sub = func(string) []string {
		once.Do(func() { close(streaming) })
		return []string{assistantStart, subStreaming}
	}
	r.subEdit = func(f *fakeProc) { f.stopHangs = true }
	// Released before the adapter's Close, so a turn that did not drain
	// fails on its events rather than hanging in its cleanup.
	t.Cleanup(func() {
		for _, f := range r.subs() {
			_ = f.Kill()
		}
	})
	var g errgroup.Group
	var events []any
	g.Go(func() error {
		var err error
		events, _, err = r.run(context.Background(), t, testCmd())
		return err
	})
	select {
	case <-streaming:
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-agent never started")
	}
	// Let its message in flight be translated before the turn is stopped.
	time.Sleep(50 * time.Millisecond)
	began := time.Now()
	if err := r.adapter.Stop(context.Background(), sandboxws.Stop{}); err != nil {
		t.Fatal(err)
	}
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	ec := lastComplete(t, events)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCancelled {
		t.Errorf("outcome %+v", ec)
	}
	if took < drain {
		t.Errorf("the turn ended %v after its stop, before the drain's %v", took, drain)
	}
	sub := r.subs()[0]
	sub.mu.Lock()
	killed := sub.killed
	sub.mu.Unlock()
	if !killed || r.adapter.Stats().SubAgentsKilled != 1 {
		t.Errorf("the sub-agent's reaper killed %v, stats %+v", killed, r.adapter.Stats())
	}
	iSpend := indexOf(events, func(ev any) bool {
		sf, ok := ev.(sandboxws.StepFinish)
		return ok && sf.SubTaskId != nil && sf.Cost.Usd == nil && sf.Cost.Tokens.Input == 9
	})
	iFinish := indexOf(events, func(ev any) bool {
		f, ok := ev.(sandboxws.SubTaskFinish)
		return ok && f.Outcome == sandboxws.SubTaskFinishOutcomeCancelled
	})
	if iSpend < 0 || iFinish < iSpend {
		t.Errorf("the killed sub-agent's spend at %d, its sub_task_finish at %d: %#v", iSpend, iFinish, events)
	}
}

// TestLane_EventsAndSpendAreTheTurns: a sub-agent's lane tags every event
// with its subTaskId under ids of its own lane, counts its spend in its
// turn's running total (what the review-cost budget reads), and sends
// nothing once its turn has ended.
func TestLane_EventsAndSpendAreTheTurns(t *testing.T) {
	c := &collector{}
	turn := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
	lane := turn.newLane(2, "sub-2")
	var rec record
	for _, line := range []string{assistantStart, subEnd} {
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		lane.handle(rec)
	}
	turn.mu.Lock()
	spent := turn.spentUSD
	turn.mu.Unlock()
	if spent < 0.03-1e-9 || spent > 0.03+1e-9 {
		t.Errorf("the turn's running spend is %v, want the sub-agent's 0.03", spent)
	}
	events := c.payloads()
	if len(events) != 3 {
		t.Fatalf("events %#v, want step_start, token, step_finish", events)
	}
	for _, ev := range events {
		var id *string
		var msg string
		switch e := ev.(type) {
		case sandboxws.StepStart:
			id, msg = e.SubTaskId, e.MessageId
		case sandboxws.Token:
			id, msg = e.SubTaskId, e.MessageId
		case sandboxws.StepFinish:
			id, msg = e.SubTaskId, e.MessageId
		}
		if id == nil || *id != "sub-2" || !strings.HasPrefix(msg, "msg1.s2.") {
			t.Errorf("%T under %s, subTaskId %v: want sub-2's lane", ev, msg, id)
		}
	}
	turn.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCompleted})
	n := len(c.payloads())
	if err := json.Unmarshal([]byte(assistantStart), &rec); err != nil {
		t.Fatal(err)
	}
	lane.handle(rec)
	lane.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled})
	if got := c.payloads(); len(got) != n {
		t.Errorf("the lane sent %#v after its turn's execution_complete", got[n:])
	}
}

// TestSubAgent_ExitedOnItsOwn: a sub-agent whose process exits mid-run
// ends failed, the spend its message in flight reported recorded
// unpriced; the request is answered failed, the process is still stopped
// so its slot is handed back, and the turn goes on to complete.
func TestSubAgent_ExitedOnItsOwn(t *testing.T) {
	r := newSubRig(t)
	streaming := make(chan struct{})
	var once sync.Once
	r.sub = func(string) []string {
		once.Do(func() { close(streaming) })
		return []string{assistantStart, subStreaming}
	}
	var g errgroup.Group
	var events []any
	g.Go(func() error {
		var err error
		events, _, err = r.run(context.Background(), t, testCmd())
		return err
	})
	select {
	case <-streaming:
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-agent never started")
	}
	time.Sleep(50 * time.Millisecond)
	r.subs()[0].die()
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Errorf("outcome %+v", ec)
	}
	if !r.subs()[0].isStopped() {
		t.Error("the sub-agent that exited was never stopped: its slot is never handed back")
	}
	answers := r.primary().dialogAnswers()
	if len(answers) != 1 || answers[0].fields["value"] != `{"ok":false,"text":"`+failExited+`"}` {
		t.Errorf("answers %+v", answers)
	}
	if indexOf(events, func(ev any) bool {
		f, ok := ev.(sandboxws.SubTaskFinish)
		return ok && f.Outcome == sandboxws.SubTaskFinishOutcomeFailed
	}) < 0 {
		t.Errorf("no failed sub_task_finish: %#v", events)
	}
	if indexOf(events, func(ev any) bool {
		sf, ok := ev.(sandboxws.StepFinish)
		return ok && sf.SubTaskId != nil && sf.Cost.Usd == nil && sf.Cost.Tokens.Input == 9
	}) < 0 {
		t.Errorf("the spend in flight was not recorded unpriced: %#v", events)
	}
}

// answerOf decodes one dialog answer: ok and text, or cancelled.
func answerOf(t *testing.T, a dialogAnswer) (ok bool, text string, cancelled bool) {
	t.Helper()
	if c, _ := a.fields["cancelled"].(bool); c {
		return false, "", true
	}
	v, _ := a.fields["value"].(string)
	var ans struct {
		OK   bool   `json:"ok"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(v), &ans); err != nil {
		t.Fatalf("answer %+v is not {ok, text}: %v", a, err)
	}
	return ans.OK, ans.Text, false
}

// subFinish is the turn's one sub_task_finish.
func subFinish(t *testing.T, events []any) sandboxws.SubTaskFinish {
	t.Helper()
	var found []sandboxws.SubTaskFinish
	for _, ev := range events {
		if f, ok := ev.(sandboxws.SubTaskFinish); ok {
			found = append(found, f)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d sub_task_finish, want 1: %#v", len(found), events)
	}
	return found[0]
}

// TestSubAgent_AnswerAgreesWithItsEnd: a sub-agent that settled but whose
// last text cannot be read did not complete: its sub_task_finish says
// failed and its answer is an error the model can act on, never a
// completion with no text. When its process dies right after its settle,
// as its text is asked for, its answer is what its sub_task_finish says,
// whichever saw the end first. The event stream and the tool result never
// disagree.
func TestSubAgent_AnswerAgreesWithItsEnd(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*fakeProc)
		runs int
		want []string
	}{
		{"its text cannot be read", func(f *fakeProc) { f.lastTextErr = errors.New("no answer") }, 1, []string{failLastText}},
		{"its process dies right after its settle", func(f *fakeProc) { f.dieOnLastText = true }, 20, []string{failLastText, failExited}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range tc.runs {
				r := newSubRig(t)
				r.subEdit = tc.edit
				events, _, err := r.run(context.Background(), t, testCmd())
				if err != nil {
					t.Fatal(err)
				}
				if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
					t.Fatalf("outcome %+v: the turn itself goes on", ec)
				}
				finish := subFinish(t, events)
				answers := r.primary().dialogAnswers()
				if len(answers) != 1 {
					t.Fatalf("answers %+v", answers)
				}
				ok, text, cancelled := answerOf(t, answers[0])
				if finish.Outcome != sandboxws.SubTaskFinishOutcomeFailed || ok || cancelled || !slices.Contains(tc.want, text) {
					t.Fatalf("sub_task_finish %s, answer ok %v %q (cancelled %v): want failed, and ok false with one of %q",
						finish.Outcome, ok, text, cancelled, tc.want)
				}
			}
		})
	}
}

// TestSubAgent_PrimaryDiesMidCall: a turn whose primary process dies while
// its narvi_task call waits (no tool_execution_end, no Stop) ends at once:
// its drain cancels the sub-agent, which is aborted and stopped through
// its reaper, never left to the drain's bound and killed.
func TestSubAgent_PrimaryDiesMidCall(t *testing.T) {
	const drain = 5 * time.Second
	r := newSubRig(t, func(c *Config) { c.Timeouts.SubAgentDrain = drain })
	r.afterRequest = true
	streaming := make(chan struct{})
	var once sync.Once
	r.sub = func(string) []string {
		once.Do(func() { close(streaming) })
		return []string{assistantStart, subStreaming}
	}
	var g errgroup.Group
	var events []any
	g.Go(func() error {
		var err error
		events, _, err = r.run(context.Background(), t, testCmd())
		return err
	})
	select {
	case <-streaming:
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-agent never started")
	}
	began := time.Now()
	r.primary().die()
	if err := g.Wait(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took >= drain/2 {
		t.Errorf("the turn ended %v after its primary died, not at once (drain %v)", took, drain)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed {
		t.Errorf("outcome %+v", ec)
	}
	if st := r.adapter.Stats(); st.SubAgentsKilled != 0 {
		t.Errorf("stats %+v: the sub-agent was killed at the drain's bound, not stopped", st)
	}
	sub := r.subs()[0]
	if !sub.isStopped() || slices.Index(sub.calls, "abort") < 0 {
		t.Errorf("the sub-agent was not aborted and stopped: calls %v, stopped %v", sub.calls, sub.isStopped())
	}
	if f := subFinish(t, events); f.Outcome != sandboxws.SubTaskFinishOutcomeCancelled {
		t.Errorf("sub_task_finish %+v, want cancelled", f)
	}
}

// taskCallLines are the primary's records for its n-th narvi_task call,
// cN, asking through dialog dN.
func taskCallLines(n int) []string {
	call := "c" + strconv.Itoa(n)
	end, _ := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "provider": "anthropic", "model": "claude-haiku-4-5", "stopReason": "toolUse",
		"content": []any{map[string]any{"type": "toolCall", "id": call, "name": "narvi_task", "arguments": map[string]any{}}},
		"usage":   map[string]any{"input": 5, "output": 1, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 6, "cost": map[string]any{"total": 0.02}},
	}})
	start, _ := json.Marshal(map[string]any{"type": "tool_execution_start", "toolCallId": call, "toolName": "narvi_task", "args": map[string]any{}})
	return []string{assistantStart, string(end), string(start), dialogLine("d"+strconv.Itoa(n), subRequest(call, "explore", "task "+strconv.Itoa(n), subPromptText))}
}

// TestSubAgent_SequentialWithinTheBounds: under the default bounds (4 at
// once, 16 per turn), five sub-agents one after another are all admitted:
// one that has ended no longer counts against those at once.
func TestSubAgent_SequentialWithinTheBounds(t *testing.T) {
	const calls = 5
	r := newSubRig(t)
	base := r.edit
	r.edit = func(f *fakeProc) {
		base(f)
		if f.cfg.OnDialog == nil {
			return
		}
		var mu sync.Mutex
		answered := 0
		f.onAnswer = func(id string, _ map[string]any) {
			mu.Lock()
			answered++
			n := answered
			mu.Unlock()
			end, _ := json.Marshal(map[string]any{
				"type": "tool_execution_end", "toolCallId": "c" + strings.TrimPrefix(id, "d"), "toolName": "narvi_task",
				"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "done"}}}, "isError": false,
			})
			f.emit(string(end))
			if n < calls {
				f.emit(taskCallLines(n + 1)...)
				return
			}
			f.emit(assistantStart, assistantEnd, settled)
		}
	}
	events, _, err := r.run(context.Background(), t, testCmd())
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %+v", ec)
	}
	answers := r.primary().dialogAnswers()
	if len(answers) != calls {
		t.Fatalf("%d answers, want %d", len(answers), calls)
	}
	for i, a := range answers {
		if ok, text, _ := answerOf(t, a); !ok {
			t.Errorf("request %d answered %q: want each admitted and answered", i+1, text)
		}
	}
	if st := r.adapter.Stats(); st.SubAgents != calls || st.SubAgentRefusals != 0 {
		t.Errorf("stats %+v: want %d sub-agents, none refused", st, calls)
	}
}

// TestDrain_ClosesTheTurnToNewSubAgents: once a turn's drain has begun, a
// request is refused, while the drain waits for a sub-agent and after it,
// even when nothing else (a stop, the turn's end) refuses it: the drain
// runs on the sandbox agent's own shutdown while the primary's consumer
// still handles what pi wrote.
func TestDrain_ClosesTheTurnToNewSubAgents(t *testing.T) {
	newTurn := func() (*Adapter, *live, *turnState) {
		a := newAdapter(Config{Timeouts: piproc.Timeouts{SubAgentDrain: 5 * time.Second}}, nil)
		l := &live{mode: piruntime.ModeBuild}
		ts := newTurnState(testCmd(), (&collector{}).sink, "anthropic", "claude-haiku-4-5")
		ts.bounds, ts.on = piruntime.DefaultSubAgentBounds(), l
		for _, c := range []string{"c1", "c2"} {
			ts.taskCalls[c] = &taskCall{messageID: "msg1.p.1"}
		}
		a.turn = ts
		return a, l, ts
	}
	req := func(call string) string { return subRequest(call, "explore", "look", "do it") }

	t.Run("after it", func(t *testing.T) {
		a, l, ts := newTurn()
		a.drainSubAgents(ts)
		if sa, reason := a.admit(l, "d2", req("c2")); sa != nil || reason != refuseNoTurn {
			t.Errorf("admit after the drain = %v, %q, want %q", sa, reason, refuseNoTurn)
		}
	})
	t.Run("while it waits", func(t *testing.T) {
		a, l, ts := newTurn()
		running, reason := a.admit(l, "d1", req("c1"))
		if running == nil {
			t.Fatalf("refused: %s", reason)
		}
		var g errgroup.Group
		g.Go(func() error {
			a.drainSubAgents(ts)
			return nil
		})
		select {
		case <-running.cancelled:
		case <-time.After(5 * time.Second):
			t.Fatal("the drain never cancelled the running sub-agent")
		}
		sa, reason := a.admit(l, "d2", req("c2"))
		a.subAgentEnded(running)
		_ = g.Wait()
		if sa != nil || reason != refuseNoTurn {
			t.Errorf("admit during the drain = %v, %q, want %q", sa, reason, refuseNoTurn)
		}
	})
}
