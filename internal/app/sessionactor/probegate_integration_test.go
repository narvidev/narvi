//go:build integration

package sessionactor

// This file proves, on real Postgres, the session actor's half of the
// probe of a model added in Settings (probegate.go, technical plan §45.3):
// a probe session's turn on its probed model, at a declared effort, is
// admitted while its probe runs and its prompt declares the model to pi;
// every other turn the catalogue does not list is refused, the probed
// model as a model added in Settings that is not active; and
// the probe turn goes only to a gen whose ready advertised the models file.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// probedModelName is the model the probe sessions here probe.
const probedModelName = "anthropic/claude-next-1"

// probeSession creates a pi session with a sandbox ready at gen 1 whose
// agent states pi, marked as the session of a probe of claude-next-1
// (declared low, medium and high, medium the default) in status, its
// model retired when retired; modelsFile records that the gen's ready
// advertised the models file. It returns the session and the probe.
func probeSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, status string, retired, modelsFile bool) (pgtype.UUID, pgtype.UUID) {
	t.Helper()
	var userID, modelID, probeID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ($1, 'Admin', 'admin') RETURNING id`,
		"probe-"+uuid.NewString()+"@example.com").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO added_models (runtime, provider, model_id, name, declared_efforts, default_effort, context_window,
		price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by, retired_at)
		VALUES ('pi', 'anthropic', 'claude-next-1', 'Claude Next', ARRAY['low','medium','high'], 'medium', 200000, 2.5, 10, 0.25, 3,
		'https://github.com/acme/widgets', $1, $1, CASE WHEN $2 THEN now() END) RETURNING id`, userID, retired).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO added_model_probes (added_model_id, revision, queued_for_version, trigger, status, started_at)
		VALUES ($1, 1, 'pin', 'added', $2, now()) RETURNING id`, modelID, status).Scan(&probeID); err != nil {
		t.Fatal(err)
	}
	sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
	if _, err := pool.Exec(ctx, `UPDATE sessions SET added_model_probe_id = $2 WHERE id = $1`, sessionID, probeID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE added_model_probes SET session_id = $2 WHERE id = $1`, probeID, sessionID); err != nil {
		t.Fatal(err)
	}
	if modelsFile {
		if _, err := pool.Exec(ctx, `UPDATE sandboxes SET models_file_gen = gen WHERE session_id = $1`, sessionID); err != nil {
			t.Fatal(err)
		}
	}
	return sessionID, probeID
}

// probeGateTurn creates a pending turn of sessionID on model at effort
// ("" for none).
func probeGateTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, model, effort string) sqlcgen.Turn {
	t.Helper()
	params := sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("probe"), ModelID: &model}
	if effort != "" {
		params.Effort = &effort
	}
	created, err := narvipg.NewTurnStore(pool).Create(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

// terminalReason is the reason of turnID's synthetic end.
func terminalReason(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID, turnID pgtype.UUID) string {
	t.Helper()
	var reason string
	if err := pool.QueryRow(ctx, `SELECT payload->>'reason' FROM events WHERE session_id = $1 AND type = 'execution_complete' AND payload->>'turn_id' = $2`,
		sessionID, turnID.String()).Scan(&reason); err != nil {
		t.Fatalf("read the turn's end: %v", err)
	}
	return reason
}

// TestDispatch_ProbeTurnOnItsModelAdmitted: a probe session's turn on its
// probed model, at a declared effort, while its probe runs, is dispatched
// although the catalogue does not list the model, and its prompt declares
// the model to pi -- every declared effort, its default, context window
// and prices -- naming the model and its effort.
func TestDispatch_ProbeTurnOnItsModelAdmitted(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID, _ := probeSession(ctx, t, pool, "running", false, true)
	target := probeGateTurn(ctx, t, pool, sessionID, probedModelName, "medium")
	rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
	settle(ctx, t, rig.actor)

	got, err := narvipg.NewTurnStore(pool).Get(ctx, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != sqlcgen.TurnStatusProcessing {
		t.Fatalf("probe turn %s, want dispatched", got.Status)
	}
	waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
	prompts := sentPromptsOf(t, rig.commander)
	if len(prompts) != 1 {
		t.Fatalf("%d prompts, want the probe turn's", len(prompts))
	}
	p := prompts[0]
	if p.Model == nil || *p.Model != probedModelName || p.Effort == nil || *p.Effort != "medium" || len(p.Models) != 1 {
		t.Fatalf("prompt model %v effort %v models %d, want the probed model at medium, declared", p.Model, p.Effort, len(p.Models))
	}
	e := p.Models[0]
	efforts := make([]string, 0, len(e.Efforts))
	for _, x := range e.Efforts {
		efforts = append(efforts, string(x))
	}
	if e.Provider != "anthropic" || e.Id != "claude-next-1" || e.Name != "Claude Next" || e.DefaultLevel != "medium" || e.ContextWindow != 200000 ||
		!slices.Equal(efforts, []string{"low", "medium", "high"}) ||
		e.Cost != (sandboxws.ModelsFileEntryCost{Input: 2.5, Output: 10, CacheRead: 0.25, CacheWrite: 3}) {
		t.Fatalf("entry %+v, want claude-next-1 at every declared effort and its prices", e)
	}
}

// TestDispatch_ProbeSessionOtherModelRefused: in a probe session, a turn
// the catalogue does not list is admitted only on the probed model, at a
// declared effort named explicitly, while the probe runs on a model not
// retired; every other one is refused before anything runs: a model never
// added not_in_catalogue, the probed model as a model added in Settings
// that is not active at this binary's pin, naming why (the probes here
// were queued at another pin). A turn on a listed model is dispatched as
// in any session, with no models declared.
func TestDispatch_ProbeSessionOtherModelRefused(t *testing.T) {
	const unlisted = "this session's runtime `pi` cannot run the model `%s`: its catalogue does not list it"
	inactive := func(why string) string {
		return "this session's runtime `pi` cannot run the model `" + probedModelName + "`: it was added in Settings and is not active: " + why
	}
	for _, tc := range []struct {
		name, status, model, effort string
		retired                     bool
		refused                     string
	}{
		{name: "another model", status: "running", model: "anthropic/claude-other-9", effort: "medium", refused: fmt.Sprintf(unlisted, "anthropic/claude-other-9")},
		{name: "an effort not declared", status: "running", model: probedModelName, effort: "xhigh", refused: inactive("probe_pending")},
		{name: "no effort", status: "running", model: probedModelName, refused: inactive("probe_pending")},
		{name: "its probe passed", status: "passed", model: probedModelName, effort: "medium", refused: inactive("runtime_changed")},
		{name: "its probe was superseded", status: "superseded", model: probedModelName, effort: "medium", refused: inactive("probe_pending")},
		{name: "its model retired", status: "running", retired: true, model: probedModelName, effort: "medium", refused: inactive("retired")},
		{name: "a listed model", status: "running", model: runtimeTestPiModel, effort: "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID, _ := probeSession(ctx, t, pool, tc.status, tc.retired, true)
			target := probeGateTurn(ctx, t, pool, sessionID, tc.model, tc.effort)
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			settle(ctx, t, rig.actor)

			got, err := narvipg.NewTurnStore(pool).Get(ctx, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.refused == "" {
				if got.Status != sqlcgen.TurnStatusProcessing {
					t.Fatalf("turn %s, want dispatched", got.Status)
				}
				waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
				if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 || prompts[0].Models != nil {
					t.Fatalf("prompts %+v, want one declaring no model", prompts)
				}
				return
			}
			if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid {
				t.Fatalf("turn %s dispatched %v, want refused before it started", got.Status, got.DispatchedAt.Valid)
			}
			if reason := terminalReason(ctx, t, pool, sessionID, target.ID); reason != tc.refused {
				t.Fatalf("reason %q, want %q", reason, tc.refused)
			}
			if n := len(sentPayloads(rig.commander)); n != 0 {
				t.Fatalf("%d commands sent, want none", n)
			}
		})
	}
}

// probeReady is a ready of gen from a current pi agent, advertising the
// models file when modelsFile.
func probeReady(gen int, modelsFile bool) SandboxEvent {
	id := "ready-" + uuid.NewString()
	agentVersion, imageDigest := "dev", "unknown"
	return SandboxEvent{Type: "ready", Gen: gen, MessageID: id, AgentVersion: &agentVersion, ImageDigest: &imageDigest,
		Raw: json.RawMessage(fmt.Sprintf(`{"type":"ready","messageId":%q,"sessionId":"s","gen":%d,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","runtimeName":"pi","capabilities":{"reviewCheckout":true,"skipRepoHooks":true,"controlPlanePush":true,"modelsFile":%t}}`, id, gen, modelsFile))}
}

// modelsFileGen is sessionID's sandboxes.models_file_gen.
func modelsFileGen(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) *int32 {
	t.Helper()
	var gen *int32
	if err := pool.QueryRow(ctx, `SELECT models_file_gen FROM sandboxes WHERE session_id = $1`, sessionID).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	return gen
}

// TestDispatch_ProbeTurnNeedsAGenThatDeclaresModels: a probe turn is
// refused before it starts on a gen whose ready did not advertise the
// models file, naming why and the remedy; the gen's latest ready decides
// (one that advertises it records the gen, one that does not clears it);
// once one does, the next probe turn is dispatched with its entry.
func TestDispatch_ProbeTurnNeedsAGenThatDeclaresModels(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID, _ := probeSession(ctx, t, pool, "running", false, false)
	first := probeGateTurn(ctx, t, pool, sessionID, probedModelName, "medium")
	rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
	settle(ctx, t, rig.actor)

	got, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid {
		t.Fatalf("probe turn on an old agent: %s dispatched %v, want refused before it started", got.Status, got.DispatchedAt.Valid)
	}
	if reason := terminalReason(ctx, t, pool, sessionID, first.ID); !strings.Contains(reason, "does not declare models added in Settings") {
		t.Fatalf("reason %q, want it to name the models file", reason)
	}
	if n := len(sentPayloads(rig.commander)); n != 0 {
		t.Fatalf("%d commands sent, want none", n)
	}

	sendSandboxEvent(ctx, t, rig.actor, probeReady(1, true))
	if gen := modelsFileGen(ctx, t, pool, sessionID); gen == nil || *gen != 1 {
		t.Fatalf("models_file_gen %v after a ready advertising it, want 1", gen)
	}
	sendSandboxEvent(ctx, t, rig.actor, probeReady(1, false))
	if gen := modelsFileGen(ctx, t, pool, sessionID); gen != nil {
		t.Fatalf("models_file_gen %v after a later ready not advertising it, want cleared", *gen)
	}
	// The next ready, advertising it again, evaluates the dispatch of the
	// turn queued meanwhile.
	second := probeGateTurn(ctx, t, pool, sessionID, probedModelName, "high")
	sendSandboxEvent(ctx, t, rig.actor, probeReady(1, true))
	settle(ctx, t, rig.actor)
	waitUntil(t, 5*time.Second, func() bool { return len(sentPromptsOf(t, rig.commander)) >= 1 })
	prompts := sentPromptsOf(t, rig.commander)
	if got, _ := narvipg.NewTurnStore(pool).Get(ctx, second.ID); got.Status != sqlcgen.TurnStatusProcessing || len(prompts) != 1 || len(prompts[0].Models) != 1 {
		t.Fatalf("second probe turn %s, %d prompts; want dispatched declaring the model", got.Status, len(prompts))
	}
}

// TestDispatch_ProbeSessionAfterItsProbePassedServesTheKeptEfforts: once
// a probe passed at this binary's pin, keeping medium alone of low,
// medium and high, a turn posted in its probe session on the probed model
// is no probe turn: it is served as any turn on an active model is,
// declaring the efforts the probe kept, never every declared one, with an
// explicit effort -- the turn's, or the default when it names none. A turn
// naming an effort the probe removed is refused at the gate, naming the
// effort and the one level the model serves (the dispatch gate's effort
// arm, technical plan §29.8), where it was dispatched before for the
// sandbox to refuse.
func TestDispatch_ProbeSessionAfterItsProbePassedServesTheKeptEfforts(t *testing.T) {
	for _, tc := range []struct {
		name, effort, wantEffort string
		// wantRefused is the gate's refusal; "" dispatches.
		wantRefused string
	}{
		{name: "an effort the probe kept, named", effort: "medium", wantEffort: "medium"},
		{name: "an effort the probe removed, named", effort: "high",
			wantRefused: "this session's runtime `pi` cannot run the model `" + probedModelName + "`: it does not serve the effort `high` (it serves medium)"},
		{name: "no effort named: the default, sent", wantEffort: "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID, probeID := probeSession(ctx, t, pool, "passed", false, true)
			if _, err := pool.Exec(ctx, `UPDATE added_model_probes SET runtime_name = 'pi', runtime_version = $2, queued_for_version = $2,
				kept_efforts = ARRAY['medium'], finished_at = now() WHERE id = $1`, probeID, thisPin(t)); err != nil {
				t.Fatal(err)
			}
			target := probeGateTurn(ctx, t, pool, sessionID, probedModelName, tc.effort)
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			settle(ctx, t, rig.actor)

			got, err := narvipg.NewTurnStore(pool).Get(ctx, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantRefused != "" {
				if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid {
					t.Fatalf("turn %s, dispatched %v; want refused before it started", got.Status, got.DispatchedAt.Valid)
				}
				if reason := terminalReason(ctx, t, pool, sessionID, target.ID); reason != tc.wantRefused {
					t.Fatalf("refusal %q, want %q", reason, tc.wantRefused)
				}
				if n := len(sentPayloads(rig.commander)); n != 0 {
					t.Fatalf("%d commands sent, want none for a refused turn", n)
				}
				return
			}
			if got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %s, want dispatched: its model is active", got.Status)
			}
			waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
			prompts := sentPromptsOf(t, rig.commander)
			if len(prompts) != 1 {
				t.Fatalf("%d prompts, want the turn's", len(prompts))
			}
			p := prompts[0]
			if p.Effort == nil || *p.Effort != tc.wantEffort || len(p.Models) != 1 || !slices.Equal(entryEfforts(p.Models[0]), []string{"medium"}) {
				t.Fatalf("prompt effort %v models %+v, want %s declaring the probed model at medium alone", p.Effort, p.Models, tc.wantEffort)
			}
		})
	}
}
