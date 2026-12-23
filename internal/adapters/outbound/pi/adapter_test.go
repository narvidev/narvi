package pi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// fakeProc is a scripted pi: a prompt's answer is followed by the records
// its script returns, written from its own goroutine as pi writes them.
type fakeProc struct {
	cfg      piproc.Config
	script   func(text string) []string
	messages int

	mu          sync.Mutex
	calls       []string
	setModelErr error
	// promptErr is the prompt's refusal, before any run starts.
	promptErr   error
	disposition string
	abortHangs  bool
	// streamOnly makes die end the stream while the process still runs,
	// as a record over the bound does, with that read error.
	streamOnly bool
	// onSetModel and onPrompt run inside SetModel and before a prompt is
	// answered, to play a Stop arriving then.
	onSetModel, onPrompt func()
	// reapLate makes Exited lag behind the stream's end, as the
	// supervisor's reaping of pi's reaper does.
	reapLate bool
	// running is a run in flight: an abort ends only that.
	running bool
	stopped bool
	// stopping is set, under mu, as Stop begins: from then on no
	// goroutine joins group, so every group.Go happens before Stop's
	// group.Wait, as a WaitGroup requires.
	stopping  bool
	done      chan struct{}
	closeOnce sync.Once
	group     errgroup.Group

	// answers are the dialog answers sent; onAnswer plays pi's reaction
	// to one.
	answers  []dialogAnswer
	onAnswer func(id string, fields map[string]any)
	// lastText is get_last_assistant_text's answer; lastTextErr its
	// refusal; dieOnLastText ends the stream as it is asked, a process
	// dying right after its settle.
	lastText      string
	lastTextErr   error
	dieOnLastText bool
	// stopHangs makes Stop wait until Kill, as a reaper that does not
	// exit does.
	stopHangs bool
	killed    bool
	killCh    chan struct{}
	killOnce  sync.Once
	// spool holds what ReadSpool answers, spoolErr OpenSpool's error; both
	// calls are recorded in calls, as "open" and "close".
	spool    fakeSpool
	spoolErr error
}

// dialogAnswer is one extension_ui_response sent.
type dialogAnswer struct {
	id     string
	fields map[string]any
}

func (f *fakeProc) emit(lines ...string) {
	for _, l := range lines {
		f.cfg.OnEvent(json.RawMessage(l))
	}
}

func (f *fakeProc) Call(_ context.Context, cmd map[string]any) (json.RawMessage, error) {
	kind, _ := cmd["type"].(string)
	f.mu.Lock()
	f.calls = append(f.calls, kind)
	disposition, abortHangs, promptErr := f.disposition, f.abortHangs, f.promptErr
	f.mu.Unlock()
	select {
	case <-f.done:
		return nil, piproc.ErrRPCClosed
	default:
	}
	switch kind {
	case "prompt":
		if promptErr != nil {
			return nil, promptErr
		}
		if disposition == "" {
			disposition = "started"
		}
		if disposition == "started" {
			f.mu.Lock()
			f.running = true
			f.mu.Unlock()
		}
		text, _ := cmd["message"].(string)
		if disposition == "started" && f.script != nil {
			lines := f.script(text)
			f.goUnlessStopping(func() { f.emit(lines...) })
		}
		return json.RawMessage(`{"disposition":"` + disposition + `"}`), nil
	case "get_last_assistant_text":
		f.mu.Lock()
		text, textErr, die := f.lastText, f.lastTextErr, f.dieOnLastText
		f.mu.Unlock()
		if die {
			f.die()
			return nil, piproc.ErrRPCClosed
		}
		if textErr != nil {
			return nil, textErr
		}
		data, _ := json.Marshal(map[string]any{"text": text})
		return data, nil
	case "abort":
		if abortHangs {
			return nil, errors.New("no answer")
		}
		// An idle pi has nothing to abort, and says nothing.
		f.mu.Lock()
		running := f.running
		f.running = false
		f.mu.Unlock()
		if running {
			f.goUnlessStopping(func() { f.emit(`{"type":"agent_settled","aborted":true}`) })
		}
		return nil, nil
	}
	return nil, nil
}

func (f *fakeProc) Prompt(ctx context.Context, message string) (json.RawMessage, error) {
	if f.onPrompt != nil {
		f.onPrompt()
	}
	return f.Call(ctx, map[string]any{"type": "prompt", "message": message})
}

func (f *fakeProc) StreamErr() error {
	select {
	case <-f.done:
	default:
		return nil
	}
	if f.streamOnly {
		return bufio.ErrTooLong
	}
	return nil
}

func (f *fakeProc) State(context.Context) (piproc.State, error) {
	return piproc.State{SessionID: f.cfg.Profile.SessionID, MessageCount: f.messages}, nil
}

func (f *fakeProc) SetModel(_ context.Context, provider, model, level string) error {
	if f.onSetModel != nil {
		f.onSetModel()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "set_model "+provider+"/"+model+"@"+level)
	return f.setModelErr
}

// goUnlessStopping runs fn on group unless Stop has begun: a process
// being stopped starts no new output.
func (f *fakeProc) goUnlessStopping(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopping {
		return
	}
	f.group.Go(func() error {
		fn()
		return nil
	})
}

func (f *fakeProc) Stop(context.Context) error {
	f.mu.Lock()
	f.stopping = true
	hangs := f.stopHangs
	f.mu.Unlock()
	if hangs {
		<-f.killCh
	}
	_ = f.group.Wait()
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	f.die()
	return nil
}

// isStopped reports whether Stop was called.
func (f *fakeProc) isStopped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

// die ends the fake's stream, as pi's exit does.
func (f *fakeProc) die() { f.closeOnce.Do(func() { close(f.done) }) }

func (f *fakeProc) Done() <-chan struct{} { return f.done }

func (f *fakeProc) Exited() (supervisor.ExitResult, bool) {
	f.mu.Lock()
	alive := (f.streamOnly || f.reapLate) && !f.stopped
	f.mu.Unlock()
	if alive {
		return supervisor.ExitResult{}, false
	}
	select {
	case <-f.done:
		return supervisor.ExitResult{}, true
	default:
		return supervisor.ExitResult{}, false
	}
}

func (f *fakeProc) Stderr() string { return "" }

// AnswerDialog records the answer, and runs onAnswer.
func (f *fakeProc) AnswerDialog(id string, fields map[string]any) error {
	f.mu.Lock()
	f.answers = append(f.answers, dialogAnswer{id: id, fields: fields})
	onAnswer := f.onAnswer
	f.mu.Unlock()
	if onAnswer != nil {
		f.goUnlessStopping(func() { onAnswer(id, fields) })
	}
	return nil
}

// Kill records the kill, releases a hanging Stop and ends the stream, as
// a killed reaper takes pi with it.
func (f *fakeProc) Kill() error {
	f.mu.Lock()
	f.killed = true
	f.mu.Unlock()
	f.killOnce.Do(func() { close(f.killCh) })
	f.die()
	return nil
}

func (f *fakeProc) OpenSpool() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "open")
	return f.spoolErr
}

func (f *fakeProc) CloseSpool() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "close")
	return nil
}

func (f *fakeProc) ReadSpool(n, size int64) ([]byte, error) { return f.spool.ReadSpool(n, size) }

func (f *fakeProc) Reaper() piproc.ReaperReport {
	return piproc.ReaperReport{Started: true, Subreaper: true}
}

// fakeRig is an adapter over fake processes.
type fakeRig struct {
	mu      sync.Mutex
	spawned []*fakeProc
	script  func(text string) []string
	edit    func(*fakeProc)
	creds   piruntime.Credentials
	adapter *Adapter
}

func newFakeRig(t *testing.T, script func(text string) []string, opts ...func(*Config)) *fakeRig {
	t.Helper()
	r := &fakeRig{script: script, creds: piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: "anthropic", Key: "k1"}}}}
	cfg := Config{
		DefaultModel: "anthropic/claude-haiku-4-5",
		SandboxID:    "sbx-fake",
		Pin:          piruntime.Pinned{PiVersion: "1.8.0"},
		Credentials: func(context.Context) (piruntime.Credentials, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.creds, nil
		},
	}
	for _, o := range opts {
		o(&cfg)
	}
	r.adapter = newAdapter(cfg, func(_ context.Context, pc piproc.Config) (process, error) {
		f := &fakeProc{cfg: pc, script: r.script, done: make(chan struct{}), killCh: make(chan struct{})}
		r.mu.Lock()
		if r.edit != nil {
			r.edit(f)
		}
		r.spawned = append(r.spawned, f)
		r.mu.Unlock()
		return f, nil
	})
	t.Cleanup(r.adapter.Close)
	return r
}

func (r *fakeRig) procs() []*fakeProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*fakeProc(nil), r.spawned...)
}

func (r *fakeRig) run(ctx context.Context, t *testing.T, cmd sandboxws.Prompt) ([]any, string, error) {
	t.Helper()
	c := &collector{}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	id, err := r.adapter.StartTurn(ctx, cmd, c.sink, nil)
	return c.payloads(), id, err
}

func lastComplete(t *testing.T, events []any) sandboxws.ExecutionComplete {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("no events")
	}
	ec, ok := events[len(events)-1].(sandboxws.ExecutionComplete)
	if !ok {
		t.Fatalf("the last event is %T, not execution_complete: %#v", events[len(events)-1], events)
	}
	for _, ev := range events[:len(events)-1] {
		if _, dup := ev.(sandboxws.ExecutionComplete); dup {
			t.Fatalf("two execution_complete: %#v", events)
		}
	}
	return ec
}

const (
	assistantStart = `{"type":"message_start","message":{"role":"assistant","content":[]}}`
	assistantEnd   = `{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"stop","content":[{"type":"text","text":"ok"}],"usage":{"input":5,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":6,"cost":{"total":0.01}}}}`
	settled        = `{"type":"agent_settled","aborted":false}`
)

func okScript(string) []string { return []string{assistantStart, assistantEnd, settled} }

func turnCmd(conversation *string) sandboxws.Prompt {
	cmd := testCmd()
	cmd.ConversationId = sandboxws.PromptConversationId(conversation)
	return cmd
}

// TestStartTurn_ProcessReuse: a turn in the live process's mode, session
// and credentials reuses it; a mode change, another session, new keys or a
// new ChatGPT token start a new process on the session, the previous one
// stopped first. The token reaches the spawn's auth file, never its
// environment.
func TestStartTurn_ProcessReuse(t *testing.T) {
	r := newFakeRig(t, okScript)
	_, conv, err := r.run(context.Background(), t, turnCmd(nil))
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		name  string
		cmd   func() sandboxws.Prompt
		creds *piruntime.Credentials
		procs int
		mode  piruntime.Mode
	}{
		{"the same mode, session and keys", func() sandboxws.Prompt { return turnCmd(&conv) }, nil, 1, piruntime.ModeBuild},
		{"plan mode", func() sandboxws.Prompt { c := turnCmd(&conv); c.PlanMode = true; return c }, nil, 2, piruntime.ModePlan},
		{"build again", func() sandboxws.Prompt { return turnCmd(&conv) }, nil, 3, piruntime.ModeBuild},
		{"new keys", func() sandboxws.Prompt { return turnCmd(&conv) }, &piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: "anthropic", Key: "k2"}}}, 4, piruntime.ModeBuild},
		{"another session", func() sandboxws.Prompt { other := "other-conv"; return turnCmd(&other) }, nil, 5, piruntime.ModeBuild},
		{"the ChatGPT link's token", func() sandboxws.Prompt { return turnCmd(&conv) }, &piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: "anthropic", Key: "k2"}}, ChatGPT: &piruntime.ChatGPTToken{Access: "t1", Expires: 1767225600000}}, 6, piruntime.ModeBuild},
		{"the same token", func() sandboxws.Prompt { return turnCmd(&conv) }, &piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: "anthropic", Key: "k2"}}, ChatGPT: &piruntime.ChatGPTToken{Access: "t1", Expires: 1767225600000}}, 6, piruntime.ModeBuild},
		{"a refreshed token", func() sandboxws.Prompt { return turnCmd(&conv) }, &piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: "anthropic", Key: "k2"}}, ChatGPT: &piruntime.ChatGPTToken{Access: "t2", Expires: 1767830400000}}, 7, piruntime.ModeBuild},
		{"the same token, a later expiry", func() sandboxws.Prompt { return turnCmd(&conv) }, &piruntime.Credentials{APIKeys: []piruntime.APIKey{{Provider: "anthropic", Key: "k2"}}, ChatGPT: &piruntime.ChatGPTToken{Access: "t2", Expires: 1768435200000}}, 8, piruntime.ModeBuild},
	}
	for _, s := range steps {
		if s.creds != nil {
			r.mu.Lock()
			r.creds = *s.creds
			r.mu.Unlock()
		}
		events, _, err := r.run(context.Background(), t, s.cmd())
		if err != nil {
			t.Fatal(err)
		}
		if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: %+v", s.name, ec)
		}
		procs := r.procs()
		if len(procs) != s.procs {
			t.Fatalf("%s: %d processes, want %d", s.name, len(procs), s.procs)
		}
		last := procs[len(procs)-1]
		tools, _ := piruntime.ToolsFor(s.mode)
		if last.cfg.Profile.Mode != s.mode || strings.Join(last.cfg.Profile.Tools, ",") != strings.Join(tools, ",") {
			t.Errorf("%s: process mode %s tools %v", s.name, last.cfg.Profile.Mode, last.cfg.Profile.Tools)
		}
		for _, p := range procs[:len(procs)-1] {
			if !p.isStopped() {
				t.Errorf("%s: a replaced process was not stopped", s.name)
			}
		}
	}
	procs := r.procs()
	if got := procs[3].cfg.Environment.APIKeys; len(got) != 1 || got[0].Key != "k2" {
		t.Errorf("the process after the key change got %v", got)
	}
	for i, want := range map[int]*piruntime.ChatGPTToken{4: nil, 5: {Access: "t1", Expires: 1767225600000}, 6: {Access: "t2", Expires: 1767830400000}, 7: {Access: "t2", Expires: 1768435200000}} {
		got := procs[i].cfg.ChatGPT
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("process %d's ChatGPT token = %v, want %v", i, got, want)
		}
		if env := procs[i].cfg.Environment.APIKeys; len(env) != 1 || env[0].Key != "k2" {
			t.Errorf("process %d's environment keys = %v, want k2 alone", i, env)
		}
	}
}

// TestStartTurn_SentinelFixRunsInItsMode: pi declares
// sentinel_fix_restriction, so a sentinel fix's turn is no longer refused:
// it runs in a process of mode sentinel_fix holding the build tools, where
// Narvi's extension holds edit and write to the test and doc patterns
// (TestRealPi_SentinelBlocks); its plan-mode turn runs in plan mode, plan
// winning as on OpenCode.
func TestStartTurn_SentinelFixRunsInItsMode(t *testing.T) {
	r := newFakeRig(t, okScript, func(c *Config) { c.CapabilityRestricted = true })
	for _, step := range []struct {
		name     string
		planMode bool
		mode     piruntime.Mode
	}{
		{"a sentinel fix's turn", false, piruntime.ModeSentinelFix},
		{"its plan-mode turn", true, piruntime.ModePlan},
	} {
		cmd := turnCmd(nil)
		cmd.PlanMode = step.planMode
		events, _, err := r.run(context.Background(), t, cmd)
		if err != nil {
			t.Fatal(err)
		}
		if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
			t.Fatalf("%s: execution_complete = %+v (%v), want completed", step.name, ec, ec.Reason)
		}
		procs := r.procs()
		last := procs[len(procs)-1]
		tools, _ := piruntime.ToolsFor(step.mode)
		if last.cfg.Profile.Mode != step.mode || !slices.Equal(last.cfg.Profile.Tools, tools) {
			t.Errorf("%s: process mode %s tools %v, want %s %v", step.name, last.cfg.Profile.Mode, last.cfg.Profile.Tools, step.mode, tools)
		}
	}
}

// TestStartTurn_RefusedBeforeAnythingIsSent: a conversation id pi does
// not accept, a model pi refuses, a prompt queued or handled, each end the
// turn failed naming why and the prompt it ends; a turn naming no model or
// such a conversation id starts no process.
func TestStartTurn_RefusedBeforeAnythingIsSent(t *testing.T) {
	tests := []struct {
		name   string
		opt    func(*Config)
		edit   func(*fakeProc)
		reason string
		spawns int
		// conversation, when set, is the conversation id the prompt names.
		conversation string
	}{
		{"a refused conversation id", nil, nil, "is not a session id pi accepts", 0, "not a session id"},
		{"no model", func(c *Config) { c.DefaultModel = "" }, nil, "names no provider/model", 0, ""},
		{"a refused model", nil, func(f *fakeProc) { f.setModelErr = errors.New("Model not found") }, "model anthropic/claude-haiku-4-5 at effort \"medium\" was refused", 1, ""},
		{"a queued prompt", nil, func(f *fakeProc) { f.disposition = "queued" }, reasonQueued, 1, ""},
		{"a handled prompt", nil, func(f *fakeProc) { f.disposition = "handled" }, reasonHandled, 1, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var opts []func(*Config)
			if tc.opt != nil {
				opts = append(opts, tc.opt)
			}
			r := newFakeRig(t, okScript, opts...)
			r.edit = tc.edit
			cmd := turnCmd(nil)
			if tc.conversation != "" {
				cmd = turnCmd(&tc.conversation)
			}
			events, _, err := r.run(context.Background(), t, cmd)
			if err != nil {
				t.Fatal(err)
			}
			ec := lastComplete(t, events)
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || !strings.Contains(*ec.Reason, tc.reason) {
				t.Errorf("execution_complete = %+v (%v), want failed naming %q", ec, ec.Reason, tc.reason)
			}
			assertEndNamesPrompt(t, ec, testCmd().MessageId)
			if got := len(r.procs()); got != tc.spawns {
				t.Errorf("%d processes, want %d", got, tc.spawns)
			}
		})
	}
}

// TestStartTurn_Stop: Stop aborts the turn, which ends cancelled; a pi
// that does not answer the abort is stopped, and the turn still ends
// cancelled.
func TestStartTurn_Stop(t *testing.T) {
	for _, hangs := range []bool{false, true} {
		t.Run(map[bool]string{false: "abort answered", true: "abort unanswered"}[hangs], func(t *testing.T) {
			started := make(chan struct{})
			r := newFakeRig(t, func(string) []string {
				close(started)
				return []string{assistantStart}
			})
			r.edit = func(f *fakeProc) { f.abortHangs = hangs }
			var g errgroup.Group
			g.Go(func() error {
				<-started
				for !r.adapter.hasProcess() {
					time.Sleep(time.Millisecond)
				}
				return r.adapter.Stop(context.Background(), sandboxws.Stop{})
			})
			events, _, err := r.run(context.Background(), t, turnCmd(nil))
			if err != nil || g.Wait() != nil {
				t.Fatal(err)
			}
			ec := lastComplete(t, events)
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCancelled || ec.Interruption != nil {
				t.Errorf("execution_complete = %+v, want cancelled with no interruption", ec)
			}
			assertEndNamesPrompt(t, ec, testCmd().MessageId)
		})
	}
}

// TestStartTurn_Shutdown: a turn whose context ends (the sandbox agent
// stopping) ends cancelled with interruption sandbox_stopping, the spend
// of a message that never ended recorded unpriced first, and StartTurn
// returns the context's error.
func TestStartTurn_Shutdown(t *testing.T) {
	started := make(chan struct{})
	r := newFakeRig(t, func(string) []string {
		defer close(started)
		return []string{assistantStart, `{"type":"message_update","usage":{"input":40,"output":3,"cacheRead":0,"cacheWrite":0,"totalTokens":43,"cost":{"total":0.2}},"assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"par"}}`}
	})
	r.edit = func(f *fakeProc) { f.abortHangs = true }
	ctx, cancel := context.WithCancel(context.Background())
	var g errgroup.Group
	g.Go(func() error {
		<-started
		time.Sleep(50 * time.Millisecond)
		cancel()
		return nil
	})
	events, _, err := r.run(ctx, t, turnCmd(nil))
	_ = g.Wait()
	if !errors.Is(err, context.Canceled) {
		t.Errorf("StartTurn = %v, want the context's error", err)
	}
	ec := lastComplete(t, events)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCancelled || ec.Interruption == nil || *ec.Interruption != sandboxws.ExecutionCompleteInterruptionSandboxStopping {
		t.Errorf("execution_complete = %+v, want cancelled with interruption sandbox_stopping", ec)
	}
	assertEndNamesPrompt(t, ec, testCmd().MessageId)
	sf, ok := events[len(events)-2].(sandboxws.StepFinish)
	if !ok || sf.Cost.Tokens.Input != 40 || sf.Cost.Usd != nil {
		t.Errorf("before execution_complete: %#v, want the unended message's usage, unpriced", events[len(events)-2])
	}
}

// TestStartTurn_ProcessDies: pi exiting mid-turn fails the turn with a
// fixed reason, and the next turn starts a new process.
func TestStartTurn_ProcessDies(t *testing.T) {
	r := newFakeRig(t, nil)
	var victim atomic.Pointer[fakeProc]
	r.script = func(string) []string {
		victim.Store(r.procs()[len(r.procs())-1])
		return []string{assistantStart}
	}
	var g errgroup.Group
	g.Go(func() error {
		for victim.Load() == nil {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		victim.Load().die()
		return nil
	})
	events, _, err := r.run(context.Background(), t, turnCmd(nil))
	_ = g.Wait()
	if err != nil {
		t.Fatal(err)
	}
	ec := lastComplete(t, events)
	if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || *ec.Reason != reasonExited {
		t.Errorf("execution_complete = %+v, want failed: %s", ec, reasonExited)
	}
	assertEndNamesPrompt(t, ec, testCmd().MessageId)
	r.script = okScript
	events, _, err = r.run(context.Background(), t, turnCmd(nil))
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted || len(r.procs()) != 2 {
		t.Errorf("the next turn: %+v on %d processes, want completed on a new one", ec, len(r.procs()))
	}
}

// TestStartTurn_StreamEndsWhileRunning: pi's output ending while pi still
// runs (a record over the bound, a closed stdout) is fatal to the process:
// it is stopped, and the turn fails with a fixed reason.
func TestStartTurn_StreamEndsWhileRunning(t *testing.T) {
	r := newFakeRig(t, nil)
	var victim atomic.Pointer[fakeProc]
	r.edit = func(f *fakeProc) { f.streamOnly = true }
	r.script = func(string) []string {
		victim.Store(r.procs()[len(r.procs())-1])
		return []string{assistantStart}
	}
	var g errgroup.Group
	g.Go(func() error {
		for victim.Load() == nil {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		victim.Load().die()
		return nil
	})
	events, _, err := r.run(context.Background(), t, turnCmd(nil))
	_ = g.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || *ec.Reason != reasonStreamEnded {
		t.Errorf("execution_complete = %+v, want failed: %s", ec, reasonStreamEnded)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !victim.Load().isStopped() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !victim.Load().isStopped() {
		t.Error("a process whose stream ended while it ran was not stopped")
	}
}

// TestStartTurn_BreachOutsideATurn: usage reported once the turn has
// ended, a prompt-cache refresh, is counted, its process stopped and
// never reused; nothing reaches the ended turn's stream.
func TestStartTurn_BreachOutsideATurn(t *testing.T) {
	r := newFakeRig(t, okScript)
	events, _, err := r.run(context.Background(), t, turnCmd(nil))
	if err != nil {
		t.Fatal(err)
	}
	n := len(events)
	first := r.procs()[0]
	first.emit(`{"type":"entry_appended","entry":{"type":"usage","kind":"cache_warm","provider":"anthropic","model":"claude-haiku-4-5","usage":{"input":1000,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":1001,"cost":{"total":0.3}}}}`)
	deadline := time.Now().Add(5 * time.Second)
	for r.adapter.Stats().Breaches == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := r.adapter.Stats().Breaches; got != 1 {
		t.Fatalf("breaches = %d, want 1", got)
	}
	if len(events) != n {
		t.Error("the breach reached the ended turn's stream")
	}
	if _, _, err := r.run(context.Background(), t, turnCmd(nil)); err != nil {
		t.Fatal(err)
	}
	if procs := r.procs(); len(procs) != 2 || !procs[0].isStopped() {
		t.Errorf("after a breach: %d processes, first stopped %v; want it stopped and a new one", len(procs), procs[0].isStopped())
	}
}

// TestStartTurn_NothingAfterComplete: records the process writes after
// the turn's agent_settled never reach its stream: every step_finish
// precedes execution_complete.
func TestStartTurn_NothingAfterComplete(t *testing.T) {
	r := newFakeRig(t, func(string) []string {
		return []string{assistantStart, assistantEnd, settled, assistantStart, assistantEnd}
	})
	c := &collector{}
	if _, err := r.adapter.StartTurn(context.Background(), turnCmd(nil), c.sink, nil); err != nil {
		t.Fatal(err)
	}
	_ = r.procs()[0].group.Wait()
	time.Sleep(20 * time.Millisecond)
	lastComplete(t, c.payloads())
}

// TestStartTurn_ModelAndEffort: the turn's own model and effort, or the
// session's default model at the catalogue's default level when the turn
// names no effort, resolved before pi starts, are set before every prompt:
// SetModel is always given a level, never an empty one.
func TestStartTurn_ModelAndEffort(t *testing.T) {
	r := newFakeRig(t, okScript)
	cmd := turnCmd(nil)
	model, effort := "openai/gpt-5", "high"
	cmd.Model, cmd.Effort = &model, &effort
	if _, _, err := r.run(context.Background(), t, cmd); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.run(context.Background(), t, turnCmd(nil)); err != nil {
		t.Fatal(err)
	}
	var sets []string
	for _, p := range r.procs() {
		for _, c := range p.calls {
			if strings.HasPrefix(c, "set_model") {
				sets = append(sets, c)
			}
		}
	}
	if want := "set_model openai/gpt-5@high|set_model anthropic/claude-haiku-4-5@" + piDefaultLevel(t, "anthropic/claude-haiku-4-5"); strings.Join(sets, "|") != want {
		t.Errorf("set_model calls = %v, want %s", sets, want)
	}
}

// piDefaultLevel is model's default level in pi's generated catalogue,
// read from it, never written here.
func piDefaultLevel(t *testing.T, model string) string {
	t.Helper()
	provider, id, _ := strings.Cut(model, "/")
	level, ok := modelcatalog.PiDefaultLevel(provider, id)
	if !ok {
		t.Fatalf("pi's catalogue does not list %s", model)
	}
	return level
}

// piLevels is model's levels in pi's generated catalogue.
func piLevels(t *testing.T, model string) []string {
	t.Helper()
	provider, id, _ := strings.Cut(model, "/")
	m, ok := modelcatalog.PiModelOf(provider, id)
	if !ok {
		t.Fatalf("pi's catalogue does not list %s", model)
	}
	return m.Variants
}

// TestStartTurn_EffortResolvedBeforePiStarts: the turn's effort is
// resolved before pi starts, by the rule the control plane applies
// (agentruntime.ResolveEffort). OpenCode's none runs off on a model that
// serves off; a level a declared model serves runs; an effort the model
// does not serve, the empty one included, ends the turn failed
// effort_not_applied, naming the effort, the model and the levels it
// serves, and a model pi knows from neither its catalogue nor the turn's
// declared models ends it model_refused, each with no process started and
// nothing sent.
func TestStartTurn_EffortResolvedBeforePiStarts(t *testing.T) {
	const listed = "anthropic/claude-haiku-4-5"
	levels := piLevels(t, listed)
	if !slices.Contains(levels, "off") || slices.Contains(levels, "max") {
		t.Fatalf("%s serves %v: the rows need off and no max", listed, levels)
	}
	str := func(s string) *string { return &s }
	effortNotApplied, modelRefused := sandboxws.ExecutionCompleteRefusalEffortNotApplied, sandboxws.ExecutionCompleteRefusalModelRefused
	tests := []struct {
		name     string
		model    string
		effort   *string
		declared []sandboxws.ModelsFileEntry
		// wantSet is the one set_model call; "" when the turn is refused.
		wantSet     string
		wantRefusal *sandboxws.ExecutionCompleteRefusal
		wantReason  []string
	}{
		{name: "none runs off", model: listed, effort: str("none"), wantSet: "set_model " + listed + "@off"},
		{name: "a served level runs as named", model: listed, effort: str("high"), wantSet: "set_model " + listed + "@high"},
		{name: "no effort runs the default", model: listed, wantSet: "set_model " + listed + "@" + piDefaultLevel(t, listed)},
		{name: "a declared model's level", model: "anthropic/claude-next-2", effort: str("low"), declared: []sandboxws.ModelsFileEntry{addedModel("claude-next-2", 3)},
			wantSet: "set_model anthropic/claude-next-2@low"},
		{name: "a declared model's default", model: "anthropic/claude-next-2", declared: []sandboxws.ModelsFileEntry{addedModel("claude-next-2", 3)},
			wantSet: "set_model anthropic/claude-next-2@high"},
		{name: "an unserved level", model: listed, effort: str("max"), wantRefusal: &effortNotApplied,
			wantReason: []string{"model " + listed, "the effort `max`", "(it serves " + strings.Join(levels, ", ") + ")"}},
		{name: "the empty effort", model: listed, effort: str(""), wantRefusal: &effortNotApplied,
			wantReason: []string{"model " + listed, `the effort ""`}},
		{name: "a level a declared model does not serve", model: "anthropic/claude-next-2", effort: str("medium"), declared: []sandboxws.ModelsFileEntry{addedModel("claude-next-2", 3)},
			wantRefusal: &effortNotApplied, wantReason: []string{"model anthropic/claude-next-2", "the effort `medium`", "(it serves low, high)"}},
		{name: "a model pi does not know", model: "anthropic/claude-nonexistent-9", effort: str("high"), wantRefusal: &modelRefused,
			wantReason: []string{"anthropic/claude-nonexistent-9", "in neither pi's catalogue nor the turn's declared models"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newFakeRig(t, okScript)
			cmd := turnCmd(nil)
			cmd.Model, cmd.Effort, cmd.Models = &tc.model, tc.effort, tc.declared
			events, _, err := r.run(context.Background(), t, cmd)
			if err != nil {
				t.Fatal(err)
			}
			ec := lastComplete(t, events)
			if tc.wantRefusal == nil {
				var sets []string
				for _, p := range r.procs() {
					for _, c := range p.calls {
						if strings.HasPrefix(c, "set_model") {
							sets = append(sets, c)
						}
					}
				}
				if len(sets) != 1 || sets[0] != tc.wantSet || ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
					t.Fatalf("set_model calls %v, outcome %s; want %s and a completed turn", sets, ec.Outcome, tc.wantSet)
				}
				return
			}
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Refusal == nil || *ec.Refusal != *tc.wantRefusal || ec.Reason == nil {
				t.Fatalf("execution_complete %+v, want failed %s", ec, *tc.wantRefusal)
			}
			for _, want := range tc.wantReason {
				if !strings.Contains(*ec.Reason, want) {
					t.Errorf("reason %q does not name %q", *ec.Reason, want)
				}
			}
			assertEndNamesPrompt(t, ec, testCmd().MessageId)
			if got := len(r.procs()); got != 0 {
				t.Errorf("%d processes started, want none: the effort is refused before pi starts", got)
			}
		})
	}
}

// hasProcess reports whether the adapter holds a live process.
func (a *Adapter) hasProcess() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cur != nil
}

// TestStartTurn_ExitSeenBeforeItsReaping: pi's stream ending cleanly is pi
// exiting, though the supervisor has not yet reaped its reaper: the turn
// fails as exited, not as a failed read.
func TestStartTurn_ExitSeenBeforeItsReaping(t *testing.T) {
	r := newFakeRig(t, nil)
	var victim atomic.Pointer[fakeProc]
	r.edit = func(f *fakeProc) { f.reapLate = true }
	r.script = func(string) []string {
		victim.Store(r.procs()[len(r.procs())-1])
		return []string{assistantStart}
	}
	var g errgroup.Group
	g.Go(func() error {
		for victim.Load() == nil {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		victim.Load().die()
		return nil
	})
	events, _, err := r.run(context.Background(), t, turnCmd(nil))
	_ = g.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if ec := lastComplete(t, events); ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || *ec.Reason != reasonExited {
		t.Errorf("execution_complete = %+v (%v), want failed: %s", ec, ec.Reason, reasonExited)
	}
}

// TestStartTurn_StopBeforeTheRun: a Stop that arrives while the model is
// being set, or while the prompt is being accepted, reaches a pi with no
// run to abort; it is honoured all the same: the prompt is never sent, or
// the run it started is aborted once accepted, and the turn ends
// cancelled.
func TestStartTurn_StopBeforeTheRun(t *testing.T) {
	for _, during := range []string{"set_model", "prompt"} {
		t.Run(during, func(t *testing.T) {
			r := newFakeRig(t, func(string) []string { return []string{assistantStart} })
			stop := func() { _ = r.adapter.Stop(context.Background(), sandboxws.Stop{}) }
			r.edit = func(f *fakeProc) {
				if during == "set_model" {
					f.onSetModel = stop
				} else {
					f.onPrompt = stop
				}
			}
			started := time.Now()
			events, _, err := r.run(context.Background(), t, turnCmd(nil))
			if err != nil {
				t.Fatal(err)
			}
			ec := lastComplete(t, events)
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeCancelled || ec.Interruption != nil {
				t.Errorf("execution_complete = %+v, want cancelled", ec)
			}
			assertEndNamesPrompt(t, ec, testCmd().MessageId)
			if took := time.Since(started); took > 5*time.Second {
				t.Errorf("the turn took %s to end", took)
			}
			sent := false
			for _, c := range r.procs()[0].calls {
				sent = sent || c == "prompt"
			}
			if want := during == "prompt"; sent != want {
				t.Errorf("prompt sent %v, want %v", sent, want)
			}
		})
	}
}

// turnInFlight returns the adapter's turn in flight, nil with none.
func (a *Adapter) turnInFlight() *turnState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.turn
}

// TestStartTurn_HeldStepReleasedOnFinalize: a turn that ends while a tool
// still runs -- pi dying, or the sandbox agent shutting down -- still
// finishes the step that called it, with the message's spend, then files
// the spend that waited behind it, all before its execution_complete.
func TestStartTurn_HeldStepReleasedOnFinalize(t *testing.T) {
	u := `{"input":10,"output":2,"cacheRead":0,"cacheWrite":0,"totalTokens":12,"cost":{"total":0.25}}`
	script := func(string) []string {
		return []string{
			assistantStart,
			`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude-haiku-4-5","stopReason":"toolUse","content":[{"type":"toolCall","id":"x","name":"read","arguments":{}},{"type":"toolCall","id":"y","name":"bash","arguments":{}}],"usage":` + u + `}}`,
			`{"type":"tool_execution_start","toolCallId":"x","toolName":"read","args":{"path":"a.txt"}}`,
			`{"type":"tool_execution_start","toolCallId":"y","toolName":"bash","args":{"command":"sleep 1000"}}`,
			`{"type":"tool_execution_end","toolCallId":"x","toolName":"read","result":{"content":[]},"isError":false}`,
			`{"type":"message_end","message":{"role":"toolResult","toolCallId":"x","usage":` + u + `}}`,
		}
	}
	want := []string{
		"start msg1.p.1.s", "call x", "call y", "result x",
		"finish msg1.p.1 msg1.p.1.s", "finish msg1.p.1 msg1.p.r1", "complete",
	}
	for _, tc := range []struct {
		name         string
		dies         bool
		outcome      sandboxws.ExecutionCompleteOutcome
		reason       string
		interruption bool
	}{
		{"pi dies mid-tool", true, sandboxws.ExecutionCompleteOutcomeFailed, reasonExited, false},
		{"the sandbox agent shuts down mid-tool", false, sandboxws.ExecutionCompleteOutcomeCancelled, reasonShutdown, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFakeRig(t, script)
			r.edit = func(f *fakeProc) { f.abortHangs = true }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var ts atomic.Pointer[turnState]
			var g errgroup.Group
			g.Go(func() error {
				// Until the step is held for y, with x's usage waiting
				// behind it; the turn is ended either way.
				defer func() {
					if tc.dies {
						r.procs()[0].die()
					} else {
						cancel()
					}
				}()
				for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
					if cur := r.adapter.turnInFlight(); cur != nil {
						cur.mu.Lock()
						waiting := cur.held != nil && len(cur.extras) == 1
						cur.mu.Unlock()
						if waiting {
							ts.Store(cur)
							return nil
						}
					}
				}
				return errors.New("the step was never held with the tool's usage waiting behind it")
			})
			c := &collector{}
			_, err := r.adapter.StartTurn(ctx, turnCmd(nil), c.sink, nil)
			if werr := g.Wait(); werr != nil {
				t.Fatal(werr)
			}
			if tc.dies != (err == nil) {
				t.Errorf("StartTurn = %v", err)
			}
			events := c.payloads()
			ec := lastComplete(t, events)
			if ec.Outcome != tc.outcome || ec.Reason == nil || *ec.Reason != tc.reason || (ec.Interruption != nil) != tc.interruption {
				t.Errorf("execution_complete = %+v (%v), want %s: %s", ec, ec.Reason, tc.outcome, tc.reason)
			}
			if got := stepTrace(events); !reflect.DeepEqual(got, want) {
				t.Errorf("events =\n  %q\nwant\n  %q", got, want)
			}
			checkSpend(t, ts.Load(), events, 0.5)
		})
	}
}

// TestStartTurn_PreflightSpendKeptWhenThePromptIsNotRun: a prompt pi
// refuses, queues or handles itself may follow a compaction its preflight
// ran; the turn ends only once every record pi wrote before its answer is
// translated (the barrier), so the compaction's spend is a step of the turn,
// before its execution_complete. The consumer is held on the adapter's
// stats lock, by an extension error queued first, until StartTurn returns
// or a while has passed: without the barrier, the turn would end with the
// compaction still queued.
func TestStartTurn_PreflightSpendKeptWhenThePromptIsNotRun(t *testing.T) {
	preflight := []string{
		`{"type":"extension_error","extensionPath":"narvi","event":"tool_call","error":"boom"}`,
		`{"type":"compaction_end","reason":"threshold","result":{"summary":"s","usage":{"input":700,"output":60,"cacheRead":0,"cacheWrite":0,"totalTokens":760,"cost":{"total":0.5}}},"aborted":false,"willRetry":false}`,
	}
	for _, tc := range []struct {
		name   string
		edit   func(*fakeProc)
		reason string
	}{
		{"refused", func(f *fakeProc) { f.promptErr = errors.New("no API key for anthropic") }, "pi: the prompt was refused: no API key for anthropic"},
		{"queued", func(f *fakeProc) { f.disposition = "queued" }, reasonQueued},
		{"handled", func(f *fakeProc) { f.disposition = "handled" }, reasonHandled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFakeRig(t, okScript)
			returned := make(chan struct{})
			var g errgroup.Group
			r.edit = func(f *fakeProc) {
				tc.edit(f)
				f.onPrompt = func() {
					r.adapter.statsMu.Lock()
					g.Go(func() error {
						select {
						case <-returned:
						case <-time.After(200 * time.Millisecond):
						}
						r.adapter.statsMu.Unlock()
						return nil
					})
					f.emit(preflight...)
				}
			}
			c := &collector{}
			_, err := r.adapter.StartTurn(context.Background(), turnCmd(nil), c.sink, nil)
			close(returned)
			_ = g.Wait()
			if err != nil {
				t.Fatal(err)
			}
			events := c.payloads()
			ec := lastComplete(t, events)
			if ec.Outcome != sandboxws.ExecutionCompleteOutcomeFailed || ec.Reason == nil || *ec.Reason != tc.reason {
				t.Errorf("execution_complete = %+v (%v), want failed: %s", ec, ec.Reason, tc.reason)
			}
			want := []string{"start msg1.p.c1", "finish msg1.p.c1 msg1.p.c1", "complete"}
			if got := stepTrace(events); !reflect.DeepEqual(got, want) {
				t.Errorf("events =\n  %q\nwant\n  %q: the preflight's compaction is missing", got, want)
			}
			checkTimeline(t, events)
		})
	}
}
