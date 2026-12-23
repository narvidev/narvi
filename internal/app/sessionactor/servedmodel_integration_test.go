//go:build integration

package sessionactor

// This file proves, on real Postgres, that the dispatch serves a model an
// administrator added in Settings while it is active at this binary's pin
// and refuses it otherwise (technical plan §45.3, modelgate.go and
// probegate.go): the refusal names why, through the model check's
// inactive arm; an active model's prompt declares its entry alone, at the
// efforts its probe kept, with an explicit effort; a row whose id the
// generated catalogue lists is never declared; a gen whose agent does not
// declare models refuses the turn; and a turn on a generated model reads
// no added row at all.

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
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/piruntime"
)

// servedModelName is the model added in Settings the tests here name:
// declared low, medium, high and xhigh, medium its default.
const servedModelName = "anthropic/claude-next-1"

// thisPin is the pi version this binary pins: the pin a model added in
// Settings is active at.
func thisPin(t *testing.T) string {
	t.Helper()
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	return pin.PiVersion
}

// addedModelOpts shapes addAddedModel's row.
type addedModelOpts struct {
	provider, id string
	retired      bool
	// priceInput is the input price, 2.5 when 0: 2500 is outside
	// anthropic's band, so the row awaits a second administrator.
	priceInput float64
}

// addAddedModel inserts a model added in Settings (servedModelName unless
// opts names another) and returns its id.
func addAddedModel(ctx context.Context, t *testing.T, pool *pgxpool.Pool, opts addedModelOpts) pgtype.UUID {
	t.Helper()
	if opts.provider == "" {
		opts.provider, opts.id = "anthropic", "claude-next-1"
	}
	if opts.priceInput == 0 {
		opts.priceInput = 2.5
	}
	var userID, modelID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ($1, 'Admin', 'admin') RETURNING id`,
		"served-"+uuid.NewString()+"@example.com").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO added_models (runtime, provider, model_id, name, declared_efforts, default_effort, context_window,
		price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by, retired_at)
		VALUES ('pi', $1, $2, 'Claude Next', ARRAY['low','medium','high','xhigh'], 'medium', 200000, $3, 10, 0.25, 3,
		'https://github.com/acme/widgets', $4, $4, CASE WHEN $5 THEN now() END) RETURNING id`,
		opts.provider, opts.id, opts.priceInput, userID, opts.retired).Scan(&modelID); err != nil {
		t.Fatal(err)
	}
	return modelID
}

// addProbe records a probe of modelID's revision 1 that ended in status at
// pin, keeping kept when it passed.
func addProbe(ctx context.Context, t *testing.T, pool *pgxpool.Pool, modelID pgtype.UUID, pin, status string, kept ...string) {
	t.Helper()
	var keptArg any
	if status == "passed" {
		keptArg = kept
	}
	if _, err := pool.Exec(ctx, `INSERT INTO added_model_probes (added_model_id, revision, runtime_name, runtime_version, queued_for_version, trigger,
		status, reason, kept_efforts, started_at, finished_at)
		VALUES ($1, 1, 'pi', $2, $2, 'added', $3, CASE WHEN $3 = 'failed' THEN 'refused' END, $4, now(), now())`,
		modelID, pin, status, keptArg); err != nil {
		t.Fatal(err)
	}
}

// editAddedModel moves modelID to revision 2 with another input price,
// as an administrator's edit does: a probe of revision 1 proves nothing of
// it.
func editAddedModel(ctx context.Context, t *testing.T, pool *pgxpool.Pool, modelID pgtype.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE added_models SET revision = 2, price_input = 3 WHERE id = $1`, modelID); err != nil {
		t.Fatal(err)
	}
}

// declareModelsFile records that sessionID's live gen advertised the
// models file in its latest ready.
func declareModelsFile(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET models_file_gen = gen WHERE session_id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
}

// servedTurn creates a pending turn of sessionID on model at effort (""
// for none), a review attempt when attempt.
func servedTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, model, effort string, attempt bool) sqlcgen.Turn {
	t.Helper()
	params := sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("do the work"),
		ModelID: &model, ReviewHeadSha: strPtr("c0ffee"), IsReviewAttempt: attempt}
	if effort != "" {
		params.Effort = &effort
	}
	created, err := narvipg.NewTurnStore(pool).Create(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

// requireRefused fails unless turnID failed before it started with reason,
// a warning naming it, and nothing sent.
func requireRefused(ctx context.Context, t *testing.T, pool *pgxpool.Pool, rig *holdRig, sessionID, turnID pgtype.UUID, reason string) {
	t.Helper()
	got, err := narvipg.NewTurnStore(pool).Get(ctx, turnID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid {
		t.Fatalf("turn %s dispatched %v, want refused before it started", got.Status, got.DispatchedAt.Valid)
	}
	if r := terminalReason(ctx, t, pool, sessionID, turnID); r != reason {
		t.Fatalf("reason %q, want %q", r, reason)
	}
	var warning string
	if err := pool.QueryRow(ctx, `SELECT payload->>'message' FROM events WHERE session_id = $1 AND type = 'warning' ORDER BY id DESC LIMIT 1`, sessionID).Scan(&warning); err != nil {
		t.Fatalf("read the refusal's warning: %v", err)
	}
	if !strings.Contains(warning, reason) || !strings.Contains(warning, "never run on another model") {
		t.Fatalf("warning %q, want it to name %q", warning, reason)
	}
	if n := len(sentPayloads(rig.commander)); n != 0 {
		t.Fatalf("%d commands sent, want none", n)
	}
}

// inactiveReason is the refusal of servedModelName on pi for why.
func inactiveReason(why string) string {
	return "this session's runtime `pi` cannot run the model `" + servedModelName + "`: it was added in Settings and is not active: " + why
}

// TestDispatch_InactiveAddedModelRefusedNamingWhy: a turn on a model added
// in Settings that is not active at this pin fails never_started before
// anything runs, its end and the session's warning naming the model, the
// runtime and why -- through the model check's inactive arm, not as a
// model the catalogue does not list -- and a review attempt's check closes
// not assessed with runtime_model; a model that was never added is still
// not in the catalogue.
func TestDispatch_InactiveAddedModelRefusedNamingWhy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		model  string
		setup  func(ctx context.Context, t *testing.T, pool *pgxpool.Pool)
		reason string
	}{
		{name: "no probe yet", kind: "web", model: servedModelName, setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			addAddedModel(ctx, t, pool, addedModelOpts{})
		}, reason: inactiveReason("probe_pending")},
		{name: "its probe failed", kind: "web", model: servedModelName, setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{}), thisPin(t), "failed")
		}, reason: inactiveReason("probe_failed")},
		{name: "its default removed", kind: "web", model: servedModelName, setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{}), thisPin(t), "passed", "low", "high")
		}, reason: inactiveReason("default_removed")},
		{name: "awaiting a second administrator", kind: "web", model: servedModelName, setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{priceInput: 2500}), thisPin(t), "passed", "medium")
		}, reason: inactiveReason("awaiting_confirmation")},
		{name: "edited since its probe", kind: "web", model: servedModelName, setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			modelID := addAddedModel(ctx, t, pool, addedModelOpts{})
			addProbe(ctx, t, pool, modelID, thisPin(t), "passed", "medium")
			editAddedModel(ctx, t, pool, modelID)
		}, reason: inactiveReason("probe_pending")},
		{name: "retired", kind: "web", model: servedModelName, setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{retired: true}), thisPin(t), "passed", "medium")
		}, reason: inactiveReason("retired")},
		{name: "a review attempt", kind: "review", model: servedModelName, setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			addAddedModel(ctx, t, pool, addedModelOpts{})
		}, reason: inactiveReason("probe_pending")},
		{name: "never added", kind: "web", model: "anthropic/claude-other-9", setup: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) {
			addAddedModel(ctx, t, pool, addedModelOpts{})
		}, reason: "this session's runtime `pi` cannot run the model `anthropic/claude-other-9`: its catalogue does not list it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			tc.setup(ctx, t, pool)
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, tc.kind, pgtype.UUID{})
			declareModelsFile(ctx, t, pool, sessionID)
			target := servedTurn(ctx, t, pool, sessionID, tc.model, "", tc.kind == "review")
			var edit func(*agentruntime.Capabilities)
			if tc.kind == "review" {
				edit = piRunsReviews
			}
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, edit))
			settle(ctx, t, rig.actor)
			requireRefused(ctx, t, pool, rig, sessionID, target.ID, tc.reason)

			if tc.kind == "review" {
				var payload []byte
				if err := pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2`, sessionID, string(ports.NotificationKindGitHubReviewCheck)).Scan(&payload); err != nil {
					t.Fatalf("read the review check emission: %v", err)
				}
				var check ports.ReviewCheckPayload
				if err := json.Unmarshal(payload, &check); err != nil {
					t.Fatal(err)
				}
				if check.Phase != string(reviewcheck.PhaseTerminalNotAssessed) || check.NotAssessedReason != string(reviewcheck.NotAssessedRuntimeModel) || check.AttemptID != target.ID.String() {
					t.Fatalf("review check phase %q reason %q attempt %q, want not assessed %q for the attempt", check.Phase, check.NotAssessedReason, check.AttemptID, reviewcheck.NotAssessedRuntimeModel)
				}
			}
		})
	}
}

// TestDispatch_RuntimeVersionChangeRefusesUntilReprobed is the exit's
// "after a runtime version change an added model is inactive until probed
// again": a model whose probe passed at another pin is refused
// runtime_changed; once a probe at this binary's pin passed, the next turn
// on it is served.
func TestDispatch_RuntimeVersionChangeRefusesUntilReprobed(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	modelID := addAddedModel(ctx, t, pool, addedModelOpts{})
	addProbe(ctx, t, pool, modelID, "0.0.1-previous", "passed", "medium")
	sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
	declareModelsFile(ctx, t, pool, sessionID)
	first := servedTurn(ctx, t, pool, sessionID, servedModelName, "medium", false)
	rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
	settle(ctx, t, rig.actor)
	requireRefused(ctx, t, pool, rig, sessionID, first.ID, inactiveReason("runtime_changed"))

	addProbe(ctx, t, pool, modelID, thisPin(t), "passed", "medium")
	second := servedTurn(ctx, t, pool, sessionID, servedModelName, "medium", false)
	settle(ctx, t, rig.actor)
	got, err := narvipg.NewTurnStore(pool).Get(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != sqlcgen.TurnStatusProcessing {
		t.Fatalf("turn after the probe at this pin %s, want dispatched", got.Status)
	}
	waitUntil(t, 5*time.Second, func() bool { return len(sentPromptsOf(t, rig.commander)) >= 1 })
	if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 || len(prompts[0].Models) != 1 || prompts[0].Models[0].Id != "claude-next-1" {
		t.Fatalf("prompts %+v, want one declaring claude-next-1", prompts)
	}
}

// entryEfforts is e's efforts as strings.
func entryEfforts(e sandboxws.ModelsFileEntry) []string {
	out := make([]string, 0, len(e.Efforts))
	for _, x := range e.Efforts {
		out = append(out, string(x))
	}
	return out
}

// TestDispatch_ActiveAddedModelCarriesItsEntryAndEffort: a turn on an
// active model added in Settings is dispatched, its prompt declaring that
// model alone -- the efforts its probe at this pin kept, in pi's order,
// its default, context window and prices -- and an explicit effort: the
// row's default when the turn names none, the turn's own otherwise.
func TestDispatch_ActiveAddedModelCarriesItsEntryAndEffort(t *testing.T) {
	for _, tc := range []struct {
		name, effort, wantEffort string
	}{
		{name: "no effort named: the row's default, sent", wantEffort: "medium"},
		{name: "an effort named: the turn's", effort: "high", wantEffort: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{}), thisPin(t), "passed", "high", "medium", "low")
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
			declareModelsFile(ctx, t, pool, sessionID)
			target := servedTurn(ctx, t, pool, sessionID, servedModelName, tc.effort, false)
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			settle(ctx, t, rig.actor)

			got, err := narvipg.NewTurnStore(pool).Get(ctx, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %s, want dispatched", got.Status)
			}
			waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
			prompts := sentPromptsOf(t, rig.commander)
			if len(prompts) != 1 {
				t.Fatalf("%d prompts, want the turn's", len(prompts))
			}
			p := prompts[0]
			if p.Model == nil || *p.Model != servedModelName || p.Effort == nil || *p.Effort != tc.wantEffort || len(p.Models) != 1 {
				t.Fatalf("prompt model %v effort %v models %d; want %s at %s, declared", p.Model, p.Effort, len(p.Models), servedModelName, tc.wantEffort)
			}
			e := p.Models[0]
			if e.Provider != "anthropic" || e.Id != "claude-next-1" || e.Name != "Claude Next" || e.DefaultLevel != "medium" || e.ContextWindow != 200000 ||
				!slices.Equal(entryEfforts(e), []string{"low", "medium", "high"}) ||
				e.Cost != (sandboxws.ModelsFileEntryCost{Input: 2.5, Output: 10, CacheRead: 0.25, CacheWrite: 3}) {
				t.Fatalf("entry %+v, want claude-next-1 at its kept efforts and prices", e)
			}
		})
	}
}

// TestDispatch_SupersededRowNeverDelivered: a row whose id pi's generated
// catalogue lists -- superseded, whatever its probes say -- is never
// declared: a turn on that id runs on the generated model with no model
// declared and no effort added, and a turn on another active added model
// declares that one alone.
func TestDispatch_SupersededRowNeverDelivered(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		wantIDs     []string
	}{
		{name: "a turn on the generated id", model: runtimeTestPiModel},
		{name: "a turn on another added model", model: servedModelName, wantIDs: []string{"claude-next-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			provider, id, _ := strings.Cut(runtimeTestPiModel, "/")
			addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{provider: provider, id: id}), thisPin(t), "passed", "medium")
			addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{}), thisPin(t), "passed", "medium")
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
			declareModelsFile(ctx, t, pool, sessionID)
			target := servedTurn(ctx, t, pool, sessionID, tc.model, "", false)
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			settle(ctx, t, rig.actor)
			if got, err := narvipg.NewTurnStore(pool).Get(ctx, target.ID); err != nil || got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %v %v, want dispatched", got.Status, err)
			}
			waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
			prompts := sentPromptsOf(t, rig.commander)
			if len(prompts) != 1 {
				t.Fatalf("%d prompts, want the turn's", len(prompts))
			}
			var ids []string
			for _, e := range prompts[0].Models {
				ids = append(ids, e.Id)
			}
			if !slices.Equal(ids, tc.wantIDs) {
				t.Fatalf("declared %v, want %v", ids, tc.wantIDs)
			}
			if tc.wantIDs == nil && prompts[0].Effort != nil {
				t.Fatalf("effort %q on a generated model's turn naming none, want none added", *prompts[0].Effort)
			}
		})
	}
}

// TestDispatch_GenWithoutModelsFileRefusesAnAddedModel: a turn on an
// active model added in Settings, bound for a gen whose ready did not
// advertise the models file, is refused before it starts, naming why: the
// session's sandbox cannot declare it.
func TestDispatch_GenWithoutModelsFileRefusesAnAddedModel(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{}), thisPin(t), "passed", "medium")
	sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
	target := servedTurn(ctx, t, pool, sessionID, servedModelName, "medium", false)
	rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
	settle(ctx, t, rig.actor)
	requireRefused(ctx, t, pool, rig, sessionID, target.ID,
		"this session's runtime `pi` cannot run the model `"+servedModelName+"`: it was added in Settings, "+
			"and this session's sandbox runs an agent that cannot declare it: the session's next sandbox can run it")
}

// openedReady is servedReady of a gen that declares models, advertising
// that it reads the opened providers' entries when opened.
func openedReady(gen int, opened bool) SandboxEvent {
	evt := servedReady(gen, true)
	if opened {
		evt.Raw = json.RawMessage(strings.Replace(string(evt.Raw), `"modelsFile":true`, `"modelsFile":true,"modelsFileOpened":true`, 1))
	}
	return evt
}

// TestDispatch_OpenedModelOnlyToAGenThatReadsIt: a turn on an active model
// of an opened provider, or whose id an agent built before them does not
// read, a probe's turn on one included, is refused before it starts by a
// gen whose ready advertised the models file alone, since that agent would
// drop the whole prompt, and is sent, declaring the model, once the gen's
// ready says it reads them. A ready that no longer does clears it.
func TestDispatch_OpenedModelOnlyToAGenThatReadsIt(t *testing.T) {
	for _, tc := range []struct{ name, provider, id string }{
		{"an opened provider", "groq", "large-1"},
		{"an id with a slash", "openai", "some-maker/large-1"},
		{"an id with a capital", "google", "Large-1"},
	} {
		for _, probe := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "", true: ", probed"}[probe], func(t *testing.T) {
				ctx := context.Background()
				pool := newTestPool(t)
				model := tc.provider + "/" + tc.id
				var sessionID pgtype.UUID
				if probe {
					sessionID, _ = probeSession(ctx, t, pool, "running", false, false)
					if _, err := pool.Exec(ctx, `UPDATE added_models SET provider = $1, model_id = $2`, tc.provider, tc.id); err != nil {
						t.Fatal(err)
					}
				} else {
					modelID := addAddedModel(ctx, t, pool, addedModelOpts{provider: tc.provider, id: tc.id})
					// A second administrator confirms the prices, whatever
					// the provider's band.
					if _, err := pool.Exec(ctx, `WITH second AS (INSERT INTO users (primary_email, display_name, role) VALUES ($2, 'Second', 'admin') RETURNING id)
						UPDATE added_models SET price_confirmed_by = second.id, price_confirmed_revision = revision FROM second WHERE added_models.id = $1`,
						modelID, "second-"+uuid.NewString()+"@example.com"); err != nil {
						t.Fatal(err)
					}
					addProbe(ctx, t, pool, modelID, thisPin(t), "passed", "medium")
					sessionID = modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
				}
				rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
				turns := narvipg.NewTurnStore(pool)

				sendSandboxEvent(ctx, t, rig.actor, openedReady(1, true))
				sendSandboxEvent(ctx, t, rig.actor, openedReady(1, false))
				refused := servedTurn(ctx, t, pool, sessionID, model, "medium", false)
				sendSandboxEvent(ctx, t, rig.actor, openedReady(1, false))
				settle(ctx, t, rig.actor)
				waitForTurnStatus(ctx, t, turns, refused.ID, sqlcgen.TurnStatusFailed)
				if got, err := turns.Get(ctx, refused.ID); err != nil || got.DispatchedAt.Valid {
					t.Fatalf("turn dispatched %v (err %v), want refused before it started", got.DispatchedAt.Valid, err)
				}
				if reason := terminalReason(ctx, t, pool, sessionID, refused.ID); !strings.Contains(reason, "cannot declare") || !strings.Contains(reason, model) {
					t.Fatalf("reason %q, want it to name the agent and the model", reason)
				}
				if n := len(sentPromptsOf(t, rig.commander)); n != 0 {
					t.Fatalf("%d prompts sent to an agent that would drop them, want none", n)
				}

				sent := servedTurn(ctx, t, pool, sessionID, model, "medium", false)
				sendSandboxEvent(ctx, t, rig.actor, openedReady(1, true))
				settle(ctx, t, rig.actor)
				waitUntil(t, 5*time.Second, func() bool { return len(sentPromptsOf(t, rig.commander)) >= 1 })
				p := sentPromptsOf(t, rig.commander)[0]
				if len(p.Models) != 1 || string(p.Models[0].Provider) != tc.provider || p.Models[0].Id != tc.id {
					t.Fatalf("prompt declares %+v, want %s alone", p.Models, model)
				}
				if got, err := turns.Get(ctx, sent.ID); err != nil || got.Status != sqlcgen.TurnStatusProcessing {
					t.Fatalf("turn %v (err %v), want dispatched", got.Status, err)
				}
			})
		}
	}
}

// TestDispatch_GeneratedModelReadsNoAddedRow: a turn on a model pi's
// generated catalogue lists, and a turn on an OpenCode session whatever
// its model, is dispatched without reading the models added in Settings.
// Both tables are renamed away for the test, so any read of them fails the
// dispatch; the turn is dispatched all the same, declaring no model.
func TestDispatch_GeneratedModelReadsNoAddedRow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		runtime agentruntime.Name
		model   string
	}{
		{name: "pi, a generated model", runtime: agentruntime.Pi, model: runtimeTestPiModel},
		{name: "OpenCode, a model pi does not list", runtime: agentruntime.OpenCode, model: servedModelName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			sessionID := modelGateSession(ctx, t, pool, tc.runtime, "web", pgtype.UUID{})
			if tc.runtime == agentruntime.Pi {
				// An OpenCode agent never advertises the models file.
				declareModelsFile(ctx, t, pool, sessionID)
			}
			target := servedTurn(ctx, t, pool, sessionID, tc.model, "", false)
			if _, err := pool.Exec(ctx, `ALTER TABLE added_model_probes RENAME TO added_model_probes_away; ALTER TABLE added_models RENAME TO added_models_away`); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(context.Background(), `ALTER TABLE added_models_away RENAME TO added_models; ALTER TABLE added_model_probes_away RENAME TO added_model_probes`); err != nil {
					t.Errorf("rename the added-model tables back: %v", err)
				}
			})
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			settle(ctx, t, rig.actor)
			got, err := narvipg.NewTurnStore(pool).Get(ctx, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %s, want dispatched with no added row readable", got.Status)
			}
			waitUntil(t, 5*time.Second, func() bool { return rig.commander.callCount() >= 1 })
			if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 || prompts[0].Models != nil {
				t.Fatalf("prompts %+v, want one declaring no model", prompts)
			}
		})
	}
}

// TestDispatch_ReSentAddedModelTurnIsRebuiltForItsNewGen is the re-send
// rule (technical plan §45.3, §35): a turn on an active model added in
// Settings, processing on gen 1 when gen 2 comes up, is re-sent to gen 2
// declaring the same model at the same efforts and effort when gen 2's
// ready advertised the models file, and is failed forward, naming why,
// when it did not -- never sent to an agent that cannot declare it.
func TestDispatch_ReSentAddedModelTurnIsRebuiltForItsNewGen(t *testing.T) {
	for _, tc := range []struct {
		name       string
		modelsFile bool
		// retired retires the model between the turn's dispatch and its
		// re-send: no longer active, it is re-sent declaring nothing and
		// naming no effort it did not name, and pi refuses the model.
		retired bool
	}{
		{name: "a new gen that declares models", modelsFile: true},
		{name: "a new gen that does not", modelsFile: false},
		{name: "the model retired since its dispatch", modelsFile: true, retired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			modelID := addAddedModel(ctx, t, pool, addedModelOpts{})
			addProbe(ctx, t, pool, modelID, thisPin(t), "passed", "medium", "high")
			sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
			turns := narvipg.NewTurnStore(pool)
			processing := servedTurn(ctx, t, pool, sessionID, servedModelName, "", false)
			gen1, firstMessage := int32(1), "msg-gen-1"
			if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
				ID: processing.ID, Status: sqlcgen.TurnStatusProcessing,
				DispatchedAt:         pgtype.Timestamptz{Time: time.Now(), Valid: true},
				DispatchedSandboxGen: &gen1, DispatchedMessageID: &firstMessage,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = 2, models_file_gen = NULL WHERE session_id = $1`, sessionID); err != nil {
				t.Fatal(err)
			}
			if tc.retired {
				if _, err := pool.Exec(ctx, `UPDATE added_models SET retired_at = now() WHERE id = $1`, modelID); err != nil {
					t.Fatal(err)
				}
			}
			rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))
			sendSandboxEvent(ctx, t, rig.actor, probeReady(2, tc.modelsFile))
			settle(ctx, t, rig.actor)

			if !tc.modelsFile {
				waitForTurnStatus(ctx, t, turns, processing.ID, sqlcgen.TurnStatusFailed)
				if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 0 {
					t.Fatalf("prompts %+v re-sent to a gen that cannot declare the model, want none", prompts)
				}
				if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%runs an agent that cannot declare it%'`, sessionID); n != 1 {
					t.Fatalf("%d warnings naming why, want 1", n)
				}
				return
			}
			waitUntil(t, 5*time.Second, func() bool { return len(sentPromptsOf(t, rig.commander)) >= 1 })
			prompts := sentPromptsOf(t, rig.commander)
			if len(prompts) != 1 {
				t.Fatalf("%d prompts, want the re-sent turn's", len(prompts))
			}
			p := prompts[0]
			if tc.retired {
				if p.Gen != 2 || p.Effort != nil || p.Models != nil {
					t.Fatalf("re-sent prompt gen %d effort %v models %+v, want gen 2 declaring nothing and naming no effort", p.Gen, p.Effort, p.Models)
				}
				return
			}
			if p.Gen != 2 || p.Effort == nil || *p.Effort != "medium" || len(p.Models) != 1 || p.Models[0].Id != "claude-next-1" ||
				!slices.Equal(entryEfforts(p.Models[0]), []string{"medium", "high"}) {
				t.Fatalf("re-sent prompt gen %d effort %v models %+v, want gen 2 at medium declaring claude-next-1 at medium and high", p.Gen, p.Effort, p.Models)
			}
		})
	}
}

// servedReady is a ready of gen from a current pi agent that sends prompt
// receipts, advertising the models file when modelsFile.
func servedReady(gen int, modelsFile bool) SandboxEvent {
	id := "ready-" + uuid.NewString()
	agentVersion, imageDigest := "dev", "unknown"
	return SandboxEvent{Type: "ready", Gen: gen, MessageID: id, AgentVersion: &agentVersion, ImageDigest: &imageDigest,
		Raw: json.RawMessage(fmt.Sprintf(`{"type":"ready","messageId":%q,"sessionId":"s","gen":%d,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown","runtimeName":"pi","capabilities":{"promptReceipt":true,"reviewCheckout":true,"skipRepoHooks":true,"controlPlanePush":true,"modelsFile":%t}}`, id, gen, modelsFile))}
}

// TestDispatch_ReceiptResendDeclaresTheModelOnlyToAGenThatStillCanTakeIt:
// a prompt re-sent on the same gen for want of a receipt is rebuilt from
// the rows and the gen's latest ready: the same entry while that ready
// advertises the models file, none once a reconnect's ready no longer does
// -- an entry never goes to an agent that does not declare it.
func TestDispatch_ReceiptResendDeclaresTheModelOnlyToAGenThatStillCanTakeIt(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	addProbe(ctx, t, pool, addAddedModel(ctx, t, pool, addedModelOpts{}), thisPin(t), "passed", "medium")
	sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
	target := servedTurn(ctx, t, pool, sessionID, servedModelName, "medium", false)
	rig := newRuntimeRigWithOffer(ctx, t, pool, sessionID, modelGateOffer(t, runtimeTestPiModel, nil))

	sendSandboxEvent(ctx, t, rig.actor, servedReady(1, true))
	settle(ctx, t, rig.actor)
	waitUntil(t, 5*time.Second, func() bool { return len(sentPromptsOf(t, rig.commander)) >= 1 })
	if got, err := narvipg.NewTurnStore(pool).Get(ctx, target.ID); err != nil || got.Status != sqlcgen.TurnStatusProcessing {
		t.Fatalf("turn %v %v, want dispatched", got.Status, err)
	}

	for i, tc := range []struct {
		modelsFile bool
		wantModels int
	}{
		{modelsFile: true, wantModels: 1},
		{modelsFile: false, wantModels: 0},
	} {
		sendSandboxEvent(ctx, t, rig.actor, servedReady(1, tc.modelsFile))
		settle(ctx, t, rig.actor)
		waitUntil(t, 5*time.Second, func() bool { return len(sentPromptsOf(t, rig.commander)) >= i+2 })
		prompts := sentPromptsOf(t, rig.commander)
		p := prompts[i+1]
		if p.MessageId != prompts[0].MessageId || len(p.Models) != tc.wantModels {
			t.Fatalf("re-send %d (ready advertising the models file: %v): messageId %q models %+v; want the original's, %d declared",
				i+1, tc.modelsFile, p.MessageId, p.Models, tc.wantModels)
		}
	}
}
