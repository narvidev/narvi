//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/platform"
)

// This file pins the model router's shadow in the session actor
// (technical plan §50.3 to §50.6): a session's first turn is considered,
// its rating made off the actor's loop and the decision recorded; each
// dispatched turn records its pick beside the model that ran; and nothing
// a turn runs changes, whether the rater answers, fails, is slow or is
// absent, or the trigger is off.

// routerLLM is a fake model port: it answers with answer or err, after
// release is closed when it is set, and counts its calls.
type routerLLM struct {
	mu      sync.Mutex
	calls   int
	answer  string
	err     error
	release chan struct{}
}

func (f *routerLLM) Complete(ctx context.Context, _ ports.CompletionRequest) (ports.CompletionResponse, error) {
	f.mu.Lock()
	f.calls++
	release := f.release
	f.mu.Unlock()
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return ports.CompletionResponse{}, ctx.Err()
		}
	}
	if f.err != nil {
		return ports.CompletionResponse{}, f.err
	}
	cost := 0.0021
	return ports.CompletionResponse{Raw: json.RawMessage(f.answer), CostUSD: &cost}, nil
}

func (f *routerLLM) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// routerParams is the version the tests activate: an identity calibration,
// XS on claude-fable-5 at low, L on claude-sonnet-5 at high.
func routerParams() modelrouter.Parameters {
	return modelrouter.Parameters{
		Rater:         modelrouter.Rater{Model: "anthropic/rater-small", Instruction: "Rate how hard the requested work is.", MaxInputChars: 8000},
		Calibration:   map[modelrouter.Level]float64{"XS": 1, "S": 1, "M": 1, "L": 1, "XL": 1},
		Thresholds:    map[modelrouter.Level]float64{"XS": 0.1, "S": 0.15, "M": 0.2, "L": 0.25},
		NoRatingLevel: modelrouter.LevelL,
		Levels: map[modelrouter.Level]modelrouter.LevelPick{
			modelrouter.LevelXS: {Model: "anthropic/claude-fable-5", Effort: "low", EffortMin: "minimal", EffortMax: "medium"},
			modelrouter.LevelL:  {Model: "anthropic/claude-sonnet-5", Effort: "high", EffortMin: "medium", EffortMax: "high"},
		},
	}
}

// setRouter sets the trigger to mode and, when params is not nil, saves
// and activates it as the version; it returns the version's id.
func setRouter(ctx context.Context, t *testing.T, pool *pgxpool.Pool, mode modelrouter.Mode, params *modelrouter.Parameters) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	if params != nil {
		content, err := modelrouter.Canonical(*params)
		if err != nil {
			t.Fatal(err)
		}
		version, sha, err := modelrouter.Version(*params)
		if err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO model_router_parameters (version, content_sha256, content) VALUES ($1, $2, $3) RETURNING id`, version, sha, content).Scan(&id); err != nil {
			t.Fatalf("save the version: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE platform_settings SET model_router_mode = $1, model_router_parameters_id = $2 WHERE id = 1`, string(mode), id); err != nil {
		t.Fatalf("set the trigger: %v", err)
	}
	return id
}

// newRouterRig is newRuntimeRigWithOffer with the model router's port and
// timeouts: a pi default model of runtimeTestPiModel.
func newRouterRig(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, llm ports.LLM, timeouts platform.Timeouts) *holdRig {
	t.Helper()
	rig := &holdRig{
		commander: &fakeSendCommander{},
		provider:  &fakeSpawnProvider{nextRef: ports.SandboxRef{ProviderID: "provider-router"}},
	}
	opts := RegistryOptions{
		GitHubBotHandle: "narvi-bot", GitHubOutbound: platform.MustNewGitHubOutboundConfig("test-token"),
		RuntimeOffer: modelGateOffer(t, runtimeTestPiModel, piRunsReviews), OpenCodeRuntimeVersion: runtimeTestOpenCodeVersion,
	}
	if llm != nil {
		opts.ModelRouterRater = llm
	}
	r, err := NewRegistry(ctx, pool, timeouts, nil, rig.commander, rig.provider, "http://localhost:8080", nil, nil, "", nil, false, opts)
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

// routerSession is a ready pi session with one pending turn naming no
// model, its prompt the request the rater rates.
func routerSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, params sqlcgen.CreateSessionParams, runtime agentruntime.Name) (pgtype.UUID, sqlcgen.Turn) {
	t.Helper()
	sessionID := createRuntimeSession(ctx, t, pool, runtime, params)
	seedReadySandbox(ctx, t, pool, sessionID)
	stateGenRuntime(ctx, t, pool, sessionID, string(runtime))
	created, err := narvipg.NewTurnStore(pool).Create(ctx, sqlcgen.CreateTurnParams{
		SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("Rename the flag in config.go"),
	})
	if err != nil {
		t.Fatalf("create pending turn: %v", err)
	}
	return sessionID, created
}

// readRouting reads the session's routing row; ok is false when there is
// none.
func readRouting(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (sqlcgen.SessionRouting, bool) {
	t.Helper()
	row, err := narvipg.NewSessionRoutingStore(pool).Get(ctx, sessionID, 3600)
	if err != nil {
		return sqlcgen.SessionRouting{}, false
	}
	return row.SessionRouting, true
}

// waitDecided waits until the session's routing row is decided.
func waitDecided(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) sqlcgen.SessionRouting {
	t.Helper()
	var row sqlcgen.SessionRouting
	waitUntil(t, 10*time.Second, func() bool {
		got, ok := readRouting(ctx, t, pool, sessionID)
		row = got
		return ok && got.DecidedAt.Valid
	})
	return row
}

// routerSentPrompt is the prompt the fake commander last sent.
func routerSentPrompt(t *testing.T, c *fakeSendCommander) sandboxws.Prompt {
	t.Helper()
	var p sandboxws.Prompt
	if err := json.Unmarshal(c.lastPayload(), &p); err != nil {
		t.Fatalf("decode the sent prompt: %v", err)
	}
	return p
}

// assertRunsAsOnMain: the turn named no model and was sent naming none, at
// no effort, as on main, and its own columns are untouched.
func assertRunsAsOnMain(ctx context.Context, t *testing.T, pool *pgxpool.Pool, rig *holdRig, turnID pgtype.UUID) sqlcgen.Turn {
	t.Helper()
	if rig.commander.callCount() == 0 {
		t.Fatal("the turn was never sent")
	}
	p := routerSentPrompt(t, rig.commander)
	if p.Model != nil || p.Effort != nil {
		t.Fatalf("the prompt named model %v, effort %v; want neither, as on main", p.Model, p.Effort)
	}
	got, err := narvipg.NewTurnStore(pool).Get(ctx, turnID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelID != nil || got.Effort != nil || got.Status != sqlcgen.TurnStatusProcessing {
		t.Fatalf("turn = model %v, effort %v, status %s; want no model, no effort, processing", got.ModelID, got.Effort, got.Status)
	}
	return got
}

// TestModelRouter_ShadowRecordsAndChangesNothing: with the trigger at
// shadow and a version active, the session's first prompt is rated, the
// decision recorded with its level and pick, and the turn records the pick
// beside the model that ran; whatever the rater does (answers, fails,
// answers what is not a distribution, is slow past the deadline, or is
// absent) the turn is sent exactly as on main, naming no model.
func TestModelRouter_ShadowRecordsAndChangesNothing(t *testing.T) {
	// A late answer is let through once a 50 ms deadline has passed; every
	// other case gets a deadline no dispatch round could outlast, so an
	// answer that lands right after the first dispatch is never read late.
	short := platform.DefaultTimeouts()
	short.ModelRouterRatingGrace = 50 * time.Millisecond
	long := platform.DefaultTimeouts()
	long.ModelRouterRatingGrace = 5 * time.Second
	for _, tc := range []struct {
		name       string
		llm        func() *routerLLM
		absent     bool
		late       bool
		wantReason modelrouter.Reason
		wantLevel  modelrouter.Level
		wantModel  string
		wantEffort string
	}{
		{name: "an answer", llm: func() *routerLLM { return &routerLLM{answer: `{"XS":1,"S":0,"M":0,"L":0,"XL":0}`} },
			wantReason: modelrouter.ReasonRated, wantLevel: "XS", wantModel: "anthropic/claude-fable-5", wantEffort: "low"},
		{name: "a failed call", llm: func() *routerLLM { return &routerLLM{err: &ports.LLMError{Code: ports.CodeTimeout}} },
			wantReason: modelrouter.ReasonRatingFailed, wantLevel: "L", wantModel: "anthropic/claude-sonnet-5", wantEffort: "high"},
		{name: "an answer that is not a distribution", llm: func() *routerLLM { return &routerLLM{err: &ports.LLMError{Code: ports.CodeInvalidOutput}} },
			wantReason: modelrouter.ReasonRatingInvalid, wantLevel: "L", wantModel: "anthropic/claude-sonnet-5", wantEffort: "high"},
		{name: "an answer after the deadline", late: true,
			llm: func() *routerLLM {
				return &routerLLM{answer: `{"XS":1,"S":0,"M":0,"L":0,"XL":0}`, release: make(chan struct{})}
			},
			wantReason: modelrouter.ReasonRatingLate, wantLevel: "L", wantModel: "anthropic/claude-sonnet-5", wantEffort: "high"},
		{name: "no rater", absent: true,
			wantReason: modelrouter.ReasonRatingFailed, wantLevel: "L", wantModel: "anthropic/claude-sonnet-5", wantEffort: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			p := routerParams()
			versionID := setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
			sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
			var llm *routerLLM
			var port ports.LLM
			if !tc.absent {
				llm = tc.llm()
				port = llm
			}
			timeouts := long
			if tc.late {
				timeouts = short
			}
			rig := newRouterRig(ctx, t, pool, sessionID, port, timeouts)
			settle(ctx, t, rig.actor)

			assertRunsAsOnMain(ctx, t, pool, rig, first.ID)
			if tc.late {
				// The first turn is dispatched; once the deadline has passed
				// on the database's clock, the answer is let through.
				waitUntil(t, 10*time.Second, func() bool {
					var passed bool
					err := pool.QueryRow(ctx, `SELECT ready_at IS NOT NULL AND now() > ready_at + interval '50 milliseconds' FROM session_routing WHERE session_id = $1`, sessionID).Scan(&passed)
					return err == nil && passed
				})
				close(llm.release)
			}
			row := waitDecided(ctx, t, pool, sessionID)
			if row.Mode != "shadow" || row.ParametersID != versionID || row.Reason == nil || *row.Reason != string(tc.wantReason) ||
				row.Level == nil || *row.Level != string(tc.wantLevel) || row.PickModel == nil || *row.PickModel != tc.wantModel ||
				row.PickEffort == nil || *row.PickEffort != tc.wantEffort || !row.RatingStartedAt.Valid || !row.ReadyAt.Valid {
				t.Fatalf("routing = %+v (reason %v, level %v, pick %v %v); want shadow under the version, %s, %s, %s at %s, started and ready",
					row, deref(row.Reason), deref(row.Level), deref(row.PickModel), deref(row.PickEffort), tc.wantReason, tc.wantLevel, tc.wantModel, tc.wantEffort)
			}
			if tc.late != row.Late {
				t.Fatalf("late = %v, want %v", row.Late, tc.late)
			}
			if !tc.absent {
				if llm.callCount() != 1 || !row.AnsweredAt.Valid || row.LatencyMs == nil {
					t.Fatalf("calls %d, answered %v, latency %v; want one call, its answer and latency recorded", llm.callCount(), row.AnsweredAt.Valid, row.LatencyMs)
				}
			}
			if tc.wantReason == modelrouter.ReasonRated && (row.CalibratedDistribution == nil || row.RawDistribution == nil || !row.CostUsd.Valid) {
				t.Fatalf("a usable rating records raw %s, calibrated %s, cost %v; want all three", row.RawDistribution, row.CalibratedDistribution, row.CostUsd)
			}

			// The turn's record: shadow, not applied, following the
			// session's pick, beside the model that ran (pi's default).
			var mode, reason, ran string
			var applied bool
			var pick, effort *string
			var params pgtype.UUID
			waitUntil(t, 10*time.Second, func() bool {
				err := pool.QueryRow(ctx, `SELECT router_mode, router_applied, router_reason, router_pick_model, router_pick_effort, router_parameters_id, router_ran_model FROM turns WHERE id = $1`, first.ID).
					Scan(&mode, &applied, &reason, &pick, &effort, &params, &ran)
				return err == nil && pick != nil
			})
			if mode != "shadow" || applied || reason != string(modelrouter.TurnSessionPick) || *pick != tc.wantModel || effort == nil || *effort != tc.wantEffort ||
				params != versionID || ran != runtimeTestPiModel {
				t.Fatalf("turn record = %s, applied %v, %s, %v %v, %v, ran %s; want shadow, not applied, session_pick, the pick, the version, ran %s",
					mode, applied, reason, *pick, deref(effort), params, ran, runtimeTestPiModel)
			}
		})
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// TestModelRouter_OffCallsAndWritesNothing: with the trigger off, no rating
// is made, no session is considered, no turn records anything, and the
// turn is sent as on main.
func TestModelRouter_OffCallsAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeOff, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	llm := &routerLLM{answer: `{"XS":1,"S":0,"M":0,"L":0,"XL":0}`}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)

	got := assertRunsAsOnMain(ctx, t, pool, rig, first.ID)
	if got.RouterMode != nil || got.RouterReason != nil || got.RouterRanModel != nil {
		t.Fatalf("the turn recorded mode %v, reason %v, ran %v; want nothing while the trigger is off", got.RouterMode, got.RouterReason, got.RouterRanModel)
	}
	if _, ok := readRouting(ctx, t, pool, sessionID); ok {
		t.Fatal("a session was considered while the trigger is off")
	}
	if llm.callCount() != 0 {
		t.Fatalf("%d rating calls while the trigger is off, want none", llm.callCount())
	}
}

// TestModelRouter_ExclusionsAreRecorded: a session the router does not
// route is decided at once, naming why, with no rating call; its turn
// records why it does not follow a pick, and runs as on main.
func TestModelRouter_ExclusionsAreRecorded(t *testing.T) {
	for _, tc := range []struct {
		name       string
		runtime    agentruntime.Name
		params     func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) sqlcgen.CreateSessionParams
		turn       func(*sqlcgen.CreateTurnParams)
		noVersion  bool
		wantReason modelrouter.Reason
		wantTurn   modelrouter.TurnReason
	}{
		{name: "a review", runtime: agentruntime.Pi, turn: func(p *sqlcgen.CreateTurnParams) { p.IsReviewAttempt, p.ReviewHeadSha = true, strPtr("c0ffee") },
			wantReason: modelrouter.ReasonReview, wantTurn: modelrouter.TurnSessionNotRouted},
		{name: "a child session", runtime: agentruntime.Pi,
			params: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) sqlcgen.CreateSessionParams {
				parent := createRuntimeSession(ctx, t, pool, agentruntime.Pi, sqlcgen.CreateSessionParams{})
				return sqlcgen.CreateSessionParams{ParentSessionID: parent, SpawnDepth: 1}
			},
			wantReason: modelrouter.ReasonChildSession, wantTurn: modelrouter.TurnSessionNotRouted},
		{name: "a first turn naming a model", runtime: agentruntime.Pi, turn: func(p *sqlcgen.CreateTurnParams) { p.ModelID = strPtr(runtimeTestPiModel) },
			wantReason: modelrouter.ReasonExplicitChoice, wantTurn: modelrouter.TurnExplicitChoice},
		{name: "a first turn naming an effort", runtime: agentruntime.Pi, turn: func(p *sqlcgen.CreateTurnParams) { p.Effort = strPtr("high") },
			wantReason: modelrouter.ReasonExplicitChoice, wantTurn: modelrouter.TurnExplicitChoice},
		{name: "another runtime", runtime: agentruntime.OpenCode,
			wantReason: modelrouter.ReasonRuntimeNotRouted, wantTurn: modelrouter.TurnSessionNotRouted},
		{name: "no version active", runtime: agentruntime.Pi, noVersion: true,
			wantReason: modelrouter.ReasonNoParameters, wantTurn: modelrouter.TurnSessionNotRouted},
		{name: "a person's own credential", runtime: agentruntime.Pi,
			params: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) sqlcgen.CreateSessionParams {
				creator := createLinkedMember(ctx, t, pool, "router-personal")
				target := creator.String()
				if _, err := narvipg.NewProviderCredentialStore(pool).Create(ctx, sqlcgen.ProviderCredentialScopeUser, &target, sqlcgen.ProviderCredentialProviderAnthropic, []byte("opaque-personal-key")); err != nil {
					t.Fatalf("create the personal credential: %v", err)
				}
				return sqlcgen.CreateSessionParams{CreatedBy: creator}
			},
			wantReason: modelrouter.ReasonPersonalCredential, wantTurn: modelrouter.TurnSessionNotRouted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			if tc.noVersion {
				setRouter(ctx, t, pool, modelrouter.ModeShadow, nil)
			} else {
				p := routerParams()
				setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
			}
			var params sqlcgen.CreateSessionParams
			if tc.params != nil {
				params = tc.params(ctx, t, pool)
			}
			sessionID := createRuntimeSession(ctx, t, pool, tc.runtime, params)
			seedReadySandbox(ctx, t, pool, sessionID)
			stateGenRuntime(ctx, t, pool, sessionID, string(tc.runtime))
			turnParams := sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("Rename the flag")}
			if tc.turn != nil {
				tc.turn(&turnParams)
			}
			first, err := narvipg.NewTurnStore(pool).Create(ctx, turnParams)
			if err != nil {
				t.Fatalf("create pending turn: %v", err)
			}
			llm := &routerLLM{answer: `{"XS":1,"S":0,"M":0,"L":0,"XL":0}`}
			rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
			settle(ctx, t, rig.actor)

			row, ok := readRouting(ctx, t, pool, sessionID)
			if !ok || row.Reason == nil || *row.Reason != string(tc.wantReason) || !row.DecidedAt.Valid || row.RatingStartedAt.Valid || row.PickModel != nil {
				t.Fatalf("routing = %+v (present %v, reason %v); want decided at once, %s, no rating, no pick", row, ok, deref(row.Reason), tc.wantReason)
			}
			if llm.callCount() != 0 {
				t.Fatalf("%d rating calls for an excluded session, want none", llm.callCount())
			}
			got, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
			if err != nil {
				t.Fatal(err)
			}
			// A review attempt may still wait for its checkout; every other
			// first turn is dispatched, and records why it follows no pick.
			held := tc.wantReason == modelrouter.ReasonReview && got.Status == sqlcgen.TurnStatusPending
			if !held && (got.RouterReason == nil || *got.RouterReason != string(tc.wantTurn)) || got.RouterPickModel != nil {
				t.Fatalf("turn record = reason %v, pick %v; want %s, no pick", deref(got.RouterReason), deref(got.RouterPickModel), tc.wantTurn)
			}
			if got.ModelID != nil && tc.wantTurn != modelrouter.TurnExplicitChoice {
				t.Fatalf("the turn's model became %v; want none, as on main", *got.ModelID)
			}
		})
	}
}

// TestModelRouter_LostAnswerIsDecidedLate: a session whose rating started
// long ago and never answered (its actor stopped with the answer) is
// decided late at its next dispatch, at the no-rating level.
func TestModelRouter_LostAnswerIsDecidedLate(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	versionID := setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, parameters_id, rater_model, rating_started_at) VALUES ($1, 'shadow', $2, 'anthropic/rater-small', now() - interval '1 hour')`, sessionID, versionID); err != nil {
		t.Fatalf("seed a lost rating: %v", err)
	}
	llm := &routerLLM{answer: `{"XS":1,"S":0,"M":0,"L":0,"XL":0}`}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)

	assertRunsAsOnMain(ctx, t, pool, rig, first.ID)
	row, ok := readRouting(ctx, t, pool, sessionID)
	if !ok || row.Reason == nil || *row.Reason != string(modelrouter.ReasonRatingLate) || row.PickModel == nil || *row.PickModel != "anthropic/claude-sonnet-5" || row.AnsweredAt.Valid {
		t.Fatalf("routing = %+v (reason %v); want decided late at L's pick, no answer recorded", row, deref(row.Reason))
	}
	if llm.callCount() != 0 {
		t.Fatalf("%d rating calls for a session considered already, want none", llm.callCount())
	}
	got, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RouterPickModel == nil || *got.RouterPickModel != "anthropic/claude-sonnet-5" {
		t.Fatalf("turn pick = %v, want L's", deref(got.RouterPickModel))
	}
}

// TestModelRouter_RecordFailureNeverFailsTheTurn: a router record that
// cannot be written (its table gone mid-flight) is rolled back alone, and
// the turn is dispatched as on main.
func TestModelRouter_RecordFailureNeverFailsTheTurn(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	// Every write of a turn's router record fails.
	for _, stmt := range []string{
		`CREATE OR REPLACE FUNCTION router_test_fail_record() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.router_mode IS NOT NULL AND OLD.router_mode IS NULL THEN RAISE EXCEPTION 'injected router record failure'; END IF; RETURN NEW; END $$`,
		`CREATE TRIGGER router_test_fail_record BEFORE UPDATE ON turns FOR EACH ROW EXECUTE FUNCTION router_test_fail_record()`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("inject the failure: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS router_test_fail_record ON turns`)
		_, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS router_test_fail_record()`)
	})
	llm := &routerLLM{answer: `{"XS":1,"S":0,"M":0,"L":0,"XL":0}`}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)

	got := assertRunsAsOnMain(ctx, t, pool, rig, first.ID)
	if got.RouterMode != nil {
		t.Fatalf("router mode %v despite the failure, want the record rolled back alone", *got.RouterMode)
	}
}

// TestModelRouter_ConsiderationFailureNeverFailsTheTurn: a consideration
// that cannot be written is rolled back alone, inside the evaluation that
// made it, and the turn is dispatched as on main; nothing is rated.
func TestModelRouter_ConsiderationFailureNeverFailsTheTurn(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	for _, stmt := range []string{
		`CREATE OR REPLACE FUNCTION router_test_fail_consider() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected consideration failure'; END $$`,
		`CREATE TRIGGER router_test_fail_consider BEFORE INSERT ON session_routing FOR EACH ROW EXECUTE FUNCTION router_test_fail_consider()`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("inject the failure: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS router_test_fail_consider ON session_routing`)
		_, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS router_test_fail_consider()`)
	})
	llm := &routerLLM{answer: `{"XS":1,"S":0,"M":0,"L":0,"XL":0}`}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)

	assertRunsAsOnMain(ctx, t, pool, rig, first.ID)
	if _, ok := readRouting(ctx, t, pool, sessionID); ok {
		t.Fatal("a consideration was written despite the failure")
	}
	if llm.callCount() != 0 {
		t.Fatalf("%d rating calls after a failed consideration, want none", llm.callCount())
	}
}
