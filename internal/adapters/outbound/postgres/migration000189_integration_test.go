//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

// This file runs the snapshot_runtime_name migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it first. The up adds what technical plan §35.5b
// and §45.3 record of a snapshot beside its runtime's version: the
// runtime's name its minting agent reported (sandboxes.snapshot_runtime_name)
// and the snapshot id that name describes
// (snapshot_runtime_name_recorded_id); the down removes them.
//
// It also pins what the migration's "Rolling deploy" and "Rolling back"
// sections say of the previous binary: its sandbox statements -- copied
// below verbatim from the sqlc output it was built with -- run with the
// columns present and leave them alone, so a snapshot it records moves
// snapshot_provenance_id but not the name's key, and reads its name as not
// recorded, never the name of the snapshot before it; it cannot boot on
// this version; and it can once the recorded version is forced back with
// the columns kept, after which this release's migration runs again and
// keeps their values.

// snapshotRuntimeNameMigration is the migration's version.
const snapshotRuntimeNameMigration = 189

// The previous binary's sandbox statements, as its sqlc output sent them:
// the column list of every SELECT * and RETURNING * on sandboxes, and the
// two statements that write snapshot_id.
const (
	pre189SandboxColumns = "id, session_id, gen, status, last_seen_at, created_at, updated_at, token_hash, provider_id, spawn_failure_count, last_spawn_failure_at, snapshot_id, pending_snapshot_message_id, pre_suspect_status, snapshot_suppressed_in_shadow, pending_push_suppressed_in_shadow, pending_push_cancelled, demotion_terminate_requested_at, agent_version, image_digest, image_decision_reason, image_decision_fingerprint, pr_delivery_started_at, boot_evidence_gen, booting_since, booting_since_gen, stop_retire_gen, prompt_receipt_gen, ready_seq, agent_max_frame_bytes, agent_max_frame_bytes_gen, lifetime_deadline_at, lifetime_seconds, lifetime_deadline_gen, review_checkout_gen, snapshot_provenance_id, snapshot_agent_protocol, snapshot_runtime_version, snapshot_minted_at, rotation_gen, rotation_message_id, rotation_started_at, snapshot_started_at, snapshot_start_message_id, heartbeat_ready_seq, heartbeats_since_ready, skip_repo_hooks_gen, skip_repo_hooks_told_gen, snapshot_skipped_repo_hooks_id, snapshot_conversation_id, snapshot_conversation_recorded_id, fresh_lineage_gen, snapshot_recap_owed_id, fresh_lineage_cause, control_plane_push_gen"
	pre189GetSandbox     = `SELECT ` + pre189SandboxColumns + ` FROM sandboxes WHERE session_id = $1`
	// pre189UpdateSnapshot is UpdateSandboxSnapshotID ($1 snapshot id, $2
	// shadow bit, $3 agent protocol, $4 runtime version, $5 session).
	pre189UpdateSnapshot = `-- name: UpdateSandboxSnapshotID :one
UPDATE sandboxes
SET snapshot_id = $1,
    snapshot_suppressed_in_shadow = $2,
    pending_snapshot_message_id = NULL,
    snapshot_started_at = NULL,
    snapshot_start_message_id = NULL,
    snapshot_provenance_id = $1,
    snapshot_agent_protocol = $3,
    snapshot_runtime_version = $4,
    snapshot_skipped_repo_hooks_id = CASE WHEN skip_repo_hooks_told_gen = gen AND skip_repo_hooks_gen = gen THEN $1 END,
    snapshot_conversation_id = (SELECT s.opencode_conversation_id FROM sessions s WHERE s.id = sandboxes.session_id),
    snapshot_conversation_recorded_id = $1,
    snapshot_recap_owed_id = CASE WHEN fresh_lineage_gen = gen THEN $1 END,
    snapshot_minted_at = now(),
    updated_at = now()
WHERE session_id = $5
RETURNING ` + pre189SandboxColumns
	// pre189ClearSnapshot is ClearSandboxSnapshot ($1 session, $2 the
	// snapshot id the caller decided on).
	pre189ClearSnapshot = `-- name: ClearSandboxSnapshot :execrows
UPDATE sandboxes
SET snapshot_id = NULL,
    snapshot_suppressed_in_shadow = false,
    snapshot_provenance_id = NULL,
    snapshot_agent_protocol = NULL,
    snapshot_runtime_version = NULL,
    snapshot_skipped_repo_hooks_id = NULL,
    snapshot_conversation_id = NULL,
    snapshot_conversation_recorded_id = NULL,
    snapshot_recap_owed_id = NULL,
    snapshot_minted_at = NULL,
    updated_at = now()
WHERE session_id = $1 AND snapshot_id = $2::text`
)

// runtimeNameReleaseUpdateSnapshot is UpdateSandboxSnapshotID as the
// release that added this migration sends it ($1 snapshot id, $2 shadow
// bit, $3 agent protocol, $4 runtime version, $5 runtime name, $6
// session), frozen here: a later release may change the statement, and
// every RETURNING * names the columns of its own version, while this test
// runs at this migration's version.
const runtimeNameReleaseUpdateSnapshot = `-- name: UpdateSandboxSnapshotID :one
UPDATE sandboxes
SET snapshot_id = $1,
    snapshot_suppressed_in_shadow = $2,
    pending_snapshot_message_id = NULL,
    snapshot_started_at = NULL,
    snapshot_start_message_id = NULL,
    snapshot_provenance_id = $1,
    snapshot_agent_protocol = $3,
    snapshot_runtime_version = $4,
    snapshot_runtime_name = $5,
    snapshot_runtime_name_recorded_id = $1,
    snapshot_skipped_repo_hooks_id = CASE WHEN skip_repo_hooks_told_gen = gen AND skip_repo_hooks_gen = gen THEN $1 END,
    snapshot_conversation_id = (SELECT s.opencode_conversation_id FROM sessions s WHERE s.id = sandboxes.session_id),
    snapshot_conversation_recorded_id = $1,
    snapshot_recap_owed_id = CASE WHEN fresh_lineage_gen = gen THEN $1 END,
    snapshot_minted_at = now(),
    updated_at = now()
WHERE session_id = $6
RETURNING ` + pre189SandboxColumns + `, snapshot_runtime_name, snapshot_runtime_name_recorded_id`

// runtimeNameColumns is the part of a sandbox row the migration is about,
// read by name, with the snapshot id and the provenance key beside it.
type runtimeNameColumns struct {
	snapshotID, provenanceID *string
	name, nameKey            *string
}

func readRuntimeNameColumns(ctx context.Context, t *testing.T, db *sql.DB, sessionID string) runtimeNameColumns {
	t.Helper()
	var c runtimeNameColumns
	if err := db.QueryRowContext(ctx, `SELECT snapshot_id, snapshot_provenance_id, snapshot_runtime_name, snapshot_runtime_name_recorded_id
		FROM sandboxes WHERE session_id = $1`, sessionID).Scan(&c.snapshotID, &c.provenanceID, &c.name, &c.nameKey); err != nil {
		t.Fatalf("read the sandbox's runtime name columns: %v", err)
	}
	return c
}

// nameRecorded reports whether the name describes the row's snapshot: its
// own key matches it, as internal/app/sessionactor's snapshotProvenance
// reads it.
func (c runtimeNameColumns) nameRecorded() bool {
	return c.snapshotID != nil && c.nameKey != nil && *c.snapshotID == *c.nameKey
}

func (c runtimeNameColumns) String() string {
	str := func(p *string) string {
		if p == nil {
			return "NULL"
		}
		return *p
	}
	return fmt.Sprintf("snapshot_id %s, snapshot_provenance_id %s, snapshot_runtime_name %s, snapshot_runtime_name_recorded_id %s",
		str(c.snapshotID), str(c.provenanceID), str(c.name), str(c.nameKey))
}

func TestMigrationSnapshotRuntimeName_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previous := versionBefore(t, snapshotRuntimeNameMigration)
	connStr, db := migrationTestDatabase(ctx, t, previous)
	sandboxColumns := len(strings.Split(pre189SandboxColumns, ","))

	columns := func() map[string]string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT table_name || '.' || column_name, is_nullable || ' ' || coalesce(column_default, '') || ' ' || data_type
			FROM information_schema.columns
			WHERE table_name = 'sandboxes' AND column_name IN ('snapshot_runtime_name', 'snapshot_runtime_name_recorded_id')`)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for rows.Next() {
			var name, shape string
			if err := rows.Scan(&name, &shape); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			got[name] = shape
		}
		iterErr := rows.Err()
		_ = rows.Close()
		if iterErr != nil {
			t.Fatal(iterErr)
		}
		return got
	}

	if got := columns(); len(got) != 0 {
		t.Fatalf("runtime name columns at %d: %v, want none", previous, got)
	}
	var sessionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	previousRow(ctx, t, db, sandboxColumns, `INSERT INTO sandboxes (session_id) VALUES ($1) RETURNING `+pre189SandboxColumns, sessionID)
	// A snapshot recorded before the migration, by the previous binary.
	previousRow(ctx, t, db, sandboxColumns, pre189UpdateSnapshot, "snap-before", false, "1.36.3", "1.14.19", sessionID)

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(snapshotRuntimeNameMigration); err != nil {
		t.Fatalf("up to %d: %v", snapshotRuntimeNameMigration, err)
	}
	want := map[string]string{
		"sandboxes.snapshot_runtime_name":             "YES  text",
		"sandboxes.snapshot_runtime_name_recorded_id": "YES  text",
	}
	if got := columns(); len(got) != len(want) {
		t.Fatalf("columns at %d = %v, want %v", snapshotRuntimeNameMigration, got, want)
	} else {
		for name, shape := range want {
			if got[name] != shape {
				t.Fatalf("%s is (nullable, default, type) %q, want %q", name, got[name], shape)
			}
		}
	}

	// A snapshot that exists at the migration records no name: no
	// backfill, and nothing inferred from its runtime version.
	if c := readRuntimeNameColumns(ctx, t, db, sessionID); c.nameRecorded() || c.name != nil || c.nameKey != nil {
		t.Fatalf("a snapshot that existed at the migration reads %v; want its runtime name unrecorded", c)
	}

	// This release records a snapshot with the name its agent reported,
	// keyed to it.
	if _, err := db.ExecContext(ctx, runtimeNameReleaseUpdateSnapshot, "snap-1", false, "1.37.0", "1.14.19", "opencode", sessionID); err != nil {
		t.Fatalf("this release's UpdateSandboxSnapshotID: %v", err)
	}
	if c := readRuntimeNameColumns(ctx, t, db, sessionID); !c.nameRecorded() || *c.snapshotID != "snap-1" || c.name == nil || *c.name != "opencode" {
		t.Fatalf("after this release's mint: %v; want snap-1 recorded as opencode", c)
	}

	// The previous binary, still running during a rolling deploy: it reads
	// sandboxes with the columns present, and its mint moves
	// snapshot_provenance_id to snap-2 but leaves the name and its key, so
	// snap-2 reads its name as not recorded -- never snap-1's opencode,
	// which a name keyed by snapshot_provenance_id would read.
	previousRow(ctx, t, db, sandboxColumns, pre189GetSandbox, sessionID)
	previousRow(ctx, t, db, sandboxColumns, pre189UpdateSnapshot, "snap-2", true, "1.36.3", "1.14.19", sessionID)
	if c := readRuntimeNameColumns(ctx, t, db, sessionID); c.nameRecorded() || c.snapshotID == nil || *c.snapshotID != "snap-2" ||
		c.provenanceID == nil || *c.provenanceID != "snap-2" || c.nameKey == nil || *c.nameKey != "snap-1" {
		t.Fatalf("after the previous binary's mint: %v; want snap-2 with its provenance keyed and the name left on snap-1 (not matching)", c)
	}
	// Its clear leaves the name on the snapshot before, which matches
	// nothing.
	if _, err := db.ExecContext(ctx, pre189ClearSnapshot, sessionID, "snap-2"); err != nil {
		t.Fatalf("the previous binary's ClearSandboxSnapshot: %v", err)
	}
	if c := readRuntimeNameColumns(ctx, t, db, sessionID); c.nameRecorded() || c.snapshotID != nil {
		t.Fatalf("after the previous binary's clear: %v; want no snapshot and no name recorded for it", c)
	}
	// This release's next mint records again, over whatever was left: an
	// agent that reported no name records none.
	if _, err := db.ExecContext(ctx, runtimeNameReleaseUpdateSnapshot, "snap-3", false, "1.37.0", nil, nil, sessionID); err != nil {
		t.Fatalf("this release's next mint: %v", err)
	}
	third := readRuntimeNameColumns(ctx, t, db, sessionID)
	if !third.nameRecorded() || *third.snapshotID != "snap-3" || third.name != nil {
		t.Fatalf("after this release's mint by an agent that reported no name: %v; want snap-3 recorded with no name", third)
	}

	// It cannot boot on this version: golang-migrate refuses a version it
	// has no file for.
	previousMigrate, pdb := previousBinaryMigrate(t, connStr, int(previous))
	if err := previousMigrate.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(snapshotRuntimeNameMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", snapshotRuntimeNameMigration, err, snapshotRuntimeNameMigration)
	}
	_ = pdb.Close()

	// Rolling back with the columns kept: force the previous version, and
	// the previous binary boots and works. Deploying this release again
	// runs the migration again, which keeps the columns and their values.
	if err := m.Force(int(previous)); err != nil {
		t.Fatalf("force %d: %v", previous, err)
	}
	previousMigrate, pdb = previousBinaryMigrate(t, connStr, int(previous))
	if err := previousMigrate.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("the previous binary's boot after force %d = %v, want no change", previous, err)
	}
	_ = pdb.Close()
	previousRow(ctx, t, db, sandboxColumns, pre189GetSandbox, sessionID)
	// Pinned to this version, like every migration test here: Up would
	// also apply whatever later migrations exist by the time this runs.
	again, adb := newMigrate(t, connStr)
	if err := again.Migrate(snapshotRuntimeNameMigration); err != nil {
		t.Fatalf("this release's migration after the rollback = %v, want it applied again", err)
	}
	_ = adb.Close()
	assertCleanVersion(t, connStr, snapshotRuntimeNameMigration)
	if c := readRuntimeNameColumns(ctx, t, db, sessionID); c.String() != third.String() {
		t.Fatalf("after the migration ran again: %v; want %v, kept", c, third)
	}

	// Down: the columns go, every row stays. Run twice -- the second time
	// on a database a rollback already brought back to the previous
	// version with the columns dropped, forced forward again -- which the
	// IF EXISTS guard allows. Up again works on that state.
	countSandboxes := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sandboxes`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countSandboxes()
	if err := m.Migrate(previous); err != nil {
		t.Fatalf("down to %d: %v", previous, err)
	}
	if got := columns(); len(got) != 0 {
		t.Fatalf("columns after the down: %v, want none", got)
	}
	if after := countSandboxes(); after != before {
		t.Fatalf("sandboxes after the down: %d, want %d", after, before)
	}
	previousRow(ctx, t, db, sandboxColumns, pre189GetSandbox, sessionID)
	if err := m.Force(snapshotRuntimeNameMigration); err != nil {
		t.Fatalf("force %d: %v", snapshotRuntimeNameMigration, err)
	}
	if err := m.Migrate(previous); err != nil {
		t.Fatalf("down to %d again, the columns already gone: %v", previous, err)
	}
	if err := m.Migrate(snapshotRuntimeNameMigration); err != nil {
		t.Fatalf("up to %d again: %v", snapshotRuntimeNameMigration, err)
	}
	assertCleanVersion(t, connStr, snapshotRuntimeNameMigration)
	if got := columns(); len(got) != len(want) {
		t.Fatalf("columns after up again = %v, want %v", got, want)
	}
}
