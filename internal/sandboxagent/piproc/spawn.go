package piproc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	// StopGrace is how long Stop waits after SIGTERM before SIGKILL.
	StopGrace time.Duration
}

// TimeoutsFrom reads pi's bounds from t.
func TimeoutsFrom(t platform.Timeouts) Timeouts {
	return Timeouts{
		VersionCheck: t.PiVersionCheckTimeout,
		Readiness:    t.PiReadinessTimeout,
		RPCCommand:   t.PiRPCCommandTimeout,
		StopGrace:    t.PiStopGrace,
	}
}

// Config is everything one pi process is started from.
type Config struct {
	// Profile is the process's closed profile, rendered by piruntime.Args.
	Profile piruntime.Profile
	// Environment is what pi's environment is built from, by
	// piruntime.Env.
	Environment piruntime.Environment
	// Pin holds the versions Node and pi must report: piruntime.Pin() in
	// the image.
	Pin piruntime.Pinned
	// AuthDir is the directory the agent directory's auth.json symlink
	// resolves into: piruntime.AuthDir in the image. Its parent must be
	// root's.
	AuthDir string
	// Ownership is who owns the files pi depends on.
	Ownership Ownership
	// Credential is the runtime's uid and gid (§30.5); nil runs pi as the
	// sandbox agent's own user, as only a test does.
	Credential *syscall.Credential
	// Timeouts bound the spawn and the process's commands.
	Timeouts Timeouts
	// OnEvent, when set, receives every record pi writes that is not an
	// answer to a command (session events, extension UI requests), on the
	// reading goroutine, in order.
	OnEvent func(json.RawMessage)
}

// afterSpawnReset runs once Spawn has reset the auth file and pi's HOME and
// TMPDIR, before anything starts. A test replaces it to plant what a
// command could have left there in the meantime; it does nothing
// otherwise.
var afterSpawnReset = func(Config) {}

// maxStderrTail bounds how much of pi's stderr is kept for diagnostics.
const maxStderrTail = 64 << 10

// Process is one running pi.
type Process struct {
	proc     *supervisor.Process
	rpc      *rpcClient
	stdin    *os.File
	stdout   *os.File
	stderr   *os.File
	tail     *tailBuffer
	group    errgroup.Group
	timeouts Timeouts
	stopOnce sync.Once
	stopErr  error
}

// Spawn starts pi closed, offline and version-checked, and returns it once
// it answers get_state on the session it was given. It refuses before
// starting anything when a file pi depends on fails its check or Node or
// pi is not the pinned version. The auth file is reset to {} and pi's own
// HOME and TMPDIR emptied first, every time.
func Spawn(ctx context.Context, sup *supervisor.Supervisor, cfg Config) (*Process, error) {
	args, err := piruntime.Args(cfg.Profile)
	if err != nil {
		return nil, err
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
	if err := checkAuthLink(cfg.Profile.Layout.AgentDir, cfg.AuthDir); err != nil {
		return nil, err
	}
	if err := prepareSessionDir(cfg.Profile.SessionDir, own); err != nil {
		return nil, err
	}
	if err := resetAuth(cfg.AuthDir, own); err != nil {
		return nil, err
	}
	if err := resetPiHome(cfg.Environment.Home, own); err != nil {
		return nil, err
	}
	if err := resetPiTmp(cfg.Environment.TmpDir, own); err != nil {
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
	readyCtx, cancel := context.WithTimeout(ctx, cfg.Timeouts.Readiness)
	defer cancel()
	state, err := p.state(readyCtx)
	if err == nil && state.SessionID != cfg.Profile.SessionID {
		err = fmt.Errorf("piproc: pi opened session %q, not %q", state.SessionID, cfg.Profile.SessionID)
	}
	if err != nil {
		stopErr := p.Stop(context.WithoutCancel(ctx))
		return nil, errors.Join(fmt.Errorf("piproc: pi did not become ready: %w (stderr: %s)", err, p.Stderr()), stopErr)
	}
	return p, nil
}

// start spawns pi with its stdio on pipes this process owns: files, never
// copied by os/exec, so a descendant holding one cannot keep the reaping
// waiting.
func start(sup *supervisor.Supervisor, cfg Config, args, env []string) (*Process, error) {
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
	stdinR, stdinW, err := pipe()
	if err != nil {
		return nil, fmt.Errorf("piproc: %w", err)
	}
	stdoutR, stdoutW, err := pipe()
	if err != nil {
		closeAll()
		return nil, fmt.Errorf("piproc: %w", err)
	}
	stderrR, stderrW, err := pipe()
	if err != nil {
		closeAll()
		return nil, fmt.Errorf("piproc: %w", err)
	}
	proc, err := sup.Spawn(supervisor.Spec{
		Path:       cfg.Profile.Layout.NodePath,
		Args:       args,
		Dir:        cfg.Profile.WorkDir,
		Env:        env,
		Stdin:      stdinR,
		Stdout:     stdoutW,
		Stderr:     stderrW,
		Credential: cfg.Credential,
	})
	if err != nil {
		closeAll()
		return nil, fmt.Errorf("piproc: start pi: %w", err)
	}
	// The child holds its own copies; this process keeps only its ends.
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()

	p := &Process{
		proc:     proc,
		rpc:      newRPCClient(stdinW, cfg.OnEvent),
		stdin:    stdinW,
		stdout:   stdoutR,
		stderr:   stderrR,
		tail:     &tailBuffer{max: maxStderrTail},
		timeouts: cfg.Timeouts,
	}
	p.group.Go(func() error { return p.rpc.readLoop(stdoutR) })
	p.group.Go(func() error {
		_, _ = io.Copy(p.tail, stderrR)
		return nil
	})
	return p, nil
}

// checkAuthLink checks that the agent directory's auth.json is a symlink
// naming the file resetAuth writes, the only auth.json pi may lock.
func checkAuthLink(agentDir, authDir string) error {
	link := filepath.Join(agentDir, authFileName)
	want := filepath.Join(authDir, authFileName)
	got, err := os.Readlink(link)
	if err != nil {
		return fmt.Errorf("%w: %s is not a symlink to %s: %w", ErrFileCheck, link, want, err)
	}
	if got != want {
		return fmt.Errorf("%w: %s links to %s, want %s", ErrFileCheck, link, got, want)
	}
	return nil
}

// Call sends one RPC command, which must hold a "type", and returns its
// data, bounded by the RPC command timeout. A command pi refuses is an
// *RPCError.
func (p *Process) Call(ctx context.Context, cmd map[string]any) (json.RawMessage, error) {
	callCtx, cancel := context.WithTimeout(ctx, p.timeouts.RPCCommand)
	defer cancel()
	return p.rpc.call(callCtx, cmd)
}

// State is the part of pi's get_state answer Narvi reads.
type State struct {
	// Provider and ModelID are the selected model's, empty when none is.
	Provider, ModelID string
	// ThinkingLevel is the session's current level.
	ThinkingLevel string
	// SessionID and SessionFile name the open session.
	SessionID, SessionFile string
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
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return State{}, fmt.Errorf("piproc: get_state: %w", err)
	}
	s := State{ThinkingLevel: raw.ThinkingLevel, SessionID: raw.SessionID, SessionFile: raw.SessionFile}
	if raw.Model != nil {
		s.Provider, s.ModelID = raw.Model.Provider, raw.Model.ID
	}
	return s, nil
}

// ModelMismatchError is a model or effort change pi accepted but does not
// hold: set_thinking_level moves an unsupported level to a supported one
// and still reports success.
type ModelMismatchError struct {
	// Want and Got are "provider/model@level".
	Want, Got string
}

func (e *ModelMismatchError) Error() string {
	return fmt.Sprintf("piproc: pi holds %s after selecting %s", e.Got, e.Want)
}

// SetModel selects provider/modelID at level: set_model, then
// set_thinking_level, then get_state, refusing on any refusal or on any
// difference between what was asked and what pi holds. An empty level is
// the model's default level in pi's catalogue; a model not in it then is
// refused before anything is sent.
func (p *Process) SetModel(ctx context.Context, provider, modelID, level string) error {
	if level == "" {
		l, ok := modelcatalog.PiDefaultLevel(provider, modelID)
		if !ok {
			return fmt.Errorf("piproc: %s/%s is not in pi's catalogue and no level was named", provider, modelID)
		}
		level = l
	}
	if _, err := p.Call(ctx, map[string]any{"type": "set_model", "provider": provider, "modelId": modelID}); err != nil {
		return err
	}
	if _, err := p.Call(ctx, map[string]any{"type": "set_thinking_level", "level": level}); err != nil {
		return err
	}
	s, err := p.State(ctx)
	if err != nil {
		return err
	}
	if s.Provider != provider || s.ModelID != modelID || s.ThinkingLevel != level {
		return &ModelMismatchError{
			Want: provider + "/" + modelID + "@" + level,
			Got:  s.Provider + "/" + s.ModelID + "@" + s.ThinkingLevel,
		}
	}
	return nil
}

// Stop ends pi: its process group sent SIGTERM, which starts pi's orderly
// shutdown, in which pi kills the process group of each command it
// started, then SIGKILL after the stop grace, which ctx never shortens,
// and its stdin closed. A command that moved to a session or process group
// of its own (setsid, a terminal multiplexer, a daemon) is not in the group
// pi kills and outlives even this Stop; so does every command of a pi that
// dies without running its handler. It
// returns once pi has exited, so a rotation's next Spawn never overlaps
// it. Later calls return the first one's result.
func (p *Process) Stop(ctx context.Context) error {
	p.stopOnce.Do(func() {
		// SIGTERM alone starts pi's orderly shutdown, and the grace is
		// given whatever ctx says: pi starts each command detached, in a
		// session of its own, and only its SIGTERM handler kills those
		// process groups, so a SIGKILL sent at once would leave them
		// running as the runtime's user. stdin is closed after, since a leader that exits before
		// the signal makes the supervisor wait out the whole grace for its
		// descendants.
		err := p.proc.Stop(context.WithoutCancel(ctx), p.timeouts.StopGrace)
		_ = p.stdin.Close()
		// pi has exited. Its output is read to the end, for the last
		// events and the stderr a failed start leaves, unless a
		// descendant outside its process group still holds a pipe past
		// the grace: then the reading ends are closed instead.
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
		p.stopErr = errors.Join(err, wait.Wait())
	})
	return p.stopErr
}

// Pid is pi's pid.
func (p *Process) Pid() int { return p.proc.Pid() }

// Exited reports whether pi has exited, and how.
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
