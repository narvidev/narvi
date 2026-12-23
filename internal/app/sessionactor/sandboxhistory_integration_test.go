//go:build integration

package sessionactor

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sandbox"
)

// history is the session's superseded gens, oldest first.
func (r *lineageRig) history(ctx context.Context, t *testing.T) []sqlcgen.SandboxHistory {
	t.Helper()
	rows, err := r.pool.Query(ctx, `SELECT * FROM sandbox_history WHERE session_id = $1 ORDER BY gen, archived_at`, r.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[sqlcgen.SandboxHistory])
	if err != nil {
		t.Fatalf("read sandbox_history: %v", err)
	}
	return out
}

// TestSandboxHistory_EveryClaimArchivesTheGenItReplaces: whatever replaces
// a gen -- a spawn, one that starts a fresh lineage, a respawn of a stuck
// one, a restore, a resume, a rotation that restores or spawns fresh --
// leaves one row for it, with its last status, its last sign of life, its
// snapshot and what replaced it.
func TestSandboxHistory_EveryClaimArchivesTheGenItReplaces(t *testing.T) {
	const compatible = `UPDATE sandboxes SET snapshot_id = 'snap-1', snapshot_provenance_id = 'snap-1', snapshot_agent_protocol = '1.31.0', snapshot_minted_at = now() WHERE session_id = $1`
	for _, tc := range []struct {
		name    string
		resume  bool
		earlier bool // a turn was dispatched to gen 1
		seed    []string
		status  sqlcgen.SandboxStatus
		want    sandbox.Replacement
	}{
		{name: "a spawn that loses nothing", status: sqlcgen.SandboxStatusFailed, want: sandbox.ReplacedBySpawn},
		{name: "a fresh lineage", earlier: true, status: sqlcgen.SandboxStatusFailed, want: sandbox.ReplacedByFreshLineage},
		{name: "a stuck gen", status: sqlcgen.SandboxStatusSpawning, want: sandbox.ReplacedByForceRespawn},
		{name: "a stuck gen that had run a turn", earlier: true, status: sqlcgen.SandboxStatusConnecting, want: sandbox.ReplacedByForceRespawn},
		{name: "a restore", earlier: true, seed: []string{compatible}, status: sqlcgen.SandboxStatusStopped, want: sandbox.ReplacedByRestore},
		{name: "a resume", resume: true, earlier: true, seed: []string{`UPDATE sandboxes SET provider_id = 'object-of-gen-1' WHERE session_id = $1`},
			status: sqlcgen.SandboxStatusStopped, want: sandbox.ReplacedByResume},
		{name: "a rotation, restored", earlier: true, seed: []string{compatible,
			`UPDATE sandboxes SET rotation_gen = gen, rotation_started_at = now() - interval '1 minute' WHERE session_id = $1`},
			status: sqlcgen.SandboxStatusStopped, want: sandbox.ReplacedByRotation},
		{name: "a rotation, spawned fresh", earlier: true, seed: []string{`UPDATE sandboxes SET rotation_gen = gen, rotation_started_at = now() WHERE session_id = $1`},
			status: sqlcgen.SandboxStatusStopped, want: sandbox.ReplacedByRotation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var before sqlcgen.Sandbox
			rig := newLineageRig(ctx, t, lineageRigOptions{
				provider: &fakeSpawnProvider{resumeSupported: tc.resume},
				seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
					if tc.earlier {
						rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
					}
					for _, sql := range tc.seed {
						rig.exec(ctx, t, sql)
					}
					rig.exec(ctx, t, `UPDATE sandboxes SET created_at = now() - interval '2 hours', last_seen_at = now() - interval '90 minutes' WHERE session_id = $1`)
					rig.setStatus(ctx, t, tc.status)
					before = rig.sandbox(ctx, t)
				},
			})

			rig.respawn(ctx, t, "carry on")

			rows := rig.history(ctx, t)
			if len(rows) != 1 {
				t.Fatalf("%d history rows, want gen 1's alone: %+v", len(rows), rows)
			}
			got := rows[0]
			if got.Gen != 1 || got.Status != tc.status || stringOrEmpty(got.ReplacedBy) != string(tc.want) {
				t.Errorf("archived gen %d, %s, replaced by %q; want gen 1, %s, %q", got.Gen, got.Status, stringOrEmpty(got.ReplacedBy), tc.status, tc.want)
			}
			if !got.CreatedAt.Time.Equal(before.CreatedAt.Time) || !got.LastSeenAt.Time.Equal(before.LastSeenAt.Time) {
				t.Errorf("began %v, last seen %v; want the row's own %v and %v", got.CreatedAt.Time, got.LastSeenAt.Time, before.CreatedAt.Time, before.LastSeenAt.Time)
			}
			if stringOrEmpty(got.SnapshotID) != stringOrEmpty(before.SnapshotID) || got.SnapshotSuppressedInShadow != before.SnapshotSuppressedInShadow {
				t.Errorf("snapshot %q, suppressed %v; want the row's own", stringOrEmpty(got.SnapshotID), got.SnapshotSuppressedInShadow)
			}
		})
	}
}

// TestSandboxHistory_AFirstClaimArchivesNothing: a session with no sandbox
// yet has no gen to supersede.
func TestSandboxHistory_AFirstClaimArchivesNothing(t *testing.T) {
	ctx := context.Background()
	rig := newLineageRig(ctx, t, lineageRigOptions{noSandbox: true})
	rig.respawn(ctx, t, "start the work")
	if rows := rig.history(ctx, t); len(rows) != 0 {
		t.Fatalf("history after a first spawn: %+v, want none", rows)
	}
}

// TestSandboxHistory_AClaimRolledBackArchivesNothing: the row and the claim
// live or die together.
func TestSandboxHistory_AClaimRolledBackArchivesNothing(t *testing.T) {
	ctx := context.Background()
	rig := newLineageRig(ctx, t, lineageRigOptions{})
	tx, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	row, err := rig.sandboxes.WithTx(tx).UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{SessionID: rig.sessionID})
	if err != nil || row.Gen != 2 {
		t.Fatalf("claim: gen %d, %v; want gen 2", row.Gen, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := rig.history(ctx, t); len(rows) != 0 || rig.sandbox(ctx, t).Gen != 1 {
		t.Fatalf("after the rollback: gen %d, history %+v; want gen 1 and none", rig.sandbox(ctx, t).Gen, rows)
	}
}

// TestSandboxHistory_AClaimTouchesItsOwnSessionAndGen: a claim archives its
// own session's gen, never another's, reads that gen's beginning from its own
// session's history, though another's has a row of the same gen, and names a
// fresh lineage on the gen it replaced alone.
func TestSandboxHistory_AClaimTouchesItsOwnSessionAndGen(t *testing.T) {
	ctx := context.Background()
	rig := newLineageRig(ctx, t, lineageRigOptions{})
	other := *rig
	other.sessionID = createTestSession(ctx, t, rig.pool)
	if _, err := rig.sandboxes.Create(ctx, other.sessionID); err != nil {
		t.Fatal(err)
	}
	spawn := string(sandbox.ReplacedBySpawn)
	claim := func(r *lineageRig) {
		t.Helper()
		if _, err := r.sandboxes.UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{SessionID: r.sessionID, ReplacedBy: &spawn}); err != nil {
			t.Fatal(err)
		}
	}

	claim(rig)
	if own, others := rig.history(ctx, t), other.history(ctx, t); len(own) != 1 || len(others) != 0 {
		t.Fatalf("after one session's claim: %d rows of its own and %d of the other's, want 1 and none", len(own), len(others))
	}
	claim(&other) // archives the other's gen 1, later than this one's
	claim(rig)
	own := rig.history(ctx, t)
	if len(own) != 2 || !own[1].CreatedAt.Time.Equal(own[0].ArchivedAt.Time) {
		t.Fatalf("history %+v, want gen 2 begun when this session's own gen 1 was archived", own)
	}

	claim(&other)
	if err := rig.sandboxes.MarkReplacedByFreshLineage(ctx, rig.sessionID, 2); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range append(rig.history(ctx, t), other.history(ctx, t)...) {
		got = append(got, stringOrEmpty(row.ReplacedBy))
	}
	if want := []string{spawn, string(sandbox.ReplacedByFreshLineage), spawn, spawn}; !slices.Equal(got, want) {
		t.Errorf("gens 1 and 2, then the other session's, read %q, want %q: the fresh lineage on this gen 2 alone", got, want)
	}
}

// TestSandboxHistoryQuery runs the shipped query over a session whose gen 2
// was replaced by a release that wrote no row: the gens in order with the
// live one last, each one's beginning its predecessor's end, the time it
// lived apart from the time it waited, and the hole said rather than
// filled.
func TestSandboxHistoryQuery(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile("../../../deploy/observability/queries/sandbox-history.sql")
	if err != nil {
		t.Fatal(err)
	}
	rig := newLineageRig(ctx, t, lineageRigOptions{})
	claim := func(by sandbox.Replacement) {
		t.Helper()
		value := string(by)
		if _, err := rig.sandboxes.UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{SessionID: rig.sessionID, ReplacedBy: &value}); err != nil {
			t.Fatal(err)
		}
	}
	// Gen 1 began an hour before its last sign of life, 40 minutes ago.
	rig.exec(ctx, t, `UPDATE sandboxes SET status = 'stopped', created_at = now() - interval '100 minutes', last_seen_at = now() - interval '40 minutes' WHERE session_id = $1`)
	claim(sandbox.ReplacedByRestore)
	// Gen 2 lived 5 minutes of the 20 since, and was archived by its claim.
	rig.exec(ctx, t, `UPDATE sandbox_history SET archived_at = now() - interval '20 minutes' WHERE session_id = $1 AND gen = 1`)
	rig.exec(ctx, t, `UPDATE sandboxes SET status = 'ready', last_seen_at = now() - interval '15 minutes' WHERE session_id = $1`)
	claim(sandbox.ReplacedByForceRespawn)
	// The previous release replaced gen 3: the gen moves, no row.
	rig.exec(ctx, t, `UPDATE sandboxes SET gen = 4, status = 'stopped', last_seen_at = now() - interval '1 minute' WHERE session_id = $1`)
	claim(sandbox.ReplacedByFreshLineage)
	// Another session with a history of its own is no part of this one's.
	other := createTestSession(ctx, t, rig.pool)
	for range 6 {
		if _, err := rig.sandboxes.UpsertForSpawn(ctx, sqlcgen.UpsertSandboxForSpawnParams{SessionID: other}); err != nil {
			t.Fatal(err)
		}
	}

	type gen struct {
		Gen           int32
		Status        string
		BeganAt       pgtype.Timestamptz
		LastSeenAt    pgtype.Timestamptz
		ReplacedAt    pgtype.Timestamptz
		ReplacedBy    *string
		LivedSeconds  *int64
		WaitedSeconds *int64
		MissingBefore int32
	}
	rows, err := rig.pool.Query(ctx, strings.TrimSuffix(strings.TrimSpace(string(raw)), ";"), rig.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByName[gen])
	if err != nil {
		t.Fatalf("run sandbox-history.sql: %v", err)
	}
	near := func(v *int64, want time.Duration) bool {
		return v != nil && time.Duration(*v)*time.Second >= want-30*time.Second && time.Duration(*v)*time.Second <= want+30*time.Second
	}
	if len(got) != 4 {
		t.Fatalf("%d gens %+v, want 1, 2, 4 and the live 5", len(got), got)
	}
	for i, want := range []struct {
		gen           int32
		status, by    string
		lived, waited time.Duration
		missing       int32
	}{
		{1, "stopped", "restore", time.Hour, 20 * time.Minute, 0},
		{2, "ready", "force_respawn", 5 * time.Minute, 15 * time.Minute, 0},
	} {
		g := got[i]
		if g.Gen != want.gen || g.Status != want.status || stringOrEmpty(g.ReplacedBy) != want.by || g.MissingBefore != want.missing ||
			!near(g.LivedSeconds, want.lived) || !near(g.WaitedSeconds, want.waited) {
			t.Errorf("gen %d = %+v (lived %v, waited %v), want %+v", i, g, orNull(g.LivedSeconds), orNull(g.WaitedSeconds), want)
		}
	}
	if g := got[2]; g.Gen != 4 || g.BeganAt.Valid || g.LivedSeconds != nil || g.MissingBefore != 1 || stringOrEmpty(g.ReplacedBy) != "fresh_lineage" {
		t.Errorf("the gen after the hole = %+v, want gen 4 with no known beginning and one missing before it", g)
	}
	if g := got[3]; g.Gen != 5 || !g.BeganAt.Time.Equal(got[2].ReplacedAt.Time) || g.ReplacedAt.Valid || g.ReplacedBy != nil || g.WaitedSeconds != nil {
		t.Errorf("the live gen = %+v, want gen 5, begun when gen 4 was replaced, not replaced itself", g)
	}
}

// orNull is v for a failure message.
func orNull(v *int64) any {
	if v == nil {
		return "NULL"
	}
	return *v
}
