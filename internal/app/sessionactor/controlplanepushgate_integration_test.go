//go:build integration

package sessionactor

// This file proves, on real Postgres, the session actor's half of
// technical plan §30.4's rule that no sandbox holds a write-capable
// repository credential (controlplanepushgate.go): a turn of a session
// whose completed turns push is sent only to a gen whose ready advertised
// capabilities.controlPlanePush.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sandbox"
)

// pushReady is a ready of gen from a current agent, advertising
// controlPlanePush when capable.
func pushReady(gen int, capable bool) SandboxEvent {
	id := "ready-" + uuid.NewString()
	caps := `,"capabilities":{"reviewCheckout":true,"skipRepoHooks":true}`
	if capable {
		caps = `,"capabilities":{"reviewCheckout":true,"skipRepoHooks":true,"controlPlanePush":true}`
	}
	agentVersion, imageDigest := "dev", "unknown"
	return SandboxEvent{Type: "ready", Gen: gen, MessageID: id, AgentVersion: &agentVersion, ImageDigest: &imageDigest,
		Raw: json.RawMessage(fmt.Sprintf(`{"type":"ready","messageId":%q,"sessionId":"s","gen":%d,"timestamp":"2026-10-01T12:00:00Z","agentVersion":"dev","imageDigest":"unknown"%s}`, id, gen, caps))}
}

// TestApplyControlPlanePushGate: a pending turn of a live session whose
// repo names a branch is sent to a gen that advertised controlPlanePush.
// A gen without it, with a snapshot, is retired and the snapshot cleared,
// the next gen spawned fresh, never restored; a fresh one has its turn
// refused naming the remedy and is never retired; one that has sent no
// ready yet is waited for, the dispatch timer armed
// ControlPlanePushReadyRecheckInterval ahead. A shadow session and one
// with no repo naming a branch are sent their turn whatever the gen.
func TestApplyControlPlanePushGate(t *testing.T) {
	const (
		sent    = "sent"
		retired = "retired"
		refused = "refused"
		waited  = "waited"
	)
	for i, tc := range []struct {
		name string
		// capable: the gen's ready advertises controlPlanePush; noReady
		// sends none, the gen suspected while connecting instead.
		capable, noReady bool
		snapshot         bool
		shadow           bool
		branch           string
		want             string
	}{
		{name: "a capable gen", capable: true, branch: "feature-x", want: sent},
		{name: "a capable gen with a snapshot", capable: true, snapshot: true, branch: "feature-x", want: sent},
		{name: "an old fresh gen", branch: "feature-x", want: refused},
		{name: "an old gen with a snapshot", snapshot: true, branch: "feature-x", want: retired},
		{name: "a gen that has sent no ready", noReady: true, snapshot: true, branch: "feature-x", want: waited},
		{name: "a shadow session, an old gen with a snapshot", snapshot: true, shadow: true, branch: "feature-x", want: sent},
		{name: "no repo names a branch, an old gen with a snapshot", snapshot: true, want: sent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			repoFullName := fmt.Sprintf("acme/push-gate-%d-%d", i, time.Now().UnixNano())
			sessionID := createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{}, "repo", "https://github.com/"+repoFullName+".git", tc.branch)
			if _, err := narvipg.NewRepoSettingsStore(pool).UpsertLiveEgressEnabled(ctx, repoFullName, !tc.shadow); err != nil {
				t.Fatal(err)
			}
			seedReadySandbox(ctx, t, pool, sessionID)
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET control_plane_push_gen = NULL,
				snapshot_id = CASE WHEN $2::boolean THEN 'snap-old-agent' END WHERE session_id = $1`, sessionID, tc.snapshot); err != nil {
				t.Fatal(err)
			}
			pending := createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), sessionID, "change the code")
			rig := newContextRig(ctx, t, pool, sessionID, nil)

			if tc.noReady {
				if _, err := pool.Exec(ctx, `UPDATE sandboxes SET status = 'suspect', pre_suspect_status = 'connecting' WHERE session_id = $1`, sessionID); err != nil {
					t.Fatal(err)
				}
				settle(ctx, t, rig.actor)
			} else {
				deliver(ctx, t, rig.actor, pushReady(1, tc.capable))
			}

			got, err := narvipg.NewTurnStore(pool).Get(ctx, pending.ID)
			if err != nil {
				t.Fatal(err)
			}
			sb, err := narvipg.NewSandboxStore(pool).Get(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			rebuild := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%through the control plane%' AND payload::text LIKE '%Rebuild the sandbox image%'`, sessionID)
			switch tc.want {
			case sent:
				if prompts := sentPromptsOf(t, rig.commander); len(prompts) != 1 || prompts[0].Text != "change the code" {
					t.Fatalf("prompts %+v, want the turn's, sent", prompts)
				}
				if got.Status != sqlcgen.TurnStatusProcessing || rig.provider.callCount() != 0 {
					t.Fatalf("turn %s, fresh spawns %d; want processing on the live gen", got.Status, rig.provider.callCount())
				}
			case refused:
				if n := len(sentPayloads(rig.commander)); n != 0 {
					t.Fatalf("%d commands sent to a gen that cannot push through the control plane, want none", n)
				}
				if got.Status != sqlcgen.TurnStatusFailed || got.DispatchedAt.Valid {
					t.Fatalf("turn %s, dispatched %v; want failed before it started", got.Status, got.DispatchedAt.Valid)
				}
				if rebuild != 1 {
					t.Fatalf("%d warnings naming the agent and the remedy, want 1", rebuild)
				}
				if rig.provider.callCount() != 0 || sb.Gen != 1 || sandbox.IsDeadSandboxStatus(sandbox.State(sb.Status)) {
					t.Fatalf("fresh spawns %d, sandbox gen %d %s; want the fresh gen kept: a respawn boots the same image", rig.provider.callCount(), sb.Gen, sb.Status)
				}
			case retired:
				if n := len(sentPayloads(rig.commander)); n != 0 {
					t.Fatalf("%d commands sent to a gen that cannot push through the control plane, want none", n)
				}
				if got.Status != sqlcgen.TurnStatusPending {
					t.Fatalf("turn %s, want pending for the fresh gen", got.Status)
				}
				if rig.provider.callCount() != 1 || rig.provider.restoreCallCount() != 0 {
					t.Fatalf("fresh spawns %d, restores %d; want the gen retired and one fresh spawn", rig.provider.callCount(), rig.provider.restoreCallCount())
				}
				if sb.SnapshotID != nil || sb.Gen != 2 {
					t.Fatalf("sandbox: snapshot %v, gen %d; want the snapshot cleared and gen 2", sb.SnapshotID, sb.Gen)
				}
				if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%snap-old-agent%' AND payload::text LIKE '%through the control plane%'`, sessionID); n != 1 {
					t.Fatalf("%d warnings naming the discarded snapshot and why, want 1", n)
				}
			case waited:
				if n := len(sentPayloads(rig.commander)); n != 0 {
					t.Fatalf("%d commands sent to a gen that has sent no ready, want none", n)
				}
				if got.Status != sqlcgen.TurnStatusPending || rebuild != 0 || rig.provider.callCount() != 0 || sb.SnapshotID == nil {
					t.Fatalf("turn %s, %d rebuild warnings, %d spawns, snapshot %v; want the turn waiting, nothing retired or refused", got.Status, rebuild, rig.provider.callCount(), sb.SnapshotID)
				}
				var dueSeconds float64
				if err := pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM fires_at - now())::float8 FROM session_timers WHERE session_id = $1 AND name = $2`, sessionID, TimerDispatch).Scan(&dueSeconds); err != nil {
					t.Fatalf("read the dispatch timer: %v", err)
				}
				if dueSeconds < 5 || dueSeconds > 10 {
					t.Fatalf("dispatch timer due in %.1fs, want about ControlPlanePushReadyRecheckInterval (10s)", dueSeconds)
				}
			}
		})
	}
}

// TestControlPlanePushGate_AReSentTurnIsGatedOnItsNewGen: a processing
// turn whose gen changed is re-sent to the new gen only through the same
// gate. A new gen without controlPlanePush and with no snapshot fails the
// turn forward, naming the remedy, and nothing is sent to it; one with a
// snapshot is retired once, the snapshot cleared, and a fresh gen spawned
// for the still-processing turn, the fresh lineage counted once under
// push_retired, never carried.
func TestControlPlanePushGate_AReSentTurnIsGatedOnItsNewGen(t *testing.T) {
	for i, tc := range []struct {
		name     string
		snapshot bool
	}{
		{name: "a fresh gen without the capability"},
		{name: "a gen without the capability, with a snapshot", snapshot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			repoFullName := fmt.Sprintf("acme/push-gate-resend-%d-%d", i, time.Now().UnixNano())
			sessionID := createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{}, "repo", "https://github.com/"+repoFullName+".git", "feature-x")
			if _, err := narvipg.NewRepoSettingsStore(pool).UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
				t.Fatal(err)
			}
			seedReadySandbox(ctx, t, pool, sessionID)
			turns := narvipg.NewTurnStore(pool)
			processing := createPendingTurn(ctx, t, turns, sessionID, "change the code")
			gen1, firstMessage := int32(1), "msg-gen-1"
			if _, err := turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
				ID: processing.ID, Status: sqlcgen.TurnStatusProcessing,
				DispatchedAt:         pgtype.Timestamptz{Time: time.Now(), Valid: true},
				DispatchedSandboxGen: &gen1, DispatchedMessageID: &firstMessage,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE sandboxes SET gen = 2, control_plane_push_gen = NULL,
				snapshot_id = CASE WHEN $2::boolean THEN 'snap-old-agent' END WHERE session_id = $1`, sessionID, tc.snapshot); err != nil {
				t.Fatal(err)
			}
			counts := freshLineageCounts(ctx, t)
			rig := newContextRig(ctx, t, pool, sessionID, nil)

			deliver(ctx, t, rig.actor, pushReady(2, false))

			if n := len(sentPayloads(rig.commander)); n != 0 {
				t.Fatalf("commands %v re-sent to a gen that cannot push through the control plane, want none", sentCommandTypes(t, rig.commander))
			}
			if !tc.snapshot {
				waitForTurnStatus(ctx, t, turns, processing.ID, sqlcgen.TurnStatusFailed)
				if n := countRows(ctx, t, pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload::text LIKE '%through the control plane%' AND payload::text LIKE '%Rebuild the sandbox image%'`, sessionID); n != 1 {
					t.Fatalf("%d warnings naming the agent and the remedy, want 1", n)
				}
				if rig.provider.callCount() != 0 {
					t.Fatalf("fresh spawns %d, want none: a respawn boots the same image", rig.provider.callCount())
				}
				return
			}
			if got, err := turns.Get(ctx, processing.ID); err != nil || got.Status != sqlcgen.TurnStatusProcessing {
				t.Fatalf("turn %v (%v), want still processing, for the fresh gen", got.Status, err)
			}
			if rig.provider.callCount() != 1 || rig.provider.restoreCallCount() != 0 {
				t.Fatalf("fresh spawns %d, restores %d; want the gen retired once and one fresh spawn", rig.provider.callCount(), rig.provider.restoreCallCount())
			}
			sb, err := narvipg.NewSandboxStore(pool).Get(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if sb.SnapshotID != nil || sb.Gen != 3 {
				t.Fatalf("sandbox: snapshot %v, gen %d; want the snapshot cleared and gen 3", sb.SnapshotID, sb.Gen)
			}
			waitUntil(t, 5*time.Second, func() bool {
				return countDelta(counts, freshLineageCounts(ctx, t))[string(sandbox.LineageCausePushRetired)] == 1
			})
			if got := countDelta(counts, freshLineageCounts(ctx, t)); len(got) != 1 {
				t.Fatalf("fresh lineages counted %v, want push_retired once, never carried", got)
			}
		})
	}
}

// TestControlPlanePushGate_AGenMidSnapshotIsRetiredAtOnce: a gen the gate
// retires is retired even while its snapshot after a turn is in progress,
// and that snapshot is forgotten (forgetRetiredGensSnapshot): the next gen
// boots fresh within the same dispatch, nothing is sent to the retired
// gen, and the snapshot's late report matches nothing. Turn 1 completes
// on gen 1 of a live session, whose agent cannot push through the control
// plane and which holds a snapshot, with turn 2 queued.
func TestControlPlanePushGate_AGenMidSnapshotIsRetiredAtOnce(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	repoFullName := fmt.Sprintf("acme/push-gate-mid-snapshot-%d", time.Now().UnixNano())
	sessionID := createTestSessionWithRepos(ctx, t, pool, pgtype.UUID{}, "repo", "https://github.com/"+repoFullName+".git", "feature-x")
	if _, err := narvipg.NewRepoSettingsStore(pool).UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
		t.Fatal(err)
	}
	rig := newRunwayRig(ctx, t, runwayRigOptions{pool: pool, sessionID: sessionID, beforeActor: func(pool *pgxpool.Pool, sessionID pgtype.UUID) {
		if _, err := pool.Exec(ctx, `UPDATE turns SET status = 'processing', dispatched_at = now(), dispatched_sandbox_gen = 1 WHERE session_id = $1`, sessionID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE sandboxes SET control_plane_push_gen = NULL WHERE session_id = $1`, sessionID); err != nil {
			t.Fatal(err)
		}
	}})
	queued := createTurnArmingDispatch(ctx, t, pool, sessionID, "a request queued behind the first")
	counts := freshLineageCounts(ctx, t)

	deliver(ctx, t, rig.actor, completedEvent(1))
	cmd := onlySnapshotCommand(t, rig.commander)
	waitUntil(t, 5*time.Second, func() bool { return rig.provider.callCount() == 1 })

	if n := promptCount(rig.commander); n != 0 {
		t.Fatalf("%d prompts sent, want none to the retired gen", n)
	}
	if rig.provider.restoreCallCount() != 0 {
		t.Fatalf("restores %d, want none: the gen's snapshots are discarded with it", rig.provider.restoreCallCount())
	}
	row := rig.sandbox(ctx, t)
	if row.Gen != 2 || row.PendingSnapshotMessageID != nil || row.SnapshotID != nil {
		t.Fatalf("sandbox gen %d, pending snapshot %v, snapshot %v; want gen 2, nothing pending, nothing to restore", row.Gen, row.PendingSnapshotMessageID, row.SnapshotID)
	}
	if got, err := narvipg.NewTurnStore(pool).Get(ctx, queued.ID); err != nil || got.Status != sqlcgen.TurnStatusPending {
		t.Fatalf("the queued turn: %v, %v; want pending for the fresh gen", got.Status, err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		return countDelta(counts, freshLineageCounts(ctx, t))[string(sandbox.LineageCausePushRetired)] == 1
	})

	// The forgotten snapshot's late report matches nothing.
	deliver(ctx, t, rig.actor, snapshotReady(1, cmd.MessageId, "snap-late", `{"agentProtocol":"1.31.0"}`))
	if row := rig.sandbox(ctx, t); row.SnapshotID != nil {
		t.Fatalf("snapshot %s recorded from the retired gen's late report, want none", *row.SnapshotID)
	}
}
