//go:build integration

package postgres_test

import (
	"context"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestMarkTurnInterrupted_OncePerGen: a turn's interruption (technical
// plan §35.4) is recorded at most once per gen, only while the turn is
// processing and ran on that gen -- a NULL dispatched gen reading as on it
// -- with the database's now() and the reason given; a later gen records
// again.
func TestMarkTurnInterrupted_OncePerGen(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	turns := narvipg.NewTurnStore(pool)
	sessionID := createTestSession(ctx, t, pool)
	created, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing})
	if err != nil {
		t.Fatalf("create turn: %v", err)
	}
	mark := func(gen int32, reason string) bool {
		t.Helper()
		wrote, err := turns.MarkInterrupted(ctx, created.ID, gen, reason)
		if err != nil {
			t.Fatalf("MarkInterrupted(%d): %v", gen, err)
		}
		return wrote
	}
	read := func() sqlcgen.Turn {
		t.Helper()
		row, err := turns.Get(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}

	if !mark(1, "sandbox_lifetime") {
		t.Fatal("no dispatched gen recorded: want the interruption recorded, as on the gen")
	}
	if mark(1, "sandbox_stopped") {
		t.Fatal("gen 1 recorded twice")
	}
	if got := read(); got.InterruptedGen == nil || *got.InterruptedGen != 1 || !got.InterruptedAt.Valid ||
		got.InterruptionReason == nil || *got.InterruptionReason != "sandbox_lifetime" {
		t.Fatalf("recorded gen %v at %v reason %v, want gen 1, sandbox_lifetime, the first write kept", got.InterruptedGen, got.InterruptedAt.Valid, got.InterruptionReason)
	}

	gen := int32(2)
	if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedSandboxGen: &gen}); err != nil {
		t.Fatal(err)
	}
	if mark(3, "sandbox_lifetime") {
		t.Fatal("recorded on gen 3, which the turn never ran on")
	}
	if !mark(2, "sandbox_stopped") {
		t.Fatal("gen 2, the turn's next gen, not recorded")
	}
	if got := read(); *got.InterruptedGen != 2 || *got.InterruptionReason != "sandbox_stopped" {
		t.Fatalf("recorded gen %d reason %s, want gen 2, sandbox_stopped", *got.InterruptedGen, *got.InterruptionReason)
	}

	if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusCompleted}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_sandbox_gen = 4 WHERE id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if mark(4, "sandbox_lifetime") {
		t.Fatal("recorded on a turn no longer processing")
	}
}
