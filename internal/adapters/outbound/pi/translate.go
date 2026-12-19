package pi

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/piruntime"
)

// overflowWarning is the warning a compaction forced by a full context
// window emits, as OpenCode's adapter emits its own.
const overflowWarning = "pi: context window overflow forced a mid-turn compaction"

// maxWarningText caps the provider text a warning carries.
const maxWarningText = 2000

// record is one pi RPC record, every field the translation reads; which
// are set depends on Type (pi's docs/json.md). Nothing is trusted beyond
// its shape: a command pi runs can write into pi's stdout.
type record struct {
	Type                  string          `json:"type"`
	Message               json.RawMessage `json:"message"`
	AssistantMessageEvent *struct {
		Type         string `json:"type"`
		ContentIndex int    `json:"contentIndex"`
		Delta        string `json:"delta"`
		Content      string `json:"content"`
	} `json:"assistantMessageEvent"`
	Usage        *usage          `json:"usage"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	Args         json.RawMessage `json:"args"`
	Result       json.RawMessage `json:"result"`
	IsError      bool            `json:"isError"`
	Reason       string          `json:"reason"`
	Aborted      bool            `json:"aborted"`
	ErrorMessage string          `json:"errorMessage"`
	Success      *bool           `json:"success"`
	FinalError   string          `json:"finalError"`
	Entry        json.RawMessage `json:"entry"`
}

// message is a pi message, the fields of an assistant's or a tool
// result's the translation reads.
type message struct {
	Role          string          `json:"role"`
	Content       json.RawMessage `json:"content"`
	Usage         *usage          `json:"usage"`
	StopReason    string          `json:"stopReason"`
	ErrorMessage  string          `json:"errorMessage"`
	Provider      string          `json:"provider"`
	Model         string          `json:"model"`
	ResponseModel string          `json:"responseModel"`
	ResponseID    string          `json:"responseId"`
	ToolCallID    string          `json:"toolCallId"`
	// ProviderThinkingLevel is the effort the provider applied, and
	// Diagnostics what the provider client reported of the request
	// (pi-ai's AssistantMessage): what a step's manifest records.
	ProviderThinkingLevel string `json:"providerThinkingLevel"`
	Diagnostics           []struct {
		Type string `json:"type"`
	} `json:"diagnostics"`
}

// block is one content block of an assistant message.
type block struct {
	Type string `json:"type"`
	Text string `json:"text"`
	// ID is a toolCall block's call id, Name its tool and Arguments its
	// input.
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// usageEntry is a usage entry pi appends to the session (entry_appended):
// a prompt-cache refresh's, which Narvi's extension stops.
type usageEntry struct {
	Type     string `json:"type"`
	Kind     string `json:"kind"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Usage    *usage `json:"usage"`
}

// assistant is the assistant message in flight.
type assistant struct {
	// id is its wire id, A = <prompt messageId>.<lane>.<seq>.
	id string
	// texts is each text block's text so far, sent the last text sent of
	// each, by content index.
	texts, sent map[int]string
	// lastUsage is its last cumulative message_update usage, recorded
	// unpriced if the message never ends (decision 18).
	lastUsage *usage
	// trace is its step's tracing from its opening (trace.go).
	trace stepOpening
}

// heldFinish is an ended assistant message's step_finish, held until the
// tools it called have returned: pi runs a message's tools after its
// message_end, and a step's tool calls belong inside the step, before its
// step_finish, as OpenCode's adapter and the session timeline have them.
type heldFinish struct {
	id   string
	cost sandboxws.StepFinishCost
	// open are the call ids whose tool_execution_end has not arrived.
	open map[string]bool
	// draft is its step's tracing, its manifest sent after its
	// step_finish; nil when the lane is not traced.
	draft *stepDraft
}

// extraStep is spend that belongs to no assistant message's step -- a
// tool's usage, a compaction, a usage entry -- waiting to be filed as a
// finished step of its own (fileExtraSteps).
type extraStep struct {
	id   string
	cost sandboxws.StepFinishCost
}

// turnState is one turn's translation. Every event goes to sink through
// it, under mu, and nothing is emitted once the turn is finalized: every
// step_finish precedes the one execution_complete, and no cost follows it.
//
// A sub-agent's lane is a turnState of its own, whose parent is its
// turn's: its events carry its subTaskId and go to the turn's sink under
// the turn's lock, never once the turn is finalized, and its spend counts
// in the turn's. Locks are taken lane first, turn second, never the
// reverse.
type turnState struct {
	mu   sync.Mutex
	cmd  sandboxws.Prompt
	sink ports.EventSink
	// provider and model are the turn's, what a compaction's summary is
	// priced on; effort is the turn's, empty for the catalogue's default
	// level. A sub-agent runs on all three.
	provider, model, effort string
	// models are the turn's declared models (Prompt.models), what a step
	// on a model the generated catalogue does not list is priced from.
	models []piruntime.ModelEntry
	// lane is the turn's lane in every minted id: "p", the primary's, or
	// "s<n>", its n-th sub-agent's.
	lane string
	seq  int

	// parent is a sub-agent's turn, nil for the turn itself; subTaskID is
	// the sub-agent's id; announced is set once its sub_task_start is
	// sent, so its sub_task_finish follows only a start.
	parent    *turnState
	subTaskID string
	announced bool

	// The turn's sub-agents (subagent.go), on the turn itself only.
	// taskCalls are its narvi_task calls in flight, by call id; subs every
	// sub-agent it started; subRunning those whose process has not
	// exited; subClosed is set once the turn drains them, after which it
	// starts none; bounds bound them; drain waits for them, before the
	// turn's end.
	taskCalls  map[string]*taskCall
	subs       []*subAgent
	subRunning int
	subClosed  bool
	bounds     piruntime.SubAgentBounds
	drain      func(*turnState)
	cur        *assistant
	// held is the ended message whose step_finish waits for its tools.
	held *heldFinish
	// extras are the extra steps reported while a step was open, filed
	// once it has finished.
	extras []extraStep
	// lastID is the last assistant message's id, the messageId of the
	// tool calls it made and of the extra steps filed after its step;
	// finalize clears it when that step is left unfinished.
	lastID string

	hasOutput bool
	last      message
	// retryFailed is a final failed retry, retryError its error.
	retryFailed bool
	retryError  string
	// compactions, toolUsages and usageEntries number the extra steps.
	compactions, toolUsages, usageEntries int
	// spentUSD is the priced spend reported so far.
	spentUSD float64

	// on is the process the turn's prompt was sent to, set once it is
	// chosen: records of another process never reach the turn.
	on *live
	// stopRequested is a Stop; shutdown the sandbox agent stopping.
	stopRequested, shutdown bool
	finalized               bool
	// out is a sub-agent lane's outcome, once finalized.
	out  outcome
	done chan struct{}

	// trace is the lane's decision tracing (trace.go), nil when the lane
	// is not traced: a sub-agent's lane has its own, over the adapter's
	// facts.
	trace *laneTrace
}

func newTurnState(cmd sandboxws.Prompt, sink ports.EventSink, provider, model string) *turnState {
	return &turnState{
		cmd: cmd, sink: sink, provider: provider, model: model, lane: "p", done: make(chan struct{}),
		taskCalls: map[string]*taskCall{},
	}
}

// newLane is the translation of the turn's n-th sub-agent, subTaskID.
func (ts *turnState) newLane(n int, subTaskID string) *turnState {
	lane := &turnState{
		cmd: ts.cmd, provider: ts.provider, model: ts.model, effort: ts.effort, models: ts.models,
		lane: "s" + strconv.Itoa(n), parent: ts, subTaskID: subTaskID, done: make(chan struct{}),
	}
	if ts.trace != nil {
		lane.trace = newLaneTrace(ts.trace.env)
	}
	return lane
}

// emit sends one event to the sink, classified; the caller holds mu. A
// sub-agent's event carries its subTaskId and goes through its turn.
func (ts *turnState) emit(payload any) {
	if ts.parent != nil {
		ts.parent.emitFromLane(withSubTask(payload, ts.subTaskID))
		return
	}
	critical, ackID := ports.ClassifyAgentEvent(payload)
	ts.sink(ports.AgentEvent{Payload: payload, Critical: critical, AckID: ackID})
}

// emitFromLane sends a sub-agent's event, unless the turn is finalized:
// nothing follows a turn's execution_complete. The caller holds the
// lane's lock, never the turn's. It reports whether the event was sent.
func (ts *turnState) emitFromLane(payload any) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.finalized {
		return false
	}
	ts.emit(payload)
	return true
}

// withSubTask sets a sub-agent's subTaskId on the events that carry one.
func withSubTask(payload any, subTaskID string) any {
	id := subTaskID
	switch e := payload.(type) {
	case sandboxws.StepStart:
		e.SubTaskId = sandboxws.StepStartSubTaskId(&id)
		return e
	case sandboxws.StepFinish:
		e.SubTaskId = sandboxws.StepFinishSubTaskId(&id)
		return e
	case sandboxws.Token:
		e.SubTaskId = sandboxws.TokenSubTaskId(&id)
		return e
	case sandboxws.ToolCall:
		e.SubTaskId = sandboxws.ToolCallSubTaskId(&id)
		return e
	case sandboxws.ToolResult:
		e.SubTaskId = sandboxws.ToolResultSubTaskId(&id)
		return e
	case sandboxws.StepManifest:
		e.SubTaskId = sandboxws.StepManifestSubTaskId(&id)
		return e
	}
	return payload
}

// prefix is the turn's id prefix.
func (ts *turnState) prefix() string { return ts.cmd.MessageId + "." + ts.lane + "." }

// spend counts a step's priced spend in the turn's running total when pi
// reports it, whenever its step_finish is emitted; the caller holds mu.
func (ts *turnState) spend(cost sandboxws.StepFinishCost) {
	if cost.Usd == nil {
		return
	}
	ts.spentUSD += *cost.Usd
	if ts.parent != nil {
		ts.parent.mu.Lock()
		ts.parent.spentUSD += *cost.Usd
		ts.parent.mu.Unlock()
	}
}

// stepFinish emits one step_finish, its spend already counted; the caller
// holds mu.
func (ts *turnState) stepFinish(messageID, stepID string, cost sandboxws.StepFinishCost) {
	ts.emit(sandboxws.StepFinish{
		Type: "step_finish", MessageId: messageID, SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen,
		StepId: stepID, Cost: cost,
	})
}

// warning emits one warning; the caller holds mu.
func (ts *turnState) warning(text string) {
	ts.emit(sandboxws.Warning{
		Type: "warning", MessageId: uuid.NewString(), SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen, Message: text,
	})
}

// handle translates one record of the turn's process (the mapping table
// in docs/DECISIONS.md). It reports whether the record is
// the turn's agent_settled, aborted being its flag.
func (ts *turnState) handle(rec record) (settled, aborted bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.finalized {
		return false, false
	}
	switch rec.Type {
	case "message_start":
		ts.messageStart(rec)
	case "message_update":
		ts.messageUpdate(rec)
	case "message_end":
		ts.messageEnd(rec)
	case "tool_execution_start":
		ts.toolStart(rec)
	case "tool_execution_end":
		ts.toolEnd(rec)
	case "compaction_start":
		// A compaction's summary request is no step's.
		ts.trace.dropPending()
	case "compaction_end":
		ts.trace.dropPending()
		ts.compactionEnd(rec)
	case "entry_appended":
		ts.entryAppended(rec)
	case "auto_retry_end":
		if rec.Success != nil && !*rec.Success {
			ts.retryFailed, ts.retryError = true, rec.FinalError
		}
	case "agent_settled":
		return true, rec.Aborted
	}
	return false, false
}

// releaseHeld emits the held step_finish, if any, then the extra steps
// that waited for it; the caller holds mu.
func (ts *turnState) releaseHeld() {
	if ts.held == nil {
		return
	}
	h := ts.held
	ts.held = nil
	ts.stepFinish(h.id, h.id+".s", h.cost)
	ts.emitManifest(h.id, h.draft)
	ts.fileExtraSteps()
}

// addExtraStep reports spend that belongs to no assistant message's step
// as a finished step of its own, stepID; the caller holds mu.
func (ts *turnState) addExtraStep(stepID string, cost sandboxws.StepFinishCost) {
	ts.spend(cost)
	ts.extras = append(ts.extras, extraStep{id: stepID, cost: cost})
	ts.fileExtraSteps()
}

// fileExtraSteps emits the extra steps waiting, once no step is open; the
// caller holds mu.
//
// Each goes under the last assistant message's id, with its own stepId:
// the control plane stores a step_finish only under a messageId whose
// step_start it stored, and drops any other, so the page's cost read
// would miss it while turns.cost_usd counts it (appendCorrelatedEvent,
// internal/app/sessionactor/toolevent.go). It waits while a step is open
// -- a message streaming, or one held for its tools -- because the
// timeline pairs a step_finish whose stepId it never saw with the
// unfinished step of its messageId: emitted then, it would close that
// step, its cost overwritten (web/src/session/timelineModel.ts). Emitted
// after that step's step_finish, it is a finished step of its own. Before
// the turn's first assistant message (a compaction pi's prompt preflight
// ran), and when the turn ends with that message's step unfinished (it
// reported no usage, finalize), there is no such finished step: it gets
// a step_start of its own, under its own id, to anchor it.
func (ts *turnState) fileExtraSteps() {
	if ts.cur != nil || ts.held != nil {
		return
	}
	for _, x := range ts.extras {
		owner := ts.lastID
		if owner == "" {
			owner = x.id
			ts.emit(sandboxws.StepStart{Type: "step_start", MessageId: owner, SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen, StepId: x.id})
		}
		ts.stepFinish(owner, x.id, x.cost)
	}
	ts.extras = nil
}

func (ts *turnState) messageStart(rec record) {
	var m message
	if json.Unmarshal(rec.Message, &m) != nil || m.Role != "assistant" {
		return
	}
	if ts.cur != nil {
		// A message pi started anew before the last one ended: its text
		// is sent whole before its state is replaced.
		ts.flushTexts()
	}
	ts.releaseHeld()
	ts.openStep()
}

// openStep mints the next assistant message's id and opens its step; the
// caller holds mu.
func (ts *turnState) openStep() {
	ts.seq++
	id := ts.prefix() + strconv.Itoa(ts.seq)
	ts.cur = &assistant{id: id, texts: map[int]string{}, sent: map[int]string{}, trace: ts.trace.open()}
	ts.lastID = id
	ts.emit(sandboxws.StepStart{Type: "step_start", MessageId: id, SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen, StepId: id + ".s"})
}

// token emits a text block's cumulative text when it changed; the caller
// holds mu.
//
// A text part reaches the control plane in at most two frames, as
// OpenCode's adapter sends it (§6.1, "Stored `token` frames"; docs/
// DECISIONS.md): its text at its first non-empty delta, so the part is
// placed where it opens, then its whole text at text_end. The control
// plane stores every distinct frame as a row, so a frame per delta would
// make a part's rows grow with every delta and its bytes quadratically.
// A part whose text_end never comes has its text sent once more when its
// message ends or is left unended (flushTexts).
func (ts *turnState) token(index int, text string) {
	if ts.cur == nil || text == "" || ts.cur.sent[index] == text {
		return
	}
	ts.cur.sent[index] = text
	ts.hasOutput = true
	ts.emit(sandboxws.Token{
		Type: "token", MessageId: ts.cur.id + ".t" + strconv.Itoa(index), SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen, Text: text,
	})
}

// flushTexts emits, in content order, each text block's text the control
// plane does not hold whole yet: the message in flight is ending, or is
// left unended (an abort, or a message pi started anew), and a part whose
// text_end never came would otherwise end on its first delta's frame. The
// caller holds mu.
func (ts *turnState) flushTexts() {
	for _, i := range slices.Sorted(maps.Keys(ts.cur.texts)) {
		ts.token(i, ts.cur.texts[i])
	}
}

func (ts *turnState) messageUpdate(rec record) {
	if ts.cur == nil {
		return
	}
	if rec.Usage != nil {
		u := *rec.Usage
		ts.cur.lastUsage = &u
	}
	ev := rec.AssistantMessageEvent
	if ev == nil || ev.ContentIndex < 0 {
		return
	}
	switch ev.Type {
	case "text_delta":
		ts.cur.texts[ev.ContentIndex] += ev.Delta
		if _, opened := ts.cur.sent[ev.ContentIndex]; !opened {
			ts.token(ev.ContentIndex, ts.cur.texts[ev.ContentIndex])
		}
	case "text_end":
		ts.cur.texts[ev.ContentIndex] = ev.Content
		ts.token(ev.ContentIndex, ev.Content)
	}
}

func (ts *turnState) messageEnd(rec record) {
	var m message
	if json.Unmarshal(rec.Message, &m) != nil {
		return
	}
	switch m.Role {
	case "assistant":
		ts.releaseHeld()
		if ts.cur == nil {
			// An end with no start: a step of its own, opened here.
			ts.openStep()
		}
		var blocks []block
		_ = json.Unmarshal(m.Content, &blocks)
		calls := map[string]bool{}
		for i, b := range blocks {
			switch b.Type {
			case "text":
				if b.Text != "" {
					ts.cur.texts[i] = b.Text
				}
			case "toolCall":
				ts.hasOutput = true
				if b.ID != "" {
					calls[b.ID] = true
				}
			}
		}
		ts.flushTexts()
		u := usage{}
		if m.Usage != nil {
			u = *m.Usage
		}
		cost := stepCost(u, m.Provider, m.Model, endedWithoutUsage(m.StopReason, u), ts.models)
		ts.spend(cost)
		var draft *stepDraft
		if ts.trace != nil {
			draft = &stepDraft{step: ts.cur.trace, calls: callsOf(blocks), response: responseOf(m)}
		}
		if len(calls) > 0 {
			ts.held = &heldFinish{id: ts.cur.id, cost: cost, open: calls, draft: draft}
		} else {
			ts.stepFinish(ts.cur.id, ts.cur.id+".s", cost)
			ts.emitManifest(ts.cur.id, draft)
		}
		// A message that ended well supersedes a retry that gave up
		// before it: pi recovered (an overflow compacted and retried, for
		// one), and the turn's outcome is how it actually ended.
		if m.StopReason != "error" && m.StopReason != "aborted" {
			ts.retryFailed, ts.retryError = false, ""
		}
		ts.last = m
		ts.cur = nil
		ts.fileExtraSteps()
	case "toolResult":
		if m.Usage == nil {
			return
		}
		ts.toolUsages++
		ts.addExtraStep(ts.prefix()+"r"+strconv.Itoa(ts.toolUsages), stepCost(*m.Usage, ts.provider, ts.model, false, ts.models))
	}
}

func (ts *turnState) toolStart(rec record) {
	input := sandboxws.ToolCallInput{}
	if len(rec.Args) > 0 {
		var args map[string]any
		if json.Unmarshal(rec.Args, &args) == nil && args != nil {
			input = args
		}
	}
	ts.hasOutput = true
	owner := ts.lastID
	if owner == "" {
		owner = ts.prefix() + "0"
	}
	if ts.parent == nil && rec.ToolName == piruntime.SubAgentTool && rec.ToolCallID != "" {
		ts.taskCalls[rec.ToolCallID] = &taskCall{messageID: owner}
	}
	ts.trace.started(rec.ToolCallID, rec.ToolName, rec.Args)
	ts.emit(sandboxws.ToolCall{
		Type: "tool_call", MessageId: owner, SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen,
		CallId: rec.ToolCallID, ToolName: rec.ToolName, Input: input,
	})
}

func (ts *turnState) toolEnd(rec record) {
	// What the tool read, hashed at its end, before anything else runs.
	ts.trace.ended(rec.ToolCallID, rec.IsError, rec.Result)
	var result struct {
		Content json.RawMessage `json:"content"`
		Details json.RawMessage `json:"details"`
	}
	_ = json.Unmarshal(rec.Result, &result)
	output := sandboxws.ToolResultOutput{}
	for key, raw := range map[string]json.RawMessage{"content": result.Content, "details": result.Details} {
		var v any
		if len(raw) > 0 && json.Unmarshal(raw, &v) == nil && v != nil {
			output[key] = v
		}
	}
	owner := ts.lastID
	if owner == "" {
		owner = ts.prefix() + "0"
	}
	ts.emit(sandboxws.ToolResult{
		Type: "tool_result", MessageId: owner, SessionId: ts.cmd.SessionId, Gen: ts.cmd.Gen,
		CallId: rec.ToolCallID, Output: output, IsError: rec.IsError,
	})
	if ts.held != nil {
		delete(ts.held.open, rec.ToolCallID)
		if len(ts.held.open) == 0 {
			ts.releaseHeld()
		}
	}
	// A narvi_task call that ends while its sub-agent runs (the turn was
	// aborted, and the call with it) stops the sub-agent.
	if tc, ok := ts.taskCalls[rec.ToolCallID]; ok {
		delete(ts.taskCalls, rec.ToolCallID)
		if tc.sub != nil {
			tc.sub.cancelNow()
		}
	}
}

func (ts *turnState) compactionEnd(rec record) {
	var result struct {
		Usage *usage `json:"usage"`
	}
	hasResult := len(rec.Result) > 0 && string(rec.Result) != "null" && json.Unmarshal(rec.Result, &result) == nil
	switch {
	case hasResult:
		ts.compactions++
		u := usage{}
		if result.Usage != nil {
			u = *result.Usage
		}
		ts.addExtraStep(ts.prefix()+"c"+strconv.Itoa(ts.compactions), stepCost(u, ts.provider, ts.model, false, ts.models))
		if rec.Reason == "overflow" {
			ts.warning(overflowWarning)
		}
	case !rec.Aborted:
		ts.warning("pi: compaction failed: " + capText(rec.ErrorMessage, maxWarningText))
	}
}

// entryAppended keeps a trace entry as the lane's pending one (trace.go),
// and records a usage entry inside the turn as a step of its own.
func (ts *turnState) entryAppended(rec record) {
	if ts.trace.appended(rec) {
		return
	}
	e, ok := usageEntryOf(rec)
	if !ok {
		return
	}
	ts.usageEntries++
	ts.addExtraStep(ts.prefix()+"u"+strconv.Itoa(ts.usageEntries), stepCost(*e.Usage, e.Provider, e.Model, false, ts.models))
}

// usageEntryOf returns rec's usage entry, when it is an entry_appended of
// one.
func usageEntryOf(rec record) (usageEntry, bool) {
	if rec.Type != "entry_appended" {
		return usageEntry{}, false
	}
	var e usageEntry
	if json.Unmarshal(rec.Entry, &e) != nil || e.Type != "usage" || e.Usage == nil {
		return usageEntry{}, false
	}
	return e, true
}

// capText cuts s to at most n bytes, never inside a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
