//go:build integration

package sessionactor

// This file proves, on real Postgres and the real claim, the runtime arm
// of technical plan §35.5b: a snapshot minted under another agent runtime
// than the session runs, a snapshot recording none read as OpenCode's, is
// never restored as is. The sandbox spawns fresh, the snapshot is cleared,
// one continuity warning names both runtimes, the session's conversation
// is forgotten and the new gen is marked a fresh lineage, which carries
// the recap; a snapshot of the session's own runtime restores as before.

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/sandbox"
)

func TestRestore_OpenCodeSnapshotForAPiSession(t *testing.T) {
	const snapshotID = "snap-runtime"
	// recordSnapshot is the sandbox at gen 1, stopped, its snapshot recorded
	// by a current agent, under runtime when it is not "".
	recordSnapshot := func(runtime string) []string {
		seed := []string{`UPDATE sandboxes SET status = 'stopped', snapshot_id = '` + snapshotID + `', snapshot_provenance_id = '` + snapshotID + `',
			snapshot_agent_protocol = '` + contracts.Version + `', snapshot_minted_at = now() WHERE session_id = $1`}
		if runtime != "" {
			seed = append(seed, `UPDATE sandboxes SET snapshot_runtime_name = '`+runtime+`', snapshot_runtime_name_recorded_id = snapshot_id WHERE session_id = $1`)
		}
		return seed
	}
	for _, tc := range []struct {
		name    string
		session agentruntime.Name
		// snapshot is the runtime the snapshot records, "" for none.
		snapshot string
		refused  bool
		// named is what the refusal's warning names.
		named []string
	}{
		{name: "OpenCode's snapshot, a pi session", session: agentruntime.Pi, snapshot: "opencode", refused: true,
			named: []string{"taken under the agent runtime opencode", "this session runs on pi"}},
		{name: "a snapshot recording no runtime, a pi session", session: agentruntime.Pi, refused: true,
			named: []string{"records no agent runtime, so it was taken under opencode", "this session runs on pi"}},
		{name: "pi's snapshot, an OpenCode session", session: agentruntime.OpenCode, snapshot: "pi", refused: true,
			named: []string{"taken under the agent runtime pi", "this session runs on opencode"}},
		{name: "pi's snapshot, a pi session", session: agentruntime.Pi, snapshot: "pi"},
		{name: "a snapshot recording no runtime, an OpenCode session", session: agentruntime.OpenCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			counts := freshLineageCounts(ctx, t)
			before := restoreCounts(ctx, t)
			offer := modelGateOffer(t, runtimeTestPiModel, nil)
			rig := newLineageRig(ctx, t, lineageRigOptions{
				session: func(ctx context.Context, t *testing.T, pool *pgxpool.Pool) pgtype.UUID {
					// No repository, so no shadow mode downgrades the restore.
					return createRuntimeSession(ctx, t, pool, tc.session, sqlcgen.CreateSessionParams{Repos: []byte(`[]`)})
				},
				offer: &offer,
				seed: func(ctx context.Context, t *testing.T, rig *lineageRig) {
					rig.seedEarlierTurn(ctx, t, 1, sqlcgen.TurnStatusCompleted)
					rig.setConversationID(ctx, t, "conv-of-gen-1")
					for _, sql := range recordSnapshot(tc.snapshot) {
						rig.exec(ctx, t, sql)
					}
				},
			})

			rig.respawn(ctx, t, "carry on")

			if !tc.refused {
				if rig.provider.restoreCallCount() != 1 || rig.provider.callCount() != 0 {
					t.Fatalf("restores %d, fresh spawns %d; want the snapshot restored", rig.provider.restoreCallCount(), rig.provider.callCount())
				}
				if got := stringOrEmpty(rig.sandbox(ctx, t).SnapshotID); got != snapshotID {
					t.Fatalf("snapshot %q after the restore, want %q kept", got, snapshotID)
				}
				if warnings := storedWarnings(ctx, t, rig.pool, rig.sessionID); len(warnings) != 0 {
					t.Fatalf("warnings %+v, want none for a restore", warnings)
				}
				return
			}

			if rig.provider.callCount() != 1 || rig.provider.restoreCallCount() != 0 {
				t.Fatalf("fresh spawns %d, restores %d; want one fresh spawn and no restore", rig.provider.callCount(), rig.provider.restoreCallCount())
			}
			row := rig.sandbox(ctx, t)
			if row.SnapshotID != nil || row.SnapshotProvenanceID != nil || row.SnapshotRuntimeName != nil {
				t.Fatalf("snapshot %v, provenance %v, runtime %v after the refusal; want the snapshot and its provenance cleared",
					row.SnapshotID, row.SnapshotProvenanceID, row.SnapshotRuntimeName)
			}
			rig.assertMarked(ctx, t, 2)
			if id := rig.conversationID(ctx, t); id != nil {
				t.Fatalf("conversation id %q after the refusal, want it forgotten: the snapshot's conversation is not held", *id)
			}
			warnings := storedWarnings(ctx, t, rig.pool, rig.sessionID)
			if len(warnings) != 1 || warnings[0].messageID != snapshotRefusalMessageIDPrefix+snapshotID || warnings[0].gen != 2 {
				t.Fatalf("warnings %+v, want exactly one, %s%s, at gen 2", warnings, snapshotRefusalMessageIDPrefix, snapshotID)
			}
			for _, want := range append([]string{snapshotID, "started fresh", "never restored into another runtime", "carries a recap"}, tc.named...) {
				if !strings.Contains(warnings[0].message, want) {
					t.Errorf("warning %q does not name %q", warnings[0].message, want)
				}
			}
			if got := countDelta(counts, freshLineageCounts(ctx, t)); len(got) != 1 || got[string(sandbox.LineageCauseRestoreRefused)] != 1 {
				t.Errorf("sandbox_fresh_lineage_total moved by %v, want %s by 1 alone", got, sandbox.LineageCauseRestoreRefused)
			}
			if got := countDelta(before, restoreCounts(ctx, t)); len(got) != 1 || got["incompatible/refused"] != 1 {
				t.Errorf("sandbox_snapshot_restore_total moved by %v, want incompatible/refused by 1 alone", got)
			}
		})
	}
}
