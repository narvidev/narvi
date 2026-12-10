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

// This file runs the agent_runtime migration through golang-migrate
// against real Postgres, in a database of its own migrated to the version
// before it first. The up adds what technical plan §45.3 and §46.4 record
// of the agent runtime: the session's (sessions.agent_runtime), the one
// each turn was dispatched to with its pinned version (turns.runtime_name,
// runtime_version), and the one each sandbox gen's agent stated
// (sandboxes.ready_runtime_name, ready_runtime_name_gen); the down removes
// them.
//
// It also pins what the migration's "Rolling deploy" and "Rolling back"
// sections say of the previous binary: its statements -- copied below
// verbatim from the sqlc output it was built with -- run with the columns
// present and leave them alone; it cannot boot on this version; and it can
// once the recorded version is forced back with the columns kept, after
// which this release's migration runs again and keeps their values. And it
// pins this release's own writes at the SQL level: a turn's runtime is set
// once, and a gen's statement is recorded by its first ready alone.

// agentRuntimeMigration is the migration's version.
const agentRuntimeMigration = 190

// The previous binary's statements, as its sqlc output sent them.
const (
	pre190SessionColumns = "id, title, status, failure_reason, archived, spawn_source, created_by, created_at, updated_at, actor_epoch, repos, opencode_conversation_id, environment_id, provenance_tag, intent_decision, build_model_id, parent_session_id, spawn_depth, build_effort, epistemic_check_enabled, create_idempotency_key, create_request_sha256, stop_requested_at"
	pre190TurnColumns    = "id, session_id, status, conversation_id, created_at, dispatched_at, completed_at, prompt, model_id, plan_mode, dispatched_sandbox_gen, progress_notified_at, effort, epistemic_outcome, review_head_sha, answer_only, review_depth, review_depth_decision, dispatched_event_id, cost_usd, review_knowledge_mode, review_knowledge_decision, correlation_id, review_verdict_context, dispatched_message_id, is_review_attempt, stop_requested_at, receipt_requested_message_id, receipt_requested_at, receipt_checked_ready_seq, receipt_resend_count, end_reason, context_unconfirmed_at, request_trigger, requested_by, request_text, context_moves, checkout_message_id, checkout_gen, checkout_requested_at, checkout_sent_at, checkout_sent_ready_seq, checkout_sends, checkout_failures, checkout_retired_gen, checked_out_sha, reenqueued_sandbox_gen, continuity_recap, continuity_recap_gen, interrupted_gen, interrupted_at, interruption_reason, reminder_of, missing_artifact, verdict_posted_at"
	pre190SandboxColumns = pre189SandboxColumns + ", snapshot_runtime_name, snapshot_runtime_name_recorded_id"

	// pre190CreateSession is CreateSession ($1 title, $2 spawn source, $3
	// creator, $4 repos, ... $13 request digest).
	pre190CreateSession = `-- name: CreateSession :one

INSERT INTO sessions (title, spawn_source, created_by, repos, environment_id, provenance_tag, build_model_id, build_effort, parent_session_id, spawn_depth, epistemic_check_enabled, create_idempotency_key, create_request_sha256)
VALUES ($1, $2, $3, COALESCE($4, '[]'::jsonb), $5, $6, $7, $8, $9, COALESCE($10, 0), $11, $12, $13)
RETURNING ` + pre190SessionColumns
	// pre190UpdateTurnStatus is UpdateTurnStatus ($1 turn, $2 status, $3
	// dispatched_at ... $9 reenqueued gen).
	pre190UpdateTurnStatus = `-- name: UpdateTurnStatus :one
UPDATE turns
SET status = $2,
    dispatched_at = COALESCE($3, dispatched_at),
    completed_at = COALESCE($4, completed_at),
    dispatched_sandbox_gen = COALESCE($5, dispatched_sandbox_gen),
    dispatched_event_id = COALESCE($6, dispatched_event_id),
    dispatched_message_id = COALESCE($7, dispatched_message_id),
    end_reason = COALESCE($8, end_reason),
    reenqueued_sandbox_gen = COALESCE($9, reenqueued_sandbox_gen)
WHERE id = $1
RETURNING ` + pre190TurnColumns
	pre190GetSandbox = `SELECT ` + pre190SandboxColumns + ` FROM sandboxes WHERE session_id = $1`
)

// This release's statements, frozen here: a later release may change them,
// while this test runs at this migration's version.
const (
	// runtimeReleaseUpdateTurnStatus is UpdateTurnStatus's runtime part
	// ($1 turn, $2 status, $3 runtime name, $4 runtime version).
	runtimeReleaseUpdateTurnStatus = `UPDATE turns
SET status = $2,
    runtime_name = COALESCE(runtime_name, $3),
    runtime_version = CASE WHEN runtime_name IS NULL THEN $4 ELSE runtime_version END
WHERE id = $1`
	// runtimeReleaseRecordReadyRuntimeName is RecordReadyRuntimeName ($1
	// name, $2 session, $3 gen).
	runtimeReleaseRecordReadyRuntimeName = `UPDATE sandboxes
SET ready_runtime_name = $1::text,
    ready_runtime_name_gen = gen,
    updated_at = now()
WHERE session_id = $2
  AND gen = $3::integer
  AND ready_runtime_name_gen IS DISTINCT FROM gen`
)

// agentRuntimeColumns reads the migration's columns by name.
type agentRuntimeColumns struct {
	session, turnName, turnVersion, readyName *string
	readyGen                                  *int32
}

func (c agentRuntimeColumns) String() string {
	str := func(p *string) string {
		if p == nil {
			return "NULL"
		}
		return *p
	}
	gen := "NULL"
	if c.readyGen != nil {
		gen = fmt.Sprint(*c.readyGen)
	}
	return fmt.Sprintf("session %s, turn %s %s, ready %s for gen %s", str(c.session), str(c.turnName), str(c.turnVersion), str(c.readyName), gen)
}

func readAgentRuntimeColumns(ctx context.Context, t *testing.T, db *sql.DB, sessionID, turnID string) agentRuntimeColumns {
	t.Helper()
	var c agentRuntimeColumns
	if err := db.QueryRowContext(ctx, `SELECT s.agent_runtime, t.runtime_name, t.runtime_version, b.ready_runtime_name, b.ready_runtime_name_gen
		FROM sessions s JOIN turns t ON t.session_id = s.id JOIN sandboxes b ON b.session_id = s.id
		WHERE s.id = $1 AND t.id = $2`, sessionID, turnID).Scan(&c.session, &c.turnName, &c.turnVersion, &c.readyName, &c.readyGen); err != nil {
		t.Fatalf("read the agent runtime columns: %v", err)
	}
	return c
}

func TestMigrationAgentRuntime_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previous := versionBefore(t, agentRuntimeMigration)
	connStr, db := migrationTestDatabase(ctx, t, previous)
	sessionColumns := len(strings.Split(pre190SessionColumns, ","))
	turnColumns := len(strings.Split(pre190TurnColumns, ","))
	sandboxColumns := len(strings.Split(pre190SandboxColumns, ","))

	columns := func() map[string]string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT table_name || '.' || column_name, is_nullable || ' ' || coalesce(column_default, '') || ' ' || data_type
			FROM information_schema.columns
			WHERE (table_name, column_name) IN (('sessions', 'agent_runtime'), ('turns', 'runtime_name'), ('turns', 'runtime_version'),
				('sandboxes', 'ready_runtime_name'), ('sandboxes', 'ready_runtime_name_gen'))`)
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
		t.Fatalf("agent runtime columns at %d: %v, want none", previous, got)
	}
	// A session, a turn and a sandbox the previous binary created before
	// the migration.
	var sessionID, turnID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status) VALUES ($1, 'pending') RETURNING id::text`, sessionID).Scan(&turnID); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sandboxes (session_id) VALUES ($1)`, sessionID); err != nil {
		t.Fatalf("insert sandbox: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(agentRuntimeMigration); err != nil {
		t.Fatalf("up to %d: %v", agentRuntimeMigration, err)
	}
	want := map[string]string{
		"sessions.agent_runtime":           "YES  text",
		"turns.runtime_name":               "YES  text",
		"turns.runtime_version":            "YES  text",
		"sandboxes.ready_runtime_name":     "YES  text",
		"sandboxes.ready_runtime_name_gen": "YES  integer",
	}
	got := columns()
	if len(got) != len(want) {
		t.Fatalf("columns at %d = %v, want %v", agentRuntimeMigration, got, want)
	}
	for name, shape := range want {
		if got[name] != shape {
			t.Fatalf("%s is (nullable, default, type) %q, want %q", name, got[name], shape)
		}
	}
	// No backfill: what existed reads as recording nothing.
	if c := readAgentRuntimeColumns(ctx, t, db, sessionID, turnID); c.String() != (agentRuntimeColumns{}).String() {
		t.Fatalf("rows that existed at the migration read %v; want nothing recorded", c)
	}

	// This release's writes: a turn's runtime is set once, its name and
	// version together; a gen's first ready records its statement, a later
	// one of the same gen changes nothing.
	if _, err := db.ExecContext(ctx, runtimeReleaseUpdateTurnStatus, turnID, "dispatched", "pi", "1.8.0"); err != nil {
		t.Fatalf("this release's dispatch write: %v", err)
	}
	if _, err := db.ExecContext(ctx, runtimeReleaseUpdateTurnStatus, turnID, "processing", "opencode", "1.17.15"); err != nil {
		t.Fatalf("this release's second write: %v", err)
	}
	if _, err := db.ExecContext(ctx, runtimeReleaseUpdateTurnStatus, turnID, "processing", nil, nil); err != nil {
		t.Fatalf("this release's status write: %v", err)
	}
	for i, name := range []any{"pi", nil} {
		res, err := db.ExecContext(ctx, runtimeReleaseRecordReadyRuntimeName, name, sessionID, 1)
		if err != nil {
			t.Fatalf("this release's ready record: %v", err)
		}
		if n, _ := res.RowsAffected(); n != int64(1-i) {
			t.Fatalf("ready record %d wrote %d rows, want %d: only the gen's first ready records", i, n, 1-i)
		}
	}
	recorded := readAgentRuntimeColumns(ctx, t, db, sessionID, turnID)
	if recorded.String() != "session NULL, turn pi 1.8.0, ready pi for gen 1" {
		t.Fatalf("after this release's writes: %v; want the turn's first runtime and the gen's first statement", recorded)
	}

	// The previous binary, still running during a rolling deploy: its
	// statements run with the columns present and leave them alone. A
	// session it creates has no runtime, and reads as OpenCode.
	previousRow(ctx, t, db, sessionColumns, pre190CreateSession, "previous", "web", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	previousRow(ctx, t, db, turnColumns, pre190UpdateTurnStatus, turnID, "completed", nil, nil, nil, nil, nil, nil, nil)
	previousRow(ctx, t, db, sandboxColumns, pre190GetSandbox, sessionID)
	if c := readAgentRuntimeColumns(ctx, t, db, sessionID, turnID); c.turnName == nil || *c.turnName != "pi" || c.turnVersion == nil || *c.turnVersion != "1.8.0" {
		t.Fatalf("after the previous binary's writes: %v; want the turn's runtime kept", c)
	}
	var previousSessionRuntime *string
	if err := db.QueryRowContext(ctx, `SELECT agent_runtime FROM sessions WHERE title = 'previous'`).Scan(&previousSessionRuntime); err != nil || previousSessionRuntime != nil {
		t.Fatalf("a session the previous binary created: runtime %v (%v), want NULL", previousSessionRuntime, err)
	}
	kept := readAgentRuntimeColumns(ctx, t, db, sessionID, turnID)

	// It cannot boot on this version: golang-migrate refuses a version it
	// has no file for.
	previousMigrate, pdb := previousBinaryMigrate(t, connStr, int(previous))
	if err := previousMigrate.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(agentRuntimeMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", agentRuntimeMigration, err, agentRuntimeMigration)
	}
	_ = pdb.Close()

	// Rolling back with the columns kept: force the previous version, and
	// the previous binary boots. Deploying this release again runs the
	// migration again, which keeps the columns and their values.
	if err := m.Force(int(previous)); err != nil {
		t.Fatalf("force %d: %v", previous, err)
	}
	previousMigrate, pdb = previousBinaryMigrate(t, connStr, int(previous))
	if err := previousMigrate.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("the previous binary's boot after force %d = %v, want no change", previous, err)
	}
	_ = pdb.Close()
	again, adb := newMigrate(t, connStr)
	if err := again.Migrate(agentRuntimeMigration); err != nil {
		t.Fatalf("this release's migration after the rollback = %v, want it applied again", err)
	}
	_ = adb.Close()
	assertCleanVersion(t, connStr, agentRuntimeMigration)
	if c := readAgentRuntimeColumns(ctx, t, db, sessionID, turnID); c.String() != kept.String() {
		t.Fatalf("after the migration ran again: %v; want %v, kept", c, kept)
	}

	// Down: the columns go, every row stays. Run twice -- the second time
	// with the columns already gone, forced forward again -- which the IF
	// EXISTS guard allows. Up again works on that state.
	count := func() string {
		t.Helper()
		var s, tu, b int
		if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sessions), (SELECT count(*) FROM turns), (SELECT count(*) FROM sandboxes)`).Scan(&s, &tu, &b); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(s, tu, b)
	}
	before := count()
	if err := m.Migrate(previous); err != nil {
		t.Fatalf("down to %d: %v", previous, err)
	}
	if got := columns(); len(got) != 0 {
		t.Fatalf("columns after the down: %v, want none", got)
	}
	if after := count(); after != before {
		t.Fatalf("rows (sessions, turns, sandboxes) after the down: %s, want %s", after, before)
	}
	previousRow(ctx, t, db, sandboxColumns, pre190GetSandbox, sessionID)
	if err := m.Force(agentRuntimeMigration); err != nil {
		t.Fatalf("force %d: %v", agentRuntimeMigration, err)
	}
	if err := m.Migrate(previous); err != nil {
		t.Fatalf("down to %d again, the columns already gone: %v", previous, err)
	}
	if err := m.Migrate(agentRuntimeMigration); err != nil {
		t.Fatalf("up to %d again: %v", agentRuntimeMigration, err)
	}
	assertCleanVersion(t, connStr, agentRuntimeMigration)
	if got := columns(); len(got) != len(want) {
		t.Fatalf("columns after up again = %v, want %v", got, want)
	}
}
