//go:build integration

package sessionactor

// This file proves technical plan §51.3's counts through the actor's real
// entry points: a turn's end on turn_end_total under its outcome, reason
// and runtime, counted once its transaction has committed and never for a
// transaction that failed; and a step's spend on turn_spend_usd_total and
// turn_unpriced_steps_total, counted once however often a reconnect
// replays the step. Every assertion is a delta on the process-wide
// otelReader (contractdrift_integration_test.go), read before and after.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
)

// metricAttrs are the attributes a data point must carry, all of them.
type metricAttrs map[string]string

// readMetricSum sums the data points of the narvi/sessionactor meter's
// counter name that carry every attribute of want, an Int64 or a Float64
// counter alike.
func readMetricSum(ctx context.Context, t *testing.T, name string, want metricAttrs) float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := otelReader.Collect(ctx, &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	matches := func(set attribute.Set) bool {
		for k, v := range want {
			got, ok := set.Value(attribute.Key(k))
			if !ok || got.AsString() != v {
				return false
			}
		}
		return true
	}
	var total float64
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != meterName {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					if matches(dp.Attributes) {
						total += float64(dp.Value)
					}
				}
			case metricdata.Sum[float64]:
				for _, dp := range data.DataPoints {
					if matches(dp.Attributes) {
						total += dp.Value
					}
				}
			default:
				t.Fatalf("%s metric data = %T, want a sum", name, m.Data)
			}
		}
	}
	return total
}

// sameUSD compares two amounts to the hundredth of a cent: a delta between
// two running float sums is exact to no last digit.
func sameUSD(got, want float64) bool { return math.Abs(got-want) < 1e-4 }

// turnEndRig is a session with a sandbox, one processing turn recorded as
// dispatched to a runtime, and its live actor, on a deployment whose pi
// default model is runtimeTestPiModel.
type turnEndRig struct {
	pool      *pgxpool.Pool
	sessionID pgtype.UUID
	turns     *narvipg.TurnStore
	turn      sqlcgen.Turn
	actor     *Actor
}

func newTurnEndRig(ctx context.Context, t *testing.T, runtime agentruntime.Name, model *string) turnEndRig {
	t.Helper()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turnStore := narvipg.NewTurnStore(pool)
	processing := createProcessingTurn(ctx, t, turnStore, sessionID)
	// What a dispatched turn carries: the runtime tryPlanDispatch stamped,
	// and the model the turn names, NULL for none.
	if _, err := pool.Exec(ctx, `UPDATE turns SET runtime_name = $2, model_id = $3 WHERE id = $1`, processing.ID, string(runtime), model); err != nil {
		t.Fatalf("stamp the turn's runtime and model: %v", err)
	}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false, RegistryOptions{
		GitHubBotHandle: "narvi-bot", GitHubOutbound: platform.MustNewGitHubOutboundConfig("test-token"),
		RuntimeOffer: testRuntimeOffer(t, agentruntime.OpenCode, runtimeTestPiModel), OpenCodeRuntimeVersion: runtimeTestOpenCodeVersion,
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return turnEndRig{pool: pool, sessionID: sessionID, turns: turnStore, turn: processing, actor: a}
}

func (r turnEndRig) executionComplete(ctx context.Context, t *testing.T, outcome sandboxws.ExecutionCompleteOutcome) SandboxEventOutcome {
	t.Helper()
	raw := executionCompleteRaw(t, r.sessionID.String(), 1, outcome)
	var envelope struct {
		MessageID string `json:"messageId"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	return sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{Type: "execution_complete", Gen: 1, MessageID: envelope.MessageID, Raw: raw})
}

func (r turnEndRig) waitStatus(ctx context.Context, t *testing.T, want sqlcgen.TurnStatus) {
	t.Helper()
	waitUntil(t, 5*time.Second, func() bool {
		got, err := r.turns.Get(ctx, r.turn.ID)
		return err == nil && got.Status == want
	})
}

// TestTurnEnd_CountedUnderItsOutcomeAndReason: an agent's end, a provider
// failing the turn among them, moves turn_end_total once under the state
// it reached, the reason it implies and the runtime the turn ran on.
func TestTurnEnd_CountedUnderItsOutcomeAndReason(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome sandboxws.ExecutionCompleteOutcome
		status  sqlcgen.TurnStatus
		want    metricAttrs
	}{
		{"a provider failing the turn", sandboxws.ExecutionCompleteOutcomeFailed, sqlcgen.TurnStatusFailed,
			metricAttrs{"outcome": "failed", "reason": "failed", "runtime": "opencode"}},
		{"a completed turn", sandboxws.ExecutionCompleteOutcomeCompleted, sqlcgen.TurnStatusCompleted,
			metricAttrs{"outcome": "completed", "reason": "none", "runtime": "opencode"}},
		{"a cancelled turn", sandboxws.ExecutionCompleteOutcomeCancelled, sqlcgen.TurnStatusCancelled,
			metricAttrs{"outcome": "cancelled", "reason": "cancelled", "runtime": "opencode"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			r := newTurnEndRig(ctx, t, agentruntime.OpenCode, nil)
			before, all := readMetricSum(ctx, t, "turn_end_total", tc.want), readMetricSum(ctx, t, "turn_end_total", nil)

			if out := r.executionComplete(ctx, t, tc.outcome); !out.Persisted {
				t.Fatalf("execution_complete: outcome %+v, want persisted", out)
			}
			r.waitStatus(ctx, t, tc.status)

			if got := readMetricSum(ctx, t, "turn_end_total", tc.want) - before; got != 1 {
				t.Errorf("turn_end_total%v moved by %v, want 1", tc.want, got)
			}
			if got := readMetricSum(ctx, t, "turn_end_total", nil) - all; got != 1 {
				t.Errorf("turn_end_total moved by %v in all, want 1: one end, one count", got)
			}
		})
	}
}

// TestTurnEnd_TheDeadlineCountsATimeout: a turn its deadline fails is
// counted as a timeout, under no runtime when none was recorded for it.
func TestTurnEnd_TheDeadlineCountsATimeout(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := createTestSession(ctx, t, pool)
	timeouts := platform.DefaultTimeouts()
	timeouts.TurnDeadline = 50 * time.Millisecond
	turnStore := narvipg.NewTurnStore(pool)
	created, err := turnStore.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turnStore.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID: created.ID, Status: sqlcgen.TurnStatusProcessing,
		DispatchedAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
	want := metricAttrs{"outcome": "failed", "reason": "timeout", "runtime": "none"}
	before := readMetricSum(ctx, t, "turn_end_total", want)

	r, err := NewRegistry(ctx, pool, timeouts, nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Send(ctx, TimerFired{Name: TimerTurnDeadline}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		got, err := turnStore.Get(ctx, created.ID)
		return err == nil && got.Status == sqlcgen.TurnStatusFailed
	})
	if got := readMetricSum(ctx, t, "turn_end_total", want) - before; got != 1 {
		t.Errorf("turn_end_total%v moved by %v, want 1", want, got)
	}
}

// TestTurnEnd_QueuedTurnsEndedAtTheCapAreNoFailure: the turns the session
// guard ends at the spend cap are counted under spend_cap, never
// never_started, so a cap reached alerts nothing; the turn that ran is
// counted completed, and its priced steps on turn_spend_usd_total.
func TestTurnEnd_QueuedTurnsEndedAtTheCapAreNoFailure(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	capped := metricAttrs{"outcome": "failed", "reason": "spend_cap", "runtime": "none"}
	neverStarted := metricAttrs{"reason": "never_started"}
	beforeCapped, beforeNever := readMetricSum(ctx, t, "turn_end_total", capped), readMetricSum(ctx, t, "turn_end_total", neverStarted)
	spend := metricAttrs{"runtime": "opencode", "model": modelcatalog.MetricUnlisted}
	beforeSpend := readMetricSum(ctx, t, "turn_spend_usd_total", spend)

	overshootFixture(ctx, t, pool, "acme/counted-at-the-cap")

	if got := readMetricSum(ctx, t, "turn_end_total", capped) - beforeCapped; got != 2 {
		t.Errorf("turn_end_total%v moved by %v, want 2: both queued turns ended at the cap", capped, got)
	}
	if got := readMetricSum(ctx, t, "turn_end_total", neverStarted) - beforeNever; got != 0 {
		t.Errorf("turn_end_total%v moved by %v, want 0: a turn ended at the cap is no failure to start", neverStarted, got)
	}
	if got := readMetricSum(ctx, t, "turn_spend_usd_total", spend) - beforeSpend; !sameUSD(got, 1.40) {
		t.Errorf("turn_spend_usd_total%v moved by %v, want 1.40, the two priced steps of the turn that ran", spend, got)
	}
}

// refuseTurnEndCommits fails the commit of every transaction that ends the
// turn, after every write of it has run, until the function it returns is
// called: a deferred constraint trigger raises at the commit.
func refuseTurnEndCommits(ctx context.Context, t *testing.T, pool *pgxpool.Pool, turnID pgtype.UUID) (allow func()) {
	t.Helper()
	fn := "refuse_end_" + uuid.NewString()[:8]
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.id = '%[2]s'::uuid AND NEW.status NOT IN ('pending', 'processing') THEN
    RAISE EXCEPTION 'the end of this turn does not commit';
  END IF;
  RETURN NEW;
END $$;
CREATE CONSTRAINT TRIGGER %[1]s AFTER UPDATE ON turns DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION %[1]s();`, fn, turnID.String())); err != nil {
		t.Fatalf("install the failing trigger: %v", err)
	}
	allow = sync.OnceFunc(func() {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`DROP TRIGGER %[1]s ON turns; DROP FUNCTION %[1]s();`, fn)); err != nil {
			t.Errorf("drop the failing trigger: %v", err)
		}
	})
	t.Cleanup(allow)
	return allow
}

// TestTurnEnd_NotCountedUntilItsTransactionCommits: an end whose
// transaction fails to commit is counted nowhere, then or at the next
// commit, and the end that commits is counted once, so a count never runs
// ahead of the row.
func TestTurnEnd_NotCountedUntilItsTransactionCommits(t *testing.T) {
	ctx := context.Background()
	r := newTurnEndRig(ctx, t, agentruntime.OpenCode, nil)
	want := metricAttrs{"outcome": "failed", "reason": "failed", "runtime": "opencode"}
	before, beforeWant := readMetricSum(ctx, t, "turn_end_total", nil), readMetricSum(ctx, t, "turn_end_total", want)

	allow := refuseTurnEndCommits(ctx, t, r.pool, r.turn.ID)

	// The raw event is stored by a transaction of its own; the end's
	// transaction is the one that fails.
	r.executionComplete(ctx, t, sandboxws.ExecutionCompleteOutcomeFailed)
	barrier(ctx, t, r.actor)
	if got, err := r.turns.Get(ctx, r.turn.ID); err != nil || got.Status != sqlcgen.TurnStatusProcessing {
		t.Fatalf("turn after the failed commit: %v (err %v), want still processing", got.Status, err)
	}
	if got := readMetricSum(ctx, t, "turn_end_total", nil) - before; got != 0 {
		t.Fatalf("turn_end_total moved by %v for an end that never committed, want 0", got)
	}

	allow()
	if out := r.executionComplete(ctx, t, sandboxws.ExecutionCompleteOutcomeFailed); !out.Persisted {
		t.Fatalf("execution_complete once the end can commit: %+v, want persisted", out)
	}
	r.waitStatus(ctx, t, sqlcgen.TurnStatusFailed)
	if got := readMetricSum(ctx, t, "turn_end_total", want) - beforeWant; got != 1 {
		t.Errorf("turn_end_total%v moved by %v once the end committed, want 1", want, got)
	}
	if got := readMetricSum(ctx, t, "turn_end_total", nil) - before; got != 1 {
		t.Errorf("turn_end_total moved by %v in all, want 1: the failed attempt is never counted", got)
	}
}

// TestTurnSpend_AReplayedStepCountsOnce: a priced step a reconnect replays
// adds its cost once, under the turn's runtime and its model when the
// catalogue lists it, unlisted otherwise; an unpriced step replayed counts
// one unpriced step and no dollar.
func TestTurnSpend_AReplayedStepCountsOnce(t *testing.T) {
	providers := modelcatalog.Catalog()
	listed := providers[0].ID + "/" + providers[0].Models[0].ID
	typed := providers[0].ID + "/a-model-typed-by-hand"
	for _, tc := range []struct {
		name      string
		runtime   agentruntime.Name
		model     *string
		wantModel string
	}{
		{"a model the catalogue lists", agentruntime.OpenCode, &listed, listed},
		{"a model as typed", agentruntime.OpenCode, &typed, modelcatalog.MetricUnlisted},
		{"no model, on a runtime with no default", agentruntime.OpenCode, nil, modelcatalog.MetricUnlisted},
		{"no model, on its runtime's default", agentruntime.Pi, nil, runtimeTestPiModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			r := newTurnEndRig(ctx, t, tc.runtime, tc.model)
			rig := unpricedStepRig{pool: r.pool, sessionID: r.sessionID, turns: r.turns, turn: r.turn, actor: r.actor}
			spend := metricAttrs{"runtime": string(tc.runtime), "model": tc.wantModel}
			unpriced := metricAttrs{"runtime": string(tc.runtime)}
			beforeSpend, beforeAll := readMetricSum(ctx, t, "turn_spend_usd_total", spend), readMetricSum(ctx, t, "turn_spend_usd_total", nil)
			beforeUnpriced := readMetricSum(ctx, t, "turn_unpriced_steps_total", unpriced)

			priced := stepFinishShape{stepID: "step-priced", input: 10, output: 20, usd: costUSDf64(0.75)}
			free := stepFinishShape{stepID: "step-unpriced", input: 10, output: 20, usd: costUSDf64(0)}
			for range 2 {
				rig.send(ctx, t, priced)
				rig.send(ctx, t, free)
			}

			if got := readMetricSum(ctx, t, "turn_spend_usd_total", spend) - beforeSpend; !sameUSD(got, 0.75) {
				t.Errorf("turn_spend_usd_total%v moved by %v, want 0.75: the replayed step counted once", spend, got)
			}
			if got := readMetricSum(ctx, t, "turn_spend_usd_total", nil) - beforeAll; !sameUSD(got, 0.75) {
				t.Errorf("turn_spend_usd_total moved by %v in all, want 0.75: an unpriced step adds no dollar", got)
			}
			if got := readMetricSum(ctx, t, "turn_unpriced_steps_total", unpriced) - beforeUnpriced; got != 1 {
				t.Errorf("turn_unpriced_steps_total%v moved by %v, want 1: the replayed unpriced step counted once", unpriced, got)
			}
		})
	}
}
