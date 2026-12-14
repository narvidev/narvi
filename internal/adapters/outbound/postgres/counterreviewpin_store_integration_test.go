//go:build integration

package postgres_test

import (
	"context"
	"testing"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestSandboxStore_CounterReviewPin pins the sandbox's record of its
// counter-reviewer (technical plan §45.2, migrations/000195):
// RecordCounterReviewPin writes the outcome, the model and the gen, NULL
// for an empty value, and only for the live gen; CarryCounterReviewPin
// moves a record to the resumed gen when it was the resumed-from gen's,
// and leaves it naming no gen otherwise.
func TestSandboxStore_CounterReviewPin(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	store := narvipg.NewSandboxStore(pool)
	token := "token-hash-counter-review"

	type record struct {
		pin, model string
		gen        int32
		recorded   bool
	}
	read := func(t *testing.T, row sqlcgen.Sandbox) record {
		t.Helper()
		var r record
		if row.CounterReviewPin != nil {
			r.pin = *row.CounterReviewPin
		}
		if row.CounterReviewerModel != nil {
			r.model = *row.CounterReviewerModel
		}
		if row.CounterReviewPinGen != nil {
			r.gen, r.recorded = *row.CounterReviewPinGen, true
		}
		return r
	}

	sessionID := createTestSession(ctx, t, pool)
	if _, err := store.Create(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	current := func(t *testing.T) record {
		t.Helper()
		row, err := store.Get(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		return read(t, row)
	}

	if err := store.RecordCounterReviewPin(ctx, sessionID, 1, "opposed", "openai/gpt-5.6-fast"); err != nil {
		t.Fatal(err)
	}
	if got, want := current(t), (record{pin: "opposed", model: "openai/gpt-5.6-fast", gen: 1, recorded: true}); got != want {
		t.Fatalf("after recording gen 1: %+v, want %+v", got, want)
	}
	if err := store.RecordCounterReviewPin(ctx, sessionID, 1, "", ""); err != nil {
		t.Fatal(err)
	}
	if got, want := current(t), (record{gen: 1, recorded: true}); got != want {
		t.Fatalf("after recording nothing for gen 1: %+v, want %+v", got, want)
	}
	if err := store.RecordCounterReviewPin(ctx, sessionID, 1, "same_family", ""); err != nil {
		t.Fatal(err)
	}
	// A record for a gen that is not the live one writes nothing.
	if err := store.RecordCounterReviewPin(ctx, sessionID, 2, "opposed", "openai/gpt-5.6-fast"); err != nil {
		t.Fatal(err)
	}
	if got, want := current(t), (record{pin: "same_family", gen: 1, recorded: true}); got != want {
		t.Fatalf("after recording a gen that is not live: %+v, want %+v", got, want)
	}

	// A resume of gen 1 into gen 2 carries gen 1's record.
	if _, err := store.UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{SessionID: sessionID, TokenHash: &token}); err != nil {
		t.Fatal(err)
	}
	if err := store.CarryCounterReviewPin(ctx, sessionID, 1, 2); err != nil {
		t.Fatal(err)
	}
	if got, want := current(t), (record{pin: "same_family", gen: 2, recorded: true}); got != want {
		t.Fatalf("after carrying gen 1 into gen 2: %+v, want %+v", got, want)
	}

	// Gen 3, spawned by a binary that records nothing, then resumed into
	// gen 4: the record is gen 2's, so it names no gen after the carry.
	for range 2 {
		if _, err := store.UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{SessionID: sessionID, TokenHash: &token}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CarryCounterReviewPin(ctx, sessionID, 3, 4); err != nil {
		t.Fatal(err)
	}
	if got, want := current(t), (record{pin: "same_family"}); got != want {
		t.Fatalf("after carrying gen 3, which recorded nothing, into gen 4: %+v, want %+v", got, want)
	}
}
