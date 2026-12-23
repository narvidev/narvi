package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/piruntime"
)

// A pi turn fans out to sub-agents through narvi_task (technical plan
// §7.1, docs/DECISIONS.md): Narvi's extension asks with a dialog whose
// placeholder is the request, and this file answers it.
//
// The request is untrusted input. A command pi runs shares pi's user and
// can write records into pi's stdout, so a dialog naming the sub-agent
// channel proves nothing: the request must decode as exactly the four
// fields, name a closed type, hold a description and a prompt within
// their bounds, and name a narvi_task call the turn's own primary process
// started and has not ended, which holds no sub-agent yet; the turn must
// be in flight, neither stopped nor ending; and the bounds must hold. A
// request failing any of these is answered refused and the turn goes on.
// Nothing in a request widens the turn: the sub-agent runs in its turn's
// mode, with its type's tools intersected with the mode's
// (piruntime.SubAgentTools), which never include narvi_task, and its own
// dialogs are answered cancelled, so it starts nothing (flat).

// subAgentRequest is narvi_task's request, the dialog's placeholder.
type subAgentRequest struct {
	CallID      string `json:"callId"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
}

// The bounds on a request before it is decoded: every byte of the prompt
// and the description escaped at its longest (\u00XX), and room for the
// rest. maxCallID bounds the call id it names.
const (
	maxSubAgentRequest = 6*(piruntime.MaxSubAgentPrompt+4*piruntime.MaxSubAgentDescription) + 4096
	maxCallID          = 256
)

// The fixed texts a refused or ended request is answered with: the
// model reads them as narvi_task's error result.
const (
	refuseOversized   = "narvi_task: the request is larger than a sub-agent's request may be"
	refuseMalformed   = "narvi_task: the request is not a sub-agent request"
	refuseType        = "narvi_task: type must be general or explore"
	refuseDescription = "narvi_task: description must be 1 to 200 characters, with no control character"
	refusePrompt      = "narvi_task: prompt must be 1 to 65536 bytes of text"
	refuseNoTurn      = "narvi_task: no turn is running"
	refuseCall        = "narvi_task: the request names no narvi_task call of this turn that is waiting for a sub-agent"
	failStart         = "narvi_task: the sub-agent could not start"
	failPrompt        = "narvi_task: the sub-agent's prompt was refused"
	failExited        = "narvi_task: the sub-agent's process exited"
	failLastText      = "narvi_task: the sub-agent finished but its answer could not be read; check what it changed before running it again"
	noText            = "(the sub-agent ended without a text answer)"
)

// failModel is the answer of a sub-agent whose model or effort pi refused:
// it names both, the turn's own, so the primary is told which effort and
// model a sub-agent cannot run.
func failModel(provider, model, effort string) string {
	return fmt.Sprintf("narvi_task: the sub-agent's model %s/%s at effort %s was refused", provider, model, effort)
}

func refuseAtOnce(n int) string {
	return fmt.Sprintf("narvi_task: at most %d sub-agents run at once; wait for one to finish", n)
}

func refusePerTurn(n int) string {
	return fmt.Sprintf("narvi_task: at most %d sub-agents run in one turn", n)
}

// taskCall is a narvi_task call of the turn's primary in flight: the
// message that made it, and the sub-agent a request started for it.
type taskCall struct {
	messageID string
	sub       *subAgent
}

// subAgent is one sub-agent of a turn.
type subAgent struct {
	primary  *live
	dialogID string
	typ      piruntime.SubAgentType
	req      subAgentRequest
	// parentMessageID is the message whose narvi_task call started it.
	parentMessageID string
	// id is its subTaskId, its pi session's id.
	id string
	// ts is its lane's translation.
	ts *turnState

	ctx        context.Context
	cancel     context.CancelFunc
	cancelled  chan struct{}
	cancelOnce sync.Once
	// settled receives its agent_settled's aborted flag.
	settled chan bool
	// done is closed once its life has ended: its process exited, its
	// request answered.
	done chan struct{}

	mu sync.Mutex
	l  *live
}

// cancelNow cancels the sub-agent: its parent call ended, or its turn is
// stopping or ending. It never blocks.
func (sa *subAgent) cancelNow() {
	sa.cancelOnce.Do(func() {
		close(sa.cancelled)
		sa.cancel()
	})
}

func (sa *subAgent) isCancelled() bool {
	select {
	case <-sa.cancelled:
		return true
	default:
		return false
	}
}

func (sa *subAgent) process() *live {
	sa.mu.Lock()
	defer sa.mu.Unlock()
	return sa.l
}

// claimSubAgentDialog is the primary's dialog handler: it claims an input
// dialog titled with the sub-agent channel's title, which the consumer
// then always answers (dialogRequest); every other dialog is answered
// cancelled at once by piproc.
func claimSubAgentDialog(_, method string, raw json.RawMessage) bool {
	if method != "input" {
		return false
	}
	var req struct {
		Title string `json:"title"`
	}
	return json.Unmarshal(raw, &req) == nil && req.Title == piruntime.SubAgentDialogTitle
}

// dialogRequest handles a dialog request of the primary process l, on its
// consumer, in order with its records: a claimed one is answered refused
// at once or starts a sub-agent, which answers it.
func (a *Adapter) dialogRequest(l *live, raw json.RawMessage) {
	var d struct {
		ID          string `json:"id"`
		Method      string `json:"method"`
		Placeholder string `json:"placeholder"`
	}
	if json.Unmarshal(raw, &d) != nil || d.ID == "" || !claimSubAgentDialog(d.ID, d.Method, raw) {
		return
	}
	sa, reason := a.admit(l, d.ID, d.Placeholder)
	if sa == nil {
		a.count(func(s *Stats) { s.SubAgentRefusals++ })
		a.log.Warn("pi: a sub-agent request was refused", "reason", reason)
		a.answer(l, d.ID, false, reason)
		return
	}
	a.count(func(s *Stats) { s.SubAgents++ })
	a.group.Go(func() error {
		a.runSubAgent(sa)
		return nil
	})
}

// validateRequest decodes and checks a request's own content: exactly its
// four fields, a closed type, a description and a prompt within their
// bounds, a call id. The empty string means it passed.
func validateRequest(placeholder string) (subAgentRequest, piruntime.SubAgentType, string) {
	if len(placeholder) > maxSubAgentRequest {
		return subAgentRequest{}, "", refuseOversized
	}
	var req subAgentRequest
	dec := json.NewDecoder(strings.NewReader(placeholder))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		return subAgentRequest{}, "", refuseMalformed
	}
	if req.CallID == "" || len(req.CallID) > maxCallID || !utf8.ValidString(req.CallID) {
		return subAgentRequest{}, "", refuseMalformed
	}
	typ := piruntime.SubAgentType(req.Type)
	if !typ.Valid() {
		return subAgentRequest{}, "", refuseType
	}
	if !utf8.ValidString(req.Description) || strings.TrimSpace(req.Description) == "" ||
		utf8.RuneCountInString(req.Description) > piruntime.MaxSubAgentDescription ||
		strings.ContainsFunc(req.Description, unicode.IsControl) {
		return subAgentRequest{}, "", refuseDescription
	}
	if !utf8.ValidString(req.Prompt) || strings.TrimSpace(req.Prompt) == "" || len(req.Prompt) > piruntime.MaxSubAgentPrompt {
		return subAgentRequest{}, "", refusePrompt
	}
	return req, typ, ""
}

// admit checks a request against its turn and the bounds, and registers
// its sub-agent: nil and the reason when it is refused.
func (a *Adapter) admit(l *live, dialogID, placeholder string) (*subAgent, string) {
	req, typ, reason := validateRequest(placeholder)
	if reason != "" {
		return nil, reason
	}
	ts := a.current(l)
	if ts == nil {
		return nil, refuseNoTurn
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	switch {
	case ts.finalized || ts.stopRequested || ts.subClosed:
		return nil, refuseNoTurn
	case ts.taskCalls[req.CallID] == nil || ts.taskCalls[req.CallID].sub != nil:
		return nil, refuseCall
	case ts.subRunning >= ts.bounds.AtOnce:
		return nil, refuseAtOnce(ts.bounds.AtOnce)
	case len(ts.subs) >= ts.bounds.PerTurn:
		return nil, refusePerTurn(ts.bounds.PerTurn)
	}
	tc := ts.taskCalls[req.CallID]
	ctx, cancel := context.WithCancel(context.Background())
	id := uuid.NewString()
	sa := &subAgent{
		primary: l, dialogID: dialogID, typ: typ, req: req, parentMessageID: tc.messageID, id: id,
		ts:  ts.newLane(len(ts.subs)+1, id),
		ctx: ctx, cancel: cancel, cancelled: make(chan struct{}), settled: make(chan bool, 1), done: make(chan struct{}),
	}
	tc.sub = sa
	ts.subs = append(ts.subs, sa)
	ts.subRunning++
	return sa, ""
}

// answer answers dialog id of the primary l with {ok, text}.
func (a *Adapter) answer(l *live, id string, ok bool, text string) {
	value, _ := json.Marshal(struct {
		OK   bool   `json:"ok"`
		Text string `json:"text"`
	}{ok, text})
	if err := l.p.AnswerDialog(id, map[string]any{"value": string(value)}); err != nil {
		a.log.Warn("pi: answering a sub-agent request failed", "error", err)
	}
}

// answerCancelled answers dialog id of the primary l cancelled: an error
// result, if the call still waits.
func (a *Adapter) answerCancelled(l *live, id string) {
	if err := l.p.AnswerDialog(id, map[string]any{"cancelled": true}); err != nil {
		a.log.Warn("pi: answering a sub-agent request failed", "error", err)
	}
}

// runSubAgent is one sub-agent's life: a process in a free slot with the
// turn's mode, its type's tools within it and a fresh session; the turn's
// model and effort (a refusal fails this request only); sub_task_start,
// then its prompt; its events translated on its lane; at its settle, its
// last text, its sub_task_finish, the answer, then Stop, which returns
// once its reaper has swept what it left. Cancelled, it is aborted and
// stopped, the spend it reported recorded, unpriced where its message
// never ended, and the request answered cancelled.
func (a *Adapter) runSubAgent(sa *subAgent) {
	defer a.subAgentEnded(sa)
	l, err := a.spawnSubAgent(sa)
	if err != nil {
		a.log.Warn("pi: a sub-agent could not start", "subTaskId", sa.id, "error", err)
		a.endUnannounced(sa, failStart)
		return
	}
	a.storeRequests(sa.ts, l) // until the process stops
	if err := l.p.SetModel(sa.ctx, sa.ts.provider, sa.ts.model, sa.ts.effort); err != nil {
		a.log.Warn("pi: a sub-agent's model was refused", "subTaskId", sa.id, "error", err)
		a.retire(context.Background(), l)
		a.endUnannounced(sa, failModel(sa.ts.provider, sa.ts.model, sa.ts.effort))
		return
	}
	if !a.announce(sa) {
		a.retire(context.Background(), l)
		a.endUnannounced(sa, "")
		return
	}
	if reason := a.promptSubAgent(sa, l); reason != "" {
		sa.ts.finalize(failed(reason))
		a.answer(sa.primary, sa.dialogID, false, reason)
		a.retire(context.Background(), l)
		return
	}
	select {
	case aborted := <-sa.settled:
		text, read := a.lastText(l)
		out := sa.ts.settle(aborted, a.RuntimeVersion(), a.cfg.SandboxID)
		if !read && out.result == sandboxws.ExecutionCompleteOutcomeCompleted {
			// Its answer is lost: never reported as a completion with no
			// text.
			out = failed(reasonLastText)
		}
		// The lane may have ended first (its process exited right after
		// its settle): the answer is then what its sub_task_finish says.
		sa.ts.finalize(out)
		a.answerOutcome(sa, sa.ts.recorded(), text)
		a.retire(context.Background(), l)
	case <-l.consumed:
		// Its process ended on its own; its lane ended with it. Stop
		// still confirms the exit and hands its slot back.
		a.answerOutcome(sa, sa.ts.recorded(), "")
		a.retire(context.Background(), l)
	case <-sa.cancelled:
		sa.ts.markStopRequested()
		if _, err := l.p.Call(context.Background(), map[string]any{"type": "abort"}); err != nil {
			a.log.Warn("pi: aborting a cancelled sub-agent failed", "subTaskId", sa.id, "error", err)
		}
		// Its stream's end finalizes its lane, cancelled, recording what
		// its message in flight reported.
		a.retire(context.Background(), l)
		a.answerCancelled(sa.primary, sa.dialogID)
	}
}

// endUnannounced ends a sub-agent that never sent its sub_task_start:
// its lane closed with no event, the request answered failed with
// reason, or cancelled when it was cancelled or reason is empty.
func (a *Adapter) endUnannounced(sa *subAgent, reason string) {
	sa.ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped})
	if reason == "" || sa.isCancelled() {
		a.answerCancelled(sa.primary, sa.dialogID)
		return
	}
	a.answer(sa.primary, sa.dialogID, false, reason)
}

// spawnSubAgent starts sa's process in a slot of its own.
func (a *Adapter) spawnSubAgent(sa *subAgent) (*live, error) {
	tools, ok := piruntime.SubAgentTools(sa.typ, sa.primary.mode)
	if !ok {
		return nil, fmt.Errorf("pi: no tools for a %s sub-agent in mode %s", sa.typ, sa.primary.mode)
	}
	servers, mcpFile := a.mcpFor(sa.primary.mode, &sa.typ)
	l := &live{
		mode: sa.primary.mode, session: sa.id, creds: sa.primary.creds, sub: sa,
		models: sa.primary.models, entries: sa.primary.entries,
		events: make(chan queued, eventQueue), consumed: make(chan struct{}),
	}
	p, err := a.spawn(sa.ctx, piproc.Config{
		Profile: piruntime.Profile{
			Layout:           a.cfg.Layout,
			WorkDir:          a.cfg.WorkDir,
			SessionDir:       a.cfg.SessionDir,
			SessionID:        sa.id,
			Mode:             sa.primary.mode,
			InstructionsPath: a.cfg.InstructionsPath,
			Tools:            tools,
			MCPServers:       servers,
		},
		Environment: piruntime.Environment{CommandEnvPath: a.cfg.CommandEnvPath, APIKeys: sa.primary.credentials.APIKeys},
		Pin:         a.cfg.Pin,
		Slots:       a.cfg.Slots,
		ToolsDir:    a.cfg.ToolsDir,
		Ownership:   a.cfg.Ownership,
		Models:      sa.primary.entries,
		ChatGPT:     sa.primary.credentials.ChatGPT,
		MCPFile:     mcpFile,
		Credential:  a.cfg.Credential,
		Timeouts:    a.cfg.Timeouts,
		OnEvent:     func(raw json.RawMessage) { l.events <- queued{raw: raw} },
		// No OnDialog: every dialog of a sub-agent is answered cancelled
		// at once, so it starts no sub-agent of its own.
	})
	if err != nil {
		return nil, err
	}
	l.p = p
	a.count(func(s *Stats) { s.Spawns++ })
	sa.mu.Lock()
	sa.l = l
	sa.mu.Unlock()
	a.group.Go(func() error { return a.consume(l) })
	if r := p.Reaper(); r.Started && !r.Subreaper {
		a.count(func(s *Stats) { s.SubreaperUnavailable++ })
	}
	return l, nil
}

// announce sends sa's sub_task_start, unless it was cancelled or its turn
// has ended; it reports whether it was sent.
func (a *Adapter) announce(sa *subAgent) bool {
	sa.ts.mu.Lock()
	defer sa.ts.mu.Unlock()
	if sa.isCancelled() || sa.ts.finalized {
		return false
	}
	callID, subType := sa.req.CallID, string(sa.typ)
	sa.ts.announced = sa.ts.parent.emitFromLane(sandboxws.SubTaskStart{
		Type: "sub_task_start", MessageId: uuid.NewString(), SessionId: sa.ts.cmd.SessionId, Gen: sa.ts.cmd.Gen,
		SubTaskId: sa.id, Label: sa.req.Description, ParentMessageId: sa.parentMessageID,
		ParentCallId: &callID, SubAgentType: &subType,
	})
	return sa.ts.announced
}

// promptSubAgent sends sa's prompt; the empty string means its run
// started, anything else is why it did not.
func (a *Adapter) promptSubAgent(sa *subAgent, l *live) string {
	data, err := l.p.Prompt(sa.ctx, sa.req.Prompt)
	if err != nil {
		if sa.isCancelled() {
			sa.ts.markStopRequested()
		}
		a.log.Warn("pi: a sub-agent's prompt was refused", "subTaskId", sa.id, "error", err)
		return failPrompt
	}
	var resp struct {
		Disposition string `json:"disposition"`
	}
	_ = json.Unmarshal(data, &resp)
	if resp.Disposition != "started" {
		return failPrompt
	}
	return ""
}

// lastText is a settled sub-agent's last text answer; read is false when
// it could not be read (pi refused or never answered, or its stream
// ended), as opposed to a sub-agent that ended with no text.
func (a *Adapter) lastText(l *live) (text string, read bool) {
	data, err := l.p.Call(context.Background(), map[string]any{"type": "get_last_assistant_text"})
	if err != nil {
		a.log.Warn("pi: reading a sub-agent's last text failed", "error", err)
		return "", false
	}
	var resp struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		a.log.Warn("pi: a sub-agent's last text is not one", "error", err)
		return "", false
	}
	if resp.Text == nil {
		return "", true
	}
	return *resp.Text, true
}

// answerOutcome answers sa's request with how its lane ended, the outcome
// its sub_task_finish carries: its last text when it completed, why it
// failed, or cancelled.
func (a *Adapter) answerOutcome(sa *subAgent, out outcome, text string) {
	switch out.result {
	case sandboxws.ExecutionCompleteOutcomeCompleted:
		if text == "" {
			text = noText
		}
		a.answer(sa.primary, sa.dialogID, true, text)
	case sandboxws.ExecutionCompleteOutcomeCancelled:
		a.answerCancelled(sa.primary, sa.dialogID)
	default:
		a.answer(sa.primary, sa.dialogID, false, failureAnswer(out.reason))
	}
}

// failureAnswer is what the model reads of a sub-agent that failed.
func failureAnswer(reason string) string {
	switch reason {
	case reasonExited, reasonStreamEnded:
		return failExited
	case reasonLastText:
		return failLastText
	}
	return "narvi_task: the sub-agent failed: " + reason
}

// subAgentEnded is the end of sa's life: no longer running, its turn told.
func (a *Adapter) subAgentEnded(sa *subAgent) {
	sa.cancel()
	parent := sa.ts.parent
	parent.mu.Lock()
	parent.subRunning--
	parent.mu.Unlock()
	close(sa.done)
}

// handleSub is one record of sub-agent process l's, on its consumer.
func (a *Adapter) handleSub(l *live, raw json.RawMessage) {
	var rec record
	if json.Unmarshal(raw, &rec) != nil {
		return
	}
	switch rec.Type {
	case "extension_error":
		a.count(func(s *Stats) { s.ExtensionErrors++ })
		a.log.Warn("pi: an extension handler of a sub-agent failed", "record", capText(string(raw), maxWarningText))
		return
	case "extension_ui_request":
		a.uiRecord(l, raw)
		return
	}
	sa := l.sub
	if sa.ts.isFinalized() {
		if _, ok := usageEntryOf(rec); ok {
			a.breach(l)
		}
		return
	}
	if settled, aborted := sa.ts.handle(rec); settled {
		select {
		case sa.settled <- aborted:
		default:
		}
	}
}

// cancelSubAgents cancels every sub-agent of ts: its turn is stopping.
func (ts *turnState) cancelSubAgents() {
	ts.mu.Lock()
	subs := slices.Clone(ts.subs)
	ts.mu.Unlock()
	for _, sa := range subs {
		sa.cancelNow()
	}
}

// drainSubAgents runs before ts's execution_complete (decision 18): no
// sub-agent starts any more, every one is cancelled (one that already
// answered is only stopping), and each is waited for until its process
// has exited, up to the drain's bound. One still running then has its
// reaper's process group killed, and its lane ends cancelled, recording
// the spend it reported, unpriced where its message never ended, so every
// cost of the turn precedes its end.
func (a *Adapter) drainSubAgents(ts *turnState) {
	ts.mu.Lock()
	ts.subClosed = true
	subs := slices.Clone(ts.subs)
	ts.mu.Unlock()
	if len(subs) == 0 {
		return
	}
	for _, sa := range subs {
		sa.cancelNow()
	}
	timer := time.NewTimer(a.cfg.Timeouts.SubAgentDrain)
	defer timer.Stop()
	expired := false
	var late []*subAgent
	for _, sa := range subs {
		if !expired {
			select {
			case <-sa.done:
				continue
			case <-timer.C:
				expired = true
			}
		}
		select {
		case <-sa.done:
		default:
			late = append(late, sa)
		}
	}
	for _, sa := range late {
		a.count(func(s *Stats) { s.SubAgentsKilled++ })
		a.log.Warn("pi: a sub-agent did not exit within the drain; killing its reaper", "subTaskId", sa.id)
		if l := sa.process(); l != nil {
			if err := l.p.Kill(); err != nil {
				a.log.Warn("pi: killing a sub-agent's reaper failed", "subTaskId", sa.id, "error", err)
			}
		}
		sa.ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped})
	}
}
