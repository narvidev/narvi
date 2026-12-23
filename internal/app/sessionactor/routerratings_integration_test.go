//go:build integration

package sessionactor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appmodelrouter "github.com/narvidev/narvi/internal/app/modelrouter"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// ratingsCounted reads model_router_ratings_total by "mode outcome".
func ratingsCounted(t *testing.T) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, mode := range ratedModes {
		for _, outcome := range modelrouter.RatingOutcomes() {
			out[string(mode)+" "+string(outcome)] = metrictest.SumFrom(t, otelReader, "model_router_ratings_total", metrictest.Attrs{"mode": string(mode), "outcome": string(outcome)})
		}
	}
	return out
}

// ratingsSince is what was counted after before, the series that moved
// alone.
func ratingsSince(t *testing.T, before map[string]int64) map[string]int64 {
	t.Helper()
	moved := map[string]int64{}
	for series, n := range ratingsCounted(t) {
		if n != before[series] {
			moved[series] = n - before[series]
		}
	}
	return moved
}

// assertRatings waits until something was counted after before, and fails
// unless it is want alone; with no want, it fails if anything was.
func assertRatings(t *testing.T, before map[string]int64, when string, want map[string]int64) {
	t.Helper()
	if len(want) > 0 {
		waitUntil(t, 10*time.Second, func() bool { return len(ratingsSince(t, before)) > 0 })
	}
	if got := ratingsSince(t, before); !maps.Equal(got, want) {
		t.Errorf("%s: model_router_ratings_total moved by %v, want %v", when, got, want)
	}
}

// refuseRouterDecisions fails the commit of every transaction that decides
// a session's routing, after every write of it has run, until allow is
// called. attempts is how many were refused: a sequence is not rolled back.
func refuseRouterDecisions(ctx context.Context, t *testing.T, pool *pgxpool.Pool) (attempts func() int, allow func()) {
	t.Helper()
	fn := "refuse_decision_" + uuid.NewString()[:8]
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
CREATE SEQUENCE %[1]s_seq;
CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.decided_at IS NOT NULL THEN
    PERFORM nextval('%[1]s_seq');
    RAISE EXCEPTION 'this decision does not commit';
  END IF;
  RETURN NEW;
END $$;
CREATE CONSTRAINT TRIGGER %[1]s AFTER INSERT OR UPDATE ON session_routing DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION %[1]s();`, fn)); err != nil {
		t.Fatalf("install the failing trigger: %v", err)
	}
	attempts = func() int {
		var n int
		if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM %s_seq`, fn)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	return attempts, func() {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER %[1]s ON session_routing; DROP FUNCTION %[1]s(); DROP SEQUENCE %[1]s_seq;`, fn)); err != nil {
			t.Fatalf("drop the failing trigger: %v", err)
		}
	}
}

// TestRouterRatings_EachOutcomeCountsOnce: a routed session counts one
// rating, by how it came out and by the trigger it was considered under,
// whichever of the answer, the deadline or the absence of a rater decides
// it; an answer that comes after a late decision adds nothing.
func TestRouterRatings_EachOutcomeCountsOnce(t *testing.T) {
	uncalibrated := routerParams()
	uncalibrated.Calibration = nil
	for _, tc := range []struct {
		name    string
		params  modelrouter.Parameters
		llm     func() *routerLLM
		outcome modelrouter.RatingOutcome
	}{
		{"an answer in time", routerParams(), func() *routerLLM { return &routerLLM{answer: xsAnswer} }, modelrouter.OutcomeOK},
		{"an answer no factor calibrates", uncalibrated, func() *routerLLM { return &routerLLM{answer: xsAnswer} }, modelrouter.OutcomeOK},
		{"an answer that is no distribution", routerParams(), func() *routerLLM { return &routerLLM{answer: `{"XS":1,"S":1,"M":1,"L":1,"XL":1}`} }, modelrouter.OutcomeInvalid},
		{"a call that fails", routerParams(), func() *routerLLM { return &routerLLM{err: errors.New("no route to the provider")} }, modelrouter.OutcomeFailed},
		{"a silent rater", routerParams(), func() *routerLLM { return &routerLLM{answer: xsAnswer, release: make(chan struct{})} }, modelrouter.OutcomeLate},
		{"no rater", routerParams(), func() *routerLLM { return nil }, modelrouter.OutcomeFailed},
	} {
		for _, mode := range ratedModes {
			t.Run(tc.name+", "+string(mode), func(t *testing.T) {
				ctx := context.Background()
				pool := newTestPool(t)
				params := tc.params
				setRouter(ctx, t, pool, mode, &params)
				sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
				llm := tc.llm()
				timeouts := platform.DefaultTimeouts()
				if tc.outcome == modelrouter.OutcomeLate {
					timeouts = shortRouterTimeouts()
				}
				before := ratingsCounted(t)
				var rig *holdRig
				if llm == nil {
					rig = newRouterRig(ctx, t, pool, sessionID, nil, timeouts)
				} else {
					rig = newRouterRig(ctx, t, pool, sessionID, llm, timeouts)
				}
				settle(ctx, t, rig.actor)
				waitDecided(ctx, t, pool, sessionID)
				want := map[string]int64{string(mode) + " " + string(tc.outcome): 1}
				assertRatings(t, before, "once decided", want)

				// The late answer of a session already decided, and every
				// round after it, add nothing.
				if err := rig.actor.Send(ctx, RatingAnswered{Outcome: appmodelrouter.RateOutcome{Status: modelrouter.RatingAnswered, Raw: map[modelrouter.Level]float64{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}}}); err != nil {
					t.Fatal(err)
				}
				if err := rig.actor.Send(ctx, routerDeadlinePassed{}); err != nil {
					t.Fatal(err)
				}
				waitDispatched(ctx, t, pool, first.ID)
				settle(ctx, t, rig.actor)
				assertRatings(t, before, "after a second answer, the deadline and another round", want)
			})
		}
	}
}

// TestRouterRatings_TakeoverCountsTheSessionsMode: an actor that takes over
// a session whose rating was lost decides it late, and counts it under the
// trigger the session was considered under, not the one in force since.
func TestRouterRatings_TakeoverCountsTheSessionsMode(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	versionID := setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, parameters_id, rater_model, rating_started_at) VALUES ($1, 'shadow', $2, 'anthropic/rater-small', now() - interval '1 hour')`, sessionID, versionID); err != nil {
		t.Fatalf("seed a lost rating: %v", err)
	}
	before := ratingsCounted(t)
	rig := newRouterRig(ctx, t, pool, sessionID, &routerLLM{answer: xsAnswer}, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)
	assertDecidedLateInShadow(ctx, t, pool, sessionID)
	waitDispatched(ctx, t, pool, first.ID)
	assertRatings(t, before, "a shadow session taken over once the trigger enforces", map[string]int64{"shadow late": 1})
}

// assertDecidedLateInShadow: the session is decided late, and still reads
// the trigger it was considered under.
func assertDecidedLateInShadow(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	if row := waitDecided(ctx, t, pool, sessionID); orNil(row.Reason) != string(modelrouter.ReasonRatingLate) || row.Mode != string(modelrouter.ModeShadow) {
		t.Fatalf("routing = reason %s in %s, want decided late in shadow", orNil(row.Reason), row.Mode)
	}
}

// TestRouterRatings_NotCountedUntilTheDecisionCommits: a decision whose
// transaction fails at its commit counts nothing, and the one that commits
// counts once, for a decision made in a transaction of its own (the
// deadline's) and for one made inside the consideration, whose count
// travels with it (no rater).
func TestRouterRatings_NotCountedUntilTheDecisionCommits(t *testing.T) {
	t.Run("at the deadline", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		p := routerParams()
		versionID := setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
		sessionID, _ := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
		if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, parameters_id, rater_model, rating_started_at) VALUES ($1, 'shadow', $2, 'anthropic/rater-small', now())`, sessionID, versionID); err != nil {
			t.Fatalf("seed a rating in flight: %v", err)
		}
		rig := newRouterRig(ctx, t, pool, sessionID, &routerLLM{answer: xsAnswer}, platform.DefaultTimeouts())
		settle(ctx, t, rig.actor)
		if _, err := pool.Exec(ctx, `UPDATE session_routing SET rating_started_at = now() - interval '1 hour' WHERE session_id = $1`, sessionID); err != nil {
			t.Fatal(err)
		}
		before := ratingsCounted(t)
		attempts, allow := refuseRouterDecisions(ctx, t, pool)
		deadline := func() {
			t.Helper()
			if err := rig.actor.Send(ctx, routerDeadlinePassed{}); err != nil {
				t.Fatal(err)
			}
			barrier(ctx, t, rig.actor)
		}
		deadline()
		if n := attempts(); n != 1 {
			t.Fatalf("%d decisions refused, want 1", n)
		}
		assertRatings(t, before, "the decision's commit fails", nil)
		allow()
		deadline()
		waitDecided(ctx, t, pool, sessionID)
		assertRatings(t, before, "the decision commits", map[string]int64{"shadow late": 1})
	})

	t.Run("in the consideration", func(t *testing.T) {
		ctx := context.Background()
		pool := newTestPool(t)
		p := routerParams()
		setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
		sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
		before := ratingsCounted(t)
		attempts, allow := refuseRouterDecisions(ctx, t, pool)
		rig := newRouterRig(ctx, t, pool, sessionID, nil, platform.DefaultTimeouts())
		settle(ctx, t, rig.actor)
		if n := attempts(); n == 0 {
			t.Fatal("no decision was refused")
		}
		if got, err := narvipg.NewTurnStore(pool).Get(ctx, first.ID); err != nil || got.DispatchedAt.Valid {
			t.Fatalf("the turn was dispatched (err %v) by an evaluation that did not commit", err)
		}
		assertRatings(t, before, "the evaluation's commit fails", nil)
		allow()
		settle(ctx, t, rig.actor)
		waitDispatched(ctx, t, pool, first.ID)
		assertRatings(t, before, "the evaluation commits", map[string]int64{"enforcing failed": 1})
	})
}

// TestRouterRatings_ARolledBackConsiderationCountsNothing: a consideration
// rolled back alone, inside an evaluation that commits, decided nothing: it
// counts nothing, then or at any later commit of the actor's.
func TestRouterRatings_ARolledBackConsiderationCountsNothing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeEnforcing, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	// The decision is written, and what the consideration writes last, the
	// pick onto the session's turns, fails: the one statement on turns that
	// finds a session decided in its own transaction. Once the savepoint is
	// rolled back none does, so the turn is dispatched.
	for _, stmt := range []string{
		`CREATE FUNCTION router_test_fail_fill() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF EXISTS (SELECT 1 FROM session_routing WHERE decided_at = now()) THEN RAISE EXCEPTION 'injected consideration failure'; END IF;
			RETURN NULL; END $$`,
		`CREATE TRIGGER router_test_fail_fill AFTER UPDATE ON turns FOR EACH STATEMENT EXECUTE FUNCTION router_test_fail_fill()`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("inject the failure: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS router_test_fail_fill ON turns; DROP FUNCTION IF EXISTS router_test_fail_fill()`)
	})
	logs := captureDefaultLoggerLocked(t)
	before := ratingsCounted(t)
	rig := newRouterRig(ctx, t, pool, sessionID, nil, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)
	waitDispatched(ctx, t, pool, first.ID)
	if _, ok := readRouting(ctx, t, pool, sessionID); ok {
		t.Fatal("a consideration was written despite the failure")
	}
	if line := logs.entry(t, "sessionactor: the model router could not consider the session; its turns run as they would anyway"); !strings.Contains(fmt.Sprint(line["error"]), "write the pick onto the session's turns") {
		t.Fatalf("the consideration failed on %v, want on the pick's write, after the decision", line["error"])
	}
	settle(ctx, t, rig.actor)
	assertRatings(t, before, "the consideration was rolled back alone", nil)
}

// TestRouterRatings_OffCountsNothing: with the trigger off, no session is
// rated; turned off with a rating in flight, neither its answer nor its
// deadline decides the session, so neither counts.
func TestRouterRatings_OffCountsNothing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	versionID := setRouter(ctx, t, pool, modelrouter.ModeOff, &p)
	sessionID, first := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	before := ratingsCounted(t)
	rig := newRouterRig(ctx, t, pool, sessionID, &routerLLM{answer: xsAnswer}, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)
	waitDispatched(ctx, t, pool, first.ID)
	if _, err := pool.Exec(ctx, `INSERT INTO session_routing (session_id, mode, parameters_id, rater_model, rating_started_at) VALUES ($1, 'enforcing', $2, 'anthropic/rater-small', now() - interval '1 hour')`, sessionID, versionID); err != nil {
		t.Fatalf("seed a rating in flight: %v", err)
	}
	for _, cmd := range []Command{RatingAnswered{Outcome: appmodelrouter.RateOutcome{Status: modelrouter.RatingFailed}}, routerDeadlinePassed{}} {
		if err := rig.actor.Send(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	barrier(ctx, t, rig.actor)
	assertRatings(t, before, "with the trigger off", nil)
}

// TestRouterRatings_AFailedCallSaysWhy: the line a failed call logs carries
// the port's code, the rater's model and nothing of the request or of the
// provider's answer.
func TestRouterRatings_AFailedCallSaysWhy(t *testing.T) {
	const marker = "MARKER-of-the-provider"
	ctx := context.Background()
	pool := newTestPool(t)
	p := routerParams()
	setRouter(ctx, t, pool, modelrouter.ModeShadow, &p)
	sessionID, _ := routerSession(ctx, t, pool, sqlcgen.CreateSessionParams{}, agentruntime.Pi)
	logs := captureDefaultLoggerLocked(t)
	llm := &routerLLM{err: &ports.LLMError{Code: ports.CodeAPIError, Err: errors.New(marker)}}
	rig := newRouterRig(ctx, t, pool, sessionID, llm, platform.DefaultTimeouts())
	settle(ctx, t, rig.actor)
	waitDecided(ctx, t, pool, sessionID)

	line := logs.entry(t, "sessionactor: the model router's rating call failed; the session is decided without one")
	if line["code"] != string(ports.CodeAPIError) || line["rater_model"] != "anthropic/rater-small" || line["level"] != "WARN" || line["session_id"] != sessionID.String() {
		t.Errorf("line = %v, want the code %s, the rater's model and the session, at WARN", line, ports.CodeAPIError)
	}
	if text := fmt.Sprint(line); strings.Contains(text, marker) || strings.Contains(text, "Rename the flag") {
		t.Errorf("the line carries the provider's words or the prompt: %s", text)
	}
}
