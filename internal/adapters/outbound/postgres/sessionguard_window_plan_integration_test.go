//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// guardWindowFixedBuffers and guardWindowBuffersPerTurn bound what the
// session guard's read of a session's no-progress window (GetSessionGuardFacts'
// window lateral, technical plan §40.3's amendment) reads of turns: one
// descent of turns_session_dispatched_idx to the window's start in the
// session's own range -- its root, an inner page, the first leaf -- and,
// for each turn in the window, its index entry's leaf (shared by many) and
// its heap row, read for its status (decision 22 of the design: a terminal
// turn with no completion counts nothing). Never a term in the session's
// turns before the window, nor in another session's.
const (
	guardWindowFixedBuffers   = 6
	guardWindowBuffersPerTurn = 2
)

// windowPlanNode is one node of an executed plan, as EXPLAIN's JSON gives
// it, with the conditions the window's scan is recognized by.
type windowPlanNode struct {
	NodeType    string            `json:"Node Type"`
	Relation    string            `json:"Relation Name"`
	Index       string            `json:"Index Name"`
	IndexCond   string            `json:"Index Cond"`
	RecheckCond string            `json:"Recheck Cond"`
	Filter      string            `json:"Filter"`
	SharedHit   float64           `json:"Shared Hit Blocks"`
	SharedRead  float64           `json:"Shared Read Blocks"`
	Plans       []json.RawMessage `json:"Plans"`
}

// windowScan is the scan of turns that reads a session's window, found in a
// plan by the window's own bound on dispatched_at, and what it read itself
// (its bitmap index scan's included, when it is a bitmap heap scan).
type windowScan struct {
	node, index, indexCond, filter string
	own                            float64
}

// windowScans returns every scan of turns in plan whose conditions name the
// session's progress mark: the window lateral's.
func windowScans(plan string) ([]windowScan, error) {
	var top []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan), &top); err != nil {
		return nil, err
	}
	if len(top) != 1 {
		return nil, fmt.Errorf("%d plans, want one", len(top))
	}
	var out []windowScan
	// walk returns the node's buffers, its children's included.
	var walk func(raw json.RawMessage) (float64, error)
	walk = func(raw json.RawMessage) (float64, error) {
		var n windowPlanNode
		if err := json.Unmarshal(raw, &n); err != nil {
			return 0, err
		}
		buffers := n.SharedHit + n.SharedRead
		childBuffers := 0.0
		var bitmapIndex windowPlanNode
		for _, child := range n.Plans {
			b, err := walk(child)
			if err != nil {
				return 0, err
			}
			childBuffers += b
			var c windowPlanNode
			if err := json.Unmarshal(child, &c); err == nil && c.NodeType == "Bitmap Index Scan" {
				bitmapIndex = c
			}
		}
		conds := n.IndexCond + " " + n.RecheckCond + " " + n.Filter
		if n.Relation == "turns" && strings.Contains(conds, "progress_observed_at") {
			s := windowScan{node: n.NodeType, index: n.Index, indexCond: n.IndexCond, filter: n.Filter, own: buffers - childBuffers}
			if n.NodeType == "Bitmap Heap Scan" {
				s.index, s.indexCond = bitmapIndex.Index, bitmapIndex.IndexCond
				s.own = buffers
			}
			out = append(out, s)
		}
		return buffers, nil
	}
	if _, err := walk(top[0].Plan); err != nil {
		return nil, err
	}
	return out, nil
}

// TestSessionGuardFacts_WindowReadStaysBounded measures, by buffers and by
// the scans the plan runs, the session guard's read of a session's
// no-progress window (technical plan §40.3's amendment) -- the count, priced
// spend and agent time of the turns dispatched since
// sessions.progress_observed_at -- under a custom and a generic plan, on the
// plan test's first two tables (many small sessions beside a long one of
// 4,000 dispatched turns with one processing; fewer, longer sessions beside
// one of 20,000, the shape that baits a sequential scan), with the long
// session's mark placed so its window holds none of its turns, its last ten,
// and all of them. In every cell the window's scan reads turns through
// turns_session_dispatched_idx alone, bounded by the mark in its index
// condition -- never filtered after a walk of the session's whole range --
// and reads at most a fixed descent plus a few buffers for each turn in the
// window, whatever the session's length; and the whole read keeps every
// bound the plan test sets on it (guardReadProblem). The window's three
// quantities are what the rows hold.
func TestSessionGuardFacts_WindowReadStaysBounded(t *testing.T) {
	modes := []string{"force_custom_plan", "force_generic_plan"}
	guard := guardPlanStatement{
		name: "GetSessionGuardFacts",
		run: func(ctx context.Context, tx pgx.Tx, p guardPlanProbe) error {
			_, err := narvipg.NewSessionGuardStore(nil).WithTx(tx).Facts(ctx, p.sessionID, p.repos)
			return err
		},
		args: func(p guardPlanProbe) string {
			quoted := make([]string, 0, len(p.repos))
			for _, r := range p.repos {
				quoted = append(quoted, "'"+r+"'")
			}
			return fmt.Sprintf("ARRAY[%s]::text[], '%s'::uuid", strings.Join(quoted, ", "), p.sessionID.String())
		},
		applies: func(guardPlanProbe) bool { return true },
	}
	for _, shape := range []guardPlanShape{
		{name: "5,000 sessions of 6 dispatched turns beside one of 4,000 and one processing", others: 5_000, perOther: 6, pendingEvery: 20, longDispatched: 4_000, longProcessing: true},
		{name: "300 sessions of 200 dispatched turns beside one of 20,000, a quarter of the table", others: 300, perOther: 200, pendingEvery: 20, longDispatched: 20_000},
	} {
		t.Run(shape.name, func(t *testing.T) {
			ctx := context.Background()
			pool, _ := holdPlanDatabase(ctx, t, guardPlanLatestVersion)
			var database string
			if err := pool.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil {
				t.Fatal(err)
			}
			for _, statement := range []string{
				`ALTER DATABASE ` + pgx.Identifier{database}.Sanitize() + ` SET max_parallel_workers_per_gather = 0`,
				`SET max_parallel_workers_per_gather = 0`,
			} {
				if _, err := pool.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			probes := storeGuardPlanShape(ctx, t, pool, shape)
			long := probes[0]
			if long.name != "the long session" {
				t.Fatalf("the first probe is %q, want the long session", long.name)
			}

			for _, place := range []struct {
				name       string
				mark       string // SQL for the mark, $1 the session
				windowTurn int
			}{
				{"none of its turns", `SELECT max(dispatched_at) + interval '1 microsecond' FROM turns WHERE session_id = $1`, 0},
				{"its last ten", `SELECT dispatched_at FROM turns WHERE session_id = $1 AND dispatched_at IS NOT NULL ORDER BY dispatched_at DESC OFFSET 9 LIMIT 1`, 10},
				{"all of them", `SELECT min(dispatched_at) FROM turns WHERE session_id = $1`, long.dispatched},
			} {
				t.Run(place.name, func(t *testing.T) {
					if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = (`+place.mark+`) WHERE id = $1`, long.sessionID); err != nil {
						t.Fatalf("place the mark: %v", err)
					}
					facts, err := narvipg.NewSessionGuardStore(pool).Facts(ctx, long.sessionID, long.repos)
					if err != nil {
						t.Fatal(err)
					}
					if facts.Window.Turns != int64(place.windowTurn) {
						t.Fatalf("window turns = %d, want %d", facts.Window.Turns, place.windowTurn)
					}
					var wantSpent string
					if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(cost_usd), 0)::numeric(20, 6)::text FROM turns t JOIN sessions s ON s.id = t.session_id
						WHERE t.session_id = $1 AND t.dispatched_at >= s.progress_observed_at`, long.sessionID).Scan(&wantSpent); err != nil {
						t.Fatal(err)
					}
					if want, err := sessionguard.ParseMicroUSD(wantSpent); err != nil || facts.Window.Spent != want {
						t.Fatalf("window spend = %s, want the window's turns' sum %s (%v)", facts.Window.Spent, wantSpent, err)
					}

					for _, mode := range modes {
						got := measureGuardPlan(ctx, t, pool, guard, long, mode, "")
						if problem := guardReadProblem(got, long.turns); problem != "" {
							t.Errorf("%s: GetSessionGuardFacts: %s", mode, problem)
						}
						var plan string
						func() {
							tx, err := pool.Begin(ctx)
							if err != nil {
								t.Fatal(err)
							}
							defer func() { _ = tx.Rollback(ctx) }()
							if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = "+mode); err != nil {
								t.Fatal(err)
							}
							plan = explainPlan(ctx, t, tx, guard.name, guard.args(long))
						}()
						scans, err := windowScans(plan)
						if err != nil {
							t.Fatalf("read the plan: %v\n%s", err, plan)
						}
						if len(scans) != 1 {
							t.Fatalf("%s: %d scans of turns name the mark, want the window's one:\n%s", mode, len(scans), plan)
						}
						w := scans[0]
						limit := float64(guardWindowFixedBuffers + guardWindowBuffersPerTurn*place.windowTurn)
						t.Logf("%s, the window holding %s (%d of %d dispatched turns): %s using %s, %.0f buffers (at most %.0f); whole read %.0f buffers",
							mode, place.name, place.windowTurn, long.dispatched, w.node, w.index, w.own, limit, got.buffers)
						if w.index != guardReadIndexes["turns"] || !strings.Contains(w.indexCond, "progress_observed_at") {
							t.Errorf("%s: the window is read by %s using %q, index condition %q, filter %q: want %s bounded by the mark in its index condition",
								mode, w.node, w.index, w.indexCond, w.filter, guardReadIndexes["turns"])
						}
						if w.own > limit {
							t.Errorf("%s: the window's scan read %.0f buffers for %d turns in it, over %.0f: a term in the session's turns outside its window", mode, w.own, place.windowTurn, limit)
						}
					}
				})
			}
		})
	}
}
