//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// This file is the session guard's read of a session's no-progress window
// on a real database (technical plan §40.3's amendment): the turns the
// server dispatched since the session's last observable progress, their
// priced spend and their agent time (GetSessionGuardFacts' window lateral).

// windowTurn is one turn a window test stores: its status, when it was
// dispatched and completed relative to the database's now() (nil for
// never), its cost ("" for none), its end reason ("" for none), and
// whether it was interrupted on gen 1 and sent again as the same turn
// (migrations/000184), which keeps its dispatched_at.
type windowTurn struct {
	status          string
	dispatchedAgo   *time.Duration
	completedAgo    *time.Duration
	cost, endReason string
	interrupted     bool
}

func ago(d time.Duration) *time.Duration { return &d }

// storeWindowTurns places sessionID's mark markAgo before the database's
// now() with kind (nil kind: NULL, a window measured since the migration),
// and stores turns.
func storeWindowTurns(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, markAgo time.Duration, kind *string, turns []windowTurn) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = now() - make_interval(secs => $2::double precision), progress_observed_kind = $3 WHERE id = $1`,
		sessionID, markAgo.Seconds(), kind); err != nil {
		t.Fatalf("place the mark: %v", err)
	}
	for _, tt := range turns {
		var dispatched, completed any
		if tt.dispatchedAgo != nil {
			dispatched = tt.dispatchedAgo.Seconds()
		}
		if tt.completedAgo != nil {
			completed = tt.completedAgo.Seconds()
		}
		var cost, endReason, interruptedGen any
		if tt.cost != "" {
			cost = tt.cost
		}
		if tt.endReason != "" {
			endReason = tt.endReason
		}
		if tt.interrupted {
			interruptedGen = 1
		}
		if _, err := pool.Exec(ctx, `INSERT INTO turns (session_id, status, dispatched_at, completed_at, cost_usd, end_reason,
			                   interrupted_gen, interrupted_at, interruption_reason)
			VALUES ($1, $2::turn_status,
			        now() - make_interval(secs => $3::double precision),
			        now() - make_interval(secs => $4::double precision),
			        $5::numeric, $6,
			        $7::integer, CASE WHEN $7::integer IS NOT NULL THEN now() END, CASE WHEN $7::integer IS NOT NULL THEN 'sandbox_lifetime' END)`,
			sessionID, tt.status, dispatched, completed, cost, endReason, interruptedGen); err != nil {
			t.Fatalf("store a turn: %v", err)
		}
	}
}

// TestSessionGuardFacts_WindowCountsTurnsDispatchedSinceTheMark: the window
// counts the session's turns dispatched at or after its mark, sums their
// priced spend, and reads the mark and its kind -- never a turn dispatched
// before the mark, nor another session's, whatever their cost.
func TestSessionGuardFacts_WindowCountsTurnsDispatchedSinceTheMark(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewSessionGuardStore(pool)
	prCreated := string(sessionguard.ProgressPRCreated)

	for _, tc := range []struct {
		name       string
		kind       *string
		wantKind   sessionguard.ProgressKind
		turns      []windowTurn
		wantTurns  int64
		wantSpent  string
		wantActive time.Duration
	}{
		{name: "nothing since the mark", kind: &prCreated, wantKind: sessionguard.ProgressPRCreated,
			turns:     []windowTurn{{status: "completed", dispatchedAgo: ago(3 * time.Hour), completedAgo: ago(2 * time.Hour), cost: "40.00"}},
			wantSpent: "0"},
		{name: "two since the mark, one before", kind: &prCreated, wantKind: sessionguard.ProgressPRCreated,
			turns: []windowTurn{
				{status: "completed", dispatchedAgo: ago(3 * time.Hour), completedAgo: ago(2 * time.Hour), cost: "40.00"},
				{status: "completed", dispatchedAgo: ago(50 * time.Minute), completedAgo: ago(40 * time.Minute), cost: "1.25"},
				{status: "completed", dispatchedAgo: ago(30 * time.Minute), completedAgo: ago(10 * time.Minute), cost: "0.000001"},
			},
			wantTurns: 2, wantSpent: "1.250001", wantActive: 30 * time.Minute},
		{name: "a window measured since the migration reads its kind as empty", kind: nil, wantKind: sessionguard.ProgressSinceMeasured,
			turns:     []windowTurn{{status: "completed", dispatchedAgo: ago(20 * time.Minute), completedAgo: ago(5 * time.Minute)}},
			wantTurns: 1, wantSpent: "0", wantActive: 15 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessionID := guardTestSession(ctx, t, pool)
			other := guardTestSession(ctx, t, pool)
			storeWindowTurns(ctx, t, pool, sessionID, time.Hour, tc.kind, tc.turns)
			storeWindowTurns(ctx, t, pool, other, 2*time.Hour, &prCreated, []windowTurn{{status: "completed", dispatchedAgo: ago(time.Hour), completedAgo: ago(0), cost: "99.00"}})

			var mark time.Time
			if err := pool.QueryRow(ctx, `SELECT progress_observed_at FROM sessions WHERE id = $1`, sessionID).Scan(&mark); err != nil {
				t.Fatal(err)
			}
			facts, err := store.Facts(ctx, sessionID, nil)
			if err != nil {
				t.Fatal(err)
			}
			w := facts.Window
			if !w.Start.Equal(mark) || w.Kind != tc.wantKind {
				t.Fatalf("window start %v kind %q, want the mark %v, kind %q", w.Start, w.Kind, mark, tc.wantKind)
			}
			if w.Turns != tc.wantTurns || w.Spent != micro(t, tc.wantSpent) {
				t.Fatalf("window turns %d spent %s, want %d and %s", w.Turns, w.Spent, tc.wantTurns, tc.wantSpent)
			}
			if w.Active != tc.wantActive {
				t.Fatalf("window active %v, want %v", w.Active, tc.wantActive)
			}
		})
	}
}

// TestSessionGuardFacts_ActiveTimeIncludesTheTurnInFlight: a turn still
// running counts from its dispatch to the read's own instant -- dispatched
// or processing -- and a completed turn from its dispatch to its
// completion, never from its creation: the time a session waits on a
// person, or a turn waits queued, is not agent time.
func TestSessionGuardFacts_ActiveTimeIncludesTheTurnInFlight(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewSessionGuardStore(pool)
	kind := string(sessionguard.ProgressPersonResumed)

	for _, status := range []string{"dispatched", "processing"} {
		t.Run(status, func(t *testing.T) {
			sessionID := guardTestSession(ctx, t, pool)
			storeWindowTurns(ctx, t, pool, sessionID, 5*time.Hour, &kind, []windowTurn{
				{status: "completed", dispatchedAgo: ago(4 * time.Hour), completedAgo: ago(3 * time.Hour)},
				{status: status, dispatchedAgo: ago(90 * time.Minute)},
			})
			// The completed turn waited queued long before its dispatch.
			if _, err := pool.Exec(ctx, `UPDATE turns SET created_at = now() - interval '5 hours' WHERE session_id = $1`, sessionID); err != nil {
				t.Fatal(err)
			}
			facts, err := store.Facts(ctx, sessionID, nil)
			if err != nil {
				t.Fatal(err)
			}
			// One hour completed, plus ninety minutes and the moments between
			// the insert and the read.
			lo, hi := 150*time.Minute, 150*time.Minute+time.Minute
			if a := facts.Window.Active; a < lo || a > hi {
				t.Fatalf("active %v, want the completed hour and the running turn's ninety minutes to now, in [%v, %v]", a, lo, hi)
			}
		})
	}
}

// TestSessionGuardFacts_TerminalTurnWithoutCompletionCountsNothing: a turn
// ended without a completion recorded counts as one dispatched turn and as
// no agent time -- never as running until now.
func TestSessionGuardFacts_TerminalTurnWithoutCompletionCountsNothing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewSessionGuardStore(pool)
	kind := string(sessionguard.ProgressSessionStarted)

	for _, status := range []string{"completed", "failed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			sessionID := guardTestSession(ctx, t, pool)
			storeWindowTurns(ctx, t, pool, sessionID, 5*time.Hour, &kind, []windowTurn{
				{status: status, dispatchedAgo: ago(3 * time.Hour), cost: "0.50"},
			})
			facts, err := store.Facts(ctx, sessionID, nil)
			if err != nil {
				t.Fatal(err)
			}
			if w := facts.Window; w.Turns != 1 || w.Active != 0 || w.Spent != micro(t, "0.50") {
				t.Fatalf("window %+v, want one turn, its cost, and no agent time", w)
			}
		})
	}
}

// TestNoProgress_AttemptsAreDispatchedTurns: the window's attempts are the
// turns the server dispatched in it, once each -- a pending turn, one ended
// context_moved and one the guard ended at dispatch (spend_cap,
// no_progress) were never dispatched and count nothing; a turn interrupted
// and sent again keeps its one dispatch and counts once.
func TestNoProgress_AttemptsAreDispatchedTurns(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewSessionGuardStore(pool)
	kind := string(sessionguard.ProgressPRMerged)

	sessionID := guardTestSession(ctx, t, pool)
	storeWindowTurns(ctx, t, pool, sessionID, time.Hour, &kind, []windowTurn{
		{status: "pending"},
		{status: "failed", completedAgo: ago(50 * time.Minute), endReason: "context_moved"},
		{status: "failed", completedAgo: ago(40 * time.Minute), endReason: "spend_cap"},
		{status: "failed", completedAgo: ago(30 * time.Minute), endReason: "no_progress"},
		{status: "completed", dispatchedAgo: ago(20 * time.Minute), completedAgo: ago(10 * time.Minute), cost: "0.10", interrupted: true},
	})
	facts, err := store.Facts(ctx, sessionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := facts.Window; w.Turns != 1 || w.Active != 10*time.Minute || w.Spent != micro(t, "0.10") {
		t.Fatalf("window %+v, want the one dispatched turn, counted once", w)
	}
	if facts.Turns != 5 {
		t.Fatalf("turn count %d, want all five: the crossing's count is every turn", facts.Turns)
	}
}
