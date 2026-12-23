package pi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// RuntimeName is the name of the runtime this adapter drives, as a
// snapshot's provenance and every ready report it.
const RuntimeName = string(agentruntime.Pi)

// eventQueue bounds the records queued for one process's consumer; a full
// queue holds pi's output, never drops it.
const eventQueue = 1024

// Config is everything the adapter starts pi processes from.
type Config struct {
	// Supervisor spawns every pi process's reaper.
	Supervisor *supervisor.Supervisor
	// Layout is the installation pi runs from (piruntime.ImageLayout()).
	Layout piruntime.Layout
	// Pin is the pinned runtime, its version confirmed by the preflight.
	Pin piruntime.Pinned
	// Slots hands out each process's run directory.
	Slots *piproc.Slots
	// ToolsDir holds rg and fd (piruntime.ToolsDir).
	ToolsDir string
	// WorkDir is the workspace pi works in.
	WorkDir string
	// SessionDir is where pi keeps its sessions.
	SessionDir string
	// InstructionsPath and CommandEnvPath are the files the sandbox
	// agent writes for pi (piproc.WriteInstructions, WriteCommandEnv).
	InstructionsPath, CommandEnvPath string
	// Ownership is who owns the files pi depends on.
	Ownership piproc.Ownership
	// Credential is the runtime's uid and gid; nil only in tests.
	Credential *syscall.Credential
	// Timeouts bound each process.
	Timeouts piproc.Timeouts
	// DefaultModel is the provider/model a turn naming none runs on
	// (SESSION_CONFIG.agentRuntime.defaultModel).
	DefaultModel string
	// CapabilityRestricted is a sentinel auto-fix session (§17.2).
	CapabilityRestricted bool
	// SandboxID names the sandbox in a diagnostic.
	SandboxID string
	// Credentials fetches the session's provider credentials, before every
	// turn: its API keys, and the ChatGPT link's access token when the
	// session's openai credential is the link.
	Credentials func(ctx context.Context) (piruntime.Credentials, error)
	// SubAgents bounds each turn's sub-agents, validated at the sandbox
	// agent's boot; zero is piruntime.DefaultSubAgentBounds.
	SubAgents piruntime.SubAgentBounds
	// MCP is the session's MCP servers (piruntime.BuildMCP): given to
	// every process piruntime.TakesMCP admits, none to the others. The
	// zero MCP gives none to any.
	MCP piruntime.MCP
	// MCPWarnings are what the session is told once, at its first turn in
	// this sandbox, of the servers BuildMCP left out (Unresolved.Warning).
	MCPWarnings []string
	// Skills is the session's delivered set (technical plan §46.2): a
	// file read under one of its directories is that skill's unit in a
	// step's manifest (trace.go). The session's delivery of its skills
	// (§46.2) fills it; until it does nothing does, and no skill is
	// labelled.
	Skills []DeliveredSkill
	// Logger receives the adapter's logs; nil is slog's default.
	Logger *slog.Logger
}

// Stats counts what the adapter observed, for its logs and its tests.
type Stats struct {
	// Resolutions counts how prompts resolved their conversation.
	Resolutions map[Resolution]int64
	// Breaches counts usage reported outside any turn: a prompt-cache
	// refresh Narvi's extension should have stopped.
	Breaches int64
	// ExtensionErrors counts extension handler errors pi reported.
	ExtensionErrors int64
	// SubreaperUnavailable counts processes whose reaper could not become
	// a child subreaper, so their leftovers are not swept.
	SubreaperUnavailable int64
	// Spawns counts pi processes started, sub-agents' included.
	Spawns int64
	// SubAgents counts sub-agent requests admitted, SubAgentRefusals
	// those refused, and SubAgentsKilled the sub-agents whose reaper the
	// drain killed.
	SubAgents, SubAgentRefusals, SubAgentsKilled int64
}

// queued is one item of a process's queue: a record pi wrote, or a barrier
// StartTurn puts behind every record already queued, closed once the
// consumer reaches it. A barrier is never a record, so nothing pi writes
// can pass for one.
type queued struct {
	raw     json.RawMessage
	barrier chan struct{}
}

// live is one running pi process and its consumer: a turn's primary, or
// one of its sub-agents (sub set).
type live struct {
	p       process
	mode    piruntime.Mode
	session string
	// creds identifies the credentials it was started with
	// (credentialsDigest).
	creds string
	// models identifies the models its models file declares (modelsDigest),
	// "" for none.
	models string
	// credentials are what a primary was started with, and entries the
	// models it declares, which its sub-agents are started with too.
	credentials piruntime.Credentials
	entries     []piruntime.ModelEntry
	sub         *subAgent
	events      chan queued
	consumed    chan struct{}
	// dead is set once its stream ended or it breached; it is never
	// reused.
	dead atomic.Bool
	// notices are pi's notices held for its next turn, mcpStatus the MCP
	// loader's status last logged, and toolsLeft the servers whose tools
	// left out were told (notice.go). Guarded by Adapter.mu.
	notices   []string
	mcpStatus string
	toolsLeft []string
}

// Adapter is the pi ports.AgentRuntime implementation. One turn runs at
// a time, on at most one primary process.
type Adapter struct {
	cfg   Config
	spawn spawner
	log   *slog.Logger

	// turnMu serialises StartTurn.
	turnMu sync.Mutex

	// mu guards cur, turn, closed and warned, and each live's notices,
	// mcpStatus and toolsLeft.
	mu     sync.Mutex
	cur    *live
	turn   *turnState
	closed bool
	// warned is set once the first turn has carried cfg.MCPWarnings.
	warned bool

	statsMu sync.Mutex
	stats   Stats

	// trace is what every lane traces its steps with (trace.go): the
	// workspace, the delivered skills and the tool facts, which outlive a
	// turn and a process.
	trace *traceEnv

	group errgroup.Group
}

var _ ports.AgentRuntime = (*Adapter)(nil)

// New returns an adapter that starts pi lazily, at the first prompt.
func New(cfg Config) *Adapter {
	return newAdapter(cfg, spawnPiproc(cfg.Supervisor))
}

func newAdapter(cfg Config, spawn spawner) *Adapter {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	if cfg.SubAgents == (piruntime.SubAgentBounds{}) {
		cfg.SubAgents = piruntime.DefaultSubAgentBounds()
	}
	return &Adapter{
		cfg: cfg, spawn: spawn, log: log, stats: Stats{Resolutions: map[Resolution]int64{}},
		trace: newTraceEnv(cfg.WorkDir, cfg.Skills, log),
	}
}

// RuntimeName implements the sandbox agent's runtime adapter: "pi".
func (a *Adapter) RuntimeName() string { return RuntimeName }

// RuntimeVersion is the pinned pi version the preflight confirmed.
func (a *Adapter) RuntimeVersion() string { return a.cfg.Pin.PiVersion }

// DeclaresModelsFile reports that this adapter declares a prompt's models
// to pi through its models file, prices their steps from them and sets
// execution_complete's refusal (technical plan §45.3): what every ready of a sandbox
// agent running it advertises as capabilities.modelsFile.
func (a *Adapter) DeclaresModelsFile() bool { return true }

// Capabilities implements ports.AgentRuntime: pi's row of the capability
// table (internal/domain/agentruntime).
func (a *Adapter) Capabilities() agentruntime.Capabilities {
	c, _ := agentruntime.Declared(agentruntime.Pi)
	return c
}

// Stats returns a copy of what the adapter counted.
func (a *Adapter) Stats() Stats {
	a.statsMu.Lock()
	defer a.statsMu.Unlock()
	s := a.stats
	s.Resolutions = map[Resolution]int64{}
	for k, v := range a.stats.Resolutions {
		s.Resolutions[k] = v
	}
	return s
}

func (a *Adapter) count(edit func(*Stats)) {
	a.statsMu.Lock()
	defer a.statsMu.Unlock()
	edit(&a.stats)
}

// CurrentTurnSpentUSD is the priced spend the turn in flight has reported,
// false with no turn in flight.
func (a *Adapter) CurrentTurnSpentUSD() (float64, bool) {
	a.mu.Lock()
	ts := a.turn
	a.mu.Unlock()
	if ts == nil {
		return 0, false
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.spentUSD, true
}

// modeFor is the turn's mode: plan for a plan-mode turn, sentinel_fix for
// a capability-restricted session, build otherwise. Plan wins, as on
// OpenCode.
func (a *Adapter) modeFor(cmd sandboxws.Prompt) piruntime.Mode {
	switch {
	case cmd.PlanMode:
		return piruntime.ModePlan
	case a.cfg.CapabilityRestricted:
		return piruntime.ModeSentinelFix
	default:
		return piruntime.ModeBuild
	}
}

// needs is what this adapter can see of a turn's needs: plan mode and the
// sentinel restriction (dispatch sees the rest).
func (a *Adapter) needs(cmd sandboxws.Prompt) []agentruntime.Capability {
	return agentruntime.Needs(agentruntime.TurnFacts{PlanMode: cmd.PlanMode, SentinelFix: a.cfg.CapabilityRestricted})
}

// turnModel is the turn's provider and model: the turn's own, or the
// session's default model.
func (a *Adapter) turnModel(cmd sandboxws.Prompt) (provider, model string, err error) {
	raw := a.cfg.DefaultModel
	if cmd.Model != nil && *cmd.Model != "" {
		raw = *cmd.Model
	}
	provider, model, ok := strings.Cut(raw, "/")
	if !ok || provider == "" || model == "" {
		return "", "", fmt.Errorf("pi: the turn names no provider/model and the session's default %q is not one", a.cfg.DefaultModel)
	}
	return provider, model, nil
}

// effortRefusal is why a turn's effort ends it before pi starts: the
// reason it names and the refusal the wire carries.
type effortRefusal struct {
	reason  string
	refusal sandboxws.ExecutionCompleteRefusal
}

// turnEffort resolves the turn's effort on provider/model before pi
// starts, with the one rule the control plane's gate and entries apply
// (agentruntime.ResolveEffort), over the levels pi serves for the model:
// the generated catalogue's, or, for a model the turn declares, its
// entry's. No effort is the model's default level; an OpenCode name with
// an equivalent the model serves is translated (none is off); anything
// else, the empty string included, is refused effort_not_applied, naming
// the effort, the model and the levels it serves. A model in neither is
// refused model_refused. The effort it returns is always a level, so
// SetModel never falls back on a level the pi process or its session file
// kept from an earlier turn.
func turnEffort(provider, model string, requested *string, entries []piruntime.ModelEntry) (string, *effortRefusal) {
	levels, defaultLevel, known := modelLevels(provider, model, entries)
	name := provider + "/" + model
	if !known {
		return "", &effortRefusal{
			reason:  fmt.Sprintf("pi: model %s is in neither pi's catalogue nor the turn's declared models", name),
			refusal: sandboxws.ExecutionCompleteRefusalModelRefused,
		}
	}
	effort, refusal, refused := agentruntime.ResolveEffort(name, levels, requested, defaultLevel)
	if refused {
		return "", &effortRefusal{
			reason:  fmt.Sprintf("pi: model %s %s", name, strings.TrimPrefix(refusal.Why(), "it ")),
			refusal: sandboxws.ExecutionCompleteRefusalEffortNotApplied,
		}
	}
	return effort, nil
}

// modelLevels is the levels pi serves for provider/model and the default
// among them: the generated catalogue's for a model it lists, the declared
// entry's for one the turn declares (declaredModels leaves out an entry
// the catalogue lists); false for neither.
func modelLevels(provider, model string, entries []piruntime.ModelEntry) (levels []string, defaultLevel string, ok bool) {
	if m, listed := modelcatalog.PiModelOf(provider, model); listed {
		return m.Variants, m.DefaultLevel, true
	}
	for _, e := range entries {
		if e.Provider == provider && e.ID == model {
			return e.Levels, e.DefaultLevel, true
		}
	}
	return nil, "", false
}

// StartTurn implements ports.AgentRuntime (package doc's steps).
func (a *Adapter) StartTurn(ctx context.Context, cmd sandboxws.Prompt, sink ports.EventSink, onConversationID ports.ConversationIDReporter) (string, error) {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()

	id, idOK := conversationID((*string)(cmd.ConversationId))
	named := cmd.ConversationId != nil && *cmd.ConversationId != ""
	provider, model, modelErr := a.turnModel(cmd)
	entries := a.declaredModels(cmd)
	var effort string
	var effortErr *effortRefusal
	if modelErr == nil {
		effort, effortErr = turnEffort(provider, model, cmd.Effort, entries)
	}
	ts := newTurnState(cmd, sink, provider, model)
	ts.effort, ts.bounds, ts.drain, ts.models = effort, a.cfg.SubAgents, a.drainSubAgents, entries
	ts.trace = newLaneTrace(a.trace)
	if !idOK {
		ts.finalize(failed(fmt.Sprintf("pi: the conversation id %q is not a session id pi accepts", id)))
		return "", nil
	}
	if onConversationID != nil {
		onConversationID(id)
	}

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonShutdown, interruption: true})
		return id, nil
	}
	a.turn = ts
	warn := !a.warned
	a.warned = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.turn == ts {
			a.turn = nil
		}
		a.mu.Unlock()
	}()
	if warn && len(a.cfg.MCPWarnings) > 0 {
		ts.mu.Lock()
		for _, w := range a.cfg.MCPWarnings {
			ts.warning(w)
		}
		ts.mu.Unlock()
	}

	if missing := agentruntime.Missing(a.needs(cmd), a.Capabilities()); len(missing) > 0 {
		ts.finalize(failed(agentruntime.RefusalMessage(agentruntime.Pi, missing)))
		return id, nil
	}
	if modelErr != nil {
		ts.finalize(failed(modelErr.Error()))
		return id, nil
	}
	// The effort is resolved before pi starts: a refused one ends the turn
	// with no process started and nothing sent.
	if effortErr != nil {
		refusal := effortErr.refusal
		return id, a.endRefused(ctx, ts, effortErr.reason, &refusal)
	}
	models, err := modelsDigest(entries)
	if err != nil {
		ts.finalize(failed(fmt.Sprintf("pi: the turn's models cannot be declared to pi: %v", err)))
		return id, nil
	}
	mode := a.modeFor(cmd)

	creds, err := a.cfg.Credentials(ctx)
	if err != nil {
		return id, a.endEarly(ctx, ts, fmt.Sprintf("pi: the session's provider credentials could not be fetched: %v", err))
	}
	l, resolution, err := a.ensure(ctx, mode, id, creds, entries, models, named)
	if err != nil {
		a.log.Warn("pi: could not start pi for the turn", "messageId", cmd.MessageId, "error", err)
		return id, a.endEarly(ctx, ts, "pi: the agent process could not start; see the sandbox log")
	}
	a.log.Info("pi: prompt resolved its conversation", "messageId", cmd.MessageId, "resolution", string(resolution), "mode", string(mode))
	a.mu.Lock()
	ts.on = l
	held := l.notices
	l.notices = nil
	a.mu.Unlock()
	for _, w := range held {
		ts.warnOpen(w)
	}
	if a.storeRequests(ts, l) {
		defer func() {
			if err := l.p.CloseSpool(); err != nil {
				a.log.Warn("pi: the turn's spooled requests could not be removed", "messageId", cmd.MessageId, "error", err)
			}
		}()
	}

	if ts.isStopRequested() {
		ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped})
		return id, nil
	}
	if err := l.p.SetModel(ctx, provider, model, effort); err != nil {
		return id, a.endRefused(ctx, ts, fmt.Sprintf("pi: model %s/%s at effort %q was refused: %v", provider, model, effort, err), refusalOf(err))
	}
	// A Stop during SetModel aborted an idle pi, which does nothing: it is
	// honoured here, before the prompt is sent.
	if ts.isStopRequested() {
		ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped})
		return id, nil
	}
	// pi answers a prompt only once the run is accepted, after a
	// preflight that may compact the conversation first: the acceptance is
	// bounded by the turn's own context and the stop path, never by the
	// RPC command timeout, and the consumer translates the run's events
	// meanwhile.
	data, err := l.p.Prompt(ctx, cmd.Text)
	if err != nil {
		a.flush(l)
		if ts.isStopRequested() && ctx.Err() == nil {
			ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped})
			return id, nil
		}
		return id, a.endEarly(ctx, ts, fmt.Sprintf("pi: the prompt was refused: %v", err))
	}
	var resp struct {
		Disposition string `json:"disposition"`
	}
	_ = json.Unmarshal(data, &resp)
	switch resp.Disposition {
	case "started":
	case "queued":
		a.flush(l)
		return id, a.endEarly(ctx, ts, reasonQueued)
	default:
		a.flush(l)
		return id, a.endEarly(ctx, ts, reasonHandled)
	}
	// A Stop between the prompt's sending and its acceptance may have
	// reached a pi with no run yet: abort the run it now has.
	if ts.isStopRequested() {
		if _, err := l.p.Call(ctx, map[string]any{"type": "abort"}); err != nil {
			a.log.Warn("pi: abort after a stop during the prompt's acceptance failed", "error", err)
		}
	}

	select {
	case <-ts.done:
		return id, nil
	case <-ctx.Done():
		a.shutdownTurn(ctx, ts, l)
		return id, ctx.Err()
	}
}

// storeRequests has each request l sends spooled for ts, the lane it runs,
// when the turn's prompt asked for its steps' requests (technical plan
// §52.4); it reports whether it did. A turn whose spool cannot be made runs,
// and its requests are not stored.
func (a *Adapter) storeRequests(ts *turnState, l *live) bool {
	if ts.cmd.RequestStore == nil || !*ts.cmd.RequestStore {
		return false
	}
	if err := l.p.OpenSpool(); err != nil {
		a.log.Warn("pi: the turn's requests cannot be spooled, and are not stored", "messageId", ts.cmd.MessageId, "error", err)
		return false
	}
	ts.mu.Lock()
	ts.trace.spool = l.p
	ts.mu.Unlock()
	return true
}

// flush waits until l's consumer has handled every record queued before
// it, so a turn that ends early still records the spend its run reported
// (a compaction run before the prompt was refused, for one). It returns at
// once once the consumer has ended.
func (a *Adapter) flush(l *live) {
	done := make(chan struct{})
	select {
	case l.events <- queued{barrier: done}:
	case <-l.consumed:
		return
	}
	select {
	case <-done:
	case <-l.consumed:
	}
}

// endEarly ends a turn that never ran: failed with reason, or, when ctx
// was cancelled meanwhile, cancelled with the sandbox_stopping
// interruption, ctx's error returned.
func (a *Adapter) endEarly(ctx context.Context, ts *turnState, reason string) error {
	if err := ctx.Err(); err != nil {
		ts.markShutdown()
		ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonShutdown, interruption: true})
		return err
	}
	ts.finalize(failed(reason))
	return nil
}

// endRefused is endEarly for a turn whose model or effort pi refused:
// failed with reason and, when pi's refusal is one the wire names,
// refusal (technical plan §45.3), or cancelled as endEarly when ctx was cancelled
// meanwhile.
func (a *Adapter) endRefused(ctx context.Context, ts *turnState, reason string, refusal *sandboxws.ExecutionCompleteRefusal) error {
	if refusal == nil || ctx.Err() != nil {
		return a.endEarly(ctx, ts, reason)
	}
	out := failed(reason)
	out.refusal = refusal
	ts.finalize(out)
	return nil
}

// refusalOf is the refusal a SetModel error names on the wire:
// model_refused when pi refused the model or holds another one,
// effort_not_applied when it took the model and not the effort, nil for a
// failure that is no refusal of pi's (its stream ended, a timeout).
func refusalOf(err error) *sandboxws.ExecutionCompleteRefusal {
	var r sandboxws.ExecutionCompleteRefusal
	switch {
	case errors.Is(err, piproc.ErrModelRefused):
		r = sandboxws.ExecutionCompleteRefusalModelRefused
	case errors.Is(err, piproc.ErrEffortNotApplied):
		r = sandboxws.ExecutionCompleteRefusalEffortNotApplied
	default:
		return nil
	}
	return &r
}

// declaredModels is the turn's models (Prompt.models) as the models file
// declares them, nil for none. An entry the generated catalogue lists for
// its provider is left out, the catalogue's model serving instead: a
// control plane on another pin can send one this agent's catalogue now
// lists, and a models-file entry must never replace a built-in model.
func (a *Adapter) declaredModels(cmd sandboxws.Prompt) []piruntime.ModelEntry {
	var out []piruntime.ModelEntry
	for _, m := range cmd.Models {
		if _, listed := modelcatalog.PiDefaultLevel(string(m.Provider), m.Id); listed {
			a.log.Warn("pi: a declared model is in pi's generated catalogue, which serves it instead",
				"messageId", cmd.MessageId, "model", string(m.Provider)+"/"+m.Id)
			continue
		}
		levels := make([]string, len(m.Efforts))
		for i, e := range m.Efforts {
			levels[i] = string(e)
		}
		out = append(out, piruntime.ModelEntry{
			Provider: string(m.Provider), ID: m.Id, Name: m.Name,
			Levels: levels, DefaultLevel: string(m.DefaultLevel), ContextWindow: m.ContextWindow,
			Prices: piruntime.ModelPrices{Input: m.Cost.Input, Output: m.Cost.Output, CacheRead: m.Cost.CacheRead, CacheWrite: m.Cost.CacheWrite},
		})
	}
	return out
}

// modelsDigest identifies a set of declared models without holding them:
// the digest of the models file they make and of each entry's default
// level, which the file does not hold but the process resolves a turn
// naming no effort with, the same for the same set in any order, "" for
// none. It fails for a set ModelsFile refuses.
func modelsDigest(entries []piruntime.ModelEntry) (string, error) {
	if len(entries) == 0 {
		return "", nil
	}
	data, err := piruntime.ModelsFile(entries)
	if err != nil {
		return "", err
	}
	defaults := make([]string, len(entries))
	for i, e := range entries {
		defaults[i] = e.Provider + "/" + e.ID + "@" + e.DefaultLevel
	}
	slices.Sort(defaults)
	h := sha256.New()
	h.Write(data)
	for _, d := range defaults {
		h.Write([]byte("\n" + d))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// shutdownTurn ends a turn the sandbox agent's own shutdown interrupts:
// pi is asked to abort, bounded, and the turn ends cancelled with the
// sandbox_stopping interruption (decision 20), its unreported spend
// recorded first.
func (a *Adapter) shutdownTurn(ctx context.Context, ts *turnState, l *live) {
	ts.markShutdown()
	if _, err := l.p.Call(context.WithoutCancel(ctx), map[string]any{"type": "abort"}); err != nil {
		a.log.Warn("pi: abort at shutdown failed", "error", err)
	}
	ts.finalize(outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonShutdown, interruption: true})
}

// credentialsDigest identifies a set of credentials without holding them:
// the API keys and the ChatGPT link's token with its expiry, all of what
// pi reads at start.
func credentialsDigest(c piruntime.Credentials) string {
	parts := make([]string, 0, len(c.APIKeys)+1)
	for _, k := range c.APIKeys {
		parts = append(parts, k.Provider+"\x00"+k.Key)
	}
	slices.Sort(parts)
	if c.ChatGPT != nil {
		parts = append(parts, piruntime.ProviderOpenAICodex+"\x00"+c.ChatGPT.Access+"\x00"+strconv.FormatInt(c.ChatGPT.Expires, 10))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x01")))
	return hex.EncodeToString(sum[:])
}

// ensure returns a process in mode on session with creds, declaring
// entries (models, their digest): the live one when it matches and still
// runs, a new one otherwise, the previous one stopped, its exit confirmed,
// first. Changed credentials restart pi on the same session, as a changed
// set of models does, so the keys, the auth file and the models file pi
// read at start are the turn's.
func (a *Adapter) ensure(ctx context.Context, mode piruntime.Mode, session string, creds piruntime.Credentials, entries []piruntime.ModelEntry, models string, named bool) (*live, Resolution, error) {
	digest := credentialsDigest(creds)
	a.mu.Lock()
	cur := a.cur
	a.mu.Unlock()
	if cur != nil {
		alive := !cur.dead.Load()
		select {
		case <-cur.p.Done():
			alive = false
		default:
		}
		if alive && cur.mode == mode && cur.session == session && cur.creds == digest && cur.models == models {
			return cur, Live, nil
		}
		a.log.Info("pi: replacing the agent process", "alive", alive,
			"modeChanged", cur.mode != mode, "sessionChanged", cur.session != session, "credentialsChanged", cur.creds != digest,
			"modelsChanged", cur.models != models)
		a.retire(ctx, cur)
	}

	tools, _ := piruntime.ToolsFor(mode)
	servers, mcpFile := a.mcpFor(mode, nil)
	l := &live{
		mode: mode, session: session, creds: digest, credentials: piruntime.Credentials{APIKeys: slices.Clone(creds.APIKeys), ChatGPT: creds.ChatGPT},
		models: models, entries: slices.Clone(entries),
		events: make(chan queued, eventQueue), consumed: make(chan struct{}),
	}
	p, err := a.spawn(ctx, piproc.Config{
		Profile: piruntime.Profile{
			Layout:           a.cfg.Layout,
			WorkDir:          a.cfg.WorkDir,
			SessionDir:       a.cfg.SessionDir,
			SessionID:        session,
			Mode:             mode,
			InstructionsPath: a.cfg.InstructionsPath,
			Tools:            tools,
			MCPServers:       servers,
		},
		Environment: piruntime.Environment{CommandEnvPath: a.cfg.CommandEnvPath, APIKeys: creds.APIKeys},
		Pin:         a.cfg.Pin,
		Slots:       a.cfg.Slots,
		ToolsDir:    a.cfg.ToolsDir,
		Ownership:   a.cfg.Ownership,
		Models:      entries,
		ChatGPT:     creds.ChatGPT,
		MCPFile:     mcpFile,
		Credential:  a.cfg.Credential,
		Timeouts:    a.cfg.Timeouts,
		OnEvent:     func(raw json.RawMessage) { l.events <- queued{raw: raw} },
		// The sub-agent channel's dialogs are the consumer's to answer
		// (subagent.go); every other dialog is answered cancelled at once.
		OnDialog: claimSubAgentDialog,
	})
	if err != nil {
		return nil, "", err
	}
	l.p = p
	a.count(func(s *Stats) { s.Spawns++ })
	a.mu.Lock()
	a.cur = l
	a.mu.Unlock()
	a.group.Go(func() error { return a.consume(l) })

	if r := p.Reaper(); r.Started && !r.Subreaper {
		a.count(func(s *Stats) { s.SubreaperUnavailable++ })
		a.log.Warn("pi: the agent process's reaper is not a child subreaper here; the commands it starts are not swept when it exits")
	}
	state, err := p.State(ctx)
	if err != nil {
		a.retire(ctx, l)
		return nil, "", err
	}
	res := resolve(named, state.MessageCount)
	a.count(func(s *Stats) { s.Resolutions[res]++ })
	return l, res, nil
}

// mcpFor is the MCP servers and the mcp.json a process of mode, a
// sub-agent of type sub when sub is not nil, is given: the session's when
// piruntime.TakesMCP admits it, none otherwise.
func (a *Adapter) mcpFor(mode piruntime.Mode, sub *piruntime.SubAgentType) ([]string, []byte) {
	if len(a.cfg.MCP.Servers) == 0 || !piruntime.TakesMCP(mode, sub) {
		return nil, nil
	}
	return a.cfg.MCP.Servers, a.cfg.MCP.File
}

// retire stops l, waits for its exit and its consumer, and forgets it.
func (a *Adapter) retire(ctx context.Context, l *live) {
	l.dead.Store(true)
	if err := l.p.Stop(context.WithoutCancel(ctx)); err != nil {
		a.log.Warn("pi: stopping the agent process failed", "error", err)
	}
	<-l.consumed
	if r := l.p.Reaper(); r.Exited {
		a.log.Info("pi: the agent process exited", "status", r.Code, "leftoversKilled", r.Swept, "leftoversLeft", r.Left)
	}
	a.mu.Lock()
	if a.cur == l {
		a.cur = nil
	}
	a.mu.Unlock()
}

// consume translates l's records until its stream ends.
func (a *Adapter) consume(l *live) error {
	defer close(l.consumed)
	for {
		select {
		case q := <-l.events:
			a.take(l, q)
		case <-l.p.Done():
			for {
				select {
				case q := <-l.events:
					a.take(l, q)
				default:
					a.ended(l)
					return nil
				}
			}
		}
	}
}

// take handles one queued item: a record, or a barrier it releases.
func (a *Adapter) take(l *live, q queued) {
	if q.barrier != nil {
		close(q.barrier)
		return
	}
	if l.sub != nil {
		a.handleSub(l, q.raw)
		return
	}
	a.handle(l, q.raw)
}

// current returns the turn in flight on l, nil when l runs none: a turn
// is on the process its prompt was sent to, never on one it replaced.
func (a *Adapter) current(l *live) *turnState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.turn == nil || a.turn.on != l {
		return nil
	}
	return a.turn
}

// handle is one record of l's.
func (a *Adapter) handle(l *live, raw json.RawMessage) {
	var rec record
	if json.Unmarshal(raw, &rec) != nil {
		return
	}
	switch rec.Type {
	case "extension_error":
		a.count(func(s *Stats) { s.ExtensionErrors++ })
		a.log.Warn("pi: an extension handler failed", "record", capText(string(raw), maxWarningText))
		return
	case "extension_ui_request":
		if !a.uiRecord(l, raw) {
			a.dialogRequest(l, raw)
		}
		return
	}
	ts := a.current(l)
	if ts == nil || ts.isFinalized() {
		if _, ok := usageEntryOf(rec); ok {
			a.breach(l)
		}
		return
	}
	if settled, aborted := ts.handle(rec); settled {
		ts.finalize(ts.settle(aborted, a.RuntimeVersion(), a.cfg.SandboxID))
	}
}

// breach is usage reported outside any turn: spend no turn accounts for,
// which Narvi's extension exists to prevent. The process is stopped,
// never reused, and the breach warned about and counted (decision 9).
func (a *Adapter) breach(l *live) {
	a.count(func(s *Stats) { s.Breaches++ })
	a.log.Warn("pi: usage reported outside any turn (a prompt-cache refresh); stopping the agent process")
	if l.dead.Swap(true) {
		return
	}
	a.group.Go(func() error {
		// On its own goroutine: Stop waits for the reading goroutine,
		// which may be waiting on this consumer.
		_ = l.p.Stop(context.Background())
		return nil
	})
}

// ended is l's stream ending: a turn in flight on it fails, or ends
// cancelled when it was stopped or the sandbox is stopping. How the read
// ended says why: at the end of the stream, every writer closed it (pi
// exited, and its reaper after sweeping, which the supervisor may not have
// reaped yet); with an error, the read itself failed (a record over the
// bound) while pi may still run, and the process is stopped. Either way a
// process not yet seen exited is stopped, which confirms its exit.
func (a *Adapter) ended(l *live) {
	retiring := l.dead.Swap(true)
	streamErr := l.p.StreamErr()
	if _, exited := l.p.Exited(); !exited && !retiring {
		if streamErr != nil {
			a.log.Warn("pi: reading the agent process's output failed while it ran; stopping it", "error", streamErr, "stderr", capText(l.p.Stderr(), maxWarningText))
		}
		a.group.Go(func() error {
			_ = l.p.Stop(context.Background())
			return nil
		})
	}
	ts := a.current(l)
	if l.sub != nil {
		ts = l.sub.ts
	}
	if ts == nil {
		return
	}
	reason := reasonExited
	if streamErr != nil {
		reason = reasonStreamEnded
	}
	ts.finalize(ts.endedOutcome(reason))
}

// Stop implements ports.AgentRuntime: the turn in flight is aborted, and
// ends cancelled through pi's agent_settled; a pi that does not answer
// the abort is stopped, and the turn ends cancelled as its stream ends.
func (a *Adapter) Stop(ctx context.Context, _ sandboxws.Stop) error {
	a.mu.Lock()
	ts, l := a.turn, a.cur
	a.mu.Unlock()
	if ts == nil {
		return nil
	}
	ts.markStopRequested()
	ts.cancelSubAgents()
	if l == nil {
		return nil
	}
	if _, err := l.p.Call(ctx, map[string]any{"type": "abort"}); err != nil {
		a.log.Warn("pi: abort failed; stopping the agent process", "error", err)
		a.group.Go(func() error {
			_ = l.p.Stop(context.WithoutCancel(ctx))
			return nil
		})
	}
	return nil
}

// Close stops the live process through its reaper, its exit and sweep
// confirmed, and waits for everything the adapter started. The sandbox
// agent calls it before stopping every other supervised process.
func (a *Adapter) Close() {
	a.mu.Lock()
	a.closed = true
	l := a.cur
	a.mu.Unlock()
	if l != nil {
		a.retire(context.Background(), l)
	}
	if err := a.group.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		a.log.Warn("pi: background work ended with an error", "error", err)
	}
}

// settle is a settled turn's outcome, under the turn's lock.
func (ts *turnState) settle(aborted bool, runtimeVersion, sandboxID string) outcome {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := ts.settleOutcome(aborted, runtimeVersion, sandboxID)
	if out.result == sandboxws.ExecutionCompleteOutcomeCancelled && ts.shutdown {
		out.reason, out.interruption = reasonShutdown, true
	}
	return out
}

// endedOutcome is the outcome of a turn whose process's stream ended.
func (ts *turnState) endedOutcome(reason string) outcome {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	switch {
	case ts.shutdown:
		return outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonShutdown, interruption: true}
	case ts.stopRequested:
		return outcome{result: sandboxws.ExecutionCompleteOutcomeCancelled, reason: reasonStopped}
	default:
		return failed(reason)
	}
}

func (ts *turnState) markStopRequested() {
	ts.mu.Lock()
	ts.stopRequested = true
	ts.mu.Unlock()
}

func (ts *turnState) isStopRequested() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.stopRequested
}

func (ts *turnState) markShutdown() {
	ts.mu.Lock()
	ts.shutdown = true
	ts.mu.Unlock()
}

func (ts *turnState) isFinalized() bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.finalized
}
