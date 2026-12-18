//go:build integration

package sessionactor

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// guardCaseCounter is the sum of the named case counter's points for key at
// the host turn_admitted, read through the binary's one meter provider.
func guardCaseCounter(ctx context.Context, t *testing.T, name string, key guard.Key) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := otelReader.Collect(ctx, &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != "narvi/guardcount" {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is a %T, want an int64 sum", name, m.Data)
			}
			for _, p := range sum.DataPoints {
				g, _ := p.Attributes.Value(attribute.Key("guard"))
				h, _ := p.Attributes.Value(attribute.Key("host"))
				if g.AsString() == string(key) && h.AsString() == string(guard.HostTurnAdmitted) {
					total += p.Value
				}
			}
		}
	}
	return total
}

// TestNoProgress_EndedAtDispatchIsOneCase: the actors' session guard counts
// its bounds through the recorder the registry is given (technical plan
// §33.6). A review session whose agent reports nothing runs the two turns
// its budget allows, each admitted at its dispatch, and its third queued
// turn is ended no_progress at dispatch: the session's case holds the
// no-progress bound, refused with its reason, and the counters read one
// evaluation and one refusal for it, however many dispatches asked.
func TestNoProgress_EndedAtDispatchIsOneCase(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := noProgressSession(ctx, t, pool, "acme/counted-at-dispatch")
	seedReadySandbox(ctx, t, pool, sessionID)
	var turns [3]sqlcgen.Turn
	for i, prompt := range []string{"the first", "the second", "the third"} {
		turns[i] = admitTurn(ctx, t, pool, sessionID, prompt)
	}
	evaluatedBefore := guardCaseCounter(ctx, t, "guard_cases_evaluated_total", guard.SessionNoProgress)
	refusedBefore := guardCaseCounter(ctx, t, "guard_cases_refused_total", guard.SessionNoProgress)

	commander := &fakeSendCommander{}
	r, err := NewRegistry(ctx, pool, budgetTimeouts(2), nil, commander, nil, "http://localhost:8080", nil, nil, "", nil, false,
		RegistryOptions{GuardCount: guardcount.NewRecorder(pool)})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 1 })
	sendExecutionComplete(ctx, t, a, sessionID)
	finishPostTurnSnapshot(ctx, t, pool, a, sessionID)
	waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 2 })
	sendExecutionComplete(ctx, t, a, sessionID)
	assertEndedNoProgress(t, waitEnded(ctx, t, pool, turns[2]))

	rows, err := pool.Query(ctx, `SELECT guard, coalesce(refused_reason, '') FROM guard_cases
		WHERE host = $1 AND subject_kind = 'session' AND subject_ref = $2 AND subject_rev = ''`, string(guard.HostTurnAdmitted), sessionID.String())
	if err != nil {
		t.Fatal(err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var p [2]string
		err := row.Scan(&p[0], &p[1])
		return p, err
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range pairs {
		got[p[0]] = p[1]
	}
	want := map[string]string{guard.HostCaseGuard: "", string(guard.SessionNoProgress): string(sessionguard.ReasonNoProgress)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the session's case %v, want %v", got, want)
	}
	if evaluated, refused := guardCaseCounter(ctx, t, "guard_cases_evaluated_total", guard.SessionNoProgress)-evaluatedBefore,
		guardCaseCounter(ctx, t, "guard_cases_refused_total", guard.SessionNoProgress)-refusedBefore; evaluated != 1 || refused != 1 {
		t.Errorf("no-progress counted %d evaluated and %d refused, want 1 and 1: one case", evaluated, refused)
	}
}
