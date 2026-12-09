package pi

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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
// and results, which pi runs once the message calling them has ended,
// under that message's id, their input verbatim;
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
	want := []string{"step_start", "step_finish", "tool_call:read", "tool_result", "step_start", "token", "step_finish"}
	if !reflect.DeepEqual(kinds, want) {
		t.Errorf("events = %v, want %v", kinds, want)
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
		`{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"529 overloaded"}`,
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
			got = append(got, "finish "+e.StepId)
		case sandboxws.Warning:
			got = append(got, "warning "+e.Message)
		default:
			got = append(got, "other")
		}
	}
	want := []string{
		"start msg1.p.1",
		"token msg1.p.1.t1 Hel",
		"token msg1.p.1.t1 Hello",
		"token msg1.p.1.t1 Hello!",
		"finish msg1.p.1.s",
		"finish msg1.p.r1",
		"finish msg1.p.c1",
		"warning " + overflowWarning,
		"warning pi: compaction failed: no room",
		"finish msg1.p.u1",
		"token msg1.p.2.t0 orphan",
		"finish msg1.p.2.s",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events =\n  %q\nwant\n  %q", got, want)
	}
	if out := ts.settleOutcome(false, "1.8.0", "sbx-1"); out.result != sandboxws.ExecutionCompleteOutcomeFailed || out.diagnostic == nil || *out.diagnostic.Message != "529 overloaded" {
		t.Errorf("a final failed retry: outcome %+v", out)
	}
	if spent := ts.spentUSD; spent != 2.5 {
		t.Errorf("spent %v, want the five priced reports' 2.5", spent)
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
			got := stepCost(tc.u, tc.provider, tc.model, unreported)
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
	agentruntime.PlanMode:    "TestRealPi_PlanModeRefusesEditWriteMCP",
	agentruntime.Compaction:  "TestRealPi_CompactionStepAndWarning",
	agentruntime.Resume:      "TestRealPi_ResumeResolution",
	agentruntime.CostPerStep: "TestRealPi_CostPerMessageNeverCumulative",
}

// TestCapabilities_EachHasItsBehaviour: every capability pi declares has a
// real-binary test of its behaviour in this package, and nothing else is
// declared.
func TestCapabilities_EachHasItsBehaviour(t *testing.T) {
	src, err := os.ReadFile("realpi_integration_test.go")
	if err != nil {
		t.Fatal(err)
	}
	declared := newAdapter(Config{}, nil).Capabilities().Allow
	for _, c := range declared {
		test, ok := capabilityBehaviour[c]
		if !ok {
			t.Errorf("pi declares %s, which no real-binary test pins", c)
			continue
		}
		if !strings.Contains(string(src), "func "+test+"(") {
			t.Errorf("pi declares %s, pinned by %s, which realpi_integration_test.go does not define", c, test)
		}
	}
	if len(declared) != len(capabilityBehaviour) {
		t.Errorf("pi declares %v; the behaviour table names %d", declared, len(capabilityBehaviour))
	}
}
