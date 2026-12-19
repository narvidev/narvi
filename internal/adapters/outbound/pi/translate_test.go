package pi

import (
	"bufio"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

const testSession = "6b1a4b1a-9b1a-4b1c-9e2e-6b1a9b1a4b1a"

// collector is a sink keeping every event.
type collector struct {
	mu     sync.Mutex
	events []ports.AgentEvent
}

func (c *collector) sink(ev ports.AgentEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *collector) payloads() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]any, 0, len(c.events))
	for _, ev := range c.events {
		out = append(out, ev.Payload)
	}
	return out
}

func testCmd() sandboxws.Prompt {
	return sandboxws.Prompt{Type: "prompt", MessageId: "msg1", SessionId: testSession, Gen: 3, Text: "hi"}
}

// replay feeds a fixture's records through a fresh turn.
func replay(t *testing.T, name string) (*turnState, *collector, bool) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	c := &collector{}
	ts := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
	settled, aborted := false, false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		var rec record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s, a := ts.handle(rec); s {
			settled, aborted = true, a
		}
	}
	if !settled {
		t.Fatalf("%s holds no agent_settled", name)
	}
	return ts, c, aborted
}

// TestTranslate replays records the real pi wrote (testdata, captured by
// the real-binary tests with -update) and checks the mapping: one
// step_start and one step_finish per assistant message, under ids
// ascending within the turn; tokens cumulative per text block; tool calls
// and results under the message calling them, inside its step: its
// step_finish is held until the tools it called have returned, though pi
// runs them after its message_end; their input verbatim;
// nothing from thinking or tool-call deltas; and the outcome.
func TestTranslate(t *testing.T) {
	ts, c, aborted := replay(t, "plain")
	if aborted {
		t.Fatal("the plain fixture settled aborted")
	}
	var kinds []string
	var lastStep string
	for _, p := range c.payloads() {
		switch e := p.(type) {
		case sandboxws.StepStart:
			kinds = append(kinds, "step_start")
			if e.StepId != e.MessageId+".s" || !strings.HasPrefix(e.MessageId, "msg1.p.") || e.MessageId <= lastStep {
				t.Errorf("step_start %+v: ids not minted ascending under the prompt's", e)
			}
			lastStep = e.MessageId
			if e.SessionId != testSession || e.Gen != 3 {
				t.Errorf("step_start carries session %s gen %d", e.SessionId, e.Gen)
			}
		case sandboxws.ToolCall:
			kinds = append(kinds, "tool_call:"+e.ToolName)
			if e.MessageId != lastStep || e.CallId == "" || e.Input["path"] != "fixture.txt" {
				t.Errorf("tool_call %+v", e)
			}
		case sandboxws.ToolResult:
			kinds = append(kinds, "tool_result")
			if e.MessageId != lastStep || e.IsError {
				t.Errorf("tool_result %+v", e)
			}
			if _, ok := e.Output["content"]; !ok {
				t.Errorf("tool_result output %v lacks content", e.Output)
			}
		case sandboxws.Token:
			kinds = append(kinds, "token")
			if e.MessageId != lastStep+".t0" || e.Text != "PLAIN-ANSWER" {
				t.Errorf("token %+v", e)
			}
		case sandboxws.StepFinish:
			kinds = append(kinds, "step_finish")
			if e.StepId != lastStep+".s" || e.Cost.Tokens.Input+e.Cost.Tokens.Output == 0 || e.Cost.Usd == nil {
				t.Errorf("step_finish %+v: want this message's priced usage", e)
			}
		default:
			t.Errorf("unexpected %T", p)
		}
	}
	want := []string{"step_start", "tool_call:read", "tool_result", "step_finish", "step_start", "token", "step_finish"}
	if !reflect.DeepEqual(kinds, want) {
		t.Errorf("events = %v, want %v", kinds, want)
	}
	if stored := checkTimeline(t, c.payloads()); stored == 0 || stored != ts.spentUSD {
		t.Errorf("stored step_finish rows add up to %v, the turn spent %v", stored, ts.spentUSD)
	}
	if out := ts.settleOutcome(false, "1.8.0", "sbx"); out.result != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Errorf("outcome = %+v, want completed", out)
	}
}

// TestTranslate_Records covers the records the fixture does not: deltas,
// an end with no start, compaction, a failed compaction, usage entries,
// tool results carrying usage, retries, and records the turn ignores.
func TestTranslate_Records(t *testing.T) {
	u := `{"input":10,"output":2,"cacheRead":3,"cacheWrite":0,"totalTokens":15,"cost":{"total":0.5}}`
	lines := []string{
		`{"type":"agent_start"}`,
		`{"type":"message_start","message":{"role":"user","content":"hi"}}`,
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_update","usage":` + u + `,"assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"hmm"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"Hel"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":1,"delta":"lo"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"toolcall_delta","contentIndex":2,"delta":"{"}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":1,"content":"Hello!"}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Hello!"}],"usage":` + u + `}}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"t1","usage":` + u + `}}`,
		`{"type":"compaction_end","reason":"overflow","result":{"summary":"s","usage":` + u + `},"aborted":false,"willRetry":true}`,
		`{"type":"compaction_end","reason":"threshold","aborted":false,"errorMessage":"no room"}`,
		`{"type":"compaction_end","reason":"threshold","aborted":true}`,
		`{"type":"entry_appended","entry":{"type":"usage","kind":"cache_warm","provider":"anthropic","model":"claude-haiku-4-5","usage":` + u + `}}`,
		`{"type":"entry_appended","entry":{"type":"custom","data":{}}}`,
		`{"type":"queue_update","steering":[],"followUp":[]}`,
		`{"type":"thinking_level_changed","level":"low"}`,
		`{"type":"agent_end","messages":[],"willRetry":false}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"orphan"}],"usage":` + u + `}}`,
		`{"type":"agent_settled","aborted":false}`,
	}
	c := &collector{}
	ts := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
	var settled bool
	for _, l := range lines {
		var rec record
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatal(err)
		}
		if s, _ := ts.handle(rec); s {
			settled = true
		}
	}
	if !settled {
		t.Fatal("no settle")
	}
	var got []string
	for _, p := range c.payloads() {
		switch e := p.(type) {
		case sandboxws.StepStart:
			got = append(got, "start "+e.MessageId)
		case sandboxws.Token:
			got = append(got, "token "+e.MessageId+" "+e.Text)
		case sandboxws.StepFinish:
			got = append(got, "finish "+e.MessageId+" "+e.StepId)
		case sandboxws.Warning:
			got = append(got, "warning "+e.Message)
		default:
			got = append(got, "other")
		}
	}
	want := []string{
		"start msg1.p.1",
		"token msg1.p.1.t1 Hel",
		"token msg1.p.1.t1 Hello!",
		"finish msg1.p.1 msg1.p.1.s",
		"finish msg1.p.1 msg1.p.r1",
		"finish msg1.p.1 msg1.p.c1",
		"warning " + overflowWarning,
		"warning pi: compaction failed: no room",
		"finish msg1.p.1 msg1.p.u1",
		"start msg1.p.2",
		"token msg1.p.2.t0 orphan",
		"finish msg1.p.2 msg1.p.2.s",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events =\n  %q\nwant\n  %q", got, want)
	}
	if out := ts.settleOutcome(false, "1.8.0", "sbx-1"); out.result != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Errorf("outcome %+v, want completed", out)
	}
	checkSpend(t, ts, c.payloads(), 2.5)
}

// TestTranslate_TokenFrames: a text part reaches the sink in at most two
// frames, as OpenCode's adapter sends it (§6.1, "Stored `token` frames"):
// its text at its first non-empty delta, then its whole text at its
// text_end, before any later part's; a part whose text_end never comes
// gets its whole text once when its message ends, is left by a message pi
// starts anew, or is cut short by the turn's end; a sub-agent's lane
// sends the same frames under its subTaskId. Each row lists the frames
// in the order they were sent, each as "<part> <text>".
func TestTranslate_TokenFrames(t *testing.T) {
	const start = `{"type":"message_start","message":{"role":"assistant","content":[]}}`
	delta := func(i int, d string) string {
		return `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":` + strconv.Itoa(i) + `,"delta":"` + d + `"}}`
	}
	textEnd := func(i int, text string) string {
		return `{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":` + strconv.Itoa(i) + `,"content":"` + text + `"}}`
	}
	end := func(content string) string {
		return `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":` + content + `,"usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"total":0.01}}}}`
	}
	tests := []struct {
		name  string
		lines []string
		// lane runs the lines on a sub-agent's lane; finalize ends the
		// turn (the lane) after them, cut short.
		lane, finalize bool
		want           []string
	}{
		{
			name:  "many deltas give one early frame and the whole text",
			lines: []string{start, delta(0, "The "), delta(0, "quick "), delta(0, "brown "), delta(0, "fox"), textEnd(0, "The quick brown fox"), end(`[{"type":"text","text":"The quick brown fox"}]`)},
			want:  []string{"t0 The ", "t0 The quick brown fox"},
		},
		{
			name:  "the early frame waits for a non-empty delta",
			lines: []string{start, delta(0, ""), delta(0, "ab"), delta(0, "cd"), textEnd(0, "abcd"), end(`[{"type":"text","text":"abcd"}]`)},
			want:  []string{"t0 ab", "t0 abcd"},
		},
		{
			name: "each part's whole text is sent at its own text_end",
			lines: []string{
				start, `{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","contentIndex":0,"delta":"hmm"}}`,
				delta(1, "one "), delta(1, "two"), textEnd(1, "one two"),
				delta(2, "three "), delta(2, "four"), textEnd(2, "three four"),
				end(`[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"one two"},{"type":"text","text":"three four"}]`),
			},
			want: []string{"t1 one ", "t1 one two", "t2 three ", "t2 three four"},
		},
		{
			name:  "a single delta is one frame",
			lines: []string{start, delta(0, "whole"), textEnd(0, "whole"), end(`[{"type":"text","text":"whole"}]`)},
			want:  []string{"t0 whole"},
		},
		{
			name:  "a part with no text_end gets its whole text at its message's end",
			lines: []string{start, delta(0, "ab"), delta(0, "cd"), end(`[{"type":"text","text":"abcd"}]`)},
			want:  []string{"t0 ab", "t0 abcd"},
		},
		{
			name:  "a message end that holds no block for a streamed part keeps its streamed text",
			lines: []string{start, delta(0, "ab"), delta(0, "cd"), end(`[]`)},
			want:  []string{"t0 ab", "t0 abcd"},
		},
		{
			name:  "a message end whose text block is empty keeps the streamed text",
			lines: []string{start, delta(0, "ab"), delta(0, "cd"), end(`[{"type":"text","text":""}]`)},
			want:  []string{"t0 ab", "t0 abcd"},
		},
		{
			name:  "a message end's text is the part's last frame",
			lines: []string{start, delta(0, "Hel"), delta(0, "lo"), textEnd(0, "Hello"), end(`[{"type":"text","text":"Hello!"}]`)},
			want:  []string{"t0 Hel", "t0 Hello", "t0 Hello!"},
		},
		{
			name:     "an aborted part gets its whole text once at the turn's end",
			lines:    []string{start, delta(0, "par"), delta(0, "tial "), delta(0, "answer")},
			finalize: true,
			want:     []string{"t0 par", "t0 partial answer"},
		},
		{
			name:  "a message pi starts anew sends the unended one's text first",
			lines: []string{start, delta(0, "fir"), delta(0, "st"), start, delta(0, "second"), textEnd(0, "second"), end(`[{"type":"text","text":"second"}]`)},
			want:  []string{"t0 fir", "t0 first", "t0 second"},
		},
		{
			name:  "a sub-agent's lane",
			lines: []string{start, delta(0, "su"), delta(0, "b "), delta(0, "answer"), textEnd(0, "sub answer"), end(`[{"type":"text","text":"sub answer"}]`)},
			lane:  true,
			want:  []string{"t0 su", "t0 sub answer"},
		},
		{
			name:     "an aborted part on a sub-agent's lane",
			lines:    []string{start, delta(0, "su"), delta(0, "b")},
			lane:     true,
			finalize: true,
			want:     []string{"t0 su", "t0 sub"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &collector{}
			turn := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
			ts := turn
			if tt.lane {
				ts = turn.newLane(1, "sub-1")
			}
			for _, l := range tt.lines {
				var rec record
				if err := json.Unmarshal([]byte(l), &rec); err != nil {
					t.Fatalf("%s: %v", l, err)
				}
				ts.handle(rec)
			}
			if tt.finalize {
				ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped})
			}
			var got []string
			lastToken, end := -1, -1
			for i, p := range c.payloads() {
				switch e := p.(type) {
				case sandboxws.Token:
					lastToken = i
					wantLane := ts.prefix()
					part := strings.TrimPrefix(e.MessageId, wantLane)
					if dot := strings.LastIndexByte(part, '.'); dot < 0 || !strings.HasPrefix(e.MessageId, wantLane) {
						t.Errorf("token under %q, want one of %s's parts", e.MessageId, wantLane)
					} else {
						part = part[dot+1:]
					}
					if tt.lane != (e.SubTaskId != nil && *e.SubTaskId == "sub-1") {
						t.Errorf("token %q carries subTaskId %v, lane %v", e.Text, e.SubTaskId, tt.lane)
					}
					got = append(got, part+" "+e.Text)
				case sandboxws.StepFinish, sandboxws.SubTaskFinish, sandboxws.ExecutionComplete:
					if end < 0 {
						end = i
					}
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("frames =\n  %q\nwant\n  %q", got, tt.want)
			}
			if end >= 0 && lastToken > end {
				t.Errorf("a token at %d follows the step's end at %d: %#v", lastToken, end, c.payloads())
			}
		})
	}
}

func f64(v float64) *float64 { return &v }

// TestStepFinish_UnpricedRules: usd is pi's own total for a model pi's
// catalogue prices; null, never 0, for one it lists unpriced, one it does
// not list, a report with no total, an aborted or errored message with no
// token, and spend recorded from a message that never ended.
func TestStepFinish_UnpricedRules(t *testing.T) {
	withCost := func(total float64, in, out int) usage {
		u := usage{Input: in, Output: out}
		u.Cost = &struct {
			Total *float64 `json:"total"`
		}{Total: f64(total)}
		return u
	}
	tests := []struct {
		name            string
		u               usage
		provider, model string
		stop            string
		unreported      bool
		want            *float64
	}{
		{"a priced model", withCost(0.25, 100, 10), "anthropic", "claude-haiku-4-5", "stop", false, f64(0.25)},
		{"a priced model reporting zero", withCost(0, 0, 0), "anthropic", "claude-haiku-4-5", "stop", false, f64(0)},
		{"a model listed unpriced", withCost(0, 100, 10), "google", "gemma-4-31b-it", "stop", false, nil},
		{"a model not listed", withCost(0, 100, 10), "anthropic", "claude-from-models-json", "stop", false, nil},
		{"no total", usage{Input: 100}, "anthropic", "claude-haiku-4-5", "stop", false, nil},
		{"aborted with no token", withCost(0, 0, 0), "anthropic", "claude-haiku-4-5", "aborted", false, nil},
		{"errored with no token", withCost(0, 0, 0), "anthropic", "claude-haiku-4-5", "error", false, nil},
		{"aborted after spending", withCost(0.1, 100, 3), "anthropic", "claude-haiku-4-5", "aborted", false, f64(0.1)},
		{"never ended", withCost(0.1, 100, 3), "anthropic", "claude-haiku-4-5", "stop", true, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			unreported := tc.unreported || endedWithoutUsage(tc.stop, tc.u)
			got := stepCost(tc.u, tc.provider, tc.model, unreported, nil)
			switch {
			case tc.want == nil && got.Usd != nil:
				t.Errorf("usd = %v, want null", *got.Usd)
			case tc.want != nil && (got.Usd == nil || *got.Usd != *tc.want):
				t.Errorf("usd = %v, want %v", got.Usd, *tc.want)
			}
			if got.Tokens.Input != tc.u.Input || got.Tokens.Output != tc.u.Output || got.Tokens.Cached == nil {
				t.Errorf("tokens = %+v", got.Tokens)
			}
		})
	}
}

// TestOutcome: aborted is cancelled; a final failed retry or an errored
// last message is failed with the allowlisted diagnostic; no output is
// failed; anything else completed.
func TestOutcome(t *testing.T) {
	tests := []struct {
		name    string
		ts      func() *turnState
		aborted bool
		want    sandboxws.ExecutionCompleteOutcome
		reason  string
	}{
		{"completed", func() *turnState { return &turnState{hasOutput: true, last: message{StopReason: "stop"}} }, false, sandboxws.ExecutionCompleteOutcomeCompleted, ""},
		{"aborted", func() *turnState { return &turnState{hasOutput: true} }, true, sandboxws.ExecutionCompleteOutcomeCancelled, reasonStopped},
		{"errored", func() *turnState {
			return &turnState{hasOutput: true, last: message{StopReason: "error", ErrorMessage: "boom", Provider: "anthropic", Model: "m", ResponseModel: "m-2", ResponseID: "req_1"}}
		}, false, sandboxws.ExecutionCompleteOutcomeFailed, reasonProviderError},
		{"retries exhausted", func() *turnState { return &turnState{hasOutput: true, retryFailed: true, retryError: "overloaded"} }, false, sandboxws.ExecutionCompleteOutcomeFailed, reasonProviderError},
		{"no output", func() *turnState { return &turnState{last: message{StopReason: "stop"}} }, false, sandboxws.ExecutionCompleteOutcomeFailed, reasonNoOutput},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := tc.ts().settleOutcome(tc.aborted, "1.8.0", "sbx-1")
			if out.result != tc.want || out.reason != tc.reason {
				t.Errorf("outcome = %+v, want %s %q", out, tc.want, tc.reason)
			}
		})
	}
	ts := &turnState{hasOutput: true, last: message{StopReason: "error", ErrorMessage: strings.Repeat("é", 2000), Provider: "anthropic", Model: "m", ResponseModel: "m-2", ResponseID: "req_1"}}
	d := ts.settleOutcome(false, "1.8.0", "sbx-1").diagnostic
	if d == nil || *d.Model != "anthropic/m (m-2)" || *d.ProviderRequestId != "req_1" || *d.RuntimeVersion != "1.8.0" || *d.SandboxId != "sbx-1" || len(*d.Message) > maxDiagnosticMessage || !strings.HasPrefix(*d.Message, "é") {
		t.Errorf("diagnostic = %+v", d)
	}
}

func TestResolution(t *testing.T) {
	for _, tc := range []struct {
		named    bool
		messages int
		want     Resolution
	}{
		{false, 0, Created},
		{true, 0, NotHeld},
		{true, 4, Resumed},
		{false, 2, Resumed},
	} {
		if got := resolve(tc.named, tc.messages); got != tc.want {
			t.Errorf("resolve(%v, %d) = %s, want %s", tc.named, tc.messages, got, tc.want)
		}
	}
	if id, ok := conversationID(nil); !ok || len(id) != 36 {
		t.Errorf("conversationID(nil) = %q, %v; want a fresh UUID", id, ok)
	}
	named := "ses_abc-1"
	if id, ok := conversationID(&named); !ok || id != named {
		t.Errorf("conversationID(%q) = %q, %v", named, id, ok)
	}
	bad := "../etc"
	if _, ok := conversationID(&bad); ok {
		t.Error("conversationID accepted a path")
	}
}

// TestCapabilities_MatchesTheTable: the adapter declares exactly pi's row.
func TestCapabilities_MatchesTheTable(t *testing.T) {
	want, ok := agentruntime.Declared(agentruntime.Pi)
	if !ok {
		t.Fatal("the table has no row for pi")
	}
	a := newAdapter(Config{}, nil)
	if got := a.Capabilities(); !reflect.DeepEqual(got, want) {
		t.Errorf("Capabilities() = %+v, want %+v", got, want)
	}
	if a.RuntimeName() != string(agentruntime.Pi) {
		t.Errorf("RuntimeName() = %q", a.RuntimeName())
	}
}

// capabilityBehaviour names, for each capability pi declares, the
// real-binary test that pins its behaviour on the pinned pi. A capability
// declared with no entry here is a capability declared without its
// behaviour.
var capabilityBehaviour = map[agentruntime.Capability]string{
	agentruntime.PlanMode:               "TestRealPi_PlanModeRefusesEditWriteMCP",
	agentruntime.Compaction:             "TestRealPi_CompactionStepAndWarning",
	agentruntime.Resume:                 "TestRealPi_ResumeResolution",
	agentruntime.CostPerStep:            "TestRealPi_CostPerMessageNeverCumulative",
	agentruntime.SubTasks:               "TestRealPi_SubAgentInPlanModeHoldsNoEditWrite",
	agentruntime.SentinelFixRestriction: "TestRealPi_SentinelBlocks",
	agentruntime.DecisionTrace:          "TestTrace_ManifestMatchesTheRequestTheProviderReceived",
}

// TestCapabilities_EachHasItsBehaviour: every capability pi declares has a
// real-binary test of its behaviour in this package (a realpi*_integration
// test file), and nothing else is declared.
func TestCapabilities_EachHasItsBehaviour(t *testing.T) {
	files, err := filepath.Glob("realpi*_integration_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no real-binary test file: %v", err)
	}
	var src []byte
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src = append(src, b...)
	}
	declared := newAdapter(Config{}, nil).Capabilities().Allow
	for _, c := range declared {
		test, ok := capabilityBehaviour[c]
		if !ok {
			t.Errorf("pi declares %s, which no real-binary test pins", c)
			continue
		}
		if !strings.Contains(string(src), "func "+test+"(") {
			t.Errorf("pi declares %s, pinned by %s, which no realpi*_integration_test.go defines", c, test)
		}
	}
	if len(declared) != len(capabilityBehaviour) {
		t.Errorf("pi declares %v; the behaviour table names %d", declared, len(capabilityBehaviour))
	}
}

// checkTimeline replays events as the control plane stores them and the
// session timeline then reads them, and returns the spend the stored
// step_finish rows add up to: what the page's cost read sums
// (web/src/session/costRollup.ts).
//
// The control plane stores a tool_call, tool_result or step_finish only
// under a messageId whose step_start it stored, and drops any other
// (appendCorrelatedEvent, internal/app/sessionactor/toolevent.go): one
// dropped is a failure, a step_finish's spend then missing from the page
// while turns.cost_usd counts it. The timeline
// (web/src/session/timelineModel.ts) opens a step at its step_start; a
// step_finish closes the step of its stepId, or else the unfinished step
// of its messageId -- a step not its own, whose cost it overwrites, a
// failure -- or else is a finished step of its own; a token or tool_call
// lands in the open step, and one arriving with no step open makes the
// timeline invent an implicit step, a failure. Every started step must be
// finished but those in unfinished: a message the turn ended before it
// reported any usage has no spend to record (decision 18), and the
// timeline leaves its step unfinished, no longer live, at the
// execution_complete.
func checkTimeline(t *testing.T, events []any, unfinished ...string) (storedUSD float64) {
	t.Helper()
	open := ""
	anchored := map[string]bool{}
	started := map[string]string{}
	finished := map[string]bool{}
	dropped := func(i int, kind, id, messageID string) {
		t.Errorf("event %d: %s %s under message %s, whose step_start was never sent: the control plane drops it", i, kind, id, messageID)
	}
	for i, ev := range events {
		switch e := ev.(type) {
		case sandboxws.StepStart:
			anchored[e.MessageId] = true
			started[e.StepId] = e.MessageId
			open = e.StepId
		case sandboxws.StepFinish:
			if !anchored[e.MessageId] {
				dropped(i, "step_finish", e.StepId, e.MessageId)
				continue
			}
			if e.Cost.Usd != nil {
				storedUSD += *e.Cost.Usd
			}
			step := ""
			if _, ok := started[e.StepId]; ok {
				step = e.StepId
			} else {
				for id, msg := range started {
					if msg == e.MessageId && !finished[id] {
						t.Errorf("event %d: step_finish %s closes step %s, not its own", i, e.StepId, id)
						step = id
					}
				}
			}
			if step == "" {
				continue
			}
			finished[step] = true
			if open == step {
				open = ""
			}
		case sandboxws.ToolCall:
			if !anchored[e.MessageId] {
				dropped(i, "tool_call", e.CallId, e.MessageId)
			}
			if open == "" {
				t.Errorf("event %d (tool_call) arrives with no step open: the timeline files it under an implicit step", i)
			}
		case sandboxws.ToolResult:
			if !anchored[e.MessageId] {
				dropped(i, "tool_result", e.CallId, e.MessageId)
			}
		case sandboxws.Token:
			if open == "" {
				t.Errorf("event %d (token) arrives with no step open: the timeline files it under an implicit step", i)
			}
		}
	}
	for id := range started {
		if !finished[id] && !slices.Contains(unfinished, id) {
			t.Errorf("step %s never finished", id)
		}
	}
	return storedUSD
}

// checkSpend checks that the spend the control plane stores is the turn's
// whole spend: its step_finish rows add up to what turns.cost_usd counts.
// unfinished is checkTimeline's.
func checkSpend(t *testing.T, ts *turnState, events []any, want float64, unfinished ...string) {
	t.Helper()
	stored := checkTimeline(t, events, unfinished...)
	ts.mu.Lock()
	spent := ts.spentUSD
	ts.mu.Unlock()
	if stored != want || spent != want {
		t.Errorf("stored step_finish rows add up to %v, the turn spent %v; want %v each", stored, spent, want)
	}
}

// TestOutcome_RetryThenRecovery: a retry that gave up does not fail a turn
// pi then recovered (an overflow compacted and retried, and that run
// ended well); one nothing recovered still fails it, with its error.
func TestOutcome_RetryThenRecovery(t *testing.T) {
	u := `{"input":10,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":12,"cost":{"total":0.1}}`
	errored := `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"error","errorMessage":"529 overloaded","content":[],"usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"total":0}}}}`
	gaveUp := `{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"529 overloaded"}`
	recovered := []string{
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"error","errorMessage":"prompt is too long: 213462 tokens > 200000 maximum","content":[],"usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0,"cost":{"total":0}}}}`,
		`{"type":"compaction_end","reason":"overflow","result":{"summary":"s","usage":` + u + `},"aborted":false,"willRetry":true}`,
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"recovered"}],"usage":` + u + `}}`,
	}
	for _, tc := range []struct {
		name  string
		lines []string
		want  sandboxws.ExecutionCompleteOutcome
	}{
		{"recovered after the retry gave up", append([]string{`{"type":"message_start","message":{"role":"assistant","content":[]}}`, errored, gaveUp}, recovered...), sandboxws.ExecutionCompleteOutcomeCompleted},
		{"nothing recovered", []string{`{"type":"message_start","message":{"role":"assistant","content":[]}}`, errored, gaveUp}, sandboxws.ExecutionCompleteOutcomeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := newTurnState(testCmd(), (&collector{}).sink, "anthropic", "claude-haiku-4-5")
			for _, l := range append(tc.lines, `{"type":"agent_settled","aborted":false}`) {
				var rec record
				if err := json.Unmarshal([]byte(l), &rec); err != nil {
					t.Fatal(err)
				}
				ts.handle(rec)
			}
			out := ts.settleOutcome(false, "1.8.0", "sbx-1")
			if out.result != tc.want {
				t.Errorf("outcome %+v, want %s", out, tc.want)
			}
			if tc.want == sandboxws.ExecutionCompleteOutcomeFailed && (out.diagnostic == nil || *out.diagnostic.Message != "529 overloaded") {
				t.Errorf("diagnostic %+v, want the retry's final error", out.diagnostic)
			}
		})
	}
}

// TestTranslate_StepHeldUntilItsTools: a message calling two tools has its
// step_finish after both results, exactly once; a tool's usage or a usage
// entry reported meanwhile never closes it: each waits, and follows it
// under its message's id as a finished step of its own.
func TestTranslate_StepHeldUntilItsTools(t *testing.T) {
	u := `{"input":10,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":12,"cost":{"total":0.125}}`
	lines := []string{
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"c1","name":"read","arguments":{}},{"type":"toolCall","id":"c2","name":"ls","arguments":{}}],"usage":` + u + `}}`,
		`{"type":"tool_execution_start","toolCallId":"c1","toolName":"read","args":{"path":"a"}}`,
		`{"type":"tool_execution_start","toolCallId":"c2","toolName":"ls","args":{}}`,
		`{"type":"tool_execution_end","toolCallId":"c1","toolName":"read","result":{"content":[]},"isError":false}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"c1","usage":` + u + `}}`,
		`{"type":"entry_appended","entry":{"type":"usage","kind":"cache_warm","provider":"anthropic","model":"claude-haiku-4-5","usage":` + u + `}}`,
		`{"type":"tool_execution_end","toolCallId":"c2","toolName":"ls","result":{"content":[]},"isError":false}`,
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"done"}],"usage":` + u + `}}`,
	}
	c := &collector{}
	ts := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
	for _, l := range lines {
		var rec record
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatal(err)
		}
		ts.handle(rec)
	}
	ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCompleted})
	var got []string
	for _, p := range c.payloads() {
		switch e := p.(type) {
		case sandboxws.StepStart:
			got = append(got, "start "+e.StepId)
		case sandboxws.StepFinish:
			got = append(got, "finish "+e.MessageId+" "+e.StepId)
		case sandboxws.ToolCall:
			got = append(got, "call "+e.CallId)
		case sandboxws.ToolResult:
			got = append(got, "result "+e.CallId)
		case sandboxws.Token:
			got = append(got, "token")
		case sandboxws.ExecutionComplete:
			got = append(got, "complete")
		}
	}
	want := []string{
		"start msg1.p.1.s", "call c1", "call c2", "result c1", "result c2",
		"finish msg1.p.1 msg1.p.1.s", "finish msg1.p.1 msg1.p.r1", "finish msg1.p.1 msg1.p.u1",
		"start msg1.p.2.s", "token", "finish msg1.p.2 msg1.p.2.s", "complete",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events =\n  %q\nwant\n  %q", got, want)
	}
	checkSpend(t, ts, c.payloads(), 0.5)
}

// feed sends each JSON record line through ts.
func feed(t *testing.T, ts *turnState, lines ...string) {
	t.Helper()
	for _, l := range lines {
		var rec record
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		ts.handle(rec)
	}
}

// stepTrace is events as "start <stepId>", "finish <messageId> <stepId>",
// "call <callId>", "result <callId>", "token" and "complete".
func stepTrace(events []any) []string {
	var got []string
	for _, p := range events {
		switch e := p.(type) {
		case sandboxws.StepStart:
			got = append(got, "start "+e.StepId)
		case sandboxws.StepFinish:
			got = append(got, "finish "+e.MessageId+" "+e.StepId)
		case sandboxws.ToolCall:
			got = append(got, "call "+e.CallId)
		case sandboxws.ToolResult:
			got = append(got, "result "+e.CallId)
		case sandboxws.Token:
			got = append(got, "token")
		case sandboxws.ExecutionComplete:
			got = append(got, "complete")
		}
	}
	return got
}

// TestTranslate_HeldStepReleasedAtTheNextMessage: a message whose tool
// never reports its end still has its step finished, with the spend that
// waited behind it, when the next message begins, whether that message
// starts or only ends.
func TestTranslate_HeldStepReleasedAtTheNextMessage(t *testing.T) {
	u := `{"input":10,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":12,"cost":{"total":0.25}}`
	calling := []string{
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"c1","name":"bash","arguments":{}}],"usage":` + u + `}}`,
		`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"sleep 1000"}}`,
		`{"type":"entry_appended","entry":{"type":"usage","kind":"cache_warm","provider":"anthropic","model":"claude-haiku-4-5","usage":` + u + `}}`,
	}
	next := `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"next"}],"usage":` + u + `}}`
	want := []string{
		"start msg1.p.1.s", "call c1", "finish msg1.p.1 msg1.p.1.s", "finish msg1.p.1 msg1.p.u1",
		"start msg1.p.2.s", "token", "finish msg1.p.2 msg1.p.2.s",
	}
	for _, tc := range []struct {
		name string
		next []string
	}{
		{"the next message starts", []string{`{"type":"message_start","message":{"role":"assistant","content":[]}}`, next}},
		{"the next message only ends", []string{next}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &collector{}
			ts := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
			feed(t, ts, append(append([]string(nil), calling...), tc.next...)...)
			if got := stepTrace(c.payloads()); !reflect.DeepEqual(got, want) {
				t.Errorf("events =\n  %q\nwant\n  %q", got, want)
			}
			checkSpend(t, ts, c.payloads(), 0.75)
		})
	}
}

// TestTranslate_SpendWaitingBehindAStreamingMessage: a usage entry
// reported while a message streams waits for that message's step, then is
// a finished step of its own: filed right after the message's step_finish,
// before the next message's step_start; when the turn ends mid-message,
// after the step_finish of the spend the message reported so far, before
// the execution_complete; and when the message reported none, so its step
// stays unfinished, under a step_start of its own, never closing that
// step.
func TestTranslate_SpendWaitingBehindAStreamingMessage(t *testing.T) {
	u := `{"input":10,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":12,"cost":{"total":0.25}}`
	start := `{"type":"message_start","message":{"role":"assistant","content":[]}}`
	waiting := []string{
		start,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"Rea"}}`,
		`{"type":"entry_appended","entry":{"type":"usage","kind":"cache_warm","provider":"anthropic","model":"claude-haiku-4-5","usage":` + u + `}}`,
	}
	ended := func(text string) string {
		return `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"` + text + `"}],"usage":` + u + `}}`
	}
	for _, tc := range []struct {
		name       string
		then       []string
		want       []string
		spent      float64
		unfinished []string
	}{
		{
			"the message ends, then the next one runs",
			[]string{ended("Reading."), start, ended("done")},
			[]string{
				"start msg1.p.1.s", "token", "token", "finish msg1.p.1 msg1.p.1.s", "finish msg1.p.1 msg1.p.u1",
				"start msg1.p.2.s", "token", "finish msg1.p.2 msg1.p.2.s", "complete",
			},
			0.75, nil,
		},
		{
			"the turn ends mid-message, its usage reported",
			[]string{`{"type":"message_update","usage":` + u + `,"assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"d"}}`},
			[]string{"start msg1.p.1.s", "token", "token", "finish msg1.p.1 msg1.p.1.s", "finish msg1.p.1 msg1.p.u1", "complete"},
			0.25, nil,
		},
		{
			"the turn ends mid-message, no usage reported",
			nil,
			[]string{"start msg1.p.1.s", "token", "start msg1.p.u1", "finish msg1.p.u1 msg1.p.u1", "complete"},
			0.25, []string{"msg1.p.1.s"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &collector{}
			ts := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
			feed(t, ts, append(append([]string(nil), waiting...), tc.then...)...)
			ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled})
			if got := stepTrace(c.payloads()); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("events =\n  %q\nwant\n  %q", got, tc.want)
			}
			checkSpend(t, ts, c.payloads(), tc.spent, tc.unfinished...)
		})
	}
}

// updateEvents rewrites testdata/spend.events.jsonl from the translation.
var updateEvents = flag.Bool("update-events", false, "rewrite testdata/spend.events.jsonl from the translation")

// spendRecords is a turn reporting spend at every point pi does: a
// compaction in the prompt's preflight, before any assistant message; a
// usage entry while a message streams; a message calling two tools; a
// tool's usage while the other still runs; a compaction between messages;
// and a last message.
func spendRecords() []string {
	u := func(total string) string {
		return `{"input":10,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":12,"cost":{"total":` + total + `}}`
	}
	return []string{
		`{"type":"compaction_end","reason":"threshold","result":{"summary":"s","usage":` + u("0.125") + `},"aborted":false,"willRetry":false}`,
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"Rea"}}`,
		`{"type":"entry_appended","entry":{"type":"usage","kind":"cache_warm","provider":"anthropic","model":"claude-haiku-4-5","usage":` + u("0.25") + `}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"toolUse","content":[{"type":"text","text":"Reading."},{"type":"toolCall","id":"a","name":"read","arguments":{}},{"type":"toolCall","id":"b","name":"ls","arguments":{}}],"usage":` + u("0.5") + `}}`,
		`{"type":"tool_execution_start","toolCallId":"a","toolName":"read","args":{"path":"a.txt"}}`,
		`{"type":"tool_execution_start","toolCallId":"b","toolName":"ls","args":{}}`,
		`{"type":"tool_execution_end","toolCallId":"a","toolName":"read","result":{"content":[]},"isError":false}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"a","usage":` + u("1") + `}}`,
		`{"type":"tool_execution_end","toolCallId":"b","toolName":"ls","result":{"content":[]},"isError":false}`,
		`{"type":"compaction_end","reason":"threshold","result":{"summary":"s","usage":` + u("2") + `},"aborted":false,"willRetry":false}`,
		`{"type":"message_start","message":{"role":"assistant","content":[]}}`,
		`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"done"}],"usage":` + u("4") + `}}`,
		`{"type":"agent_settled","aborted":false}`,
	}
}

// spendTotal is what spendRecords' turn spends.
const spendTotal = 7.875

// TestTranslate_SpendFiledWhereTheControlPlaneStoresIt: every spend pi
// reports in a turn is a step_finish the control plane stores, under a
// message whose step_start it stored, and the timeline files each as a
// finished step of its own, never closing another; the stored rows add up
// to the turn's whole spend. Its step and tool events are
// testdata/spend.events.jsonl, which the session actor's integration test
// sends through the real actor
// (TestStepCost_PiTurnStoredRowsAddUpToTheTurnCost,
// internal/app/sessionactor).
func TestTranslate_SpendFiledWhereTheControlPlaneStoresIt(t *testing.T) {
	c := &collector{}
	ts := newTurnState(testCmd(), c.sink, "anthropic", "claude-haiku-4-5")
	feed(t, ts, spendRecords()...)
	ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCompleted})
	want := []string{
		"start msg1.p.c1", "finish msg1.p.c1 msg1.p.c1",
		"start msg1.p.1.s", "token", "token", "call a", "call b", "result a", "result b",
		"finish msg1.p.1 msg1.p.1.s", "finish msg1.p.1 msg1.p.u1", "finish msg1.p.1 msg1.p.r1",
		"finish msg1.p.1 msg1.p.c2",
		"start msg1.p.2.s", "token", "finish msg1.p.2 msg1.p.2.s", "complete",
	}
	if got := stepTrace(c.payloads()); !reflect.DeepEqual(got, want) {
		t.Errorf("events =\n  %q\nwant\n  %q", got, want)
	}
	checkSpend(t, ts, c.payloads(), spendTotal)

	var lines []string
	for _, p := range c.payloads() {
		switch p.(type) {
		case sandboxws.StepStart, sandboxws.StepFinish, sandboxws.ToolCall, sandboxws.ToolResult:
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(raw))
		}
	}
	got := strings.Join(lines, "\n") + "\n"
	path := filepath.Join("testdata", "spend.events.jsonl")
	if *updateEvents {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(golden) != got {
		t.Errorf("%s is not what the translation emits; rerun with -update-events:\n%s", path, got)
	}
}
