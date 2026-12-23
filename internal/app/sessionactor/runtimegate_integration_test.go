//go:build integration

package sessionactor

// This file proves, on real Postgres, technical plan §45.3's choice of a
// session's agent runtime on the session actor's side (runtimegate.go,
// dispatchrefusal.go): the runtime each gen's agent states is recorded by
// its first ready; a turn is sent only to a gen whose agent runs its
// session's runtime; a turn needing a capability its session's runtime
// does not declare is refused before anything runs; and the turn records
// the runtime it was dispatched to, and the version this binary pins.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/provenance"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

const (
	// runtimeTestPiModel is the pi default model the rig configures, one
	// pi's generated catalogue lists.
	runtimeTestPiModel = "anthropic/claude-haiku-4-5"
	// runtimeTestOpenCodeVersion is the OpenCode version the rig pins,
	// distinct from Load's default and from what the sandbox reports.
	runtimeTestOpenCodeVersion = "1.17.99"
	// runtimeTestSandboxVersion is what the sandbox row says its runtime
	// is at, which no turn may record.
	runtimeTestSandboxVersion = "9.9.9-sandbox"
)

// runtimeReady is a ready of gen from a current agent, with every
// capability this package's other gates read, stating runtime when it is
// not "", as an agent built before contracts 1.38.0 states none.
func runtimeReady(gen int, runtime string) SandboxEvent {
	id := "ready-" + uuid.NewString()
	stated := ""
	if runtime != "" {
		stated = fmt.Sprintf(`,"runtimeName":%q`, runtime)
	}
	agentVersion, imageDigest := "dev", "unknown"
	return SandboxEvent{Type: "ready", Gen: gen, MessageID: id, AgentVersion: &agentVersion, ImageDigest: &imageDigest,
		Raw: json.RawMessage(fmt.Sprintf(`{"type":"ready","messageId":%q,"sessionId":"s","gen":%d,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","capabilities":{"reviewCheckout":true,"skipRepoHooks":true,"controlPlanePush":true}%s}`, id, gen, stated))}
}

// newRuntimeRig hosts sessionID's actor on a registry of its own, wired
// like production, with pi's default model and the OpenCode version
// configured.
func newRuntimeRig(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) *holdRig {
	t.Helper()
	return newRuntimeRigWithModel(ctx, t, pool, sessionID, runtimeTestPiModel)
}

// newRuntimeRigWithModel is newRuntimeRig with piDefaultModel as the
// deployment's pi default model, "" for none.
func newRuntimeRigWithModel(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, piDefaultModel string) *holdRig {
	t.Helper()
	return newRuntimeRigWithOffer(ctx, t, pool, sessionID, testRuntimeOffer(t, agentruntime.OpenCode, piDefaultModel))
}

// newRuntimeRigWithOffer is newRuntimeRig with offer as the deployment's
// runtime offer.
func newRuntimeRigWithOffer(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, offer agentruntime.Offer) *holdRig {
	t.Helper()
	rig := &holdRig{
		commander: &fakeSendCommander{},
		provider:  &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "provider-runtime"}},
	}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, rig.commander, rig.provider, "http://localhost:8080", nil, nil, "", nil, false, RegistryOptions{
		GitHubBotHandle: "narvi-bot", GitHubOutbound: platform.MustNewGitHubOutboundConfig("test-token"),
		RuntimeOffer: offer, OpenCodeRuntimeVersion: runtimeTestOpenCodeVersion,
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	rig.registry = r
	if rig.actor, err = r.GetOrSpawn(ctx, sessionID); err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return rig
}

// createRuntimeSession creates a session through the store every creation
// path uses, naming runtime ("" for none, which records the offer's
// default, OpenCode) on a store offering both runtimes, and one repo with
// no branch, so no push gate is involved.
func createRuntimeSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, runtime agentruntime.Name, params sqlcgen.CreateSessionParams) pgtype.UUID {
	t.Helper()
	if params.SpawnSource == "" {
		params.SpawnSource = sqlcgen.SessionSpawnSourceWeb
	}
	if params.Repos == nil {
		params.Repos = []byte(`[{"name":"widgets","url":"https://github.com/acme/widgets","branch":null}]`)
	}
	params.AgentRuntime = string(runtime)
	store := narvipg.NewSessionStore(pool).WithRuntimeOffer(modelGateOffer(t, "anthropic/claude-haiku-4-5", nil))
	created, err := store.Create(ctx, params)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return created.ID
}

// stateGenRuntime records that sessionID's live gen 1 stated runtime in
// its ready ("" for an agent that stated none), as a ready of a current
// agent would have.
func stateGenRuntime(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, runtime string) {
	t.Helper()
	var name *string
	if runtime != "" {
		name = &runtime
	}
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET ready_runtime_name = $2, ready_runtime_name_gen = gen WHERE session_id = $1`, sessionID, name); err != nil {
		t.Fatal(err)
	}
}

// spawnedSessionConfigs is every SESSION_CONFIG the fake provider was asked
// to spawn with.
func spawnedSessionConfigs(p *fakeSpawnProvider) []ports.CreateSpec {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ports.CreateSpec(nil), p.calls...)
}

// TestApplyRuntimeGate: a pending turn is sent to a gen whose ready stated
// its session's runtime, the first ready of the gen recording what it
// stated. A pi session's gen whose agent stated none -- an agent older
// than the statement, which runs OpenCode -- or stated another runtime is
// retired with its snapshot, the next gen spawned fresh with pi in its
// SESSION_CONFIG, never restored; a fresh one has its turn refused naming
// the remedy and is never retired; one that has sent no ready yet is
// waited for. An OpenCode session is sent its turn by an agent that states
// none.
func TestApplyRuntimeGate(t *testing.T) {
	const (
		sent    = "sent"
		retired = "retired"
		refused = "refused"
		waited  = "waited"
	)
	for _, tc := range []struct {
		name     string
		runtime  agentruntime.Name
		stated   string
		noReady  bool
		snapshot bool
		want     string
	}{
		{name: "pi: the gen states pi", runtime: agentruntime.Pi, stated: "pi", want: sent},
		{name: "pi: the gen states pi, with a snapshot", runtime: agentruntime.Pi, stated: "pi", snapshot: true, want: sent},
		{name: "pi: an older agent states none, fresh gen", runtime: agentruntime.Pi, want: refused},
		{name: "pi: an older agent states none, with a snapshot", runtime: agentruntime.Pi, snapshot: true, want: retired},
		{name: "pi: the gen states opencode, fresh gen", runtime: agentruntime.Pi, stated: "opencode", want: refused},
		{name: "pi: the gen states opencode, with a snapshot", runtime: agentruntime.Pi, stated: "opencode", snapshot: true, want: retired},
		{name: "pi: a gen that has sent no ready", runtime: agentruntime.Pi, noReady: true, snapshot: true, want: waited},
		{name: "opencode: an older agent states none, with a snapshot", runtime: agentruntime.OpenCode, snapshot: true, want: sent},
		{name: "opencode: the gen states pi, fresh gen", runtime: agentruntime.OpenCode, stated: "pi", want: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID := createRuntimeSession(ctx, t, pool, tc.runtime, sqlcgen.CreateSessionParams{})
			seedReadySandbox(ctx, t, pool, sessionID)
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET snapshot_id = CASE WHEN $2::boolean THEN 'snap-other-runtime' END WHERE session_id = $1`, sessionID, tc.snapshot); err != nil {
				t.Fatal(err)
			}
			pending := createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "change the code")
			rig := newRuntimeRig(ctx, t, pool, sessionID)

			if tc.noReady {
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'suspect', pre_suspect_status = 'connecting' WHERE session_id = $1`, sessionID); err != nil {
					t.Fatal(err)
				}
				settle(ctx, t, rig.actor)
			} else {
				deliver(ctx, t, rig.actor, runtimeReady(1, tc.stated))
			}

			got, err := narvipg.NewTurnStore(pool).Get(ctx, pending.ID)
			if err != nil {
				t.Fatal(err)
			}
			sb, err := narvipg.NewSandboxStore(pool).Get(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			rebuild := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%runs on `+"`"+`%' AND payload::text LIKE '%Rebuild the sandbox image%'`, sessionID)
			switch tc.want {
			case sent:
				if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 || prompts[0].Text != "change the code" {
					t.Fatalf("prompts %+v, want the turn's, sent", prompts)
				}
				if got.Status != sqlcgen.TurnStatusProcessing || rig.provider.callCount() != 0 {
					t.Fatalf("turn %s, fresh spawns %d; want processing on the live gen", got.Status, rig.provider.callCount())
				}
				// The gen's first ready recorded what it stated, and nothing else.
				if sb.ReadyRuntimeNameGen == nil || *sb.ReadyRuntimeNameGen != 1 || stringOrEmpty(sb.ReadyRuntimeName) != tc.stated {
					t.Fatalf("recorded runtime %v for gen %v, want %q for gen 1", sb.ReadyRuntimeName, sb.ReadyRuntimeNameGen, tc.stated)
				}
			case refused:
				if n := len(sentPayloads(rig.commander)); n != 0 {
					t.Fatalf("%d commands sent to a gen that runs another runtime, want none", n)
				}
				if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid || got.RuntimeName != nil {
					t.Fatalf("turn %s, dispatched %v, runtime %v; want failed before it started, no runtime recorded", got.Status, got.DispatchedAt.Valid, got.RuntimeName)
				}
				if rebuild != 1 {
					t.Fatalf("%d warnings naming the session's runtime and the remedy, want 1", rebuild)
				}
				if rig.provider.callCount() != 0 || sb.Gen != 1 || sandbox.IsDeadSandboxStatus(sandbox.State(sb.Status)) {
					t.Fatalf("fresh spawns %d, sandbox gen %d %s; want the fresh gen kept: a respawn boots the same image", rig.provider.callCount(), sb.Gen, sb.Status)
				}
			case retired:
				if n := len(sentPayloads(rig.commander)); n != 0 {
					t.Fatalf("%d commands sent to a gen that runs another runtime, want none", n)
				}
				if got.Status != sqlcgen.TurnStatusPending {
					t.Fatalf("turn %s, want pending for the fresh gen", got.Status)
				}
				if rig.provider.callCount() != 1 || rig.provider.restoreCallCount() != 0 {
					t.Fatalf("fresh spawns %d, restores %d; want the gen retired and one fresh spawn", rig.provider.callCount(), rig.provider.restoreCallCount())
				}
				if sb.SnapshotID != nil || sb.Gen != 2 {
					t.Fatalf("sandbox: snapshot %v, gen %d; want the snapshot cleared and gen 2", sb.SnapshotID, sb.Gen)
				}
				if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%snap-other-runtime%' AND payload::text LIKE '%runs on `+"`pi`"+`%'`, sessionID); n != 1 {
					t.Fatalf("%d warnings naming the discarded snapshot and the session's runtime, want 1", n)
				}
				spec := spawnedSessionConfigs(rig.provider)[0].SessionConfig
				if spec.AgentRuntime == nil || string(spec.AgentRuntime.Name) != "pi" || spec.AgentRuntime.DefaultModel == nil || *spec.AgentRuntime.DefaultModel != runtimeTestPiModel {
					t.Fatalf("the fresh gen's SESSION_CONFIG agentRuntime = %+v, want pi with %s", spec.AgentRuntime, runtimeTestPiModel)
				}
			case waited:
				if n := len(sentPayloads(rig.commander)); n != 0 {
					t.Fatalf("%d commands sent to a gen that has sent no ready, want none", n)
				}
				if got.Status != sqlcgen.TurnStatusPending || rebuild != 0 || rig.provider.callCount() != 0 || sb.SnapshotID == nil {
					t.Fatalf("turn %s, %d rebuild warnings, %d spawns, snapshot %v; want the turn waiting, nothing retired or refused", got.Status, rebuild, rig.provider.callCount(), sb.SnapshotID)
				}
				var dueSeconds float64
				if err := pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM fires_at - now())::float8 FROM session_timers WHERE session_id = $1 AND name = $2`, sessionID, TimerDispatch).Scan(&dueSeconds); err != nil {
					t.Fatalf("read the dispatch timer: %v", err)
				}
				if dueSeconds < 5 || dueSeconds > 10 {
					t.Fatalf("dispatch timer due in %.1fs, want about ControlPlanePushReadyRecheckInterval (10s)", dueSeconds)
				}
			}
		})
	}
}

// TestRuntimeGate_APiSpawnNeedsTheDefaultModel: a pi session whose
// deployment sets no pi default model is never spawned -- its sandbox
// would refuse to boot without one -- and its pending turn ends through the
// spawn refusal (endTurnsOnSpawnRefusal): never_started, its synthetic end
// and the session's warning naming NARVI_PI_DEFAULT_MODEL. An OpenCode
// session on the same deployment is spawned as before.
func TestRuntimeGate_APiSpawnNeedsTheDefaultModel(t *testing.T) {
	const want = "this session runs on pi, and this deployment sets no NARVI_PI_DEFAULT_MODEL, which a pi sandbox needs to boot"
	for _, tc := range []struct {
		name        string
		runtime     agentruntime.Name
		wantRefused bool
	}{
		{name: "a pi session", runtime: agentruntime.Pi, wantRefused: true},
		{name: "an opencode session", runtime: agentruntime.OpenCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID := createRuntimeSession(ctx, t, pool, tc.runtime, sqlcgen.CreateSessionParams{})
			turns := narvipg.NewTurnStore(pool)
			pending := createPendingTurn(ctx, t, turns, sessionID, "change the code")
			rig := newRuntimeRigWithModel(ctx, t, pool, sessionID, "")
			settle(ctx, t, rig.actor)

			if !tc.wantRefused {
				waitUntil(t, 5*time.Second, func() bool { return rig.provider.callCount() == 1 })
				if spec := spawnedSessionConfigs(rig.provider)[0].SessionConfig; spec.AgentRuntime != nil {
					t.Fatalf("an OpenCode session's SESSION_CONFIG names a runtime: %+v", spec.AgentRuntime)
				}
				return
			}
			if n := rig.provider.callCount(); n != 0 {
				t.Fatalf("%d spawns for a pi session with no default model, want none", n)
			}
			if n := countRows(ctx, t, pool, `SELECT count(*) FROM sandboxes WHERE session_id = $1`, sessionID); n != 0 {
				t.Fatalf("%d sandbox rows, want none: the spawn was refused before it was claimed", n)
			}
			got, err := turns.Get(ctx, pending.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid {
				t.Fatalf("turn %s, dispatched %v; want failed before it started", got.Status, got.DispatchedAt.Valid)
			}
			session, err := narvipg.NewSessionStore(pool).Get(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if session.FailureReason == nil || *session.FailureReason != sqlcgen.SessionFailureReasonNeverStarted {
				t.Fatalf("session failure reason %v, want never_started", session.FailureReason)
			}
			var reason string
			if err := pool.QueryRow(ctx, `SELECT payload->>'reason' FROM events WHERE session_id = $1 AND type = 'execution_complete' AND (payload->>'synthetic')::boolean`, sessionID).Scan(&reason); err != nil {
				t.Fatalf("read the refused turn's terminal event: %v", err)
			}
			if reason != want {
				t.Fatalf("terminal reason %q, want %q", reason, want)
			}
			if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%open turns were ended%' AND payload::text LIKE '%NARVI_PI_DEFAULT_MODEL%'`, sessionID); n != 1 {
				t.Fatalf("%d warnings naming NARVI_PI_DEFAULT_MODEL, want 1", n)
			}
		})
	}
}

// TestRuntimeGate_TheFirstReadyOfAGenRecordsItsRuntime: a later ready of
// the same gen -- a reconnect, or anything holding the gen's bearer --
// changes nothing the first recorded, in either direction; a ready of the
// next gen records that gen's own statement.
func TestRuntimeGate_TheFirstReadyOfAGenRecordsItsRuntime(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createRuntimeSession(ctx, t, pool, agentruntime.Pi, sqlcgen.CreateSessionParams{})
	seedReadySandbox(ctx, t, pool, sessionID)
	rig := newRuntimeRig(ctx, t, pool, sessionID)
	read := func() (string, int32) {
		t.Helper()
		sb, err := narvipg.NewSandboxStore(pool).Get(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		gen := int32(-1)
		if sb.ReadyRuntimeNameGen != nil {
			gen = *sb.ReadyRuntimeNameGen
		}
		return stringOrEmpty(sb.ReadyRuntimeName), gen
	}

	deliver(ctx, t, rig.actor, runtimeReady(1, ""))
	deliver(ctx, t, rig.actor, runtimeReady(1, "pi"))
	if name, gen := read(); name != "" || gen != 1 {
		t.Fatalf("after a gen's first ready stated none and its second pi: %q for gen %d, want none for gen 1", name, gen)
	}
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = 2, status = 'ready' WHERE session_id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	deliver(ctx, t, rig.actor, runtimeReady(2, "pi"))
	deliver(ctx, t, rig.actor, runtimeReady(2, "opencode"))
	if name, gen := read(); name != "pi" || gen != 2 {
		t.Fatalf("after gen 2's first ready stated pi and its second opencode: %q for gen %d, want pi for gen 2", name, gen)
	}
	// A ready outside the pattern reads as stating none.
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = 3, status = 'ready' WHERE session_id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	deliver(ctx, t, rig.actor, runtimeReady(3, "Pi Runtime"))
	if name, gen := read(); name != "" || gen != 3 {
		t.Fatalf("after gen 3 stated a name outside the pattern: %q for gen %d, want none for gen 3", name, gen)
	}
}

// TestRuntimeGate_AReSentTurnIsGatedOnItsNewGen: a processing turn of a
// pi session whose gen changed is re-sent to the new gen only through the
// same gate. A fresh new gen whose agent states none fails the turn
// forward, naming the remedy, nothing sent to it; and the failing write
// keeps the runtime the turn's first dispatch recorded.
func TestRuntimeGate_AReSentTurnIsGatedOnItsNewGen(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createRuntimeSession(ctx, t, pool, agentruntime.Pi, sqlcgen.CreateSessionParams{})
	seedReadySandbox(ctx, t, pool, sessionID)
	turns := narvipg.NewTurnStore(pool)
	processing := createPendingTurn(ctx, t, turns, sessionID, "change the code")
	gen1, firstMessage, pi, version := int32(1), "msg-gen-1", "pi", "1.8.0"
	if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID: processing.ID, Status: sqlcgen.TurnStatusProcessing,
		DispatchedAt:         pgtype.Timestamptz{Time: time.Now(), Valid: true},
		DispatchedSandboxGen: &gen1, DispatchedMessageID: &firstMessage,
		RuntimeName: &pi, RuntimeVersion: &version,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = 2 WHERE session_id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	rig := newRuntimeRig(ctx, t, pool, sessionID)

	deliver(ctx, t, rig.actor, runtimeReady(2, ""))

	if n := len(sentPayloads(rig.commander)); n != 0 {
		t.Fatalf("commands %v re-sent to a gen that runs another runtime, want none", sentCommandTypes(t, rig.commander))
	}
	waitForTurnStatus(ctx, t, turns, processing.ID, sqlcgen.TurnStatusFailed)
	if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%runs on `+"`pi`"+`%' AND payload::text LIKE '%Rebuild the sandbox image%'`, sessionID); n != 1 {
		t.Fatalf("%d warnings naming the session's runtime and the remedy, want 1", n)
	}
	if rig.provider.callCount() != 0 {
		t.Fatalf("fresh spawns %d, want none: a respawn boots the same image", rig.provider.callCount())
	}
	got, err := turns.Get(ctx, processing.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stringOrEmpty(got.RuntimeName) != "pi" || stringOrEmpty(got.RuntimeVersion) != "1.8.0" {
		t.Fatalf("turn runtime %v %v after its end, want pi 1.8.0, kept", got.RuntimeName, got.RuntimeVersion)
	}
}

// TestCapabilityGate_RefusesWhatTheRuntimeDoesNotDeclare: a pending turn
// needing a capability its session's runtime does not declare is refused
// before anything is spawned or sent for it -- failed, never_started, its
// synthetic end and the session's warning naming the runtime and the
// capability, a review attempt's check closed not assessed with
// runtime_capability -- whatever else the turn is, a plan-mode turn
// included. A turn whose runtime declares what it needs is dispatched: of a
// review session's turns on pi, the release composition pass alone, told by
// what the control plane recorded of the turn beside its prompt, so no turn
// a person wrote passes for it.
func TestCapabilityGate_RefusesWhatTheRuntimeDoesNotDeclare(t *testing.T) {
	sentinel := provenance.SentinelAutoFix
	composition := compositionPrompt()
	for i, tc := range []struct {
		name     string
		runtime  agentruntime.Name
		kind     string // "web", "review" or "sentinel"
		planMode bool
		// notAttempt makes a review session's turn one that is no review
		// attempt (IsReviewAttempt false), its head recorded all the same.
		notAttempt bool
		// prompt is the turn's text, "do the work" when empty.
		prompt string
		// noHead leaves a review session's turn with no head recorded: one
		// a person sent from the session's page.
		noHead bool
		// trigger is the request trigger a lane recorded, none when empty.
		trigger string
		// reminder makes the turn a follow-up on a turn that ended.
		reminder bool
		// missing is the capability the refusal names; "" when the turn
		// is dispatched.
		missing agentruntime.Capability
	}{
		{name: "pi: a review session", runtime: agentruntime.Pi, kind: "review", missing: agentruntime.ReviewSubAgents},
		{name: "pi: a review session's plan-mode turn", runtime: agentruntime.Pi, kind: "review", planMode: true, missing: agentruntime.ReviewSubAgents},
		// A turn of a review session that is no review attempt, a person's
		// follow-up, needs what the session's review needs all the same.
		{name: "pi: a review session's turn that is no attempt", runtime: agentruntime.Pi, kind: "review", notAttempt: true, missing: agentruntime.ReviewSubAgents},
		// The release composition pass needs none of it.
		{name: "pi: the release composition pass", runtime: agentruntime.Pi, kind: "review", notAttempt: true, prompt: composition},
		{name: "opencode: the release composition pass", runtime: agentruntime.OpenCode, kind: "review", notAttempt: true, prompt: composition},
		{name: "pi: a mention that copies the composition prompt", runtime: agentruntime.Pi, kind: "review", notAttempt: true, prompt: review.RenderTurnPrompt(composition, review.PreFetchedContext{Diff: "diff --git a/x b/x"}), missing: agentruntime.ReviewSubAgents},
		{name: "pi: a person's turn that copies the composition prompt", runtime: agentruntime.Pi, kind: "review", notAttempt: true, noHead: true, prompt: composition, missing: agentruntime.ReviewSubAgents},
		{name: "pi: a triggered turn that copies the composition prompt", runtime: agentruntime.Pi, kind: "review", notAttempt: true, trigger: "mention", prompt: composition, missing: agentruntime.ReviewSubAgents},
		{name: "pi: a reminder that copies the composition prompt", runtime: agentruntime.Pi, kind: "review", notAttempt: true, reminder: true, prompt: composition, missing: agentruntime.ReviewSubAgents},
		{name: "pi: a review attempt that copies the composition prompt", runtime: agentruntime.Pi, kind: "review", prompt: composition, missing: agentruntime.ReviewSubAgents},
		// pi declares sentinel_fix_restriction (Narvi's extension's path
		// check), so a sentinel fix's turns are dispatched on it.
		{name: "pi: a sentinel fix", runtime: agentruntime.Pi, kind: "sentinel"},
		{name: "pi: a sentinel fix's plan-mode turn", runtime: agentruntime.Pi, kind: "sentinel", planMode: true},
		{name: "pi: a plan-mode turn", runtime: agentruntime.Pi, kind: "web", planMode: true},
		{name: "opencode: a review session", runtime: agentruntime.OpenCode, kind: "review"},
		{name: "opencode: a sentinel fix's plan-mode turn", runtime: agentruntime.OpenCode, kind: "sentinel", planMode: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			params := sqlcgen.CreateSessionParams{}
			switch tc.kind {
			case "review":
				params.SpawnSource = sqlcgen.SessionSpawnSourceGithub
			case "sentinel":
				params.ProvenanceTag = &sentinel
			}
			sessionID := createRuntimeSession(ctx, t, pool, tc.runtime, params)
			if tc.kind == "review" {
				claimPullRequest(ctx, t, pool, "acme/widgets", int32(300+i), sessionID)
			}
			seedReadySandbox(ctx, t, pool, sessionID)
			stateGenRuntime(ctx, t, pool, sessionID, string(tc.runtime))
			turns := narvipg.NewTurnStore(pool)
			turnParams := sqlcgen.CreateTurnParams{
				SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("do the work"),
				PlanMode: tc.planMode, IsReviewAttempt: tc.kind == "review" && !tc.notAttempt,
			}
			if tc.prompt != "" {
				turnParams.Prompt = &tc.prompt
			}
			if tc.trigger != "" {
				turnParams.RequestTrigger = &tc.trigger
			}
			if tc.reminder {
				reminded, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusCompleted, Prompt: strPtr("the reminded turn")})
				if err != nil {
					t.Fatalf("create the reminded turn: %v", err)
				}
				turnParams.ReminderOf = reminded.ID
			}
			if tc.kind == "review" && !tc.noHead {
				// A review attempt's check is keyed on the head it records.
				turnParams.ReviewHeadSha = strPtr("c0ffee")
			}
			created, err := turns.Create(ctx, turnParams)
			if err != nil {
				t.Fatalf("create pending turn: %v", err)
			}
			rig := newRuntimeRig(ctx, t, pool, sessionID)
			settle(ctx, t, rig.actor)

			got, err := turns.Get(ctx, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.missing == "" {
				if got.Status != sqlcgen.TurnStatusProcessing {
					t.Fatalf("turn %s, want processing: its runtime declares what it needs", got.Status)
				}
				if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 {
					t.Fatalf("prompts sent %d, want 1", len(prompts))
				}
				return
			}
			if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid || got.RuntimeName != nil {
				t.Fatalf("turn %s, dispatched %v, runtime %v; want failed before it started", got.Status, got.DispatchedAt.Valid, got.RuntimeName)
			}
			if n := len(sentPayloads(rig.commander)); n != 0 || rig.provider.callCount() != 0 {
				t.Fatalf("%d commands sent, %d spawns; want nothing run for a refused turn", n, rig.provider.callCount())
			}
			session, err := narvipg.NewSessionStore(pool).Get(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if session.FailureReason == nil || *session.FailureReason != sqlcgen.SessionFailureReasonNeverStarted {
				t.Fatalf("session failure reason %v, want never_started", session.FailureReason)
			}
			want := "this session's runtime `pi` does not declare `" + string(tc.missing) + "`"
			var reason string
			if err := pool.QueryRow(ctx, `SELECT payload->>'reason' FROM events WHERE session_id = $1 AND type = 'execution_complete' AND (payload->>'synthetic')::boolean`, sessionID).Scan(&reason); err != nil {
				t.Fatalf("read the refused turn's terminal event: %v", err)
			}
			if reason != want {
				t.Fatalf("terminal reason %q, want %q", reason, want)
			}
			var warning string
			if err := pool.QueryRow(ctx, `SELECT payload->>'message' FROM events WHERE session_id = $1 AND type = 'warning'`, sessionID).Scan(&warning); err != nil {
				t.Fatalf("read the refusal's warning: %v", err)
			}
			if !strings.Contains(warning, want) {
				t.Fatalf("warning %q, want it to name %q", warning, want)
			}
			if tc.kind != "review" {
				if n := countOutboxRowsForSession(ctx, t, pool, sessionID); n != 0 {
					t.Fatalf("outbox rows %d, want none: not a review attempt", n)
				}
				return
			}
			if tc.notAttempt {
				// No attempt, so no check of its own to close.
				return
			}
			var payload []byte
			if err := pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2`, sessionID, string(ports.NotificationKindGitHubReviewCheck)).Scan(&payload); err != nil {
				t.Fatalf("read the review check emission: %v", err)
			}
			var check ports.ReviewCheckPayload
			if err := json.Unmarshal(payload, &check); err != nil {
				t.Fatal(err)
			}
			if check.Phase != string(reviewcheck.PhaseTerminalNotAssessed) || check.NotAssessedReason != string(reviewcheck.NotAssessedRuntimeCapability) {
				t.Fatalf("review check phase %q reason %q, want %q %q", check.Phase, check.NotAssessedReason, reviewcheck.PhaseTerminalNotAssessed, reviewcheck.NotAssessedRuntimeCapability)
			}
		})
	}
}

// compositionPrompt is the prompt internal/app/releasereview stores on a
// release's composition turn.
func compositionPrompt() string {
	return review.RenderCompositionReviewPrompt("Review this release's composition.", review.PreFetchedContext{Diff: "diff --git a/x b/x"})
}

// TestCapabilityGate_TheCompositionPassRunsBesideARefusedReview: a release
// pull request's review session on pi holds its review attempt and its
// composition pass together. Each turn is judged on its own: the attempt is
// refused, and the pass, next in the same round, is dispatched on pi.
func TestCapabilityGate_TheCompositionPassRunsBesideARefusedReview(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createRuntimeSession(ctx, t, pool, agentruntime.Pi, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	claimPullRequest(ctx, t, pool, "acme/widgets", 390, sessionID)
	seedReadySandbox(ctx, t, pool, sessionID)
	stateGenRuntime(ctx, t, pool, sessionID, string(agentruntime.Pi))
	turns := narvipg.NewTurnStore(pool)
	attempt, err := turns.Create(ctx, sqlcgen.CreateTurnParams{
		SessionID: sessionID, Status: sqlcgen.TurnStatusPending, ReviewHeadSha: strPtr("c0ffee"), IsReviewAttempt: true,
		Prompt: strPtr(review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{})),
	})
	if err != nil {
		t.Fatalf("create the review attempt: %v", err)
	}
	pass, err := turns.Create(ctx, sqlcgen.CreateTurnParams{
		SessionID: sessionID, Status: sqlcgen.TurnStatusPending, ReviewHeadSha: strPtr("c0ffee"),
		Prompt: strPtr(compositionPrompt()),
	})
	if err != nil {
		t.Fatalf("create the composition pass: %v", err)
	}
	rig := newRuntimeRig(ctx, t, pool, sessionID)
	settle(ctx, t, rig.actor)

	refused, err := turns.Get(ctx, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if refused.Status != sqlcgen.TurnStatusFailed || refused.DispatchedAt.Valid {
		t.Errorf("the review attempt is %s, dispatched %v; want failed before it started", refused.Status, refused.DispatchedAt.Valid)
	}
	ran, err := turns.Get(ctx, pass.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ran.Status != sqlcgen.TurnStatusProcessing || stringOrEmpty(ran.RuntimeName) != string(agentruntime.Pi) {
		t.Fatalf("the composition pass is %s on runtime %v, want processing on pi", ran.Status, ran.RuntimeName)
	}
	prompts := sentPromptsOf(t, rig.commander)
	if len(prompts) != 1 || !review.PromptIsCompositionReview(prompts[0].Text) {
		t.Fatalf("%d prompts sent, want the composition pass's alone", len(prompts))
	}
}

// TestRecordTurnRuntime_AtDispatch: the write that dispatches a turn
// records its session's runtime and the version this control plane's
// binary pins for it -- never the version the sandbox row reports -- and
// the write that moves it to processing right after keeps them.
func TestRecordTurnRuntime_AtDispatch(t *testing.T) {
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		runtime     agentruntime.Name
		wantName    string
		wantVersion string
	}{
		{name: "opencode", runtime: agentruntime.OpenCode, wantName: "opencode", wantVersion: runtimeTestOpenCodeVersion},
		{name: "pi", runtime: agentruntime.Pi, wantName: "pi", wantVersion: pin.PiVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID := createRuntimeSession(ctx, t, pool, tc.runtime, sqlcgen.CreateSessionParams{})
			seedReadySandbox(ctx, t, pool, sessionID)
			stateGenRuntime(ctx, t, pool, sessionID, tc.wantName)
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET snapshot_runtime_version = $2, snapshot_runtime_name = 'sandbox-says' WHERE session_id = $1`, sessionID, runtimeTestSandboxVersion); err != nil {
				t.Fatal(err)
			}
			turns := narvipg.NewTurnStore(pool)
			pending := createPendingTurn(ctx, t, turns, sessionID, "change the code")
			rig := newRuntimeRig(ctx, t, pool, sessionID)
			settle(ctx, t, rig.actor)

			got, err := turns.Get(ctx, pending.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != sqlcgen.TurnStatusProcessing || !got.DispatchedAt.Valid {
				t.Fatalf("turn %s, dispatched %v; want processing", got.Status, got.DispatchedAt.Valid)
			}
			if stringOrEmpty(got.RuntimeName) != tc.wantName || stringOrEmpty(got.RuntimeVersion) != tc.wantVersion {
				t.Fatalf("turn runtime %q %q, want %q %q (never the sandbox's %s)", stringOrEmpty(got.RuntimeName), stringOrEmpty(got.RuntimeVersion), tc.wantName, tc.wantVersion, runtimeTestSandboxVersion)
			}
		})
	}
}
