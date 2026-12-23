//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestStallStore_Ages: the oldest processing turn's age, counted from its
// first dispatch, and how long the oldest due timer has waited; turns in
// any other state and timers not yet due age nothing, and with nothing to
// age both are 0.
func TestStallStore_Ages(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	stalls, turns, sessions := postgres.NewStallStore(pool), postgres.NewTurnStore(pool), postgres.NewSessionStore(pool)
	check := func(step string, turn, timer time.Duration) {
		t.Helper()
		got, err := stalls.Ages(ctx)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		for _, age := range []struct {
			name string
			got  float64
			want time.Duration
		}{{"turn_processing", got.TurnProcessing, turn}, {"timer_due", got.TimerDue, timer}} {
			if low := age.want.Seconds(); (age.want == 0 && age.got != 0) || age.got < low || age.got > low+30 {
				t.Errorf("%s: %s = %v, want about %v", step, age.name, age.got, low)
			}
		}
	}
	turn := func(status sqlcgen.TurnStatus, dispatched time.Duration) {
		t.Helper()
		session, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
		if err != nil {
			t.Fatal(err)
		}
		created, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: status})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_at = now() - make_interval(secs => $2) WHERE id = $1`, created.ID, dispatched.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	timer := func(name string, due time.Duration) {
		t.Helper()
		session, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
		if err != nil {
			t.Fatal(err)
		}
		// Due on the database's clock, which the ages are read on: this
		// machine's may be ahead of it or behind.
		if _, err := pool.Exec(ctx, `INSERT INTO session_timers (session_id, name, fires_at) VALUES ($1, $2, now() - make_interval(secs => $3))`, session.ID, name, due.Seconds()); err != nil {
			t.Fatal(err)
		}
	}

	check("an empty database", 0, 0)
	turn(sqlcgen.TurnStatusCompleted, 9*time.Hour)
	turn(sqlcgen.TurnStatusPending, 9*time.Hour)
	turn(sqlcgen.TurnStatusDispatched, 9*time.Hour)
	timer("turn_deadline", -time.Hour)
	check("nothing processing, nothing due", 0, 0)
	turn(sqlcgen.TurnStatusProcessing, 10*time.Minute)
	turn(sqlcgen.TurnStatusProcessing, 70*time.Minute)
	timer("dispatch", 2*time.Minute)
	timer("dispatch", 5*time.Minute)
	check("the oldest of each", 70*time.Minute, 5*time.Minute)
}
