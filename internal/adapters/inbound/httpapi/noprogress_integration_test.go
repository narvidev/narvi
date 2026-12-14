//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// This file is technical plan §40.3's no-progress budget as the REST routes
// meet it: a person's own act is never refused by the budget and is what
// resumes a session past it, the spend cap still binds that person, and
// raising the cap resets nothing of the window.

// askAutomaticTurn asks the guard, at the owner's default budget, for an
// automatic turn of sessionID -- as an automatic producer or an MCP-driven
// request asks -- under the session's row lock, rolled back, and records
// the refusal, if any. It returns the refusal, nil when admitted.
func askAutomaticTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) *sessionguard.Refusal {
	t.Helper()
	guard := turnguard.New(pool, nil, false)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := narvipg.NewSessionStore(pool).WithTx(tx).GetActorEpochForUpdate(ctx, sessionID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	_, refusal, err := guard.Admit(ctx, tx, sessionID, sessionguard.OriginAutomatic, turnguard.StageCreate)
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatalf("ask the guard: %v", err)
	}
	if refusal != nil {
		guard.RecordRefusal(ctx, sessionID, refusal)
	}
	return refusal
}

// progressMarkOf reads sessionID's window start and kind.
func progressMarkOf(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (time.Time, string) {
	t.Helper()
	var at time.Time
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, sessionID).Scan(&at, &kind); err != nil {
		t.Fatal(err)
	}
	if kind == nil {
		return at, ""
	}
	return at, *kind
}

// waitDispatchEvaluated waits until the dispatch evaluation a create
// triggered has run: it deletes the session's dispatch timer first.
func waitDispatchEvaluated(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var timers int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM session_timers WHERE session_id = $1 AND name = 'dispatch'`, sessionID).Scan(&timers); err != nil {
			t.Fatal(err)
		}
		if timers == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the dispatch evaluation never ran")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestNoProgress_APersonsPromptResumesARefusedSession: a session past its
// no-progress budget is refused its next automatic turn with the typed
// reason, and keeps waiting on a person; a person's REST prompt is then
// admitted -- 201, and its dispatch evaluation leaves it queued rather than
// ending it -- opening a new window as a person's resumption, after which
// the next automatic turn is admitted again.
func TestNoProgress_APersonsPromptResumesARefusedSession(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	owner, token := rig.createAuthenticatedUser(ctx, t)
	session := createSessionForUser(ctx, t, rig, owner.ID, nil)
	if _, err := rig.pool.Exec(ctx, `INSERT INTO turns (session_id, status, dispatched_at, completed_at, cost_usd) VALUES ($1, 'completed', now(), now(), 50)`, session.ID); err != nil {
		t.Fatal(err)
	}
	if refusal := askAutomaticTurn(ctx, t, rig.pool, session.ID); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
		t.Fatalf("the next automatic turn: %v, want refused no_progress", refusal)
	}
	if row, err := rig.sessions.Get(ctx, session.ID); err != nil || row.Status == sqlcgen.SessionStatusFailed {
		t.Fatalf("session %v (%v), want not failed: it waits on a person", row.Status, err)
	}

	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", turnBody("carry on"), &created, token); status != http.StatusCreated || created.Status != "pending" {
		t.Fatalf("the person's prompt: status %d, %+v; want 201 and a pending turn", status, created)
	}
	waitDispatchEvaluated(ctx, t, rig.pool, session.ID)
	var turnStatus string
	var endReason *string
	if err := rig.pool.QueryRow(ctx, `SELECT status::text, end_reason FROM turns WHERE id = $1::uuid`, created.ID).Scan(&turnStatus, &endReason); err != nil {
		t.Fatal(err)
	}
	if turnStatus != "pending" || endReason != nil {
		t.Fatalf("the person's turn after its dispatch evaluation: %s (end reason %v), want still queued: its window is new", turnStatus, endReason)
	}
	if _, kind := progressMarkOf(ctx, t, rig.pool, session.ID); kind != string(sessionguard.ProgressPersonResumed) {
		t.Fatalf("mark kind %q, want person_resumed", kind)
	}

	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', dispatched_at = now(), completed_at = now() WHERE id = $1::uuid`, created.ID); err != nil {
		t.Fatal(err)
	}
	if refusal := askAutomaticTurn(ctx, t, rig.pool, session.ID); refusal != nil {
		t.Fatalf("the next automatic turn after the person's act: %v, want admitted", refusal)
	}
}

// TestNoProgress_APersonsTurnIsStillCapped: the budget's exemption of a
// person's act is no exemption from the spend cap -- a person's prompt on a
// session at its cap and past its budget is refused for the cap.
func TestNoProgress_APersonsTurnIsStillCapped(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	owner, token := rig.createAuthenticatedUser(ctx, t)
	session := createSessionForUser(ctx, t, rig, owner.ID, nil)
	seed := spendCapSeed{repo: "acme/np-capped", cap: "1.00", spent: "50.000000"}
	seedSpendCap(ctx, t, rig.pool, session.ID, seed, false)

	var body refusalBody
	status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", turnBody("one more thing"), &body, token)
	assertSpendCapRefusal(ctx, t, rig, session.ID, seed, status, body, 1)
}

// TestSpendCapRaise_DoesNotReopenTheWindow: an administrator's audited
// raise of the cap lifts the cap and nothing else -- the session's window
// does not move, its next automatic turn is still refused for its budget,
// and a person's prompt, which the raise re-admits, is what resumes it.
func TestSpendCapRaise_DoesNotReopenTheWindow(t *testing.T) {
	ctx := context.Background()
	rig := newTestRig(t)
	owner, ownerToken := rig.createAuthenticatedUser(ctx, t)
	_, adminToken := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleAdmin)
	session := createSessionForUser(ctx, t, rig, owner.ID, nil)
	seed := spendCapSeed{repo: "acme/np-raise", cap: "40.00", spent: "50.000000"}
	seedSpendCap(ctx, t, rig.pool, session.ID, seed, false)
	rig.markRepoKnown(ctx, t, seed.repo)

	var refused refusalBody
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", turnBody("go on"), &refused, ownerToken); status != http.StatusConflict || refused.Reason != "spend_cap" {
		t.Fatalf("at the cap: status %d, body %+v; want a 409 with reason spend_cap", status, refused)
	}
	beforeAt, beforeKind := progressMarkOf(ctx, t, rig.pool, session.ID)
	if status := rig.doJSON(t, http.MethodPut, "/api/repos/"+seed.repo+"/session-spend-cap", capBody("100"), nil, adminToken); status != http.StatusOK {
		t.Fatalf("raise: status %d, want 200", status)
	}
	if at, kind := progressMarkOf(ctx, t, rig.pool, session.ID); !at.Equal(beforeAt) || kind != beforeKind {
		t.Fatalf("mark after the raise %v %q, want unmoved %v %q: a raise is no observable progress", at, kind, beforeAt, beforeKind)
	}
	if refusal := askAutomaticTurn(ctx, t, rig.pool, session.ID); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
		t.Fatalf("the next automatic turn after the raise: %v, want refused for its budget", refusal)
	}
	var created struct {
		Status string `json:"status"`
	}
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", turnBody("go on"), &created, ownerToken); status != http.StatusCreated {
		t.Fatalf("the person's prompt after the raise: status %d, want 201", status)
	}
}
