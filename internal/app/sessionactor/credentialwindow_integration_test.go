//go:build integration

package sessionactor

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// readWindowForTest reads the credential windows of sessionID's sandbox at
// gen with the shipped bound.
func readWindowForTest(ctx context.Context, t *testing.T, sandboxes *narvipg.SandboxStore, sessionID pgtype.UUID, gen int32) CreatorCredentialWindow {
	t.Helper()
	w, err := ReadCreatorCredentialWindow(ctx, sandboxes, sessionID, gen, platform.DefaultTimeouts().MCPStatusDeliveryWindow)
	if err != nil {
		t.Fatalf("ReadCreatorCredentialWindow: %v", err)
	}
	return w
}

// lastCommandType is the type of the last command the fake commander
// accepted (commandTypes, sessionguard_integration_test.go).
func lastCommandType(t *testing.T, c *fakeSendCommander) string {
	t.Helper()
	types := commandTypes(c)
	if len(types) == 0 {
		t.Fatal("no command was sent")
	}
	return types[len(types)-1]
}

// TestCreatorCredentialWindow_UnansweredPushThenNextTurn_ClosesOnceTheBoundPasses:
// a completed turn's push is sent and never answered -- no push_complete,
// no push_error -- and the next turn is dispatched to the same gen while
// the delivery stamp is still set. The push window is open while the
// stamp is younger than MCPStatusDeliveryWindow, as every reader of the
// stamp counts the delivery as under way; once the bound has passed on the
// database's clock it is closed, the stamp still set, and the sandbox
// running a turn is outside both windows.
func TestCreatorCredentialWindow_UnansweredPushThenNextTurn_ClosesOnceTheBoundPasses(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessionID := createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{},
		"repo1", "https://github.com/window-owner/repo1.git", "feature-x")
	if _, err := narvipg.NewRepoSettingsStore(pool).UpsertLiveEgressEnabled(ctx, "window-owner/repo1", true); err != nil {
		t.Fatalf("arm live egress: %v", err)
	}
	sandboxStore := narvipg.NewSandboxStore(pool)
	if _, err := sandboxStore.Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if _, err := sandboxStore.UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: sessionID, Status: sqlcgen.SandboxStatusReady}); err != nil {
		t.Fatalf("move sandbox to ready: %v", err)
	}
	markRepoHooksCapable(ctx, t, pool, sessionID)

	turnStore := narvipg.NewTurnStore(pool)
	first := createProcessingTurn(ctx, t, turnStore, sessionID)
	if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_at = now(), dispatched_sandbox_gen = 1 WHERE id = $1`, first.ID); err != nil {
		t.Fatalf("stamp the first turn's dispatch: %v", err)
	}

	commander := &fakeSendCommander{}
	r := newDispatchTestRegistry(t, ctx, pool, nil, commander)
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}

	// The first turn completes: its post-turn snapshot and its push are
	// sent, and the commander accepts both. Nothing ever answers the push.
	sendSandboxEventForTest(ctx, t, a, SandboxEvent{
		Type: "execution_complete",
		Gen:  1,
		Raw:  executionCompleteRaw(t, sessionID.String(), 1, sandboxws.ExecutionCompleteOutcomeCompleted),
	})
	waitUntil(t, 5*time.Second, func() bool { return commander.callCount() == 2 })
	if got := commandTypes(commander); len(got) != 2 || got[0] != "snapshot" || got[1] != "push" {
		t.Fatalf("commands = %v, want the post-turn snapshot, then the push", got)
	}
	if w := readWindowForTest(ctx, t, sandboxStore, sessionID, 1); !w.Push || w.Boot {
		t.Fatalf("after the push was sent: window = %+v, want the push window open and the boot window closed", w)
	}

	// The snapshot is reported (the row back to ready, as snapshot_ready
	// leaves it), and the next turn is dispatched to the same gen, the
	// push still unanswered.
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'ready', snapshot_started_at = NULL, snapshot_start_message_id = NULL WHERE session_id = $1`, sessionID); err != nil {
		t.Fatalf("report the snapshot: %v", err)
	}
	next := createPendingTurn(ctx, t, turnStore, sessionID, "the next thing")
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 5*time.Second, func() bool { return commander.callCount() == 3 })
	if got := lastCommandType(t, commander); got != "prompt" {
		t.Fatalf("third command = %q, want prompt", got)
	}
	got, err := turnStore.Get(ctx, next.ID)
	if err != nil {
		t.Fatalf("get the next turn: %v", err)
	}
	if got.Status != sqlcgen.TurnStatusProcessing || got.DispatchedSandboxGen == nil || *got.DispatchedSandboxGen != 1 {
		t.Fatalf("next turn status %s on gen %v, want processing on gen 1", got.Status, got.DispatchedSandboxGen)
	}
	if w := readWindowForTest(ctx, t, sandboxStore, sessionID, 1); !w.Push {
		t.Fatalf("inside the bound: window = %+v, want the push window still open (the bounded residual)", w)
	}

	// The bound passes on the database's clock: the stamp is still set,
	// and the window is closed.
	bound := platform.DefaultTimeouts().MCPStatusDeliveryWindow
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET pr_delivery_started_at = now() - make_interval(secs => $2) WHERE session_id = $1`,
		sessionID, (bound + time.Minute).Seconds()); err != nil {
		t.Fatalf("age the delivery stamp past the bound: %v", err)
	}
	row, err := sandboxStore.Get(ctx, sessionID)
	if err != nil {
		t.Fatalf("get sandbox: %v", err)
	}
	if !row.PrDeliveryStartedAt.Valid {
		t.Fatal("the delivery stamp was cleared; this case is the stamp nothing clears")
	}
	if w := readWindowForTest(ctx, t, sandboxStore, sessionID, 1); w.Open() {
		t.Fatalf("past the bound: window = %+v, want both windows closed", w)
	}
}

// TestCreatorCredentialWindow_SuspectGenDispatchedTo_EndsItsBootWindow: a
// gen suspected while booting, with no turn dispatched to it, is inside
// its boot window -- it may still be cloning. The actor dispatches a
// pending turn to a suspect gen; once it has, the gen's boot window is
// closed, and stays closed when the gen's next frame returns it to
// booting, with the prompt running.
func TestCreatorCredentialWindow_SuspectGenDispatchedTo_EndsItsBootWindow(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	sessionID := createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{},
		"repo1", "https://github.com/window-owner/repo1.git", "feature-x")
	sandboxStore := narvipg.NewSandboxStore(pool)
	if _, err := sandboxStore.Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'suspect', pre_suspect_status = 'booting' WHERE session_id = $1`, sessionID); err != nil {
		t.Fatalf("suspect the sandbox mid-boot: %v", err)
	}
	markRepoHooksCapable(ctx, t, pool, sessionID)
	if w := readWindowForTest(ctx, t, sandboxStore, sessionID, 1); !w.Boot {
		t.Fatalf("suspected mid-boot, no turn: window = %+v, want the boot window open", w)
	}

	turnStore := narvipg.NewTurnStore(pool)
	pending := createPendingTurn(ctx, t, turnStore, sessionID, "do the thing")
	commander := &fakeSendCommander{}
	r := newDispatchTestRegistry(t, ctx, pool, nil, commander)
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	sendEnsureDispatched(ctx, t, a)
	waitUntil(t, 5*time.Second, func() bool { return commander.callCount() == 1 })
	if got := lastCommandType(t, commander); got != "prompt" {
		t.Fatalf("command = %q, want prompt", got)
	}
	got, err := turnStore.Get(ctx, pending.ID)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	if got.DispatchedSandboxGen == nil || *got.DispatchedSandboxGen != 1 {
		t.Fatalf("turn dispatched to gen %v, want 1", got.DispatchedSandboxGen)
	}
	if w := readWindowForTest(ctx, t, sandboxStore, sessionID, 1); w.Boot {
		t.Fatalf("after a turn was dispatched to the suspect gen: window = %+v, want the boot window closed", w)
	}

	// The gen's next frame returns it to the state it was suspected from.
	if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'booting', pre_suspect_status = NULL WHERE session_id = $1`, sessionID); err != nil {
		t.Fatalf("return the sandbox to booting: %v", err)
	}
	if w := readWindowForTest(ctx, t, sandboxStore, sessionID, 1); w.Open() {
		t.Fatalf("booting again with the prompt running: window = %+v, want both windows closed", w)
	}
}
