//go:build integration

// Resilience scenario #19 (§9.3, docs/IMPLEMENTATION_PLAN.md row 139):
// "Fresh-lineage respawn after a sandbox is lost -> the recap reaches the
// agent framed as a third-party report, the continuity warning is
// persisted and survives a reload, and no claim in the recap is presented
// as the agent's own memory (§35.5)."
//
// The control plane is real: a registry with a real wshub commander, the
// real sandbox and client socket handlers and the real event history
// endpoint behind a test server, real Postgres. Each sandbox is a real
// wsbridge.Bridge dialling that server with its gen's SessionConfig; its
// agent runs a prompt by streaming a step and its final text through the
// bridge, then completing it, and opens a conversation when the prompt
// names none, as the runtime adapter does. The provider takes no
// snapshots: it declares none, and the snapshot command the actor sends
// after each turn finds no sandbox that could take one, so the sandbox goes
// back to ready at once and no snapshot is ever recorded. Its CreateSandbox
// starts the new gen's agent with the SessionConfig the claim minted -- its
// token, its gen -- once the claim has recorded the provider object.
package resilience_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/narvidev/narvi/contracts/gen/go/clientws"
	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/contracts/gen/go/sessionconfig"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/adapters/inbound/wshub"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/domain/continuity"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/wsbridge"
)

const (
	scenario19Wait       = 15 * time.Second
	scenario19Gen1Object = "provider-gen-1"
	scenario19Gen1Token  = "scenario19-gen-1-token"
	scenario19Notice     = "sandbox_fresh_lineage:2"
)

// The four requests of the scenario and the final text each turn reports.
var scenario19Turns = []struct{ request, report string }{
	{"add a retry to the importer", "Added the retry with a test, and pushed it to the branch."},
	{"now make the backoff exponential", "Made the backoff exponential.\nNot pushed yet: the build was still running."},
	{"and add a jitter to it", "Added the jitter."},
	{"document the retry policy", "Documented it in the README."},
}

// scenario19Report is the final text the agent streams for a prompt whose
// text ends with one of the scenario's requests.
func scenario19Report(text string) string {
	for _, tc := range scenario19Turns {
		if strings.HasSuffix(text, tc.request) {
			return tc.report
		}
	}
	return "Done."
}

// lineageAgent is one gen's sandbox-agent: it runs a prompt by recording
// it, opening a conversation when the prompt names none, and streaming a
// step and its final text before completing it.
type lineageAgent struct {
	noopCommandHandler
	ctx          context.Context
	bridge       *wsbridge.Bridge
	conversation string

	mu      sync.Mutex
	prompts []sandboxws.Prompt
	// ended is what Run returned, once it has.
	ended atomic.Pointer[error]
}

func (a *lineageAgent) HandlePrompt(_ context.Context, cmd sandboxws.Prompt) {
	a.mu.Lock()
	a.prompts = append(a.prompts, cmd)
	a.mu.Unlock()
	if cmd.ConversationId == nil {
		conversation := a.conversation
		a.bridge.SetConversationID(&conversation)
	}
	step := uuid.NewString()
	_ = a.bridge.SendBestEffort(a.ctx, sandboxws.StepStart{Type: "step_start", MessageId: "msg_" + step, SessionId: cmd.SessionId, Gen: cmd.Gen, StepId: step})
	_ = a.bridge.SendBestEffort(a.ctx, sandboxws.Token{Type: "token", MessageId: "prt_" + step, SessionId: cmd.SessionId, Gen: cmd.Gen, Text: scenario19Report(cmd.Text)})
	id := "ec-" + cmd.MessageId
	_ = a.bridge.SendCritical(a.ctx, sandboxws.ExecutionComplete{
		Type: "execution_complete", MessageId: id, SessionId: cmd.SessionId, Gen: cmd.Gen,
		AckId: "execution_complete:" + id, Outcome: sandboxws.ExecutionCompleteOutcomeCompleted,
	}, "execution_complete:"+id)
}

func (a *lineageAgent) seenPrompts() []sandboxws.Prompt {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]sandboxws.Prompt(nil), a.prompts...)
}

// snapshotlessCommander is the rig's ports.SandboxCommander: the real
// wshub commander, except that a snapshot command finds no sandbox that
// could take one -- the provider takes no snapshots -- so the actor puts
// the sandbox back to ready at once.
type snapshotlessCommander struct {
	inner ports.SandboxCommander
}

func (c snapshotlessCommander) SendCommand(sessionID string, payload json.RawMessage) error {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &head) == nil && head.Type == "snapshot" {
		return ports.ErrNoLiveSandboxConnection
	}
	return c.inner.SendCommand(sessionID, payload)
}

// lineageProvider is the rig's ports.SandboxProvider: it takes no
// snapshots, and a CreateSandbox starts the new gen's agent.
type lineageProvider struct {
	rig *scenario19Rig

	mu       sync.Mutex
	creates  []int
	restores int
}

var _ ports.SandboxProvider = (*lineageProvider)(nil)

func (p *lineageProvider) Capabilities() ports.Capabilities { return ports.Capabilities{} }
func (p *lineageProvider) CreateSandbox(_ context.Context, spec ports.CreateSpec) (ports.SandboxRef, error) {
	p.mu.Lock()
	p.creates = append(p.creates, spec.Gen)
	p.mu.Unlock()
	object := fmt.Sprintf("provider-gen-%d", spec.Gen)
	p.rig.startAgentOnceRecorded(spec.SessionConfig, object)
	return ports.SandboxRef{ProviderID: object}, nil
}
func (p *lineageProvider) StopSandbox(context.Context, ports.SandboxRef) error { return nil }
func (p *lineageProvider) ResumeSandbox(context.Context, ports.SandboxRef) error {
	return errors.New("lineageProvider: no resume")
}
func (p *lineageProvider) TakeSnapshot(context.Context, ports.SandboxRef) (ports.SnapshotID, error) {
	return "", errors.New("lineageProvider: no snapshots")
}
func (p *lineageProvider) RestoreFromSnapshot(context.Context, ports.SnapshotID, ports.CreateSpec) (ports.SandboxRef, error) {
	p.mu.Lock()
	p.restores++
	p.mu.Unlock()
	return ports.SandboxRef{}, errors.New("lineageProvider: no snapshots to restore")
}
func (p *lineageProvider) BuildImage(context.Context, ports.ImageSpec) (ports.BuildOutcome, error) {
	return ports.BuildOutcome{}, errors.New("lineageProvider: no image builds")
}
func (p *lineageProvider) DeleteImage(context.Context, ports.ImageRef) error { return nil }
func (p *lineageProvider) List(context.Context) ([]ports.SandboxRef, error)  { return nil, nil }

func (p *lineageProvider) recorded() (creates []int, restores int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.creates...), p.restores
}

// scenario19Rig is one session on the real control-plane stack.
type scenario19Rig struct {
	h         *Harness
	registry  *sessionactor.Registry
	sessionID pgtype.UUID
	serverURL string
	provider  *lineageProvider
	ctx       context.Context
	group     *errgroup.Group

	mu     sync.Mutex
	agents map[int]*lineageAgent
	stops  map[int]context.CancelFunc
}

func newScenario19Rig(ctx context.Context, t *testing.T) *scenario19Rig {
	t.Helper()
	h := newHarness(t)
	runCtx, cancel := context.WithCancel(ctx)
	rig := &scenario19Rig{h: h, ctx: runCtx, group: &errgroup.Group{}, agents: map[int]*lineageAgent{}, stops: map[int]context.CancelFunc{}}
	t.Cleanup(func() {
		cancel()
		if err := rig.group.Wait(); err != nil {
			t.Errorf("agents: %v", err)
		}
	})
	rig.provider = &lineageProvider{rig: rig}

	var handler atomic.Pointer[http.Handler]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*handler.Load()).ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	rig.serverURL = server.URL

	commander := wshub.NewSandboxRegistry(h.Timeouts)
	rig.registry = h.NewRegistryWithProvider(ctx, t, snapshotlessCommander{inner: commander}, rig.provider, server.URL)
	t.Cleanup(func() { _ = rig.registry.Shutdown() })
	router := chi.NewRouter()
	router.Get("/sessions/{sessionID}/ws", wshub.NewHandler(
		wshub.NewSandboxHandler(rig.registry, h.Sandboxes, commander, h.Timeouts),
		wshub.NewClientHandler(rig.registry, h.Sessions, h.Turns, h.Sandboxes, h.Events, narvipg.NewArtifactStore(h.Pool),
			narvipg.NewWSTokenStore(h.Pool), narvipg.NewUserStore(h.Pool), h.Hub, h.Timeouts)))
	router.Get("/api/sessions/{sessionID}/events", httpapi.ListEvents(h.Sessions, h.Events))
	var routed http.Handler = router
	handler.Store(&routed)

	rig.sessionID = h.CreateSession(ctx, t)
	if _, err := h.Sandboxes.Create(ctx, rig.sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if _, err := h.Pool.Exec(ctx, `UPDATE sandboxes SET status = 'ready', gen = 1, provider_id = $2, last_seen_at = now() WHERE session_id = $1`,
		rig.sessionID, scenario19Gen1Object); err != nil {
		t.Fatalf("seed gen 1: %v", err)
	}
	return rig
}

func (r *scenario19Rig) socketURL(kind string) string {
	return "ws" + strings.TrimPrefix(r.serverURL, "http") + "/sessions/" + r.sessionID.String() + "/ws?type=" + kind
}

// startAgent runs gen's agent with cfg, its boot completed; the agent opens
// conversation when a prompt names none.
func (r *scenario19Rig) startAgent(cfg sessionconfig.SessionConfig) *lineageAgent {
	agentCtx, stop := context.WithCancel(r.ctx)
	agent := &lineageAgent{ctx: agentCtx, conversation: fmt.Sprintf("conv-of-gen-%d", cfg.Gen)}
	agent.bridge = wsbridge.New(cfg, fmt.Sprintf("sbx-scenario19-gen-%d", cfg.Gen), "test-agent-version", "test-image-digest", agent,
		ackTestDialTimeout, ackTestHeartbeat, ackTestMinBackoff, ackTestMaxBackoff)
	agent.bridge.ReportBootStarted()
	agent.bridge.MarkBootComplete()
	r.mu.Lock()
	r.agents[cfg.Gen] = agent
	r.stops[cfg.Gen] = stop
	r.mu.Unlock()
	r.group.Go(func() error {
		err := agent.bridge.Run(agentCtx)
		agent.ended.Store(&err)
		return nil
	})
	return agent
}

// startAgentOnceRecorded starts the agent of a gen the provider was asked
// to create once the claim has recorded its provider object, as a
// provider's sandbox dials back after the provider answered.
func (r *scenario19Rig) startAgentOnceRecorded(cfg sessionconfig.SessionConfig, object string) {
	r.group.Go(func() error {
		for {
			row, err := r.h.Sandboxes.Get(r.ctx, r.sessionID)
			if err == nil && int(row.Gen) == cfg.Gen && row.ProviderID != nil && *row.ProviderID == object {
				break
			}
			select {
			case <-r.ctx.Done():
				return nil
			case <-time.After(20 * time.Millisecond):
			}
		}
		r.startAgent(cfg)
		return nil
	})
}

func (r *scenario19Rig) agent(gen int) *lineageAgent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.agents[gen]
}

// silence ends gen's agent, as a sandbox that is lost goes silent, and
// waits until its bridge has stopped.
func (r *scenario19Rig) silence(t *testing.T, gen int) {
	t.Helper()
	r.mu.Lock()
	stop, agent := r.stops[gen], r.agents[gen]
	r.mu.Unlock()
	stop()
	waitUntil(t, scenario19Wait, func() bool { return agent.ended.Load() != nil })
}

func (r *scenario19Rig) sandbox(ctx context.Context, t *testing.T) sqlcgen.Sandbox {
	t.Helper()
	row, err := r.h.Sandboxes.Get(ctx, r.sessionID)
	if err != nil {
		t.Fatalf("get sandbox: %v", err)
	}
	return row
}

func (r *scenario19Rig) conversationID(ctx context.Context, t *testing.T) string {
	t.Helper()
	row, err := r.h.Sessions.Get(ctx, r.sessionID)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if row.OpencodeConversationID == nil {
		return ""
	}
	return *row.OpencodeConversationID
}

// runTurn queues request, asks for its dispatch as the turn's creation
// does, and waits until the turn has completed.
func (r *scenario19Rig) runTurn(ctx context.Context, t *testing.T, request string) sqlcgen.Turn {
	t.Helper()
	created, err := r.h.Turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: r.sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &request})
	if err != nil {
		t.Fatalf("create the turn: %v", err)
	}
	actor, err := r.registry.GetOrSpawn(ctx, r.sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	if err := actor.Send(ctx, sessionactor.EnsureDispatched{}); err != nil {
		t.Fatalf("EnsureDispatched: %v", err)
	}
	var row sqlcgen.Turn
	waitUntil(t, scenario19Wait, func() bool {
		row, err = r.h.Turns.Get(ctx, created.ID)
		return err == nil && row.Status == sqlcgen.TurnStatusCompleted
	})
	return row
}

// fireDue brings the session's timer name due and pumps until the sandbox
// is at status.
func (r *scenario19Rig) fireDue(ctx context.Context, t *testing.T, name string, status sqlcgen.SandboxStatus) {
	t.Helper()
	if _, err := r.h.Timers.Upsert(ctx, sqlcgen.UpsertSessionTimerParams{
		SessionID: r.sessionID, Name: name, FiresAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	}); err != nil {
		t.Fatalf("bring %s due: %v", name, err)
	}
	waitUntil(t, scenario19Wait, func() bool {
		if err := r.registry.PumpOnce(ctx); err != nil {
			t.Logf("PumpOnce: %v (retrying)", err)
		}
		return r.sandbox(ctx, t).Status == status
	})
}

// scenario19Warning is a warning as a reader of the session's history
// decodes it.
type scenario19Warning struct {
	MessageID string  `json:"messageId"`
	Gen       int     `json:"gen"`
	Message   string  `json:"message"`
	Scope     *string `json:"scope"`
}

// historyEvent is one event of a history page, as both readers serve it.
type historyEvent struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// warningsOf decodes the warnings among events.
func warningsOf(t *testing.T, events []historyEvent) []scenario19Warning {
	t.Helper()
	var out []scenario19Warning
	for _, e := range events {
		if e.Type != "warning" {
			continue
		}
		var w scenario19Warning
		if err := json.Unmarshal(e.Payload, &w); err != nil {
			t.Fatalf("decode a warning: %v", err)
		}
		out = append(out, w)
	}
	return out
}

// fetchHistoryWarnings reloads the session as a web page does: it
// subscribes on the real client socket, as a member holding a token, and
// sends fetch_history from the start of the log; it returns the reply's
// warnings.
func (r *scenario19Rig) fetchHistoryWarnings(ctx context.Context, t *testing.T) []scenario19Warning {
	t.Helper()
	token, err := platform.GenerateToken()
	if err != nil {
		t.Fatalf("generate ws token: %v", err)
	}
	user, err := narvipg.NewUserStore(r.h.Pool).Create(ctx, sqlcgen.CreateUserParams{
		PrimaryEmail: "scenario19-" + uuid.NewString() + "@example.com", DisplayName: "Scenario 19 Reader", Role: sqlcgen.UserRoleMember,
	})
	if err != nil {
		t.Fatalf("create the reader: %v", err)
	}
	if _, err := narvipg.NewWSTokenStore(r.h.Pool).Create(ctx, sqlcgen.CreateWSTokenParams{
		SessionID: r.sessionID, UserID: user.ID, TokenHash: platform.HashToken(token),
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("store ws token: %v", err)
	}
	readCtx, cancel := context.WithTimeout(ctx, scenario19Wait)
	defer cancel()
	conn, _, err := websocket.Dial(readCtx, r.socketURL("client"), nil)
	if err != nil {
		t.Fatalf("dial the client socket: %v", err)
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(4 * platform.FetchHistoryMaxReplyBytes)
	subscribe, err := json.Marshal(clientws.SubscribeRequest{Token: token, ClientId: "scenario19-reload"})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(readCtx, websocket.MessageText, subscribe); err != nil {
		t.Fatalf("write subscribe: %v", err)
	}
	if _, _, err := conn.Read(readCtx); err != nil {
		t.Fatalf("read the subscribed reply: %v", err)
	}
	request := fmt.Sprintf(`{"type":"fetch_history","sessionId":%q,"cursor":null,"limit":100}`, r.sessionID.String())
	if err := conn.Write(readCtx, websocket.MessageText, []byte(request)); err != nil {
		t.Fatalf("write fetch_history: %v", err)
	}
	for {
		_, data, err := conn.Read(readCtx)
		if err != nil {
			t.Fatalf("no fetch_history reply: %v", err)
		}
		var reply struct {
			Events *[]historyEvent `json:"events"`
		}
		if json.Unmarshal(data, &reply) != nil || reply.Events == nil {
			continue // a broadcast
		}
		return warningsOf(t, *reply.Events)
	}
}

// restHistoryWarnings reads the session's history from GET
// /api/sessions/:id/events from the start, and returns its warnings.
func (r *scenario19Rig) restHistoryWarnings(ctx context.Context, t *testing.T) []scenario19Warning {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.serverURL+"/api/sessions/"+r.sessionID.String()+"/events?limit=500", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET events = %d, want 200", resp.StatusCode)
	}
	var page struct {
		Events []historyEvent `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decode the events page: %v", err)
	}
	return warningsOf(t, page.Events)
}

// assertTheNotice fails unless warnings is exactly the continuity notice of
// gen 2's fresh lineage.
func assertTheNotice(t *testing.T, reader string, warnings []scenario19Warning) {
	t.Helper()
	if len(warnings) != 1 {
		t.Fatalf("%s: %d warnings %+v, want the continuity notice alone", reader, len(warnings), warnings)
	}
	w := warnings[0]
	if w.MessageID != scenario19Notice || w.Gen != 2 || w.Scope == nil || *w.Scope != "continuity" {
		t.Fatalf("%s: warning %+v, want %s at gen 2, scope continuity", reader, w, scenario19Notice)
	}
	for _, must := range []string{"started fresh", "not in the new sandbox", "carries a recap", "not as its own memory"} {
		if !strings.Contains(w.Message, must) {
			t.Fatalf("%s: notice %q does not say %q", reader, w.Message, must)
		}
	}
}

// TestResilience_Scenario19_FreshLineageRespawn_RecapAsAThirdPartyReport_NoticeSurvivesAReload:
// gen 1 runs two turns, streaming their final texts through the real event
// path, then goes silent: its liveness check finds it stale, it is
// suspected, and its terminal grace runs out, failed. With no snapshot, a
// third turn spawns gen 2 fresh, never a restore. Its claim writes one
// warning, scope continuity, sandbox_fresh_lineage:2 at gen 2, with no
// outbox row; the prompt gen 2's agent receives names no conversation and
// opens with the recap, every earlier request and final text quoted on its
// own "> " lines under the template's framing -- a third-party report, not
// the agent's memory, to check against the repository -- and the current
// request after the closing line. The agent's first event clears the mark;
// a reload by fetch_history and by GET /api/sessions/:id/events still
// shows the notice; a fourth turn carries no recap.
func TestResilience_Scenario19_FreshLineageRespawn_RecapAsAThirdPartyReport_NoticeSurvivesAReload(t *testing.T) {
	ctx := context.Background()
	rig := newScenario19Rig(ctx, t)
	gen1 := rig.startAgent(sessionconfig.SessionConfig{
		BootMode: sessionconfig.SessionConfigBootModeFresh, ControlPlaneWsUrl: rig.socketURL("sandbox"),
		Gen: 1, SandboxToken: scenario19Gen1Token, SessionId: rig.sessionID.String(),
	})
	waitUntil(t, scenario19Wait, func() bool {
		var n int
		err := rig.h.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'ready'`, rig.sessionID).Scan(&n)
		return err == nil && n > 0
	})

	// Gen 1 runs two turns; its runtime opens a conversation on the first.
	rig.runTurn(ctx, t, scenario19Turns[0].request)
	waitUntil(t, scenario19Wait, func() bool { return rig.conversationID(ctx, t) == "conv-of-gen-1" })
	rig.runTurn(ctx, t, scenario19Turns[1].request)
	if prompts := gen1.seenPrompts(); len(prompts) != 2 || prompts[1].ConversationId == nil || *prompts[1].ConversationId != "conv-of-gen-1" {
		t.Fatalf("gen 1's prompts = %+v, want two, the second naming conv-of-gen-1", prompts)
	}

	// Gen 1 goes silent: liveness, suspect, terminal grace, failed.
	rig.silence(t, 1)
	if _, err := rig.h.Pool.Exec(ctx, `UPDATE sandboxes SET last_seen_at = now() - interval '1 hour' WHERE session_id = $1`, rig.sessionID); err != nil {
		t.Fatal(err)
	}
	rig.fireDue(ctx, t, sessionactor.TimerLivenessCheck, sqlcgen.SandboxStatusSuspect)
	rig.fireDue(ctx, t, sessionactor.TimerTerminalGrace, sqlcgen.SandboxStatusFailed)
	if row := rig.sandbox(ctx, t); row.Gen != 1 || row.SnapshotID != nil {
		t.Fatalf("lost sandbox at gen %d with snapshot %v, want gen 1 with none", row.Gen, row.SnapshotID)
	}

	// A third turn: gen 2 is spawned fresh and runs it.
	third := rig.runTurn(ctx, t, scenario19Turns[2].request)

	// 1. Gen 2 was created fresh, never restored.
	creates, restores := rig.provider.recorded()
	if len(creates) != 1 || creates[0] != 2 || restores != 0 {
		t.Fatalf("provider: creates %v, restores %d; want gen 2 created fresh, nothing restored", creates, restores)
	}
	if third.DispatchedSandboxGen == nil || *third.DispatchedSandboxGen != 2 || third.ContinuityRecapGen == nil || *third.ContinuityRecapGen != 2 {
		t.Fatalf("third turn dispatched on gen %v with a recap for gen %v, want both gen 2", third.DispatchedSandboxGen, third.ContinuityRecapGen)
	}

	// 2. Exactly one warning, the continuity notice, and no outbox row.
	var stored []historyEvent
	rows, err := rig.h.Pool.Query(ctx, `SELECT type, payload FROM events WHERE session_id = $1 AND type = 'warning' ORDER BY id`, rig.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var e historyEvent
		if err := rows.Scan(&e.Type, &e.Payload); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		stored = append(stored, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	assertTheNotice(t, "the event log", warningsOf(t, stored))
	var outbox int
	if err := rig.h.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE session_id = $1`, rig.sessionID).Scan(&outbox); err != nil || outbox != 0 {
		t.Fatalf("%d outbox rows (%v), want none: the notice is posted to no channel", outbox, err)
	}

	// 3. The prompt gen 2's agent received.
	gen2 := rig.agent(2)
	if gen2 == nil {
		t.Fatal("no gen 2 agent was started")
	}
	prompts := gen2.seenPrompts()
	if len(prompts) != 1 || prompts[0].Gen != 2 {
		t.Fatalf("gen 2's prompts = %+v, want the third turn's, once", prompts)
	}
	first := prompts[0]
	if first.ConversationId != nil {
		t.Fatalf("gen 2's first prompt names conversation %q, want none: the fresh sandbox holds none", *first.ConversationId)
	}
	recap, ok := strings.CutSuffix(first.Text, continuity.Separator+scenario19Turns[2].request)
	if !ok || !strings.HasPrefix(recap, continuity.LineHeader+"\n") || !strings.HasSuffix(recap, "\n"+continuity.LineClosing) {
		t.Fatalf("gen 2's first prompt %q, want the recap, its closing line, then the current request", first.Text)
	}
	lines := strings.Split(recap, "\n")
	for _, line := range lines {
		if !continuity.IsTemplateLine(line) && line != continuity.LineEmptyQuote && !strings.HasPrefix(line, continuity.QuotePrefix) {
			t.Fatalf("recap line %q is neither the template's nor a quoted excerpt line", line)
		}
	}
	for _, tc := range scenario19Turns[:2] {
		for _, text := range append([]string{tc.request}, strings.Split(tc.report, "\n")...) {
			if !strings.Contains(recap, "\n"+continuity.QuotePrefix+text+"\n") {
				t.Fatalf("recap %q does not quote %q on its own line", recap, text)
			}
			for _, line := range lines {
				if strings.Contains(line, text) && !strings.HasPrefix(line, continuity.QuotePrefix) {
					t.Fatalf("recap line %q carries %q unquoted: an earlier instance's claim reads as framing", line, text)
				}
			}
		}
	}
	for _, framing := range []string{continuity.LineThirdParty, continuity.LineQuotedIsData} {
		if !strings.Contains(recap, "\n"+framing+"\n") {
			t.Fatalf("recap %q lacks the framing line %q", recap, framing)
		}
	}
	if !strings.Contains(continuity.LineThirdParty, "a third-party report, not your memory") || !strings.Contains(continuity.LineThirdParty, "check the claim against the repository") {
		t.Fatalf("the framing %q no longer names a third-party report or asks for it to be checked", continuity.LineThirdParty)
	}
	if strings.Contains(recap, scenario19Turns[2].request) {
		t.Fatalf("recap %q holds the current request, want it after the closing line alone", recap)
	}

	// 4. After the agent's first event the mark is cleared.
	if row := rig.sandbox(ctx, t); row.Gen != 2 || row.FreshLineageGen != nil {
		t.Fatalf("sandbox at gen %d marked %v after the agent's events, want gen 2 unmarked", row.Gen, row.FreshLineageGen)
	}

	// 5. A reload still shows the notice.
	assertTheNotice(t, "fetch_history", rig.fetchHistoryWarnings(ctx, t))
	assertTheNotice(t, "GET /api/sessions/:id/events", rig.restHistoryWarnings(ctx, t))

	// 6. A fourth turn carries no recap, and names the conversation gen 2
	// opened.
	waitUntil(t, scenario19Wait, func() bool { return rig.conversationID(ctx, t) == "conv-of-gen-2" })
	rig.runTurn(ctx, t, scenario19Turns[3].request)
	prompts = gen2.seenPrompts()
	if len(prompts) != 2 || prompts[1].Text != scenario19Turns[3].request || prompts[1].ConversationId == nil || *prompts[1].ConversationId != "conv-of-gen-2" {
		t.Fatalf("gen 2's prompts = %+v, want the fourth request alone, naming conv-of-gen-2", prompts)
	}
	assertTheNotice(t, "fetch_history after the fourth turn", rig.fetchHistoryWarnings(ctx, t))
}
