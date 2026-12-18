//go:build integration

package resilience_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/inbound/wshub"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/automation"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domainautomation "github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/wsbridge"
	"github.com/narvidev/narvi/piruntime"
)

// This file is Step 211's first exit criterion on the real control-plane
// stack (technical plan §45.3, docs/DECISIONS.md decision 13): an
// automation pinned to pi, on a deployment whose default is OpenCode,
// fires; the engine creates its run's session on pi; the session actor
// spawns its sandbox with a SESSION_CONFIG naming pi; the sandbox agent,
// built for the runtime its SESSION_CONFIG names as the real one is,
// states pi in its ready; and the run's turn is dispatched to it, recording
// pi and the version this binary pins.

const (
	automationRuntimeWait    = 20 * time.Second
	automationRuntimePiModel = "anthropic/claude-haiku-4-5"
	automationRuntimeRepo    = "e1-pinned"
)

// runtimeAgent is a spawned gen's sandbox agent: it states the runtime its
// SESSION_CONFIG names, OpenCode when it names none, and completes every
// prompt it is sent.
type runtimeAgent struct {
	noopCommandHandler
	ctx    context.Context
	bridge *wsbridge.Bridge

	mu      sync.Mutex
	prompts []sandboxws.Prompt
}

func (a *runtimeAgent) HandlePrompt(_ context.Context, cmd sandboxws.Prompt) {
	a.mu.Lock()
	a.prompts = append(a.prompts, cmd)
	a.mu.Unlock()
	id := "ec-" + cmd.MessageId
	_ = a.bridge.SendCritical(a.ctx, sandboxws.ExecutionComplete{
		Type: "execution_complete", MessageId: id, SessionId: cmd.SessionId, Gen: cmd.Gen,
		AckId: "execution_complete:" + id, Outcome: sandboxws.ExecutionCompleteOutcomeCompleted,
	}, "execution_complete:"+id)
}

func (a *runtimeAgent) seenPrompts() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.prompts)
}

// spawningProvider is the deployment's ports.SandboxProvider: a create
// records its SESSION_CONFIG and starts that gen's agent once the spawn
// claim has recorded the provider object, as a real sandbox dials back
// after the provider answered.
type spawningProvider struct {
	h     *Harness
	ctx   context.Context
	group *errgroup.Group

	mu      sync.Mutex
	configs []sessionconfig.SessionConfig
	agent   atomic.Pointer[runtimeAgent]
}

var _ ports.SandboxProvider = (*spawningProvider)(nil)

func (p *spawningProvider) Capabilities() ports.Capabilities { return ports.Capabilities{} }
func (p *spawningProvider) CreateSandbox(_ context.Context, spec ports.CreateSpec) (ports.SandboxRef, error) {
	object := "provider-" + uuid.NewString()
	p.mu.Lock()
	p.configs = append(p.configs, spec.SessionConfig)
	p.mu.Unlock()
	cfg := spec.SessionConfig
	p.group.Go(func() error {
		var sessionID pgtype.UUID
		if err := sessionID.Scan(cfg.SessionId); err != nil {
			return err
		}
		for {
			row, err := p.h.Sandboxes.Get(p.ctx, sessionID)
			if err == nil && int(row.Gen) == cfg.Gen && row.ProviderID != nil && *row.ProviderID == object {
				break
			}
			select {
			case <-p.ctx.Done():
				return nil
			case <-time.After(20 * time.Millisecond):
			}
		}
		agent := &runtimeAgent{ctx: p.ctx}
		agent.bridge = wsbridge.New(cfg, "sbx-"+object, "e1-agent", "e1-image", agent,
			ackTestDialTimeout, ackTestHeartbeat, ackTestMinBackoff, ackTestMaxBackoff)
		runtime := string(agentruntime.OpenCode)
		if cfg.AgentRuntime != nil {
			runtime = string(cfg.AgentRuntime.Name)
		}
		agent.bridge.AdvertiseRuntimeName(runtime)
		agent.bridge.AdvertiseSkipRepoHooks()
		agent.bridge.AdvertiseControlPlanePush()
		agent.bridge.ReportBootStarted()
		agent.bridge.MarkBootComplete()
		p.agent.Store(agent)
		return agent.bridge.Run(p.ctx)
	})
	return ports.SandboxRef{ProviderID: object}, nil
}
func (p *spawningProvider) StopSandbox(context.Context, ports.SandboxRef) error   { return nil }
func (p *spawningProvider) ResumeSandbox(context.Context, ports.SandboxRef) error { return nil }
func (p *spawningProvider) TakeSnapshot(context.Context, ports.SandboxRef) (ports.SnapshotID, error) {
	return "", errors.New("spawningProvider: no snapshots")
}
func (p *spawningProvider) RestoreFromSnapshot(context.Context, ports.SnapshotID, ports.CreateSpec) (ports.SandboxRef, error) {
	return ports.SandboxRef{}, errors.New("spawningProvider: no snapshots")
}
func (p *spawningProvider) BuildImage(context.Context, ports.ImageSpec) (ports.BuildOutcome, error) {
	return ports.BuildOutcome{}, errors.New("spawningProvider: no image builds")
}
func (p *spawningProvider) DeleteImage(context.Context, ports.ImageRef) error { return nil }
func (p *spawningProvider) List(context.Context) ([]ports.SandboxRef, error)  { return nil, nil }

func (p *spawningProvider) sessionConfigs() []sessionconfig.SessionConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]sessionconfig.SessionConfig(nil), p.configs...)
}

// TestAutomation_PinnedToPiRunsThere: the deployment's default is OpenCode
// and pi's default model is set. An automation created on pi fires: its
// run's session records pi, the sandbox spawned for it is given a
// SESSION_CONFIG naming pi, its agent's ready states pi, and the run's turn
// is dispatched to that agent with runtime_name pi and the pi version this
// binary pins -- never OpenCode's.
func TestAutomation_PinnedToPiRunsThere(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	offer, err := agentruntime.NewOffer(agentruntime.OpenCode, map[agentruntime.Name]agentruntime.Offered{
		agentruntime.OpenCode: {Capabilities: openCode},
		agentruntime.Pi:       {Capabilities: pi, DefaultModel: automationRuntimePiModel},
	})
	if err != nil {
		t.Fatal(err)
	}
	sessions := narvipg.NewSessionStore(h.Pool).WithRuntimeOffer(offer)
	automations := narvipg.NewAutomationStore(h.Pool).WithRuntimeOffer(offer)

	runCtx, cancel := context.WithCancel(ctx)
	group := &errgroup.Group{}
	t.Cleanup(func() {
		cancel()
		if err := group.Wait(); err != nil {
			t.Errorf("agents: %v", err)
		}
	})
	provider := &spawningProvider{h: h, ctx: runCtx, group: group}

	var handler atomic.Pointer[http.Handler]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*handler.Load()).ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	commander := wshub.NewSandboxRegistry(h.Timeouts)
	registry, err := sessionactor.NewRegistry(ctx, h.Pool, h.Timeouts, h.Hub, commander, provider, server.URL, nil, nil, "", nil, false, sessionactor.RegistryOptions{
		GitHubBotHandle: "narvi-bot", GitHubOutbound: platform.MustNewGitHubOutboundConfig("test-token"),
		RuntimeOffer: offer,
	})
	if err != nil {
		t.Fatalf("sessionactor.NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = registry.Shutdown() })
	router := chi.NewRouter()
	router.Get("/sessions/{sessionID}/ws", wshub.NewSandboxHandler(registry, h.Sandboxes, commander, h.Timeouts))
	var routed http.Handler = router
	handler.Store(&routed)

	engine, err := automation.NewEngine(automations, narvipg.NewAutomationInvocationStore(h.Pool), narvipg.NewAutomationRunStore(h.Pool), sessions, h.Turns,
		narvipg.NewEnvironmentStore(h.Pool), narvipg.NewAuditLogStore(h.Pool), h.Pool, registry, h.Timeouts, false, platform.RolloutModeOpen,
		narvipg.NewRepoSettingsStore(h.Pool), narvipg.NewGitHubPRSessionStore(h.Pool), narvipg.NewProviderCredentialStore(h.Pool))
	if err != nil {
		t.Fatalf("automation.NewEngine: %v", err)
	}

	if err := narvipg.NewGitHubPRSessionStore(h.Pool).EnsureRow(ctx, "acme/"+automationRuntimeRepo, 1); err != nil {
		t.Fatalf("make the target known: %v", err)
	}
	targets := []domainautomation.Target{{Name: automationRuntimeRepo, URL: "https://github.com/acme/" + automationRuntimeRepo}}
	targetsJSON, err := automation.MarshalTargets(targets)
	if err != nil {
		t.Fatal(err)
	}
	prompt := "audit the dependencies"
	auto, err := automations.Create(ctx, sqlcgen.CreateAutomationParams{
		Name: "e1 pinned to pi", Prompt: &prompt, Repos: targetsJSON, EnvVars: []byte("[]"),
		TriggerType: sqlcgen.AutomationTriggerTypeManual, TriggerConfig: []byte("{}"), AgentRuntime: string(agentruntime.Pi),
	})
	if err != nil {
		t.Fatalf("create the automation: %v", err)
	}
	if auto.AgentRuntime != "pi" {
		t.Fatalf("the automation stores %q, want pi", auto.AgentRuntime)
	}
	inv, err := automation.CreateInvocation(ctx, narvipg.NewAutomationInvocationStore(h.Pool), auto.ID, targets)
	if err != nil {
		t.Fatalf("create the invocation: %v", err)
	}
	if err := engine.PumpOnce(ctx); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}

	var sessionID pgtype.UUID
	var reason *string
	if err := h.Pool.QueryRow(ctx, `SELECT session_id, failure_reason FROM automation_runs WHERE invocation_id = $1`, inv.ID).Scan(&sessionID, &reason); err != nil {
		t.Fatalf("read the run: %v", err)
	}
	if !sessionID.Valid || reason != nil {
		t.Fatalf("run session %v reason %v, want a session and no reason", sessionID.Valid, reason)
	}
	session, err := sessions.Get(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if session.AgentRuntime != "pi" {
		t.Fatalf("the run's session records %q, want pi", session.AgentRuntime)
	}

	// The turn is dispatched to the agent the spawn started.
	var turn sqlcgen.Turn
	waitUntil(t, automationRuntimeWait, func() bool {
		turns, err := h.Turns.ListForSession(ctx, sessionID)
		if err != nil || len(turns) != 1 || !turns[0].DispatchedAt.Valid {
			return false
		}
		turn = turns[0]
		return true
	})
	configs := provider.sessionConfigs()
	if len(configs) != 1 || configs[0].AgentRuntime == nil || configs[0].AgentRuntime.Name != "pi" {
		t.Fatalf("SESSION_CONFIGs spawned %+v, want one naming pi", configs)
	}
	var stated *string
	if err := h.Pool.QueryRow(ctx, `SELECT payload->>'runtimeName' FROM events WHERE session_id = $1 AND type = 'ready' ORDER BY created_at LIMIT 1`, sessionID).Scan(&stated); err != nil {
		t.Fatalf("read the agent's ready: %v", err)
	}
	if stated == nil || *stated != "pi" {
		t.Fatalf("the agent's ready states %v, want pi", stated)
	}
	if turn.RuntimeName == nil || *turn.RuntimeName != "pi" || turn.RuntimeVersion == nil || *turn.RuntimeVersion != pin.PiVersion {
		t.Fatalf("the turn was dispatched on %v %v, want pi %s", turn.RuntimeName, turn.RuntimeVersion, pin.PiVersion)
	}
	// The turn is recorded dispatched when the control plane sends its
	// prompt; the agent's bridge delivers it on its own goroutine, so wait
	// for the agent to see it before counting, and print the count, never
	// the agent, whose bridge that goroutine is still writing.
	agent := provider.agent.Load()
	if agent == nil {
		t.Fatal("no agent was started for the run's turn")
	}
	waitUntil(t, automationRuntimeWait, func() bool { return agent.seenPrompts() >= 1 })
	if n := agent.seenPrompts(); n != 1 {
		t.Fatalf("the agent was sent %d prompts, want the run's turn", n)
	}
}
