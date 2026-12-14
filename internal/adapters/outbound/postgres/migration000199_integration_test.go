//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"

	"github.com/narvidev/narvi/migrations"
)

// This file runs the session_progress_observed migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it (technical plan §40.3's amendment). The up gives
// every session the start of its no-progress window with fast defaults:
// every session that exists then reads the migration's own instant and a
// NULL kind -- never its created_at -- and every session created afterwards
// its creation and 'session_started'. Both are catalog changes: the table
// is not rewritten. The previous binary's session insert and read run
// against the new shape. It also pins the file's "Rolling back" section:
// the previous binary cannot boot on it, forcing the version back keeps
// every mark, the down drops both columns and runs again once they are
// gone, and an up after the down opens every window at its own instant.

// sessionProgressObservedMigration is this migration's version.
const sessionProgressObservedMigration = 199

// previousCreateSession is the previous binary's CreateSession, as it sends
// it: its column list names neither progress column.
const previousCreateSession = `INSERT INTO sessions (title, spawn_source, created_by, repos, environment_id, provenance_tag, build_model_id, build_effort, parent_session_id, spawn_depth, epistemic_check_enabled, create_idempotency_key, create_request_sha256, agent_runtime)
VALUES ($1, $2, $3, COALESCE($4, '[]'::jsonb), $5, $6, $7, $8, $9, COALESCE($10, 0), $11, $12, $13, $14)
RETURNING id, title, status, failure_reason, archived, spawn_source, created_by, created_at, updated_at, actor_epoch, repos, opencode_conversation_id, environment_id, provenance_tag, intent_decision, build_model_id, parent_session_id, spawn_depth, build_effort, epistemic_check_enabled, create_idempotency_key, create_request_sha256, stop_requested_at, agent_runtime`

// previousGetSession is the previous binary's GetSession, as it sends it.
const previousGetSession = `SELECT id, title, status, failure_reason, archived, spawn_source, created_by, created_at, updated_at, actor_epoch, repos, opencode_conversation_id, environment_id, provenance_tag, intent_decision, build_model_id, parent_session_id, spawn_depth, build_effort, epistemic_check_enabled, create_idempotency_key, create_request_sha256, stop_requested_at, agent_runtime FROM sessions
WHERE id = $1`

// previousSessionInsert runs previousCreateSession for a web session and
// returns its id, reading every column the previous binary reads back.
func previousSessionInsert(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.QueryContext(ctx, previousCreateSession, nil, "web", nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "opencode")
	if err != nil {
		t.Fatalf("the previous binary's session insert: %v", err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil || len(cols) != 24 {
		t.Fatalf("the previous binary's session insert returned %d columns (%v), want its 24", len(cols), err)
	}
	if !rows.Next() {
		t.Fatalf("the previous binary's session insert returned no row: %v", rows.Err())
	}
	dest := make([]any, len(cols))
	for i := range dest {
		dest[i] = new(any)
	}
	if err := rows.Scan(dest...); err != nil {
		t.Fatalf("scan the previous binary's session row: %v", err)
	}
	id := *(dest[0].(*any))
	switch v := id.(type) {
	case string:
		return v
	case [16]byte:
		return fmt.Sprintf("%x-%x-%x-%x-%x", v[0:4], v[4:6], v[6:8], v[8:10], v[10:16])
	default:
		t.Fatalf("session id of type %T", id)
		return ""
	}
}

// TestMigrationSessionProgressObserved_ExistingSessionsWindowStartsAtTheMigration
// is the migration's exit test (technical plan §40.3's amendment): an
// existing session's window starts at the migration's own instant with a
// NULL kind, never at its created_at; a session created afterwards, by this
// binary or the previous one, starts at its creation with
// 'session_started'; no rewrite; the previous binary runs against both
// columns and cannot boot on the version; force keeps the marks; the down
// drops both and is guarded.
func TestMigrationSessionProgressObserved_ExistingSessionsWindowStartsAtTheMigration(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, sessionProgressObservedMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	// shape reads both columns' type, nullability and default ("" when
	// absent).
	shape := func() (at, kind string) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT
				COALESCE((SELECT data_type || '/' || is_nullable || '/' || COALESCE(column_default, '') FROM information_schema.columns
					WHERE table_name = 'sessions' AND column_name = 'progress_observed_at'), ''),
				COALESCE((SELECT data_type || '/' || is_nullable || '/' || COALESCE(column_default, '') FROM information_schema.columns
					WHERE table_name = 'sessions' AND column_name = 'progress_observed_kind'), '')`).Scan(&at, &kind); err != nil {
			t.Fatalf("read the columns: %v", err)
		}
		return at, kind
	}
	relfilenode := func() (n int64) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT relfilenode FROM pg_class WHERE oid = 'sessions'::regclass`).Scan(&n); err != nil {
			t.Fatalf("read sessions' relfilenode: %v", err)
		}
		return n
	}
	// mark reads a session's window start, kind ("" for NULL) and created_at.
	mark := func(id string) (at time.Time, kind string, createdAt time.Time) {
		t.Helper()
		var k sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT progress_observed_at, progress_observed_kind, created_at FROM sessions WHERE id = $1::uuid`, id).Scan(&at, &k, &createdAt); err != nil {
			t.Fatalf("read the session's mark: %v", err)
		}
		return at, k.String, createdAt
	}
	dbNow := func() (now time.Time) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}

	// Two sessions created long before the budget was measured, one of them
	// by the previous binary.
	var oldA string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos, created_at) VALUES ('github', '[]'::jsonb, '2020-01-01T00:00:00Z') RETURNING id::text`).Scan(&oldA); err != nil {
		t.Fatalf("insert an old session: %v", err)
	}
	oldB := previousSessionInsert(ctx, t, db)
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET created_at = '2021-06-01T00:00:00Z' WHERE id = $1::uuid`, oldB); err != nil {
		t.Fatal(err)
	}
	if at, kind := shape(); at != "" || kind != "" {
		t.Fatalf("at %d: progress_observed_at %q, kind %q; want neither column", previousVersion, at, kind)
	}
	before, fileBefore := dbNow(), relfilenode()

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(sessionProgressObservedMigration); err != nil {
		t.Fatalf("up to %d: %v", sessionProgressObservedMigration, err)
	}
	after := dbNow()
	if at, kind := shape(); at != "timestamp with time zone/NO/now()" || kind != "text/YES/'session_started'::text" {
		t.Fatalf("after the up: progress_observed_at %q, kind %q; want timestamptz NOT NULL DEFAULT now(), text nullable DEFAULT 'session_started'", at, kind)
	}
	if relfilenode() != fileBefore {
		t.Fatal("the up rewrote sessions: both defaults must be catalog-only")
	}

	atA, kindA, createdA := mark(oldA)
	atB, kindB, createdB := mark(oldB)
	if atA.Before(before) || atA.After(after) || kindA != "" {
		t.Fatalf("an existing session's window: %v, kind %q; want the migration's instant (between %v and %v) and a NULL kind, never its created_at %v", atA, kindA, before, after, createdA)
	}
	if !atB.Equal(atA) || kindB != "" || atB.Equal(createdB) {
		t.Fatalf("another existing session's window: %v, kind %q (created %v); want the same migration instant %v, NULL kind: the default is evaluated once", atB, kindB, createdB, atA)
	}

	// Sessions created after the up: by this binary's insert (the columns
	// left to their defaults) and by the previous binary's.
	var fresh string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('web', '[]'::jsonb) RETURNING id::text`).Scan(&fresh); err != nil {
		t.Fatalf("insert a new session: %v", err)
	}
	previousFresh := previousSessionInsert(ctx, t, db)
	for _, id := range []string{fresh, previousFresh} {
		at, kind, created := mark(id)
		if !at.Equal(created) || kind != "session_started" {
			t.Fatalf("a session created after the up: window %v, kind %q; want its creation %v and session_started", at, kind, created)
		}
	}
	if rows, err := db.QueryContext(ctx, previousGetSession, previousFresh); err != nil {
		t.Fatalf("the previous binary's session read: %v", err)
	} else {
		cols, _ := rows.Columns()
		_ = rows.Close()
		if len(cols) != 24 {
			t.Fatalf("the previous binary's session read returned %d columns, want its 24", len(cols))
		}
	}

	// A mark a writer moved survives a forced re-run of the up.
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET progress_observed_at = '2030-01-01T00:00:00Z', progress_observed_kind = 'pr_merged' WHERE id = $1::uuid`, fresh); err != nil {
		t.Fatal(err)
	}
	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(sessionProgressObservedMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", sessionProgressObservedMigration, err, sessionProgressObservedMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(sessionProgressObservedMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", sessionProgressObservedMigration, err)
	}
	if at, kind, _ := mark(fresh); !at.Equal(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)) || kind != "pr_merged" {
		t.Fatalf("after the up ran again: window %v, kind %q; want the mark kept", at, kind)
	}
	if at, kind, _ := mark(oldA); !at.Equal(atA) || kind != "" {
		t.Fatalf("after the up ran again: an existing session's window %v, kind %q; want %v, NULL kept", at, kind, atA)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if at, kind := shape(); at != "" || kind != "" {
		t.Fatalf("after the down: progress_observed_at %q, kind %q; want neither column", at, kind)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_session_progress_observed.down.sql", sessionProgressObservedMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once its columns are gone: %v", err)
	}
	reUp := dbNow()
	if err := m.Migrate(sessionProgressObservedMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", sessionProgressObservedMigration, err)
	}
	if at, kind, _ := mark(fresh); at.Before(reUp) || kind != "" {
		t.Fatalf("after a down and an up: window %v, kind %q; want the new up's instant (after %v) and a NULL kind: the down lost the mark", at, kind, reUp)
	}
}
