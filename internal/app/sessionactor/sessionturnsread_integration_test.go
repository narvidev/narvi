//go:build integration

package sessionactor

// This file proves, on real Postgres, that the read behind GET
// /api/sessions/{sessionID}/turns (technical plan §45.3,
// TurnStore.ListForSessionRead) serves what the session actor's own
// dispatch wrote, read after the session has ended: the runtime and the
// pinned version of a turn the actor dispatched, the messageId of the
// prompt the actor sent, and nothing for a turn the dispatch gate refused
// or a turn dispatched before migration 000190. The route itself, on the
// production router, is controlplane's TestListSessionTurns_*.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/piruntime"
)

// TestListSessionTurns_ReadsWhatTheDispatchWrote: a pi session holds a turn
// dispatched before migration 000190 (its dispatch columns set, its runtime
// NULL), then turn A naming a model pi's catalogue does not list and turn B
// naming none. One round refuses A at dispatch and dispatches B on pi; once
// B and the session have ended, the read returns the three oldest first:
// the old turn with no runtime, A with every dispatch column null, B with
// pi, the version this binary pins, and the messageId of the prompt the
// actor actually sent.
func TestListSessionTurns_ReadsWhatTheDispatchWrote(t *testing.T) {
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := modelGateSession(ctx, t, pool, agentruntime.Pi, "web", pgtype.UUID{})
	turns := narvipg.NewTurnStore(pool)

	old := modelGateTurn(ctx, t, pool, sessionID, "", false)
	oldMessageID := "pre-000190-prompt"
	if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID: old.ID, Status: sqlcgen.TurnStatusCompleted,
		DispatchedAt:        pgtype.Timestamptz{Time: old.CreatedAt.Time, Valid: true},
		CompletedAt:         pgtype.Timestamptz{Time: old.CreatedAt.Time, Valid: true},
		DispatchedMessageID: &oldMessageID,
	}); err != nil {
		t.Fatalf("end the turn dispatched before 000190: %v", err)
	}
	refused := modelGateTurn(ctx, t, pool, sessionID, modelGateUnlisted, false)
	dispatched := modelGateTurn(ctx, t, pool, sessionID, "", false)

	rig := newRuntimeRig(ctx, t, pool, sessionID)
	settle(ctx, t, rig.actor)
	prompts := sentPromptsOf(t, rig.commander)
	if len(prompts) != 1 {
		t.Fatalf("prompts sent %d, want 1: B's", len(prompts))
	}
	if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: dispatched.ID, Status: sqlcgen.TurnStatusCompleted}); err != nil {
		t.Fatalf("complete B: %v", err)
	}
	if _, err := narvipg.NewSessionStore(pool).UpdateStatus(ctx, sqlcgen.UpdateSessionStatusParams{ID: sessionID, Status: sqlcgen.SessionStatusCompleted}); err != nil {
		t.Fatalf("end the session: %v", err)
	}

	rows, err := turns.ListForSessionRead(ctx, sessionID, platform.MaxTurnsListed+1)
	if err != nil {
		t.Fatal(err)
	}
	str := func(p *string) string {
		if p == nil {
			return "<null>"
		}
		return *p
	}
	type read struct {
		id                     pgtype.UUID
		status                 sqlcgen.TurnStatus
		dispatched             bool
		messageID, model       string
		runtimeName, runtimeVv string
	}
	want := []read{
		{old.ID, sqlcgen.TurnStatusCompleted, true, oldMessageID, "<null>", "<null>", "<null>"},
		{refused.ID, sqlcgen.TurnStatusFailed, false, "<null>", modelGateUnlisted, "<null>", "<null>"},
		{dispatched.ID, sqlcgen.TurnStatusCompleted, true, string(prompts[0].MessageId), "<null>", "pi", pin.PiVersion},
	}
	if len(rows) != len(want) {
		t.Fatalf("read %d turns, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		got := read{row.ID, row.Status, row.DispatchedAt.Valid, str(row.DispatchedMessageID), str(row.ModelID), str(row.RuntimeName), str(row.RuntimeVersion)}
		if got != want[i] {
			t.Fatalf("turn %d read %+v, want %+v", i, got, want[i])
		}
	}
}
