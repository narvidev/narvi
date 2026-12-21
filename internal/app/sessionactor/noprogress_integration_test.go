//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/turnguard"
	"github.com/narvidev/narvi/internal/domain/session"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// This file is the session actor's half of technical plan §40.3's
// no-progress budget: a session whose turns since its last observable
// progress reached the deployment's budget takes new turns only from a
// person's own act. The second check, made as a queued turn is about to be
// dispatched, ends every queued turn without failing the session and never
// touches the turn in flight; the actor's own automatic producers are
// refused like every other; and nothing the agent reports about itself
// opens a new window.

// noProgressPrefix is how every no-progress refusal's text begins.
const noProgressPrefix = "This session now takes new turns only from a person's own act"

// noProgressSession creates a code-host review session claiming a pull
// request of repo, with no spend cap: only the no-progress budget can
// refuse it.
func noProgressSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repo string) pgtype.UUID {
	t.Helper()
	sessionID := createTestSessionWithSpawnSource(ctx, t, pool, sqlcgen.SessionSpawnSourceGithub)
	if _, err := pool.Exec(ctx, `INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ($1, 9, $2)`, repo, sessionID); err != nil {
		t.Fatalf("claim the pull request: %v", err)
	}
	return sessionID
}

// budgetTimeouts is the shipped timeouts with the no-progress budget's turns
// set to maxTurns (the owner's 40 when 0).
func budgetTimeouts(maxTurns int) platform.Timeouts {
	to := platform.DefaultTimeouts()
	if maxTurns > 0 {
		to.NoProgressMaxTurns = maxTurns
	}
	return to
}

// newBudgetRegistry is newDispatchTestRegistry with the no-progress budget's
// turns set to maxTurns (the owner's 40 when 0).
func newBudgetRegistry(ctx context.Context, t *testing.T, pool *pgxpool.Pool, provider ports.SandboxProvider, commander ports.SandboxCommander, maxTurns int) *Registry {
	t.Helper()
	r, err := NewRegistry(ctx, pool, budgetTimeouts(maxTurns), nil, commander, provider, "http://localhost:8080", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	return r
}

// askAutomatic asks the guard, with budget, for an automatic turn of
// sessionID the way a writer outside the actor does -- under the session's
// row lock, rolled back -- and records the refusal, if any
// (Guard.RecordRefusal). It returns the refusal, nil when admitted.
func askAutomatic(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, budget sessionguard.NoProgressBudget) *sessionguard.Refusal {
	t.Helper()
	guard := turnguard.New(pool, nil, false).WithNoProgressBudget(budget)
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

// databaseNow is the test database's own clock, for an instant the
// database compares with instants it stamped itself with now(): a session's
// start, a turn's dispatch. Go's clock is the host's, and where the database
// runs in a VM (Docker on macOS) its clock drifts from the host's by tens of
// milliseconds: ahead by more than the test takes from its first write to
// the merge, an instant read from Go falls before the rows it just wrote.
func databaseNow(ctx context.Context, t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// noProgressRecorded counts sessionID's no-progress warnings, those at
// messageID, and its code-host guard notices.
func noProgressRecorded(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, messageID string) (warnings, atID, notices int) {
	t.Helper()
	warnings = scalarInt(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload->>'message' LIKE $2`, sessionID, noProgressPrefix+"%")
	atID = scalarInt(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND message_id = $2`, sessionID, messageID)
	notices = scalarInt(ctx, t, pool, `SELECT count(*) FROM outbox WHERE session_id = $1 AND kind = $2`, sessionID, string(ports.NotificationKindGitHubSessionGuard))
	return warnings, atID, notices
}

// waitEnded waits until q has an end reason, and returns it.
func waitEnded(ctx context.Context, t *testing.T, pool *pgxpool.Pool, q sqlcgen.Turn) sqlcgen.Turn {
	t.Helper()
	store := narvipg.NewTurnStore(pool)
	waitUntil(t, 10*time.Second, func() bool {
		got, err := store.Get(ctx, q.ID)
		return err == nil && got.EndReason != nil
	})
	got, err := store.Get(ctx, q.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// assertEndedNoProgress fails unless got ended no_progress at dispatch,
// never dispatched.
func assertEndedNoProgress(t *testing.T, got sqlcgen.Turn) {
	t.Helper()
	if got.EndReason == nil || *got.EndReason != turn.EndReasonNoProgress || got.DispatchedAt.Valid || turn.State(got.Status) != turn.StateFailed {
		t.Fatalf("queued turn %s: %s, end reason %v, dispatched %v; want ended no_progress on the abandon edge, never dispatched",
			got.ID.String(), got.Status, got.EndReason, got.DispatchedAt.Valid)
	}
}

// silentFixture is the turns case of a silent agent: a review session
// with three automatic turns queued while it was under its budget, run by
// an actor whose budget is two turns; the agent answers each prompt with an
// execution_complete and nothing else -- no tool call, no step outcome --
// so the first two run and the third is ended at its dispatch. withSteps
// makes each turn report a priced step too, as a diligent agent does.
func silentFixture(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repo string, withSteps bool) (pgtype.UUID, [3]sqlcgen.Turn, *fakeSendCommander) {
	t.Helper()
	sessionID := noProgressSession(ctx, t, pool, repo)
	seedReadySandbox(ctx, t, pool, sessionID)
	var turns [3]sqlcgen.Turn
	for i, prompt := range []string{"the first", "the second", "the third"} {
		turns[i] = admitTurn(ctx, t, pool, sessionID, prompt)
	}
	commander := &fakeSendCommander{}
	r := newBudgetRegistry(ctx, t, pool, nil, commander, 2)
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 1 })
	if withSteps {
		sendStepCost(ctx, t, a, sessionID, 1, 0.01)
	}
	sendExecutionComplete(ctx, t, a, sessionID)
	finishPostTurnSnapshot(ctx, t, pool, a, sessionID)
	waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 2 })
	if withSteps {
		sendStepCost(ctx, t, a, sessionID, 1, 0.01)
	}
	sendExecutionComplete(ctx, t, a, sessionID)
	assertEndedNoProgress(t, waitEnded(ctx, t, pool, turns[2]))
	return sessionID, turns, commander
}

// finishPostTurnSnapshot completes the snapshot a turn's end started
// (triggerSnapshotBestEffort): once the sandbox is snapshotting, it is made
// ready again with no pending command, as its snapshot_ready would, and the
// actor is asked to dispatch -- the next turn waits for that cycle.
func finishPostTurnSnapshot(ctx context.Context, t *testing.T, pool *pgxpool.Pool, a *Actor, sessionID pgtype.UUID) {
	t.Helper()
	waitUntil(t, 10*time.Second, func() bool {
		return scalarInt(ctx, t, pool, `SELECT count(*) FROM sandboxes WHERE session_id = $1 AND status = 'snapshotting'`, sessionID) == 1
	})
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'ready', pending_snapshot_message_id = NULL WHERE session_id = $1`, sessionID); err != nil {
		t.Fatalf("finish the post-turn snapshot: %v", err)
	}
	sendEnsureDispatched(ctx, t, a)
}

// assertNoStopSent fails if any command sent to the sandbox was a stop: the
// guard sends nothing to it -- a snapshot after a turn's end is the turn's
// own, never the guard's.
func assertNoStopSent(t *testing.T, commander *fakeSendCommander) {
	t.Helper()
	for i, typ := range commandTypes(commander) {
		if typ != "prompt" && typ != "snapshot" {
			t.Fatalf("command %d sent was %q: the guard sends nothing to the sandbox, a stop least of all", i, typ)
		}
	}
}

// TestNoProgress_SilentAgentIsStoppedOnTurns: an agent that never reports
// anything is stopped all the same -- the server counts the turns it
// dispatched, not what the agent says: past the budget of turns the queued
// turn is ended no_progress before it is dispatched, never sent, with the
// crossing's one warning, whose text is the refusal's, and one notice.
func TestNoProgress_SilentAgentIsStoppedOnTurns(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID, turns, commander := silentFixture(ctx, t, pool, "acme/silent-turns", false)

	if n := promptCount(commander); n != 2 {
		t.Fatalf("prompts sent = %d, want the two within the budget", n)
	}
	budget := budgetTimeouts(2).NoProgressBudget()
	refusal := askAutomatic(ctx, t, pool, sessionID, budget)
	if refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress || !slices.Equal(refusal.Exceeded, []sessionguard.Quantity{sessionguard.QuantityTurns}) || refusal.Window.Turns != 2 {
		t.Fatalf("the next automatic turn: %+v, want refused no_progress on its two turns alone", refusal)
	}
	warnings, atID, notices := noProgressRecorded(ctx, t, pool, sessionID, turnguard.WarningMessageID(*refusal))
	if warnings != 1 || atID != 1 || notices != 1 {
		t.Fatalf("warnings %d (%d at the crossing's id), notices %d; want one of each", warnings, atID, notices)
	}
	var message string
	if err := pool.QueryRow(ctx, `SELECT payload->>'message' FROM events WHERE session_id = $1 AND message_id = $2`, sessionID, turnguard.WarningMessageID(*refusal)).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if message != sessionguard.Text(*refusal) {
		t.Fatalf("warning = %q, want %q", message, sessionguard.Text(*refusal))
	}
	for _, done := range turns[:2] {
		got, err := narvipg.NewTurnStore(pool).Get(ctx, done.ID)
		if err != nil {
			t.Fatal(err)
		}
		if turn.State(got.Status) != turn.StateCompleted || got.EndReason != nil {
			t.Fatalf("turn within the budget: %s (end reason %v), want completed", got.Status, got.EndReason)
		}
	}
}

// TestNoProgress_SilentAgentIsStoppedOnActiveTime: past the owner's four
// hours of agent time -- one turn that ran four hours since the window
// opened -- the queued turn is ended no_progress at its dispatch, naming
// the agent time alone, though the agent reported nothing.
func TestNoProgress_SilentAgentIsStoppedOnActiveTime(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := noProgressSession(ctx, t, pool, "acme/silent-active")
	seedReadySandbox(ctx, t, pool, sessionID)
	long := admitTurn(ctx, t, pool, sessionID, "the long one")
	queued := admitTurn(ctx, t, pool, sessionID, "queued behind it")

	commander := &fakeSendCommander{}
	r := newBudgetRegistry(ctx, t, pool, nil, commander, 0)
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 1 })
	// The window opened five hours ago and the turn was dispatched four
	// hours ago: it has run four hours when it completes now.
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = progress_observed_at - interval '5 hours' WHERE id = $1`, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_at = dispatched_at - interval '4 hours' WHERE id = $1`, long.ID); err != nil {
		t.Fatal(err)
	}
	sendExecutionComplete(ctx, t, a, sessionID)

	assertEndedNoProgress(t, waitEnded(ctx, t, pool, queued))
	if n := promptCount(commander); n != 1 {
		t.Fatalf("prompts sent = %d, want the long turn's alone", n)
	}
	refusal := askAutomatic(ctx, t, pool, sessionID, platform.DefaultTimeouts().NoProgressBudget())
	if refusal == nil || !slices.Equal(refusal.Exceeded, []sessionguard.Quantity{sessionguard.QuantityActiveTime}) || refusal.Window.Turns != 1 || refusal.Window.Active < 4*time.Hour {
		t.Fatalf("the next automatic turn: %+v, want refused on its four hours of agent time alone", refusal)
	}
}

// TestNoProgress_SilentAgentIsStoppedOnSpend: past the owner's $50 of priced
// spend -- one turn's step cost -- the queued turn is ended no_progress at
// its dispatch, naming the spend alone.
func TestNoProgress_SilentAgentIsStoppedOnSpend(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := noProgressSession(ctx, t, pool, "acme/silent-spend")
	seedReadySandbox(ctx, t, pool, sessionID)
	_ = admitTurn(ctx, t, pool, sessionID, "the costly one")
	queued := admitTurn(ctx, t, pool, sessionID, "queued behind it")

	commander := &fakeSendCommander{}
	r := newBudgetRegistry(ctx, t, pool, nil, commander, 0)
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 1 })
	sendStepCost(ctx, t, a, sessionID, 1, 50.00)
	sendExecutionComplete(ctx, t, a, sessionID)

	assertEndedNoProgress(t, waitEnded(ctx, t, pool, queued))
	refusal := askAutomatic(ctx, t, pool, sessionID, platform.DefaultTimeouts().NoProgressBudget())
	if refusal == nil || !slices.Equal(refusal.Exceeded, []sessionguard.Quantity{sessionguard.QuantitySpend}) || refusal.Window.Spent != 50_000_000 {
		t.Fatalf("the next automatic turn: %+v, want refused on its $50 of priced spend alone", refusal)
	}
}

// TestNoProgress_AgentPostsNeverReopenTheWindow: an agent that reports a
// priced step and a completed execution on every turn -- self-declared
// success -- is stopped exactly as a silent one: its window's start and kind
// never move, and the next automatic turn is still refused.
func TestNoProgress_AgentPostsNeverReopenTheWindow(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID, _, _ := silentFixture(ctx, t, pool, "acme/self-declared", true)
	var created, start time.Time
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT created_at, progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, sessionID).Scan(&created, &start, &kind); err != nil {
		t.Fatal(err)
	}
	if !start.Equal(created) || kind == nil || *kind != string(sessionguard.ProgressSessionStarted) {
		t.Fatalf("mark %v (%v), want the session's creation %v, session_started: nothing the agent reported moved it", start, kind, created)
	}
	if refusal := askAutomatic(ctx, t, pool, sessionID, budgetTimeouts(2).NoProgressBudget()); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
		t.Fatalf("the next automatic turn: %v, want still refused no_progress", refusal)
	}
}

// TestNoProgress_EndedQueuedTurnsLeaveTheSessionUnfailed: the queued turn
// ended past the budget is no outcome of the session's: it reads
// completed, its last run is the turn that ran, nothing is queued or
// running, and its activity is finished -- waiting on a person, never
// failed -- and the turn's end reason is the budget's own.
func TestNoProgress_EndedQueuedTurnsLeaveTheSessionUnfailed(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID, turns, _ := silentFixture(ctx, t, pool, "acme/np-unfailed", false)

	sessions := narvipg.NewSessionStore(pool)
	waitUntil(t, 5*time.Second, func() bool {
		row, err := sessions.Get(ctx, sessionID)
		return err == nil && row.Status == sqlcgen.SessionStatusCompleted
	})
	row, err := sessions.Get(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != sqlcgen.SessionStatusCompleted || row.FailureReason != nil {
		t.Fatalf("session %s (failure reason %v), want completed: a turn ended past the budget fails nothing", row.Status, row.FailureReason)
	}
	facts, err := sessions.ActivityFacts(ctx, sessionID, ReviewAutoRetriggerBudget)
	if err != nil {
		t.Fatal(err)
	}
	if facts.LastRunTurnID != turns[1].ID || facts.LastRunStatus != "completed" {
		t.Fatalf("last run = %s %q, want the second turn, the last that ran", facts.LastRunTurnID.String(), facts.LastRunStatus)
	}
	var counts map[string]int
	if err := json.Unmarshal(facts.TurnCounts, &counts); err != nil {
		t.Fatal(err)
	}
	in := session.ActivityInput{TurnCounts: map[turn.State]int{}}
	for state, n := range counts {
		in.TurnCounts[turn.State(state)] = n
	}
	if got := session.DeriveActivity(in); got != session.ActivityFinished {
		t.Fatalf("activity = %s (turns %v), want finished", got, counts)
	}
	if got := waitEnded(ctx, t, pool, turns[2]); *got.EndReason != "no_progress" {
		t.Fatalf("end reason %q, want no_progress", *got.EndReason)
	}
}

// TestNoProgress_ExpiryLetsTheTurnInFlightEnd: a step cost that takes the
// window past its budget mid-turn stops nothing -- no stop is sent, the turn
// keeps running and completes as the agent ends it -- while an automatic
// turn asked meanwhile is refused and the turn queued behind it is ended
// no_progress at its dispatch. And the turn in flight re-sent to a new
// sandbox gen is the same turn, never asked about.
func TestNoProgress_ExpiryLetsTheTurnInFlightEnd(t *testing.T) {
	ctx := context.Background()
	budget := platform.DefaultTimeouts().NoProgressBudget()

	t.Run("it runs to its end", func(t *testing.T) {
		pool := newTestPool(t)
		sessionID := noProgressSession(ctx, t, pool, "acme/np-in-flight")
		seedReadySandbox(ctx, t, pool, sessionID)
		inFlight := admitTurn(ctx, t, pool, sessionID, "the long one")

		commander := &fakeSendCommander{}
		r := newBudgetRegistry(ctx, t, pool, nil, commander, 0)
		a, err := r.GetOrSpawn(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		sendEnsureDispatched(ctx, t, a)
		waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 1 })
		queued := admitTurn(ctx, t, pool, sessionID, "queued while it ran, under the budget")

		sendStepCost(ctx, t, a, sessionID, 1, 60.00)
		if refusal := askAutomatic(ctx, t, pool, sessionID, budget); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
			t.Fatalf("an automatic turn asked mid-turn: %v, want refused no_progress", refusal)
		}
		sendEnsureDispatched(ctx, t, a)

		store := narvipg.NewTurnStore(pool)
		got, err := store.Get(ctx, inFlight.ID)
		if err != nil {
			t.Fatal(err)
		}
		if turn.State(got.Status) != turn.StateProcessing || got.StopRequestedAt.Valid {
			t.Fatalf("the turn in flight past the budget: %s (stop flagged %v), want still processing", got.Status, got.StopRequestedAt.Valid)
		}
		sendExecutionComplete(ctx, t, a, sessionID)
		waitUntil(t, 10*time.Second, func() bool {
			got, err := store.Get(ctx, inFlight.ID)
			return err == nil && turn.State(got.Status) == turn.StateCompleted
		})
		if got, err := store.Get(ctx, inFlight.ID); err != nil || got.EndReason != nil {
			t.Fatalf("the turn in flight: end reason %v (%v), want none: it ran to its own end", got.EndReason, err)
		}
		assertEndedNoProgress(t, waitEnded(ctx, t, pool, queued))
		assertNoStopSent(t, commander)
		if n := promptCount(commander); n != 1 {
			t.Fatalf("prompts sent = %d, want the turn in flight's alone", n)
		}
	})

	t.Run("its re-send is not gated", func(t *testing.T) {
		pool := newTestPool(t)
		sessionID := noProgressSession(ctx, t, pool, "acme/np-reenqueue")
		turnStore := narvipg.NewTurnStore(pool)
		created, err := turnStore.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, Prompt: stringPtrForTest("finish the job")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_sandbox_gen = 1, dispatched_at = now(), cost_usd = 60 WHERE id = $1`, created.ID); err != nil {
			t.Fatal(err)
		}
		sandboxStore := narvipg.NewSandboxStore(pool)
		tokenHash := "irrelevant-token-hash"
		for i := 0; i < 2; i++ {
			if _, err := sandboxStore.UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{SessionID: sessionID, TokenHash: &tokenHash}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := sandboxStore.UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: sessionID, Status: sqlcgen.SandboxStatusReady}); err != nil {
			t.Fatal(err)
		}
		markRepoHooksCapable(ctx, t, pool, sessionID)
		if refusal := askAutomatic(ctx, t, pool, sessionID, budget); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
			t.Fatalf("the session: %v, want past its budget", refusal)
		}

		commander := &fakeSendCommander{}
		r := newBudgetRegistry(ctx, t, pool, nil, commander, 0)
		a, err := r.GetOrSpawn(ctx, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		sendEnsureDispatched(ctx, t, a)
		waitUntil(t, 10*time.Second, func() bool { return promptCount(commander) == 1 })
		got, err := turnStore.Get(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if turn.State(got.Status) != turn.StateProcessing || got.EndReason != nil || got.DispatchedSandboxGen == nil || *got.DispatchedSandboxGen != 2 {
			t.Fatalf("the re-sent turn: %s, end reason %v, gen %v; want processing on gen 2", got.Status, got.EndReason, got.DispatchedSandboxGen)
		}
	})
}

// TestNoProgress_OneWarningAndOneNoticePerCrossing: two refused automatic
// creations and a dispatch-time end of the same crossing record one warning
// and send one notice between them, whoever observed the crossing first.
func TestNoProgress_OneWarningAndOneNoticePerCrossing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := noProgressSession(ctx, t, pool, "acme/np-one-notice")
	spendOn(ctx, t, pool, sessionID, "50.00")
	queued := createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "queued")
	budget := platform.DefaultTimeouts().NoProgressBudget()
	first := askAutomatic(ctx, t, pool, sessionID, budget)
	second := askAutomatic(ctx, t, pool, sessionID, budget)
	if first == nil || second == nil || turnguard.WarningMessageID(*first) != turnguard.WarningMessageID(*second) {
		t.Fatalf("refusals %v and %v, want two of one crossing", first, second)
	}

	seedReadySandbox(ctx, t, pool, sessionID)
	r := newBudgetRegistry(ctx, t, pool, nil, &fakeSendCommander{}, 0)
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	sendEnsureDispatched(ctx, t, a)
	assertEndedNoProgress(t, waitEnded(ctx, t, pool, queued))

	warnings, atID, notices := noProgressRecorded(ctx, t, pool, sessionID, turnguard.WarningMessageID(*first))
	if warnings != 1 || atID != 1 || notices != 1 {
		t.Fatalf("warnings %d (%d at the crossing's id), notices %d; want one warning and one notice for one crossing", warnings, atID, notices)
	}
}

// TestNoProgress_ANewWindowIsANewCrossing: a window opened by observable
// progress is a new crossing even with no turn admitted in between -- here a
// turn queued before the progress, dispatched after it, takes the new
// window past its budget: the session's turn count has not moved, and the
// refusal is told again, a new warning and a new notice.
func TestNoProgress_ANewWindowIsANewCrossing(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessionID := noProgressSession(ctx, t, pool, "acme/np-new-window")
	budget := platform.DefaultTimeouts().NoProgressBudget()
	spendOn(ctx, t, pool, sessionID, "50.00")
	queued := createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "queued before the pull request was opened")
	first := askAutomatic(ctx, t, pool, sessionID, budget)
	if first == nil {
		t.Fatal("the first window: admitted, want refused")
	}

	if err := narvipg.NewSessionStore(pool).MarkSessionProgress(ctx, sessionID, sessionguard.ProgressPRCreated); err != nil {
		t.Fatal(err)
	}
	if refusal := askAutomatic(ctx, t, pool, sessionID, budget); refusal != nil {
		t.Fatalf("the new window, empty: %v, want admitted", refusal)
	}
	if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'completed', dispatched_at = now(), completed_at = now(), cost_usd = 50 WHERE id = $1`, queued.ID); err != nil {
		t.Fatal(err)
	}
	second := askAutomatic(ctx, t, pool, sessionID, budget)
	if second == nil || second.Turns != first.Turns || !second.Window.Start.After(first.Window.Start) || second.Window.Kind != sessionguard.ProgressPRCreated {
		t.Fatalf("the new window's refusal %+v, want one at the same turn count in a later window opened by the pull request", second)
	}
	warnings, firstAt, notices := noProgressRecorded(ctx, t, pool, sessionID, turnguard.WarningMessageID(*first))
	_, secondAt, _ := noProgressRecorded(ctx, t, pool, sessionID, turnguard.WarningMessageID(*second))
	if warnings != 2 || firstAt != 1 || secondAt != 1 || notices != 2 {
		t.Fatalf("warnings %d (%d and %d at each crossing's id), notices %d; want one warning and one notice for each crossing", warnings, firstAt, secondAt, notices)
	}
}

// TestNoProgress_ProgressDoesNotLiftTheSpendCap: observable progress opens a
// new window and resets nothing else -- a session at its spend cap whose
// pull request is merged is still refused, for its cap, whoever asks.
func TestNoProgress_ProgressDoesNotLiftTheSpendCap(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	const repo = "acme/np-cap"
	sessionID := capReviewSession(ctx, t, pool, repo, "1.00")
	spendOn(ctx, t, pool, sessionID, "1.00")
	if _, err := narvipg.NewGitHubPRSessionStore(pool).MarkSessionsProgressForMergedPR(ctx, repo, 9, "https://github.com/acme/np-cap/pull/9", databaseNow(ctx, t, pool)); err != nil {
		t.Fatal(err)
	}
	var kind string
	if err := pool.QueryRow(ctx, `SELECT progress_observed_kind FROM sessions WHERE id = $1`, sessionID).Scan(&kind); err != nil || kind != string(sessionguard.ProgressPRMerged) {
		t.Fatalf("mark kind %q (%v), want pr_merged", kind, err)
	}
	if refusal := askAutomatic(ctx, t, pool, sessionID, platform.DefaultTimeouts().NoProgressBudget()); refusal == nil || refusal.Reason != sessionguard.ReasonSpendCap {
		t.Fatalf("an automatic turn after the merge: %v, want refused for the cap", refusal)
	}
	if refusal := refuseTurn(ctx, t, pool, sessionID); refusal.Reason != sessionguard.ReasonSpendCap {
		t.Fatalf("a person's turn after the merge: %v, want refused for the cap", refusal)
	}
}

// TestNoProgress_AnObservedPullRequestResumesARefusedSession: a session
// refused its next automatic turn past its budget takes one again once a
// pull request of it is observed merged, as the code host reports it.
func TestNoProgress_AnObservedPullRequestResumesARefusedSession(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	const repo = "acme/np-merged"
	sessionID := noProgressSession(ctx, t, pool, repo)
	spendOn(ctx, t, pool, sessionID, "50.00")
	budget := platform.DefaultTimeouts().NoProgressBudget()
	if refusal := askAutomatic(ctx, t, pool, sessionID, budget); refusal == nil || refusal.Reason != sessionguard.ReasonNoProgress {
		t.Fatalf("before the merge: %v, want refused no_progress", refusal)
	}
	if _, err := narvipg.NewGitHubPRSessionStore(pool).MarkSessionsProgressForMergedPR(ctx, repo, 9, "https://github.com/acme/np-merged/pull/9", databaseNow(ctx, t, pool)); err != nil {
		t.Fatal(err)
	}
	if refusal := askAutomatic(ctx, t, pool, sessionID, budget); refusal != nil {
		t.Fatalf("after the merge: %v, want admitted", refusal)
	}
}

// TestAutoRetrigger_NoProgress_DropsWithoutSpendingBudget: the automatic
// re-review is inside the no-progress budget (the owner, 2026-12-14): a
// debounce firing for a review session past it drops that firing -- no
// turn, none of the pull request's re-review budget spent, the pushed head
// kept, the debounce deleted -- with the crossing's warning and its one
// notice. Once a person mentions the bot, which the guard admits as a
// person's act and so opens a new window, the next firing reviews.
func TestAutoRetrigger_NoProgress_DropsWithoutSpendingBudget(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newAutoRetriggerFixture(ctx, t, pool)
	if _, err := f.repoSettings.UpsertAutoRetriggerReviewToggle(ctx, f.repoFullName, true); err != nil {
		t.Fatal(err)
	}
	spendOn(ctx, t, pool, f.sessionID, "50.00")
	f.setPendingHeadSHA(ctx, t, "sha-pushed-past-the-budget")
	f.armDebounceTimer(ctx, t)
	before := f.getPRSession(ctx, t).AutoRetriggerCount

	fetcher := &fakeReviewDiffFetcher{nextHeadSHA: "sha-live", nextBaseRef: "main", nextDiff: oneLineReadableDiff}
	r := newAutoRetriggerRegistry(ctx, t, pool, fetcher)
	fireDebounceTimer(ctx, t, r, f)

	if n := scalarInt(ctx, t, pool, `SELECT count(*) FROM turns WHERE session_id = $1 AND is_review_attempt`, f.sessionID); n != 0 {
		t.Fatalf("review turns = %d, want none past the budget", n)
	}
	row := f.getPRSession(ctx, t)
	if row.AutoRetriggerCount != before {
		t.Fatalf("auto_retrigger_count = %d, want %d: a refused firing spends no budget", row.AutoRetriggerCount, before)
	}
	if row.PendingRetriggerHeadSha == nil || *row.PendingRetriggerHeadSha != "sha-pushed-past-the-budget" {
		t.Fatalf("pending head = %v, want kept", row.PendingRetriggerHeadSha)
	}
	fetcher.mu.Lock()
	reads := fetcher.getPRCalls
	fetcher.mu.Unlock()
	if reads != 0 {
		t.Fatalf("pull request reads = %d, want none: refused before the code host is read", reads)
	}
	refusal := askAutomatic(ctx, t, pool, f.sessionID, platform.DefaultTimeouts().NoProgressBudget())
	if refusal == nil {
		t.Fatal("the session: admitted, want past its budget")
	}
	if warnings, atID, notices := noProgressRecorded(ctx, t, pool, f.sessionID, turnguard.WarningMessageID(*refusal)); warnings != 1 || atID != 1 || notices != 1 {
		t.Fatalf("warnings %d (%d at the crossing's id), notices %d; want one of each", warnings, atID, notices)
	}

	// A person mentions the bot: the code host's mention lane asks the
	// guard for a person's act (turnguard.OriginForRequest of its
	// requester), which, admitted, opens a new window.
	personsMention(ctx, t, pool, f.sessionID)
	f.armDebounceTimer(ctx, t)
	fireDebounceTimer(ctx, t, r, f)
	if n := scalarInt(ctx, t, pool, `SELECT count(*) FROM turns WHERE session_id = $1 AND is_review_attempt`, f.sessionID); n != 1 {
		t.Fatalf("review turns after a person's mention = %d, want the re-review", n)
	}
}

// personsMention admits a person's act on sessionID the way a mention of
// the bot is admitted -- the guard's admission of OriginPerson, committed
// -- which records the session's resumption.
func personsMention(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := narvipg.NewSessionStore(pool).WithTx(tx).GetActorEpochForUpdate(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, refusal, err := turnguard.New(pool, nil, false).Admit(ctx, tx, sessionID, sessionguard.OriginPerson, turnguard.StageCreate); err != nil || refusal != nil {
		t.Fatalf("a person's mention: refusal %v, error %v; want admitted", refusal, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestOwedReviewRequest_NoProgress_DroppedAndRequesterTold: a person's
// request owed after its pull request moved, served when the session has
// since run its budget of work with no observable progress, is dropped
// rather than re-run -- its re-run would be an automatic turn -- and its
// requester is told once why and how to resume it, beside the crossing's
// own warning and notice. Nothing is inserted.
func TestOwedReviewRequest_NoProgress_DroppedAndRequesterTold(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newContextFixture(ctx, t, pool, "acme/owed-no-progress", 861)
	seedOwedRequest(ctx, t, f, createRequester(ctx, t, pool, "no-progress"))
	spendOn(ctx, t, pool, f.sessionID, "50.00")
	auth := &fakeReviewRequestAuthorizer{allowed: true}
	rig := newOwedRig(ctx, t, pool, f.sessionID, nil, auth)

	pumpUntilOwedServed(ctx, t, rig, f)
	if runs := reRuns(ctx, t, f); len(runs) != 0 {
		t.Fatalf("re-runs = %d, want none past the budget", len(runs))
	}
	notices := dropNotices(ctx, t, f)
	if len(notices) != 1 || !strings.Contains(notices[0], "the Re-run review button") || !strings.Contains(notices[0], "run its budget of work with no observable progress") ||
		!strings.Contains(notices[0], "Ask for the review again to resume it.") || strings.Contains(notices[0], "spend cap") {
		t.Fatalf("drop notices = %q, want one telling the requester the session ran its budget, and how to resume it", notices)
	}
	if warnings := dropWarnings(ctx, t, f); len(warnings) != 1 || !strings.Contains(warnings[0], "no observable progress") {
		t.Fatalf("drop warnings = %q, want one saying why", warnings)
	}
	refusal := askAutomatic(ctx, t, pool, f.sessionID, platform.DefaultTimeouts().NoProgressBudget())
	if refusal == nil {
		t.Fatal("the session: admitted, want past its budget")
	}
	if warnings, atID, guardNotices := noProgressRecorded(ctx, t, pool, f.sessionID, turnguard.WarningMessageID(*refusal)); warnings != 1 || atID != 1 || guardNotices != 1 {
		t.Fatalf("guard warnings %d (%d at the crossing's id), notices %d; want the crossing's one of each", warnings, atID, guardNotices)
	}
	if n := sentPrompts(t, rig.commander); n != 0 {
		t.Fatalf("prompts sent = %d, want none", n)
	}
	if n := len(auth.requests()); n != 0 {
		t.Fatalf("authorizations asked = %d, want none: refused before anything was done for it", n)
	}
}
