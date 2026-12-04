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
