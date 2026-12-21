//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/platform"
)

// This file pins the model router's enforcing in the session actor
// (technical plan §50.4, §50.5): a routed session's turns naming neither
// model nor effort run on the pick, written onto the turn before the
// dispatch gate; a choice of a person's runs as named; the trigger's flips
// need no restart and apply as A8 says; the first turn waits for the
// decision until the deadline and no longer, a later turn never waits; and
// a turn re-sent keeps what its first dispatch ran.

const (
	xsPickModel  = "anthropic/claude-fable-5"
	xsPickEffort = "low"
	lPickModel   = "anthropic/claude-sonnet-5"
	lPickEffort  = "high"
)

// flipRouter sets the trigger to mode as an administrator's change does:
// its generation counts one more, and when it changed moves to now.
func flipRouter(ctx context.Context, t *testing.T, pool *pgxpool.Pool, mode modelrouter.Mode) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE platform_settings SET model_router_mode = $1, model_router_mode_generation = model_router_mode_generation + 1, model_router_mode_changed_at = now(), model_router_mode_reason = 'a test flip' WHERE id = 1`, string(mode)); err != nil {
		t.Fatalf("flip the trigger to %s: %v", mode, err)
	}
}

// triggerGeneration is SQL for the trigger's generation now, which a
// session seeded as considered under it records.
const triggerGeneration = `(SELECT model_router_mode_generation FROM platform_settings WHERE id = 1)`

// sentModel is what a prompt the fake commander sent named.
type sentModel struct {
	Model  *string
	Effort *string
}

// promptSentFor is the prompt the fake commander sent for turnID's
// dispatch, found by its message id. The dispatch commits the turn
// dispatched before it sends the prompt, outside the transaction, so a
// turn read dispatched may not have its prompt sent yet: wait for it.
func promptSentFor(ctx context.Context, t *testing.T, pool *pgxpool.Pool, c *fakeSendCommander, turnID pgtype.UUID) sentModel {
	t.Helper()
	var messageID *string
	if err := pool.QueryRow(ctx, `SELECT dispatched_message_id FROM turns WHERE id = $1`, turnID).Scan(&messageID); err != nil || messageID == nil {
		t.Fatalf("the turn's message id = %v (err %v), want the turn dispatched", messageID, err)
	}
	find := func() (sentModel, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, raw := range c.payloads {
			var p struct {
				Type      string  `json:"type"`
				MessageID string  `json:"messageId"`
				Model     *string `json:"model"`
				Effort    *string `json:"effort"`
			}
			if json.Unmarshal(raw, &p) == nil && p.Type == "prompt" && p.MessageID == *messageID {
				return sentModel{Model: p.Model, Effort: p.Effort}, true
			}
		}
		return sentModel{}, false
	}
	var sent sentModel
	waitUntil(t, 10*time.Second, func() bool {
		var ok bool
		sent, ok = find()
		return ok
	})
	return sent
}

// waitDispatched waits until turnID was dispatched, and returns it.
func waitDispatched(ctx context.Context, t *testing.T, pool *pgxpool.Pool, turnID pgtype.UUID) sqlcgen.Turn {
	t.Helper()
	var got sqlcgen.Turn
	waitUntil(t, 10*time.Second, func() bool {
		var err error
		got, err = narvipg.NewTurnStore(pool).Get(ctx, turnID)
		return err == nil && got.DispatchedAt.Valid
	})
	return got
}

// nextTurn ends the session's turn in flight and queues one more, naming
// what edit sets.
func nextTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID, ending pgtype.UUID, edit func(*sqlcgen.CreateTurnParams)) sqlcgen.Turn {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'completed', completed_at = now() WHERE id = $1`, ending); err != nil {
		t.Fatal(err)
	}
	params := sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("And the next step")}
	if edit != nil {
		edit(&params)
	}
	created, err := narvipg.NewTurnStore(pool).Create(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

// assertRan: the turn was sent naming model and effort ("" for none), its
// own columns carry them, and its record says how it came to: applied or
// not, the trigger then, and why.
func assertRan(ctx context.Context, t *testing.T, pool *pgxpool.Pool, rig *holdRig, turnID pgtype.UUID, model, effort string, applied bool, mode modelrouter.Mode, reason modelrouter.TurnReason) sqlcgen.Turn {
	t.Helper()
	got := waitDispatched(ctx, t, pool, turnID)
	sent := promptSentFor(ctx, t, pool, rig.commander, turnID)
	if orNil(sent.Model) != orEmptyNil(model) || orNil(sent.Effort) != orEmptyNil(effort) {
		t.Fatalf("the prompt named model %s, effort %s; want %s, %s", orNil(sent.Model), orNil(sent.Effort), orEmptyNil(model), orEmptyNil(effort))
	}
	if orNil(got.ModelID) != orEmptyNil(model) || orNil(got.Effort) != orEmptyNil(effort) {
		t.Fatalf("the turn's model %s, effort %s; want %s, %s", orNil(got.ModelID), orNil(got.Effort), orEmptyNil(model), orEmptyNil(effort))
	}
	if got.RouterApplied == nil || *got.RouterApplied != applied || orNil(got.RouterMode) != string(mode) || orNil(got.RouterReason) != string(reason) {
		t.Fatalf("the turn's record = applied %v, mode %s, reason %s; want applied %v, %s, %s",
			got.RouterApplied, orNil(got.RouterMode), orNil(got.RouterReason), applied, mode, reason)
	}
	return got
}

// orEmptyNil is s as orNil prints it, "" reading as nil.
func orEmptyNil(s string) string {
	if s == "" {
		return "<nil>"
	}
	return s
}

// TestModelRouter_EnforcingAppliesThePick (§50.5, A9): in enforcing, a
// routed session's turns naming neither model nor effort carry the pick in
// turns.model_id and effort, the prompt sends it, and the readers of the
// column (the cost by model) read it; a turn naming a model runs it, and
// the next naming none returns to the pick. The pick is written before the
// dispatch gate, which checks it: a pick the gate refuses fails the turn
// as any model the runtime cannot run does.
func TestModelRouter_EnforcingAppliesThePick(t *testing.T) {
	t.Run("every turn naming none runs the pick, a choice its own", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		p := routerParams()
		versionID := setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
		sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
		llm := &routerLLM{answer: xsAnswer}
		rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
		settle(ctx, t, rig.actor)

		got := assertRan(ctx, t, pool, rig, first.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
		if orNil(got.RouterPickModel) != xsPickModel || orNil(got.RouterRanModel) != xsPickModel || got.RouterParametersID != versionID {
			t.Fatalf("the first turn's record = pick %s, ran %s, version %v; want the pick, run, under the version", orNil(got.RouterPickModel), orNil(got.RouterRanModel), got.RouterParametersID)
		}
		if row, ok := readRouting(ctx, t, pool, sessionID); !ok || row.Mode != "enforcing" || orNil(row.Reason) != string(modelrouter.ReasonRated) || row.Late {
			t.Fatalf("routing = %+v (present %v); want considered in enforcing, rated, not late", row, ok)
		}

		// The cost-by-model readout reads the turn's model: the pick.
		if _, err := pool.Exec(ctx, `UPDATE turns SET cost_usd = 0.42 WHERE id = $1`, first.ID); err != nil {
			t.Fatal(err)
		}
		byModel, err := narvipg.NewTurnStore(pool).ListCostByModelInWindow(ctx, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true})
		if err != nil || len(byModel) != 1 || byModel[0].ModelID != xsPickModel {
			t.Fatalf("cost by model = %+v (err %v), want the turn's cost under the pick", byModel, err)
		}

		second := nextTurn(ctx, t, pool, sessionID, first.ID, nil)
		settle(ctx, t, rig.actor)
		assertRan(ctx, t, pool, rig, second.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)

		explicit := nextTurn(ctx, t, pool, sessionID, second.ID, func(p *sqlcgen.CreateTurnParams) { p.ModelID = strPtr(runtimeTestPiModel) })
		settle(ctx, t, rig.actor)
		assertRan(ctx, t, pool, rig, explicit.ID, runtimeTestPiModel, "", false, modelrouter.ModeEnforcing, modelrouter.TurnExplicitChoice)

		back := nextTurn(ctx, t, pool, sessionID, explicit.ID, nil)
		settle(ctx, t, rig.actor)
		assertRan(ctx, t, pool, rig, back.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
		if llm.callCount() != 1 {
			t.Fatalf("%d rating calls, want the session rated once", llm.callCount())
		}
	})

	t.Run("a pick that fell to the default names no model", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		p := routerParams()
		setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
		sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
		// M, which the version leaves unmapped: the default.
		llm := &routerLLM{answer: `{"XS":0,"S":0,"M":1,"L":0,"XL":0}`}
		rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
		settle(ctx, t, rig.actor)
		got := assertRan(ctx, t, pool, rig, first.ID, "", "", true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
		if orNil(got.RouterRanModel) != runtimeTestPiModel {
			t.Fatalf("the turn ran %s, want the runtime's default %s", orNil(got.RouterRanModel), runtimeTestPiModel)
		}
		if row, _ := readRouting(ctx, t, pool, sessionID); orNil(row.PickSource) != string(modelrouter.SourceDefault) || orNil(row.Level) != "M" {
			t.Fatalf("routing = level %s, source %s; want M, from the default", orNil(row.Level), orNil(row.PickSource))
		}
	})

	t.Run("the trigger and the session both read enforcing", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			trigger, session modelrouter.Mode
			wantReason       modelrouter.TurnReason
		}{
			{name: "a session considered in shadow", trigger: modelrouter.ModeEnforcing, session: modelrouter.ModeShadow, wantReason: modelrouter.TurnDecidedInShadow},
			{name: "the trigger back at shadow", trigger: modelrouter.ModeShadow, session: modelrouter.ModeEnforcing, wantReason: modelrouter.TurnSessionPick},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				pool := newTestPool(t)
				p := routerParams()
				// Set as at a deployment's start: never changed since.
				versionID := setRouter(ctx, t, pool, tc.trigger, &p)
				sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
				if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, mode_generation, parameters_id, rater_model, rating_started_at, reason, decided_at, level, pick_model, pick_effort, pick_source)
					VALUES ($1, $2, `+triggerGeneration+`, $3, 'anthropic/rater-small', now(), 'rated', now(), 'XS', $4, $5, 'level')`, sessionID, string(tc.session), versionID, xsPickModel, xsPickEffort); err != nil {
					t.Fatalf("seed the decision: %v", err)
				}
				rig := newRouterRig(ctx, t, pool, sessionID, &routerLLM{answer: xsAnswer}, platform.DefaultTimeouts())
				settle(ctx, t, rig.actor)
				assertRan(ctx, t, pool, rig, first.ID, "", "", false, tc.trigger, tc.wantReason)
			})
		}
	})

	t.Run("the dispatch gate checks the pick", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		p := routerParams()
		versionID := setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
		sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
		// The session was decided on a model pi's catalogue no longer
		// lists (a pin moved since).
		const gone = "anthropic/claude-gone-1"
		if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, mode_generation, parameters_id, rater_model, rating_started_at, reason, decided_at, level, pick_model, pick_effort, pick_source)
			VALUES ($1, 'enforcing', `+triggerGeneration+`, $2, 'anthropic/rater-small', now(), 'rated', now(), 'XS', $3, 'low', 'level')`, sessionID, versionID, gone); err != nil {
			t.Fatalf("seed the decision: %v", err)
		}
		llm := &routerLLM{answer: xsAnswer}
		rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
		settle(ctx, t, rig.actor)

		got, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid || orNil(got.ModelID) != gone || got.RouterApplied == nil || !*got.RouterApplied {
			t.Fatalf("turn = %s, dispatched %v, model %s, applied %v; want refused before it started, on the pick", got.Status, got.DispatchedAt.Valid, orNil(got.ModelID), got.RouterApplied)
		}
		if rig.commander.callCount() != 0 || llm.callCount() != 0 {
			t.Fatalf("%d commands sent, %d rating calls; want nothing sent and nothing rated", rig.commander.callCount(), llm.callCount())
		}
		if warnings := sessionWarnings(ctx, t, pool, sessionID); len(warnings) != 1 || !strings.Contains(warnings[0], gone) {
			t.Fatalf("session warnings = %q, want the refusal's, naming the pick %s", warnings, gone)
		}
	})
}

// TestModelRouter_FlipNeedsNoRestart (A8): with no restart, a flip to
// enforcing runs the sessions considered after it on their pick, while a
// session considered in shadow keeps running what it ran (decided_in_shadow);
// a flip back to shadow runs the next dispatched turn of every session on
// what it would have run; and a session considered before the trigger
// last turned to enforcing never changes model for it.
func TestModelRouter_FlipNeedsNoRestart(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)

	shadowed, shadowedFirst := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	llm := &routerLLM{answer: xsAnswer}
	rig := newRouterRig(ctx, t, pool, shadowed, llm, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)
	assertRan(ctx, t, pool, rig, shadowedFirst.ID, "", "", false, modelrouter.ModeShadow, modelrouter.TurnSessionPick)
	waitDecided(ctx, t, pool, shadowed)

	flipRouter(ctx, t, pool, modelrouter.ModeEnforcing)
	shadowedNext := nextTurn(ctx, t, pool, shadowed, shadowedFirst.ID, nil)
	settle(ctx, t, rig.actor)
	got := assertRan(ctx, t, pool, rig, shadowedNext.ID, "", "", false, modelrouter.ModeEnforcing, modelrouter.TurnDecidedInShadow)
	if orNil(got.RouterPickModel) != xsPickModel {
		t.Fatalf("a turn decided in shadow records pick %s, want what the session would run, %s", orNil(got.RouterPickModel), xsPickModel)
	}

	enforced, enforcedFirst := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	enforcedActor, err := rig.registry.GetOrSpawn(ctx, enforced)
	if err != nil {
		t.Fatal(err)
	}
	settle(ctx, t, enforcedActor)
	assertRan(ctx, t, pool, rig, enforcedFirst.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)

	flipRouter(ctx, t, pool, modelrouter.ModeShadow)
	enforcedNext := nextTurn(ctx, t, pool, enforced, enforcedFirst.ID, nil)
	settle(ctx, t, enforcedActor)
	assertRan(ctx, t, pool, rig, enforcedNext.ID, "", "", false, modelrouter.ModeShadow, modelrouter.TurnSessionPick)

	flipRouter(ctx, t, pool, modelrouter.ModeEnforcing)
	enforcedLast := nextTurn(ctx, t, pool, enforced, enforcedNext.ID, nil)
	settle(ctx, t, enforcedActor)
	assertRan(ctx, t, pool, rig, enforcedLast.ID, "", "", false, modelrouter.ModeEnforcing, modelrouter.TurnDecidedInShadow)

	if llm.callCount() != 2 {
		t.Fatalf("%d rating calls, want each session rated once", llm.callCount())
	}
}

// TestModelRouter_EnforcingFirstTurnWaitsAtMostTheGrace (A6): in
// enforcing, the session's first turn, its sandbox ready, waits for the
// decision: sent at once when the answer comes within the grace, on the
// rated pick; sent at the deadline, on the no-rating level's pick, when it
// never comes; and a later turn never waits. While it waits, the session's
// dispatch timer is armed for the deadline, for an actor taking it over.
func TestModelRouter_EnforcingFirstTurnWaitsAtMostTheGrace(t *testing.T) {
	t.Run("an answer within the grace", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		p := routerParams()
		setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
		sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
		timeouts := platform.DefaultTimeouts()
		timeouts.ModelRouterRatingGrace = 5 * time.Second
		llm := &routerLLM{answer: xsAnswer, release: make(chan struct{})}
		rig := newRouterRig(ctx, t, pool, sessionID, llm, timeouts)
		settle(ctx, t, rig.actor)

		held, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
		if err != nil || held.Status != sqlcgen.TurnStatusPending || rig.commander.callCount() != 0 {
			t.Fatalf("before the answer: turn %s (err %v), %d commands sent; want the turn held, nothing sent", held.Status, err, rig.commander.callCount())
		}
		var armedForDeadline bool
		if err := pool.QueryRow(ctx, `SELECT abs(extract(epoch FROM t.fires_at - (r.ready_at + interval '5 seconds'))) < 0.5
			FROM session_timers t JOIN session_routing r ON r.session_id = t.session_id
			WHERE t.session_id = $1 AND t.name = 'dispatch'`, sessionID).Scan(&armedForDeadline); err != nil || !armedForDeadline {
			t.Fatalf("the dispatch timer armed for the deadline = %v (err %v), want it armed at ready plus the grace", armedForDeadline, err)
		}

		released := time.Now()
		close(llm.release)
		assertRan(ctx, t, pool, rig, first.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
		if waited := time.Since(released); waited > 2500*time.Millisecond {
			t.Fatalf("the turn was sent %v after the answer, want at once, well before the 5 s deadline", waited)
		}
		row, _ := readRouting(ctx, t, pool, sessionID)
		if orNil(row.Reason) != string(modelrouter.ReasonRated) || row.Late || !row.ReadyAt.Valid || row.DecidedAt.Time.Sub(row.ReadyAt.Time) >= 5*time.Second {
			t.Fatalf("routing = reason %s, late %v, decided %v after ready; want rated, not late, before the deadline", orNil(row.Reason), row.Late, row.DecidedAt.Time.Sub(row.ReadyAt.Time))
		}

		// Well within the first turn's grace, the next turn is sent by the
		// round its creation asks for, never held.
		next := nextTurn(ctx, t, pool, sessionID, first.ID, nil)
		settle(ctx, t, rig.actor)
		if got, err := narvipg.NewTurnStore(pool).Get(ctx, next.ID); err != nil || !got.DispatchedAt.Valid {
			t.Fatalf("a later turn after its round = dispatched %v (err %v), want sent at once", got.DispatchedAt.Valid, err)
		}
		assertRan(ctx, t, pool, rig, next.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
	})

	t.Run("no answer", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		p := routerParams()
		setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
		sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
		timeouts := platform.DefaultTimeouts()
		timeouts.ModelRouterRatingGrace = 300 * time.Millisecond
		// A rater that never answers within the test.
		llm := &routerLLM{answer: xsAnswer, release: make(chan struct{})}
		rig := newRouterRig(ctx, t, pool, sessionID, llm, timeouts)
		started := time.Now()
		settle(ctx, t, rig.actor)

		assertRan(ctx, t, pool, rig, first.ID, lPickModel, lPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
		if sent := time.Since(started); sent > 3*time.Second {
			t.Fatalf("the turn was sent %v after its round, want at the 300 ms deadline", sent)
		}
		row, _ := readRouting(ctx, t, pool, sessionID)
		waited := row.DecidedAt.Time.Sub(row.ReadyAt.Time)
		if orNil(row.Reason) != string(modelrouter.ReasonRatingLate) || row.AnsweredAt.Valid || waited < 300*time.Millisecond || waited > 3*time.Second {
			t.Fatalf("routing = reason %s, answered %v, decided %v after ready; want late, unanswered, at the deadline", orNil(row.Reason), row.AnsweredAt.Valid, waited)
		}
	})
}

// TestModelRouter_EnforcingPastTheDeadlineDecidesBeforeSending (A6): a
// round that finds the first turn's deadline passed with no answer, its
// actor's own deadline still far (lost, as when the dispatch timer brings
// a new actor), decides the session late itself and sends the turn on that
// pick, never on the model it would have run.
func TestModelRouter_EnforcingPastTheDeadlineDecidesBeforeSending(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	versionID := setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	// A rating started just now and in flight: the actor's deadline is the
	// call's whole bound away.
	if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, mode_generation, parameters_id, rater_model, rating_started_at) VALUES ($1, 'enforcing', `+triggerGeneration+`, $2, 'anthropic/rater-small', now())`, sessionID, versionID); err != nil {
		t.Fatalf("seed a rating in flight: %v", err)
	}
	llm := &routerLLM{answer: xsAnswer}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	if _, err := pool.Exec(ctx, `UPDATE session_routing SET ready_at = now() - interval '1 hour' WHERE session_id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	settle(ctx, t, rig.actor)
	assertRan(ctx, t, pool, rig, first.ID, lPickModel, lPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
	if row, _ := readRouting(ctx, t, pool, sessionID); orNil(row.Reason) != string(modelrouter.ReasonRatingLate) || llm.callCount() != 0 {
		t.Fatalf("routing reason %s, %d rating calls; want decided late, nothing rated again", orNil(row.Reason), llm.callCount())
	}
}

// TestModelRouter_EnforcingTakeoverDecidesAtOnce (A6): an actor taking over
// a session considered in enforcing whose first turn's deadline passed
// with no answer decides it at once, with no new turn and before the
// rating's own bound, and sends the turn on that pick.
func TestModelRouter_EnforcingTakeoverDecidesAtOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	versionID := setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, mode_generation, parameters_id, rater_model, rating_started_at, ready_at) VALUES ($1, 'enforcing', `+triggerGeneration+`, $2, 'anthropic/rater-small', now(), now() - interval '1 hour')`, sessionID, versionID); err != nil {
		t.Fatalf("seed a held first turn: %v", err)
	}
	llm := &routerLLM{answer: xsAnswer}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	// No round is asked for: the new actor's own deadline decides.
	row := waitDecidedWithin(ctx, t, pool, sessionID, 3*time.Second)
	if orNil(row.Reason) != string(modelrouter.ReasonRatingLate) {
		t.Fatalf("routing reason %s, want decided late", orNil(row.Reason))
	}
	assertRan(ctx, t, pool, rig, first.ID, lPickModel, lPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
}

// waitDecidedWithin waits at most within for the session's decision.
func waitDecidedWithin(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, within time.Duration) sqlcgen.SessionRouting {
	t.Helper()
	var row sqlcgen.SessionRouting
	waitUntil(t, within, func() bool {
		got, ok := readRouting(ctx, t, pool, sessionID)
		row = got
		return ok && got.DecidedAt.Valid
	})
	return row
}

// TestModelRouter_PickTakenBackWhenEnforcingEnds (A8): a pick written onto
// a pending turn whose round sent nothing (its sandbox was gone) is taken
// back when the trigger leaves enforcing before the turn is sent: the turn
// runs what it would have run.
func TestModelRouter_PickTakenBackWhenEnforcingEnds(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	llm := &routerLLM{answer: xsAnswer}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)
	assertRan(ctx, t, pool, rig, first.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)

	// The sandbox is gone: the next turn's round writes the pick and plans
	// a spawn, sending nothing.
	if _, err := narvipg.NewSandboxStore(pool).UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: sessionID, Status: sqlcgen.SandboxStatusStopped}); err != nil {
		t.Fatal(err)
	}
	next := nextTurn(ctx, t, pool, sessionID, first.ID, nil)
	settle(ctx, t, rig.actor)
	pending, err := narvipg.NewTurnStore(pool).Get(ctx, next.ID)
	if err != nil || pending.DispatchedAt.Valid || orNil(pending.ModelID) != xsPickModel || pending.RouterApplied == nil || !*pending.RouterApplied {
		t.Fatalf("the pending turn = dispatched %v, model %s, applied %v (err %v); want pending, carrying the pick", pending.DispatchedAt.Valid, orNil(pending.ModelID), pending.RouterApplied, err)
	}

	flipRouter(ctx, t, pool, modelrouter.ModeShadow)
	sandboxes := narvipg.NewSandboxStore(pool)
	if _, err := sandboxes.UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: sessionID, Status: sqlcgen.SandboxStatusReady}); err != nil {
		t.Fatal(err)
	}
	markRepoHooksCapable(ctx, t, pool, sessionID)
	stateGenRuntime(ctx, t, pool, sessionID, string(agentruntime.Pi))
	settle(ctx, t, rig.actor)
	assertRan(ctx, t, pool, rig, next.ID, "", "", false, modelrouter.ModeShadow, modelrouter.TurnSessionPick)
}

// TestModelRouter_EnforcingFailureFailsTheRound (S5): in enforcing, the
// pick's write and the first turn's hold are the dispatch gate's inputs: a
// write of theirs that fails fails the round, which sends nothing, never
// the turn on the model it would have run; once the failure clears, the
// next round sends it on the pick. The hold fails the very round that
// considers the session (its sandbox is ready), so nothing is rated until
// it clears.
func TestModelRouter_EnforcingFailureFailsTheRound(t *testing.T) {
	for _, tc := range []struct {
		name, table, when string
		rated             int
	}{
		{name: "the pick's write", table: "turns", when: "NEW.router_applied IS TRUE AND OLD.router_applied IS NULL", rated: 1},
		{name: "the hold's record", table: "session_routing", when: "NEW.ready_at IS NOT NULL AND OLD.ready_at IS NULL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			p := routerParams()
			setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
			sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
			for _, stmt := range []string{
				`CREATE OR REPLACE FUNCTION router_test_fail_enforcing() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF ` + tc.when + ` THEN RAISE EXCEPTION 'injected router failure'; END IF; RETURN NEW; END $$`,
				`CREATE TRIGGER router_test_fail_enforcing BEFORE UPDATE ON ` + tc.table + ` FOR EACH ROW EXECUTE FUNCTION router_test_fail_enforcing()`,
			} {
				if _, err := pool.Exec(ctx, stmt); err != nil {
					t.Fatalf("inject the failure: %v", err)
				}
			}
			dropFailure := func() {
				_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS router_test_fail_enforcing ON `+tc.table)
				_, _ = pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS router_test_fail_enforcing()`)
			}
			t.Cleanup(dropFailure)
			llm := &routerLLM{answer: xsAnswer}
			rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
			settle(ctx, t, rig.actor)
			waitUntil(t, 10*time.Second, func() bool { return llm.callCount() == tc.rated })
			barrier(ctx, t, rig.actor)
			if _, ok := readRouting(ctx, t, pool, sessionID); ok != (tc.rated == 1) {
				t.Fatalf("routing present %v with the failure, want %v", ok, tc.rated == 1)
			}

			got, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
			if err != nil || got.Status != sqlcgen.TurnStatusPending || got.ModelID != nil || rig.commander.callCount() != 0 {
				t.Fatalf("with the failure: turn %s, model %s (err %v), %d commands sent; want the turn pending, nothing sent", got.Status, orNil(got.ModelID), err, rig.commander.callCount())
			}

			dropFailure()
			settle(ctx, t, rig.actor)
			assertRan(ctx, t, pool, rig, first.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
		})
	}
}

// TestModelRouter_EnforcingSecondRoundKeepsTheHold (A6): while the first
// turn waits for the decision, a second round (a sandbox frame, the
// dispatch timer, a turn queued) neither sends it nor decides the session
// late: only the deadline does that. The answer then sends it on the
// rated pick.
func TestModelRouter_EnforcingSecondRoundKeepsTheHold(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	timeouts := platform.DefaultTimeouts()
	timeouts.ModelRouterRatingGrace = 5 * time.Second
	llm := &routerLLM{answer: xsAnswer, release: make(chan struct{})}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, timeouts)
	settle(ctx, t, rig.actor)
	settle(ctx, t, rig.actor)
	settle(ctx, t, rig.actor)

	held, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
	if err != nil || held.Status != sqlcgen.TurnStatusPending || rig.commander.callCount() != 0 {
		t.Fatalf("after three rounds within the grace: turn %s, model %s (err %v), %d commands sent; want the turn held, nothing sent", held.Status, orNil(held.ModelID), err, rig.commander.callCount())
	}
	if row, ok := readRouting(ctx, t, pool, sessionID); !ok || row.DecidedAt.Valid {
		t.Fatalf("routing = decided %v, reason %s (present %v); want undecided while the grace runs", row.DecidedAt.Valid, orNil(row.Reason), ok)
	}
	close(llm.release)
	assertRan(ctx, t, pool, rig, first.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
}

// TestModelRouter_FlipDuringTheHoldReleasesTheFirstTurn (A8, S4): a flip
// out of enforcing while the first turn waits for the decision releases
// it at the answer or at the deadline, whichever comes first, as a flip
// applies at the next dispatched turn: the turn runs what it would have
// run, never later than the deadline it was held for. Nothing here reads
// the dispatch timer, which only the timer pump would: a turn left to it
// would wait for the pump's next read.
func TestModelRouter_FlipDuringTheHoldReleasesTheFirstTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		flip   modelrouter.Mode
		answer bool
	}{
		{name: "to shadow, the answer within the grace", flip: modelrouter.ModeShadow, answer: true},
		{name: "to shadow, no answer", flip: modelrouter.ModeShadow},
		{name: "to off, the answer within the grace", flip: modelrouter.ModeOff, answer: true},
		{name: "to off, no answer", flip: modelrouter.ModeOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			p := routerParams()
			setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
			sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
			timeouts := platform.DefaultTimeouts()
			// With an answer, a deadline far off, so the answer releases
			// the turn; with none, one second, so the deadline does.
			timeouts.ModelRouterRatingGrace = time.Second
			if tc.answer {
				timeouts.ModelRouterRatingGrace = 5 * time.Second
			}
			llm := &routerLLM{answer: xsAnswer, release: make(chan struct{})}
			rig := newRouterRig(ctx, t, pool, sessionID, llm, timeouts)
			settle(ctx, t, rig.actor)
			if held, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID); err != nil || held.Status != sqlcgen.TurnStatusPending || rig.commander.callCount() != 0 {
				t.Fatalf("before the flip: turn %s (err %v), %d commands sent; want the turn held", held.Status, err, rig.commander.callCount())
			}

			flipRouter(ctx, t, pool, tc.flip)
			if tc.answer {
				close(llm.release)
			}
			// Well before a timer pump's 5 s, and within the deadline (and
			// a margin) without an answer.
			waitUntil(t, 3*time.Second, func() bool {
				got, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID)
				return err == nil && got.DispatchedAt.Valid
			})
			if tc.flip == modelrouter.ModeShadow {
				assertRan(ctx, t, pool, rig, first.ID, "", "", false, modelrouter.ModeShadow, modelrouter.TurnSessionPick)
				return
			}
			// With the trigger off, the turn records nothing (S4).
			got := waitDispatched(ctx, t, pool, first.ID)
			sent := promptSentFor(ctx, t, pool, rig.commander, first.ID)
			if sent.Model != nil || sent.Effort != nil || got.ModelID != nil || got.RouterMode != nil || got.RouterApplied != nil {
				t.Fatalf("the turn sent model %s, effort %s, its own model %s, record mode %s; want what it would have run, nothing recorded", orNil(sent.Model), orNil(sent.Effort), orNil(got.ModelID), orNil(got.RouterMode))
			}
		})
	}
}

// TestModelRouter_ConsideredAcrossAFlipIsEnforced (A8): a dispatch round
// that began before a flip to enforcing and read the trigger once the flip
// had committed records the session at the trigger's generation it read,
// and routes it, though its considered_at (the round's start) precedes the
// flip's changed_at: the pick applies by the generation, not the instants.
func TestModelRouter_ConsideredAcrossAFlipIsEnforced(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	rig := newRouterRig(ctx, t, pool, sessionID, &routerLLM{answer: xsAnswer}, platform.DefaultTimeouts())
	barrier(ctx, t, rig.actor)

	// The round's transaction begins, then waits on the dispatch timer's
	// delete, its first write, while another transaction holds the table;
	// the flip commits meanwhile.
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.Background()) }()
	if _, err := blocker.Exec(ctx, `LOCK TABLE session_timers IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("hold the timers table: %v", err)
	}
	sendEnsureDispatched(ctx, t, rig.actor)
	waitUntil(t, 10*time.Second, func() bool {
		var waiting bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%DeleteSessionDispatchTimer%')`).Scan(&waiting)
		return err == nil && waiting
	})
	flipRouter(ctx, t, pool, modelrouter.ModeEnforcing)
	if err := blocker.Commit(ctx); err != nil {
		t.Fatalf("release the timers table: %v", err)
	}
	barrier(ctx, t, rig.actor)

	var straddled bool
	var mode string
	if err := pool.QueryRow(ctx, `SELECT r.considered_at < p.model_router_mode_changed_at, r.mode FROM session_routing r, platform_settings p WHERE r.session_id = $1 AND p.id = 1`, sessionID).Scan(&straddled, &mode); err != nil {
		t.Fatalf("read the consideration: %v", err)
	}
	if !straddled || mode != string(modelrouter.ModeEnforcing) {
		t.Fatalf("considered before the flip %v, in %s; want a round begun before the flip that read it", straddled, mode)
	}
	assertRan(ctx, t, pool, rig, first.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
}

// TestModelRouter_PersonalKeyAfterTheDecisionStopsThePick (S9, read at
// every turn): once the session's creator adds their own key for the
// pick's provider, a turn the pick would apply to names nothing and runs
// what it would have run without the router, recording why, its pick
// kept beside it; a pick written onto a pending turn before the key came
// is taken back. The router never moves spend onto a person's account. A
// pick that fell to the default moves none: it still applies.
func TestModelRouter_PersonalKeyAfterTheDecisionStopsThePick(t *testing.T) {
	for _, tc := range []struct {
		name string
		// pendingFirst: the next turn's round writes the pick and sends
		// nothing (its sandbox is gone) before the key is added.
		pendingFirst bool
		// toDefault: the rating's level is unmapped, so the pick is the
		// runtime's default, which the turn runs anyway.
		toDefault bool
	}{
		{name: "the next turn"},
		{name: "a pending turn already carrying the pick", pendingFirst: true},
		{name: "a pick that fell to the default", toDefault: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			p := routerParams()
			setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
			creator := createLinkedMember(ctx, t, pool, "router-later-key")
			sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{CreatedBy: creator}, agentruntime.Pi)
			answer, pickModel, pickEffort := xsAnswer, xsPickModel, xsPickEffort
			if tc.toDefault {
				// M, which the version leaves unmapped.
				answer, pickModel, pickEffort = `{"XS":0,"S":0,"M":1,"L":0,"XL":0}`, "", ""
			}
			rig := newRouterRig(ctx, t, pool, sessionID, &routerLLM{answer: answer}, platform.DefaultTimeouts())
			settle(ctx, t, rig.actor)
			assertRan(ctx, t, pool, rig, first.ID, pickModel, pickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)

			sandboxes := narvipg.NewSandboxStore(pool)
			if tc.pendingFirst {
				if _, err := sandboxes.UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: sessionID, Status: sqlcgen.SandboxStatusStopped}); err != nil {
					t.Fatal(err)
				}
			}
			next := nextTurn(ctx, t, pool, sessionID, first.ID, nil)
			if tc.pendingFirst {
				settle(ctx, t, rig.actor)
				pending, err := narvipg.NewTurnStore(pool).Get(ctx, next.ID)
				if err != nil || pending.DispatchedAt.Valid || orNil(pending.ModelID) != xsPickModel {
					t.Fatalf("the pending turn = dispatched %v, model %s (err %v); want pending, carrying the pick", pending.DispatchedAt.Valid, orNil(pending.ModelID), err)
				}
			}

			target := creator.String()
			if _, err := narvipg.NewProviderCredentialStore(pool).Create(ctx, sqlcgen.ProviderCredentialScopeUser, &target, sqlcgen.ProviderCredentialProviderAnthropic, []byte("opaque-personal-key")); err != nil {
				t.Fatalf("create the personal credential: %v", err)
			}
			if tc.pendingFirst {
				if _, err := sandboxes.UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: sessionID, Status: sqlcgen.SandboxStatusReady}); err != nil {
					t.Fatal(err)
				}
				markRepoHooksCapable(ctx, t, pool, sessionID)
				stateGenRuntime(ctx, t, pool, sessionID, string(agentruntime.Pi))
			}
			settle(ctx, t, rig.actor)
			if tc.toDefault {
				assertRan(ctx, t, pool, rig, next.ID, "", "", true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
				return
			}
			got := assertRan(ctx, t, pool, rig, next.ID, "", "", false, modelrouter.ModeEnforcing, modelrouter.TurnPersonalCredential)
			if orNil(got.RouterPickModel) != xsPickModel || orNil(got.RouterRanModel) != runtimeTestPiModel {
				t.Fatalf("the turn's record = pick %s, ran %s; want the pick kept beside the default it ran, %s", orNil(got.RouterPickModel), orNil(got.RouterRanModel), runtimeTestPiModel)
			}
		})
	}
}

// TestModelRouter_ReminderFollowsThePickWhileItApplies (§50.5, §36.2): a
// turn that ran on the pick and ended without the report its step
// requires is reminded by a turn naming nothing, so the reminder runs the
// pick only while it applies and its record never reads the pick as a
// person's choice: with the trigger still enforcing it runs the pick,
// applied; after a flip to shadow it runs what it would have run.
func TestModelRouter_ReminderFollowsThePickWhileItApplies(t *testing.T) {
	for _, tc := range []struct {
		name          string
		flip          modelrouter.Mode
		model, effort string
		applied       bool
		mode          modelrouter.Mode
	}{
		{name: "the trigger still enforcing", model: xsPickModel, effort: xsPickEffort, applied: true, mode: modelrouter.ModeEnforcing},
		{name: "after a flip to shadow", flip: modelrouter.ModeShadow, mode: modelrouter.ModeShadow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			p := routerParams()
			setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
			sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
			rig := newRouterRig(ctx, t, pool, sessionID, &routerLLM{answer: xsAnswer}, platform.DefaultTimeouts())
			settle(ctx, t, rig.actor)
			assertRan(ctx, t, pool, rig, first.ID, xsPickModel, xsPickEffort, true, modelrouter.ModeEnforcing, modelrouter.TurnSessionPick)
			attachMandatedStep(ctx, t, pool, sessionID, first.ID)

			if tc.flip != "" {
				flipRouter(ctx, t, pool, tc.flip)
			}
			ending := &artifactRig{pool: pool, sessionID: sessionID, turnID: first.ID, actor: rig.actor, turns: narvipg.NewTurnStore(pool)}
			ending.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
			reminders := ending.followUps(ctx, t)
			if len(reminders) != 1 {
				t.Fatalf("%d reminders, want the step's report asked for once", len(reminders))
			}
			finishSnapshot(ctx, t, pool, rig.actor, sessionID)
			settle(ctx, t, rig.actor)
			assertRan(ctx, t, pool, rig, reminders[0].ID, tc.model, tc.effort, tc.applied, tc.mode, modelrouter.TurnSessionPick)
		})
	}
}

// finishSnapshot answers the snapshot a turn's end asked of the session's
// sandbox (gen 1), as the sandbox does, so its next turn can be sent.
func finishSnapshot(ctx context.Context, t *testing.T, pool *pgxpool.Pool, a *Actor, sessionID pgtype.UUID) {
	t.Helper()
	var pending *string
	waitUntil(t, 10*time.Second, func() bool {
		err := pool.QueryRow(ctx, `SELECT pending_snapshot_message_id FROM sandboxes WHERE session_id = $1`, sessionID).Scan(&pending)
		return err == nil && pending != nil
	})
	id := "sr-" + *pending
	raw := json.RawMessage(`{"type":"snapshot_ready","messageId":"` + id + `","sessionId":"` + sessionID.String() + `","gen":1,"ackId":"snapshot_ready:` + id + `","snapshotId":"snap-` + *pending + `","commandMessageId":"` + *pending + `"}`)
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{Type: "snapshot_ready", Gen: 1, MessageID: id, Raw: raw})
	barrier(ctx, t, a)
}

// attachMandatedStep makes turnID the attempt of a one-step workflow whose
// step requires an outcome report (§36.2).
func attachMandatedStep(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID, turnID pgtype.UUID) {
	t.Helper()
	var defID, stepID pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_definitions (lane, name, is_built_in, version) VALUES ('request', 'test-router-reminder', false, 1) RETURNING id`).Scan(&defID); err != nil {
		t.Fatalf("insert the definition: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO workflow_step_definitions (workflow_definition_id, step_order, kind, prompt_template, requires_outcome) VALUES ($1, 1, 'agent', 'Audit: {{prompt}}', true) RETURNING id`, defID).Scan(&stepID); err != nil {
		t.Fatalf("insert the step: %v", err)
	}
	workflows := narvipg.NewWorkflowStore(pool)
	run, err := workflows.CreateRun(ctx, sessionID, "request", defID, 1)
	if err != nil {
		t.Fatalf("create the run: %v", err)
	}
	stepRun, err := workflows.CreateStepRun(ctx, run.ID, stepID)
	if err != nil {
		t.Fatalf("create the attempt: %v", err)
	}
	if err := workflows.AttachTurn(ctx, stepRun.ID, turnID); err != nil {
		t.Fatalf("attach the turn: %v", err)
	}
}
