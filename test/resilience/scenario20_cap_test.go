//go:build integration

// Resilience scenario #20, the cap half (§9.3, technical plan §40.1,
// docs/IMPLEMENTATION_PLAN.md row 148): "Session spend reaches its cap
// mid-run -> the in-flight turn completes, the next dispatch is refused
// with a typed reason and one notice, the session is not marked failed, and
// an audited raise re-admits the next turn." The freeze half, and the rig,
// are scenario20_freeze_test.go's.
package resilience_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// spend reports a step of the run in progress that cost usd, as the agent
// does.
func (a *freezeAgent) spend(t *testing.T, id string, usd float64) {
	t.Helper()
	a.mu.Lock()
	last := a.prompts[len(a.prompts)-1]
	a.mu.Unlock()
	if err := a.bridge.SendBestEffort(a.ctx, sandboxws.StepFinish{
		Type: "step_finish", MessageId: id, SessionId: last.SessionId, Gen: last.Gen, StepId: id + "-step",
		Cost: sandboxws.StepFinishCost{Tokens: sandboxws.StepFinishCostTokens{Input: 10, Output: 20}, Usd: &usd},
	}); err != nil {
		t.Fatalf("report the step: %v", err)
	}
}

// spent waits until the session's recorded spend is usd.
func (s *scenario20) spent(ctx context.Context, t *testing.T, sessionID pgtype.UUID, usd string) {
	t.Helper()
	waitUntil(t, scenario20Wait, func() bool {
		return s.count(ctx, t, `SELECT count(*) FROM (SELECT SUM(cost_usd) AS spent FROM turns WHERE session_id = $1) AS s WHERE s.spent = $2::numeric`, sessionID, usd) == 1
	})
}

// queueBehind creates a turn behind the session's running one, as a second
// message in its thread does: admitted by the guard in the inserting
// transaction, under the session's lock.
func (s *scenario20) queueBehind(ctx context.Context, t *testing.T, sessionID pgtype.UUID, text string) sqlcgen.Turn {
	t.Helper()
	tx, err := s.h.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := s.h.Sessions.WithTx(tx).GetActorEpochForUpdate(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	admission, refusal, err := s.guard.Admit(ctx, tx, sessionID, sessionguard.OriginPerson, turnguard.StageCreate)
	if err != nil || refusal != nil {
		t.Fatalf("admit a turn under the cap: refusal %v, error %v", refusal, err)
	}
	created, err := s.h.Turns.WithTx(tx).CreateAndArmDispatch(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusPending, Prompt: &text}, admission)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return created
}

// TestResilience_Scenario20_SpendCapMidRun_RefusesTheNextTurnUntilRaised is
// scenario #20's cap half, end to end: a chat session whose repository is
// capped through the admin route crosses the cap while a turn runs on a
// real sandbox agent, with another turn queued behind it.
func TestResilience_Scenario20_SpendCapMidRun_RefusesTheNextTurnUntilRaised(t *testing.T) {
	ctx := context.Background()
	s := newScenario20(ctx, t)
	const repoFullName, capPath = "acme/s20-cap", "/api/repos/acme/s20-cap/session-spend-cap"
	sessionID, agent := s.sandboxSession(ctx, t, `[{"name":"s20-cap","url":"https://github.com/acme/s20-cap.git","branch":null}]`, false)
	// A session started from a chat thread, which is where it is told.
	if _, err := s.h.Pool.Exec(ctx, `UPDATE sessions SET spawn_source = 'slack' WHERE id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.Pool.Exec(ctx, `INSERT INTO slack_thread_sessions (channel_id, thread_ts, session_id) VALUES ('C-s20', '20.0', $1)`, sessionID); err != nil {
		t.Fatalf("name the session's thread: %v", err)
	}
	// The deployment knows a repository by a pull request it met there.
	if err := narvipg.NewGitHubPRSessionStore(s.h.Pool).EnsureRow(ctx, repoFullName, 9); err != nil {
		t.Fatalf("make the repository known: %v", err)
	}
	if status := s.adminCall(t, http.MethodPut, capPath, `{"capUsd": 1.00}`); status != http.StatusOK {
		t.Fatalf("set the cap: %d", status)
	}
	warnings := func() int {
		return s.count(ctx, t, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload->>'message' LIKE '%at or past its spend cap of $1.00, set on repository acme/s20-cap.%'`, sessionID)
	}
	notices := func() int {
		return s.count(ctx, t, `SELECT count(*) FROM outbox WHERE session_id = $1 AND kind = $2`, sessionID, string(ports.NotificationKindSlackSessionGuard))
	}

	// --- The cap is reached mid-run. ---

	running := s.prompt(ctx, t, sessionID, "the run that crosses the cap")
	waitUntil(t, scenario20Wait, func() bool { prompts, _ := agent.counts(); return prompts == 1 })
	agent.spend(t, "s20-step-1", 0.90)
	s.spent(ctx, t, sessionID, "0.90")
	queued := s.queueBehind(ctx, t, sessionID, "a message queued behind it")
	agent.spend(t, "s20-step-2", 0.50)
	s.spent(ctx, t, sessionID, "1.40")
	if status := s.turnStatus(ctx, t, running.ID); status != sqlcgen.TurnStatusProcessing {
		t.Fatalf("the turn in flight is %s once the cap is crossed, want still processing", status)
	}

	// --- It completes; the turn behind it is refused at dispatch. ---

	agent.completeLast(t)
	waitUntil(t, scenario20Wait, func() bool { return turn.IsTerminal(turn.State(s.turnStatus(ctx, t, queued.ID))) })
	if status := s.turnStatus(ctx, t, running.ID); status != sqlcgen.TurnStatusCompleted {
		t.Errorf("the turn that crossed the cap ended %s, want completed", status)
	}
	ended, err := s.h.Turns.Get(ctx, queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ended.EndReason == nil || *ended.EndReason != turn.EndReasonSpendCap || ended.DispatchedAt.Valid {
		t.Errorf("the queued turn: end reason %v, dispatched %v; want %s, never dispatched", ended.EndReason, ended.DispatchedAt.Valid, turn.EndReasonSpendCap)
	}
	if prompts, stops := agent.counts(); prompts != 1 || stops != 0 {
		t.Errorf("the agent received %d prompts and %d stops, want the one run and no stop", prompts, stops)
	}

	// --- A person's prompt is refused with the typed reason, told once. ---

	turnsBefore := s.count(ctx, t, `SELECT count(*) FROM turns WHERE session_id = $1`, sessionID)
	_, _, cerr := httpapi.CreateTurnCore(ctx, s.h.Pool, s.h.Sessions, s.h.Turns, nil, nil, s.auditLog, s.registry, s.guard, sessionID,
		"please go on", nil, false, false, pgtype.UUID{}, httpapi.RejectIfOpen)
	var refusal *sessionguard.Refusal
	if cerr == nil || cerr.Status != http.StatusConflict || !errors.As(cerr, &refusal) || refusal.Reason != sessionguard.ReasonSpendCap {
		t.Fatalf("a prompt past the cap: %+v (refusal %+v), want 409 for %s", cerr, refusal, sessionguard.ReasonSpendCap)
	}
	if got := s.count(ctx, t, `SELECT count(*) FROM turns WHERE session_id = $1`, sessionID); got != turnsBefore {
		t.Errorf("%d turns after the refusal, want %d: nothing is inserted", got, turnsBefore)
	}
	if w, n := warnings(), notices(); w != 1 || n != 1 {
		t.Errorf("%d warnings and %d notices for one crossing, want one of each", w, n)
	}
	session, err := s.h.Sessions.Get(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if session.Status != sqlcgen.SessionStatusCompleted || session.FailureReason != nil {
		t.Errorf("the session reads %s (failure %v), want completed: the cap fails no session", session.Status, session.FailureReason)
	}

	// --- An audited raise re-admits the next turn. ---

	if status := s.adminCall(t, http.MethodPut, capPath, `{"capUsd": 5.00}`); status != http.StatusOK {
		t.Fatalf("raise the cap: %d", status)
	}
	if n := s.count(ctx, t, `SELECT count(*) FROM audit_log WHERE action = 'session_spend_cap.set' AND (detail_json->>'previous_usd')::numeric = 1 AND (detail_json->>'cap_usd')::numeric = 5`); n != 1 {
		t.Errorf("%d audit rows name the raise from 1 to 5, want 1", n)
	}
	agent.setAuto(true)
	next := s.prompt(ctx, t, sessionID, "please go on")
	waitUntil(t, scenario20Wait, func() bool { return s.turnStatus(ctx, t, next.ID) == sqlcgen.TurnStatusCompleted })
	if prompts, stops := agent.counts(); prompts != 2 || stops != 0 {
		t.Errorf("the agent received %d prompts and %d stops, want the second run on the same sandbox", prompts, stops)
	}
	if w, n := warnings(), notices(); w != 1 || n != 1 {
		t.Errorf("%d warnings and %d notices once the cap was raised, want still one of each", w, n)
	}
}
