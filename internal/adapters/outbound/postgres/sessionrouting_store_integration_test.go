//go:build integration

// Integration tests for SessionRoutingStore and the turn's router record
// (technical plan §50.6): each write happens once, the answer's lateness is
// read on the database's clock, and a re-sent turn keeps its first record.
package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

func strRouting(s string) *string { return &s }

func TestSessionRoutingStore_WritesOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessions := narvipg.NewSessionStore(pool)
	routing := narvipg.NewSessionRoutingStore(pool)
	turns := narvipg.NewTurnStore(pool)

	excluded, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
	if err != nil {
		t.Fatal(err)
	}
	row, err := routing.Insert(ctx, sqlcgen.InsertSessionRoutingParams{SessionID: excluded.ID, Mode: "shadow", Reason: strRouting("review")})
	if err != nil || row.Reason == nil || *row.Reason != "review" || !row.DecidedAt.Valid || row.RatingStartedAt.Valid {
		t.Fatalf("an excluded session = %+v (err %v), want decided at once, no rating", row, err)
	}
	if _, err := routing.Insert(ctx, sqlcgen.InsertSessionRoutingParams{SessionID: excluded.ID, Mode: "shadow", RaterModel: strRouting("anthropic/rater")}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a second consideration = %v, want pgx.ErrNoRows", err)
	}

	routed, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
	if err != nil {
		t.Fatal(err)
	}
	row, err = routing.Insert(ctx, sqlcgen.InsertSessionRoutingParams{SessionID: routed.ID, Mode: "shadow", RaterModel: strRouting("anthropic/rater")})
	if err != nil || row.Reason != nil || row.DecidedAt.Valid || !row.RatingStartedAt.Valid {
		t.Fatalf("a routed session = %+v (err %v), want a rating in flight", row, err)
	}

	// Answered before the first dispatch: never late.
	latency := int64(120)
	answered, err := routing.RecordAnswer(ctx, sqlcgen.RecordSessionRoutingAnswerParams{SessionID: routed.ID, Answer: strRouting("answered"), LatencyMs: &latency, GraceSeconds: 0.001})
	if err != nil || answered.Late || !answered.AnsweredAt.Valid {
		t.Fatalf("an answer before the first dispatch = %+v (err %v), want recorded, not late", answered, err)
	}
	if _, err := routing.RecordAnswer(ctx, sqlcgen.RecordSessionRoutingAnswerParams{SessionID: routed.ID, Answer: strRouting("failed"), LatencyMs: &latency, GraceSeconds: 0.001}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a second answer = %v, want pgx.ErrNoRows", err)
	}

	// Answered after the deadline: late.
	lateSession, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routing.Insert(ctx, sqlcgen.InsertSessionRoutingParams{SessionID: lateSession.ID, Mode: "shadow", RaterModel: strRouting("anthropic/rater")}); err != nil {
		t.Fatal(err)
	}
	if err := routing.RecordReady(ctx, lateSession.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE session_routing SET ready_at = now() - interval '2 seconds' WHERE session_id = $1`, lateSession.ID); err != nil {
		t.Fatal(err)
	}
	if err := routing.RecordReady(ctx, lateSession.ID); err != nil {
		t.Fatal(err)
	}
	got, err := routing.Get(ctx, lateSession.ID, 3600)
	if err != nil || got.SessionRouting.ReadyAt.Time.IsZero() {
		t.Fatal(err)
	}
	late, err := routing.RecordAnswer(ctx, sqlcgen.RecordSessionRoutingAnswerParams{SessionID: lateSession.ID, Answer: strRouting("answered"), LatencyMs: &latency, GraceSeconds: 1})
	if err != nil || !late.Late || !late.ReadyAt.Time.Equal(got.SessionRouting.ReadyAt.Time) {
		t.Fatalf("an answer 2 s after the first dispatch with a 1 s grace = %+v (err %v), want late, the first ready kept", late, err)
	}

	decided, err := routing.Decide(ctx, sqlcgen.DecideSessionRoutingParams{SessionID: routed.ID, Reason: strRouting("rated"), Level: strRouting("XS"), PickSource: strRouting("level"), PickModel: strRouting("anthropic/claude-fable-5")})
	if err != nil || !decided.DecidedAt.Valid || *decided.Level != "XS" {
		t.Fatalf("Decide = %+v (err %v), want the decision", decided, err)
	}
	if _, err := routing.Decide(ctx, sqlcgen.DecideSessionRoutingParams{SessionID: routed.ID, Reason: strRouting("rating_late"), Level: strRouting("L"), PickSource: strRouting("level")}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a second decision = %v, want pgx.ErrNoRows", err)
	}

	// Overdue: a rating that started long ago and never answered.
	lost, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routing.Insert(ctx, sqlcgen.InsertSessionRoutingParams{SessionID: lost.ID, Mode: "shadow", RaterModel: strRouting("anthropic/rater")}); err != nil {
		t.Fatal(err)
	}
	if got, err := routing.Get(ctx, lost.ID, 60); err != nil || got.Overdue || got.UntilOverdueUs <= 50_000_000 || got.UntilOverdueUs > 60_000_000 {
		t.Fatalf("a rating started now = overdue %v in %d us (err %v), want not overdue, nearly the whole 60 s bound left", got.Overdue, got.UntilOverdueUs, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE session_routing SET rating_started_at = now() - interval '2 minutes' WHERE session_id = $1`, lost.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := routing.Get(ctx, lost.ID, 60); err != nil || !got.Overdue || got.UntilOverdueUs != 0 {
		t.Fatalf("a rating started 2 minutes ago, 60 s bound = overdue %v in %d us (err %v), want overdue, nothing left", got.Overdue, got.UntilOverdueUs, err)
	}

	// A turn's record is written once; the picks fill only the turns
	// following the session's pick and still without one.
	first, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: routed.ID, Status: sqlcgen.TurnStatusPending, Prompt: strRouting("a")})
	if err != nil {
		t.Fatal(err)
	}
	explicit, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: routed.ID, Status: sqlcgen.TurnStatusPending, Prompt: strRouting("b")})
	if err != nil {
		t.Fatal(err)
	}
	record := func(id pgtype.UUID, reason, ran string) {
		t.Helper()
		applied := false
		if err := turns.RecordRouter(ctx, sqlcgen.RecordTurnRouterParams{ID: id, RouterMode: strRouting("shadow"), RouterApplied: &applied, RouterReason: strRouting(reason), RouterRanModel: strRouting(ran)}); err != nil {
			t.Fatal(err)
		}
	}
	record(first.ID, "session_pick", "anthropic/claude-haiku-4-5")
	record(first.ID, "explicit_choice", "anthropic/other")
	record(explicit.ID, "explicit_choice", "anthropic/claude-opus-5")
	if err := turns.FillRouterPicks(ctx, routed.ID, strRouting("anthropic/claude-fable-5"), strRouting("low")); err != nil {
		t.Fatal(err)
	}
	a, _ := turns.Get(ctx, first.ID)
	b, _ := turns.Get(ctx, explicit.ID)
	if a.RouterReason == nil || *a.RouterReason != "session_pick" || *a.RouterRanModel != "anthropic/claude-haiku-4-5" || a.RouterPickModel == nil || *a.RouterPickModel != "anthropic/claude-fable-5" {
		t.Fatalf("the first record = %v, %v, %v; want the first write kept, and the pick filled", a.RouterReason, a.RouterRanModel, a.RouterPickModel)
	}
	if b.RouterPickModel != nil {
		t.Fatalf("an explicit choice's pick = %v, want none", *b.RouterPickModel)
	}
}
