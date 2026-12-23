package piproc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// Timeouts are the bounds Spawn and Process work under, from
// platform.Timeouts.
type Timeouts struct {
	// VersionCheck bounds each version run.
	VersionCheck time.Duration
	// Readiness bounds pi's answer to its first get_state.
	Readiness time.Duration
	// RPCCommand bounds each command sent to pi.
	RPCCommand time.Duration
	// StopGrace is how long pi's reaper waits after forwarding SIGTERM
	// before it SIGKILLs pi's process group.
	StopGrace time.Duration
	// LeftoverSweep bounds the reaper's sweep once pi has exited.
	LeftoverSweep time.Duration
	// ReaperExit is how long Stop waits for the reaper to exit after
	// SIGTERM before it SIGKILLs it.
	ReaperExit time.Duration
	// ZombieReap is how often the reaper reaps the orphans that exit
	// while pi runs.
	ZombieReap time.Duration
	// SweepPause is the reaper's pause between sweep rounds that reaped
	// nothing.
	SweepPause time.Duration
	// SubAgentDrain bounds how long a turn's end waits for its sub-agent
	// processes to exit before it kills their reapers (Kill).
	SubAgentDrain time.Duration
	// SpoolRemoval bounds each removal of the spool directory.
	SpoolRemoval time.Duration
}

// TimeoutsFrom reads pi's bounds from t.
func TimeoutsFrom(t platform.Timeouts) Timeouts {
	return Timeouts{
		VersionCheck:  t.PiVersionCheckTimeout,
		Readiness:     t.PiReadinessTimeout,
		RPCCommand:    t.PiRPCCommandTimeout,
		StopGrace:     t.PiStopGrace,
		LeftoverSweep: t.PiLeftoverSweepTimeout,
		ReaperExit:    t.PiReaperExitTimeout,
		ZombieReap:    t.PiZombieReapInterval,
		SweepPause:    t.PiSweepPause,
		SubAgentDrain: t.PiSubAgentDrainTimeout,
		SpoolRemoval:  t.PiSpoolRemovalTimeout,
	}
}

// Config is everything one pi process is started from.
type Config struct {
	// Profile is the process's closed profile, rendered by piruntime.Args.
	// Its Layout.AgentDir is set to the slot's at spawn.
	Profile piruntime.Profile
	// Environment is what pi's environment is built from, by
	// piruntime.Env. Its Home and TmpDir are set to the slot's at spawn.
	Environment piruntime.Environment
	// Pin holds the versions Node and pi must report: piruntime.Pin() in
	// the image.
	Pin piruntime.Pinned
	// Slots hands out the run directory the process runs in.
	Slots *Slots
	// ToolsDir holds the rg and fd every slot's agent directory links to:
	// piruntime.ToolsDir in the image.
	ToolsDir string
	// Ownership is who owns the files pi depends on.
	Ownership Ownership
	// Models are the models added in Settings declared to pi through the
	// models file of its slot's agent directory (technical plan §45.3), which PrepareSlot
	// writes when there is one at least; SetModel reads a declared model's
	// default level from its entry.
	Models []piruntime.ModelEntry
	// ChatGPT, when the session's openai credential is the ChatGPT link,
	// is written into the slot's auth file (piruntime.AuthFile) before pi
	// starts; nil leaves it {}. API keys reach pi through
	// Environment.APIKeys, never the auth file.
	ChatGPT *piruntime.ChatGPTToken
	// MCPFile is the mcp.json of the slot's agent directory
	// (piruntime.BuildMCP's MCP.File), which PrepareSlot writes: set
	// exactly when Profile.MCPServers names the servers it configures.
	MCPFile []byte
	// Credential is the runtime's uid and gid (§30.5); nil runs pi as the
	// sandbox agent's own user, as only a test does. pi's reaper runs as
	// the sandbox agent's user and drops to it for pi alone.
	Credential *syscall.Credential
	// Timeouts bound the spawn and the process's commands.
	Timeouts Timeouts
	// OnEvent, when set, receives every record pi writes that is not an
	// answer to a command (session events, extension UI requests), on the
	// reading goroutine, in order. It may block, which holds pi's output.
	OnEvent func(json.RawMessage)
	// OnDialog, when set, is offered every dialog request first; nil has
	// every one answered cancelled at once.
	OnDialog DialogHandler
}

// afterSpawnReset runs once Spawn has laid out the process's slot, before
// anything starts. A test replaces it to plant what a command could have
// left there in the meantime; it does nothing otherwise.
var afterSpawnReset = func(Config) {}

// reaperExecutable is the binary re-executed as pi's reaper: this one.
var reaperExecutable = func() (string, error) {
	if runtime.GOOS == "linux" {
		// Robust to the binary's path being replaced while it runs, as
		// the hard-link probe re-executes it.
		return "/proc/self/exe", nil
	}
	return os.Executable()
}

// maxStderrTail bounds how much of pi's stderr is kept for diagnostics.
const maxStderrTail = 64 << 10

// ReadyStatusKey is the extension status key whose ready:<mode> value
// Spawn waits for, and ReadyStatusPrefix its value's prefix: Narvi's
// extension reports it once the session starts with a known mode
// (piruntime/extension/index.ts).
const (
	ReadyStatusKey    = "narvi"
	ReadyStatusPrefix = "ready:"
)

// Process is one running pi, under its own reaper.
type Process struct {
	proc     *supervisor.Process
	rpc      *rpcClient
	stdin    *os.File
	stdout   *os.File
	stderr   *os.File
	status   *os.File
	tail     *tailBuffer
	group    errgroup.Group
	timeouts Timeouts
	mode     piruntime.Mode
	slot     piruntime.Slot
	spool    spool
	// models are the models its models file declares.
	models []piruntime.ModelEntry

	reportMu sync.Mutex
	report   reaperReport

	release  func()
	stopOnce sync.Once
	stopErr  error
}

// Spawn starts pi closed, offline and version-checked, under a reaper of
// its own, in a slot of its own, and returns it once Narvi's extension has
// reported ready in the process's mode and pi answers get_state on the
// session it was given. It refuses before starting anything when a file
// pi depends on fails its check, Node or pi is not the pinned version, or
// this binary cannot run the reaper. The slot is laid out afresh first,
// every time: agent directory, auth file (cfg.ChatGPT's entry, or {}),
// pi's own HOME and TMPDIR.
func Spawn(ctx context.Context, sup *supervisor.Supervisor, cfg Config) (*Process, error) {
	if cfg.Slots == nil {
		return nil, fmt.Errorf("%w: no slots to run pi in", ErrFileCheck)
	}
	if !reaperAnswered.Load() {
		return nil, errors.New("piproc: this binary cannot run pi's reaper: its entry point never called RunReaperIfRequested")
	}
	slot, n := cfg.Slots.acquire()
	release := func() { cfg.Slots.release(n) }
	cfg.Profile.Layout.AgentDir = slot.AgentDir()
	cfg.Environment.Home, cfg.Environment.TmpDir = slot.Home(), slot.Tmp()
	p, err := spawnIn(ctx, sup, cfg, slot, release)
	if err != nil {
		release()
		return nil, err
	}
	return p, nil
}

func spawnIn(ctx context.Context, sup *supervisor.Supervisor, cfg Config, slot piruntime.Slot, release func()) (*Process, error) {
	args, err := piruntime.Args(cfg.Profile)
	if err != nil {
		return nil, err
	}
	if (cfg.MCPFile != nil) != (len(cfg.Profile.MCPServers) > 0) {
		return nil, fmt.Errorf("%w: an MCP configuration is given without the servers it names, or the reverse", piruntime.ErrInvalidProfile)
	}
	env, err := piruntime.Env(cfg.Environment)
	if err != nil {
		return nil, err
	}
	own := cfg.Ownership
	if err := checkRootReadable("instructions", cfg.Profile.InstructionsPath, own); err != nil {
		return nil, err
	}
	if err := checkRootReadable("command environment file", cfg.Environment.CommandEnvPath, own); err != nil {
		return nil, err
	}
	for _, skill := range cfg.Profile.Skills {
		if err := checkSkill(skill, own); err != nil {
			return nil, err
		}
	}
	if err := prepareSessionDir(cfg.Profile.SessionDir, own); err != nil {
		return nil, err
	}
	if err := PrepareSlot(slot, cfg.ToolsDir, own, cfg.Models, cfg.ChatGPT, cfg.MCPFile); err != nil {
		return nil, err
	}
	afterSpawnReset(cfg)
	if err := checkVersions(ctx, sup, cfg.Profile.Layout, env, cfg.Credential, cfg.Pin, cfg.Timeouts.VersionCheck); err != nil {
		return nil, err
	}

	p, err := start(sup, cfg, args, env)
	if err != nil {
		return nil, err
	}
	p.slot = slot
	p.spool.dir, p.spool.own, p.spool.removal = slot.Spool(), own, cfg.Timeouts.SpoolRemoval
	p.models = slices.Clone(cfg.Models)
	readyCtx, cancel := context.WithTimeout(ctx, cfg.Timeouts.Readiness)
	defer cancel()
	state, err := p.state(readyCtx)
	if err == nil && state.SessionID != cfg.Profile.SessionID {
		err = fmt.Errorf("piproc: pi opened session %q, not %q", state.SessionID, cfg.Profile.SessionID)
	}
	if err == nil {
		// The extension reports its status from session_start, which pi
		// runs before it reads its first command, so the status record
		// precedes the get_state answer on stdout and has been read.
		want := ReadyStatusPrefix + string(cfg.Profile.Mode)
		if got, ok := p.rpc.status(ReadyStatusKey); !ok || got != want {
			err = fmt.Errorf("piproc: Narvi's extension reported %q, not %q, before pi's first answer", got, want)
		}
	}
	if err != nil {
		stopErr := p.Stop(context.WithoutCancel(ctx))
		return nil, errors.Join(fmt.Errorf("piproc: pi did not become ready: %w (stderr: %s)", err, p.Stderr()), stopErr)
	}
	// Only a process that became ready hands its slot back on Stop: a
	// failed spawn's caller releases it, once Stop above has confirmed
	// the exit.
	p.release = release
	return p, nil
}

// start spawns pi's reaper, which starts pi, with pi's stdio on pipes this
// process owns: files, never copied by os/exec, so a descendant holding
// one cannot keep the reaping waiting. The reaper's status pipe is its
// fourth descriptor, which pi never receives.
func start(sup *supervisor.Supervisor, cfg Config, args, env []string) (*Process, error) {
	exe, err := reaperExecutable()
	if err != nil {
		return nil, fmt.Errorf("piproc: locate this binary to run pi's reaper: %w", err)
	}
	var files []*os.File
	closeAll := func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
	pipe := func() (r, w *os.File, err error) {
		r, w, err = os.Pipe()
		if err == nil {
			files = append(files, r, w)
		}
		return r, w, err
	}
	var ends [4][2]*os.File
	for i := range ends {
		if ends[i][0], ends[i][1], err = pipe(); err != nil {
			closeAll()
			return nil, fmt.Errorf("piproc: %w", err)
		}
	}
	stdinR, stdinW := ends[0][0], ends[0][1]
	stdoutR, stdoutW := ends[1][0], ends[1][1]
	stderrR, stderrW := ends[2][0], ends[2][1]
	statusR, statusW := ends[3][0], ends[3][1]
	uid, gid := -1, -1
	if cfg.Credential != nil {
		uid, gid = int(cfg.Credential.Uid), int(cfg.Credential.Gid)
	}
	reaper := append([]string{reaperArg}, reaperArgs(reaperConfig{
		uid: uid, gid: gid,
		grace: cfg.Timeouts.StopGrace, sweep: cfg.Timeouts.LeftoverSweep,
		reapInterval: cfg.Timeouts.ZombieReap, sweepPause: cfg.Timeouts.SweepPause,
		argv: append([]string{cfg.Profile.Layout.NodePath}, args...),
	})...)
	proc, err := sup.Spawn(supervisor.Spec{
		Path:       exe,
		Args:       reaper,
		Dir:        cfg.Profile.WorkDir,
		Env:        env,
		Stdin:      stdinR,
		Stdout:     stdoutW,
		Stderr:     stderrW,
		ExtraFiles: []*os.File{statusW},
	})
	if err != nil {
		closeAll()
		return nil, fmt.Errorf("piproc: start pi's reaper: %w", err)
	}
	// The child holds its own copies; this process keeps only its ends.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	_ = statusW.Close()

	p := &Process{
		proc:     proc,
		rpc:      newRPCClient(stdinW, cfg.OnEvent, cfg.OnDialog),
		stdin:    stdinW,
		stdout:   stdoutR,
		stderr:   stderrR,
		status:   statusR,
		tail:     &tailBuffer{max: maxStderrTail},
		timeouts: cfg.Timeouts,
		mode:     cfg.Profile.Mode,
	}
	p.group.Go(func() error { return p.rpc.readLoop(stdoutR) })
	p.group.Go(func() error {
		_, _ = io.Copy(p.tail, stderrR)
		return nil
	})
	p.group.Go(func() error {
		sc := bufio.NewScanner(statusR)
		for sc.Scan() {
			p.reportMu.Lock()
			_ = p.report.parse(sc.Text())
			p.reportMu.Unlock()
		}
		return nil
	})
	return p, nil
}

// Call sends one RPC command, which must hold a "type", and returns its
// data, bounded by the RPC command timeout. A command pi refuses is an
// *RPCError.
func (p *Process) Call(ctx context.Context, cmd map[string]any) (json.RawMessage, error) {
	callCtx, cancel := context.WithTimeout(ctx, p.timeouts.RPCCommand)
	defer cancel()
	return p.rpc.call(callCtx, cmd)
}

// Prompt sends message as a prompt and returns pi's answer, which pi
// writes only once the run is accepted: after its preflight, which may run
// a threshold compaction, a full summarization call. So it is bounded by
// ctx alone, never by the RPC command timeout; the run's events arrive
// meanwhile, and a stop aborts it. A prompt pi refuses is an *RPCError.
func (p *Process) Prompt(ctx context.Context, message string) (json.RawMessage, error) {
	return p.rpc.call(ctx, map[string]any{"type": "prompt", "message": message})
}

// StreamErr is why pi's RPC stream ended, once Done is closed: nil when
// every writer closed it (pi and its reaper exited), an error when the
// read itself failed (a record over the bound).
func (p *Process) StreamErr() error {
	select {
	case <-p.rpc.done:
	default:
		return nil
	}
	p.rpc.mu.Lock()
	defer p.rpc.mu.Unlock()
	return p.rpc.readErr
}

// State is the part of pi's get_state answer Narvi reads.
type State struct {
	// Provider and ModelID are the selected model's. With no model
	// available pi 1.8.0 reports a placeholder ("unknown" for both), never
	// an absent model, so nothing reads "no model" from them; SetModel
	// confirms what it selected instead.
	Provider, ModelID string
	// ThinkingLevel is the session's current level.
	ThinkingLevel string
	// SessionID and SessionFile name the open session.
	SessionID, SessionFile string
	// MessageCount is how many messages the open session holds: above zero
	// right after a spawn, the session was resumed; zero, it is new, even
	// when a session id was named (pi creates a missing one silently).
	MessageCount int
}

// State asks pi for its state.
func (p *Process) State(ctx context.Context) (State, error) {
	callCtx, cancel := context.WithTimeout(ctx, p.timeouts.RPCCommand)
	defer cancel()
	return p.state(callCtx)
}

func (p *Process) state(ctx context.Context) (State, error) {
	data, err := p.rpc.call(ctx, map[string]any{"type": "get_state"})
	if err != nil {
		return State{}, err
	}
	var raw struct {
		Model *struct {
			Provider string `json:"provider"`
			ID       string `json:"id"`
		} `json:"model"`
		ThinkingLevel string `json:"thinkingLevel"`
		SessionID     string `json:"sessionId"`
		SessionFile   string `json:"sessionFile"`
		MessageCount  int    `json:"messageCount"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return State{}, fmt.Errorf("piproc: get_state: %w", err)
	}
	s := State{ThinkingLevel: raw.ThinkingLevel, SessionID: raw.SessionID, SessionFile: raw.SessionFile, MessageCount: raw.MessageCount}
	if raw.Model != nil {
		s.Provider, s.ModelID = raw.Model.Provider, raw.Model.ID
	}
	return s, nil
}

// The two refusals SetModel's errors wrap, so a caller tells a model pi
// refused from an effort it did not apply without reading a message, and
// either from a failure that is no refusal of pi's (its stream ended, the
// context, a command's timeout), which wraps neither.
var (
	// ErrModelRefused: pi refused set_model, or holds another model after
	// it, or the model is in neither pi's catalogue nor the process's
	// models file and no level was named.
	ErrModelRefused = errors.New("piproc: pi refused the model")
	// ErrEffortNotApplied: pi took the model but refused
	// set_thinking_level, or holds another level after it (pi moves a
	// level the model does not offer to one it does, and reports success).
	ErrEffortNotApplied = errors.New("piproc: pi did not apply the effort")
)

// ModelMismatchError is a model or effort change pi accepted but does not
// hold: set_thinking_level moves an unsupported level to a supported one
// and still reports success. It wraps ErrModelRefused when pi holds
// another model, ErrEffortNotApplied when only the level differs.
type ModelMismatchError struct {
	// Want and Got are "provider/model@level".
	Want, Got string
	// refusal is the refusal it wraps.
	refusal error
}

func (e *ModelMismatchError) Error() string {
	return fmt.Sprintf("piproc: pi holds %s after selecting %s", e.Got, e.Want)
}

// Unwrap returns ErrModelRefused or ErrEffortNotApplied.
func (e *ModelMismatchError) Unwrap() error { return e.refusal }

// SetModel selects provider/modelID at level: set_model, then
// set_thinking_level, then get_state, refusing on any refusal or on any
// difference between what was asked and what pi holds. An empty level is
// the model's default level: pi's catalogue's, or, for a model the
// process's models file declares, its entry's; a model in neither is then
// refused before anything is sent. Every refusal wraps ErrModelRefused or
// ErrEffortNotApplied.
func (p *Process) SetModel(ctx context.Context, provider, modelID, level string) error {
	if level == "" {
		l, ok := p.defaultLevel(provider, modelID)
		if !ok {
			return fmt.Errorf("%w: %s/%s is not in pi's catalogue or in its models file, and no level was named", ErrModelRefused, provider, modelID)
		}
		level = l
	}
	if _, err := p.Call(ctx, map[string]any{"type": "set_model", "provider": provider, "modelId": modelID}); err != nil {
		return refusedAs(ErrModelRefused, err)
	}
	if _, err := p.Call(ctx, map[string]any{"type": "set_thinking_level", "level": level}); err != nil {
		return refusedAs(ErrEffortNotApplied, err)
	}
	s, err := p.State(ctx)
	if err != nil {
		return err
	}
	if s.Provider != provider || s.ModelID != modelID || s.ThinkingLevel != level {
		refusal := ErrEffortNotApplied
		if s.Provider != provider || s.ModelID != modelID {
			refusal = ErrModelRefused
		}
		return &ModelMismatchError{
			Want:    provider + "/" + modelID + "@" + level,
			Got:     s.Provider + "/" + s.ModelID + "@" + s.ThinkingLevel,
			refusal: refusal,
		}
	}
	return nil
}

// refusedAs wraps err in refusal when it is pi's own refusal of the
// command, an *RPCError, and returns it unchanged otherwise.
func refusedAs(refusal, err error) error {
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return fmt.Errorf("%w: %w", refusal, err)
	}
	return err
}

// defaultLevel is the level provider/modelID runs at when a turn names
// none: pi's catalogue's for a model it lists, the models file's entry's
// for one the process declares.
func (p *Process) defaultLevel(provider, modelID string) (string, bool) {
	if l, ok := modelcatalog.PiDefaultLevel(provider, modelID); ok {
		return l, true
	}
	for _, m := range p.models {
		if m.Provider == provider && m.ID == modelID {
			return m.DefaultLevel, true
		}
	}
	return "", false
}

// Stop ends pi through its reaper and returns once the reaper has exited,
// so a rotation's next Spawn never overlaps it and the slot is free. The
// reaper is sent SIGTERM, which it forwards to pi's process group,
// starting pi's orderly shutdown, in which pi kills the process group of
// each command it still tracks; after the stop grace, which ctx never
// shortens, it SIGKILLs the group, then kills every leftover reparented to
// it, the commands that left pi's tracking or outlived a pi that died
// without running its handler. A reaper still running after ReaperExit is
// SIGKILLed, pi with it through its parent-death signal, and the sweep is
// then not done. pi's stdin is closed once the reaper has exited. Later
// calls return the first one's result.
func (p *Process) Stop(ctx context.Context) error {
	p.stopOnce.Do(func() {
		var err error
		if _, exited := p.proc.Exited(); !exited {
			beforeReaperStop(p)
			err = p.stopReaper(ctx)
		}
		_ = p.stdin.Close()
		// The reaper has exited, and pi and its swept leftovers with it.
		// Their output is read to the end, for the last events and the
		// stderr a failed start leaves, unless something unswept still
		// holds a pipe past the grace: then the reading ends are closed
		// instead.
		readersDone := make(chan struct{})
		var wait errgroup.Group
		wait.Go(func() error {
			defer close(readersDone)
			return p.group.Wait()
		})
		timer := time.NewTimer(p.timeouts.StopGrace)
		defer timer.Stop()
		select {
		case <-readersDone:
		case <-timer.C:
		case <-ctx.Done():
		}
		_ = p.stdout.Close()
		_ = p.stderr.Close()
		_ = p.status.Close()
		p.stopErr = errors.Join(err, wait.Wait())
		if p.release != nil {
			// Before the slot is another process's, and now that the
			// commands that could still write in it are killed. One that
			// cannot be removed is, with the whole slot, at its next spawn.
			_ = p.spool.close(true)
			p.release()
		}
	})
	return p.stopErr
}

// beforeReaperStop runs in Stop once Stop has seen the reaper running,
// before the supervisor stops it. A test replaces it to have the reaper
// exit on its own in between; it does nothing otherwise.
var beforeReaperStop = func(*Process) {}

// stopReaper stops the reaper through the supervisor and returns once it
// has exited: SIGTERM, then SIGKILL after ReaperExit, which ctx never
// shortens. The reaper can exit on its own after Stop saw it running (pi
// died at start, or mid-session as its stream ended, or Kill landed): the
// supervisor, finding its leader already gone, would then wait out the
// whole bound for group members before returning, and the reaper's group
// holds the reaper alone. So the supervisor's wait also ends once the
// reaper has exited.
func (p *Process) stopReaper(ctx context.Context) error {
	stopCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	var watch errgroup.Group
	watch.Go(func() error {
		_, _ = p.proc.Wait(stopCtx)
		cancel()
		return nil
	})
	// The reaper's process group holds the reaper alone: pi runs in a
	// group of its own, so this SIGTERM reaches pi only as the reaper
	// forwards it.
	err := p.proc.Stop(stopCtx, p.timeouts.ReaperExit)
	cancel()
	_ = watch.Wait()
	return err
}

// Kill SIGKILLs pi's reaper's process group, which holds the reaper
// alone, at once: the last resort of a turn whose sub-agent did not exit
// within its drain. pi dies with the reaper through its parent-death
// signal; its leftovers are not swept. A reaper already seen exited is
// left alone, so no reused process group is ever signalled. Stop still
// confirms the exit.
func (p *Process) Kill() error {
	if _, exited := p.proc.Exited(); exited {
		return nil
	}
	if err := syscall.Kill(-p.proc.Pid(), syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("piproc: kill pi's reaper: %w", err)
	}
	return nil
}

// Mode is the mode the process was started in.
func (p *Process) Mode() piruntime.Mode { return p.mode }

// Done is closed once pi's RPC stream has ended: pi exited or closed its
// stdout, or a record over the bound ended the read. A stream that ended
// while the process is alive is fatal to it.
func (p *Process) Done() <-chan struct{} { return p.rpc.done }

// AnswerDialog answers the dialog request id a DialogHandler claimed, with
// fields ("value", "confirmed" or "cancelled").
func (p *Process) AnswerDialog(id string, fields map[string]any) error {
	return p.rpc.answerDialog(id, fields)
}

// Counts reports the lines pi's stdout carried that were not a JSON record,
// and the dialogs answered cancelled.
func (p *Process) Counts() (dropped, cancelledDialogs int) { return p.rpc.counts() }

// ReaperReport is what pi's reaper reported.
type ReaperReport struct {
	// PiPid is pi's pid, 0 until the reaper reported it.
	PiPid int
	// Subreaper is false when the reaper could not become a child
	// subreaper, so pi's leftovers are not swept (any system but Linux).
	Subreaper bool
	// OOMProtected is true when the reaper lowered its own oom_score_adj
	// to -1000, after forking pi (it takes privilege).
	OOMProtected bool
	// Started is true once the reaper reported pi started.
	Started bool
	// Exited is true once the reaper reported pi's exit; Code is pi's
	// status, Swept the leftovers it killed, Left those still there at
	// the sweep's bound.
	Exited            bool
	Code, Swept, Left int
}

// Reaper returns what pi's reaper has reported so far.
func (p *Process) Reaper() ReaperReport {
	p.reportMu.Lock()
	defer p.reportMu.Unlock()
	r := p.report
	return ReaperReport{PiPid: r.piPid, Subreaper: r.subreaper, OOMProtected: r.oomProtected, Started: r.started, Exited: r.exited, Code: r.code, Swept: r.swept, Left: r.left}
}

// Pid is pi's reaper's pid; Reaper().PiPid is pi's own.
func (p *Process) Pid() int { return p.proc.Pid() }

// Exited reports whether pi's reaper has exited, and how: it exits with
// pi's status once pi has exited and its leftovers are swept.
func (p *Process) Exited() (supervisor.ExitResult, bool) { return p.proc.Exited() }

// Stderr returns the end of what pi wrote to stderr.
func (p *Process) Stderr() string { return p.tail.String() }

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
