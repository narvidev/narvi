//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// seedCostedRuntimeTurn creates one costed turn on sessionID, dispatched to
// runtime through the dispatch write production uses (UpdateTurnStatus
// stamping runtime_name and runtime_version), "" leaving the runtime
// unrecorded, as a turn dispatched before migration 000190 left it, then
// completes the turn and the session.
func seedCostedRuntimeTurn(ctx context.Context, t *testing.T, rig testRig, runtime string, amountUSD float64) {
	t.Helper()
	sessionID := mustCreateSession(ctx, t, rig)
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	dispatch := sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedAt: pgtype.Timestamptz{Time: created.CreatedAt.Time, Valid: true}}
	if runtime != "" {
		version := "1.0.0"
		dispatch.RuntimeName, dispatch.RuntimeVersion = &runtime, &version
	}
	if _, err := rig.turns.UpdateStatus(ctx, dispatch); err != nil {
		t.Fatalf("dispatch turn: %v", err)
	}
	if _, err := rig.turns.RecordStepCostUSD(ctx, sessionID, "step-1", amountUSD); err != nil {
		t.Fatalf("record step cost: %v", err)
	}
	mustCompleteSession(ctx, t, rig, sessionID)
}

// TestCostByRuntime_SumsToTheCostTile (technical plan §45.3): GET
// /api/analytics groups the window's costed turns by the runtime each was
// dispatched to, spend descending, two turns of one runtime summed into
// one entry, and keeps the turns whose runtime was never recorded as one
// entry with a null runtimeName -- never dropped, never attributed to a
// runtime -- so the entries sum to the cost tile, as costByModel's do.
func TestCostByRuntime_SumsToTheCostTile(t *testing.T) {
	type cost struct {
		runtime string
		usd     float64
	}
	for _, tc := range []struct {
		name   string
		turns  []cost
		want   []cost
		wantOK bool
	}{
		{name: "no costed turn", wantOK: false},
		{
			name:   "runtimes and the unrecorded bucket",
			turns:  []cost{{"pi", 3}, {"opencode", 10}, {"", 2}, {"pi", 1}},
			want:   []cost{{"opencode", 10}, {"pi", 4}, {"", 2}},
			wantOK: true,
		},
		{
			name:   "only unrecorded",
			turns:  []cost{{"", 5}},
			want:   []cost{{"", 5}},
			wantOK: true,
		},
		// Equal spend: the order is the same on every read, a runtime's
		// name breaking the tie and the unrecorded bucket last. Seeded
		// against that order. MUTATION TEST: make the query's tie-break
		// "runtime_name ASC NULLS FIRST", or drop it, and re-run.
		{
			name:   "a runtime and the unrecorded bucket at equal spend",
			turns:  []cost{{"", 4}, {"pi", 4}},
			want:   []cost{{"pi", 4}, {"", 4}},
			wantOK: true,
		},
		{
			name:   "two runtimes at equal spend",
			turns:  []cost{{"pi", 4}, {"opencode", 4}},
			want:   []cost{{"opencode", 4}, {"pi", 4}},
			wantOK: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleViewer)
			for _, c := range tc.turns {
				seedCostedRuntimeTurn(ctx, t, rig, c.runtime, c.usd)
			}

			var resp restdtos.PlatformAnalytics
			if status := rig.doJSON(t, http.MethodGet, "/api/analytics", nil, &resp, token); status != http.StatusOK {
				t.Fatalf("status = %d, want %d", status, http.StatusOK)
			}
			if resp.CostByRuntimeComputed != tc.wantOK || resp.CostByRuntimeComputed != resp.CostComputed {
				t.Fatalf("CostByRuntimeComputed = %v (CostComputed %v), want %v", resp.CostByRuntimeComputed, resp.CostComputed, tc.wantOK)
			}
			if !tc.wantOK {
				if resp.CostByRuntime != nil {
					t.Fatalf("CostByRuntime = %v, want nil", resp.CostByRuntime)
				}
				return
			}
			if resp.CostByRuntime == nil {
				t.Fatal("CostByRuntime = nil, want entries")
			}
			got := make([]cost, len(*resp.CostByRuntime))
			sum := 0.0
			for i, entry := range *resp.CostByRuntime {
				name := ""
				if entry.RuntimeName != nil {
					if *entry.RuntimeName == "" {
						t.Fatalf("entry %d names the empty runtime, want a name or null", i)
					}
					name = *entry.RuntimeName
				}
				got[i] = cost{name, entry.TotalUsd}
				sum += entry.TotalUsd
			}
			if len(got) != len(tc.want) {
				t.Fatalf("CostByRuntime = %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("CostByRuntime = %v, want %v (\"\" is the null runtimeName)", got, tc.want)
				}
			}
			if resp.CostTotalUsd == nil || *resp.CostTotalUsd != sum {
				t.Fatalf("entries sum to %v, the cost tile says %v", sum, resp.CostTotalUsd)
			}
		})
	}
}
