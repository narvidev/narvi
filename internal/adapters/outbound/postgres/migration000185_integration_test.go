//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"

	"github.com/narvidev/narvi/migrations"
)

// This file runs the broken_contract migration through golang-migrate
// against real Postgres, in a database of its own migrated to the version
// before it (technical plan §36.2). The up adds three nullable columns to
// every turn with no backfill; a follow-up is once per reminded turn and
// never a review attempt; the previous binary's turn statements, which
// name their columns, run against them; the previous binary cannot boot
// on it, and forcing the version back keeps the values; the down drops
// everything, guarded, and runs again once it is gone.

// brokenContractMigration is this migration's version.
const brokenContractMigration = 185

func TestMigrationBrokenContract_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, brokenContractMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	columns := func() map[string]string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT column_name, data_type || '/' || is_nullable FROM information_schema.columns
			WHERE table_name = 'turns' AND column_name IN ('reminder_of', 'missing_artifact', 'verdict_posted_at')`)
		if err != nil {
			t.Fatalf("read the columns: %v", err)
		}
		out := map[string]string{}
		for rows.Next() {
			var name, shape string
			if err := rows.Scan(&name, &shape); err != nil {
				_ = rows.Close()
				t.Fatalf("scan a column: %v", err)
			}
			out[name] = shape
		}
		iterErr := rows.Err()
		_ = rows.Close()
		if iterErr != nil {
			t.Fatal(iterErr)
		}
		return out
	}
	var sessionID, reminded string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('github', '[]'::jsonb) RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert a session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status, is_review_attempt) VALUES ($1::uuid, 'completed', true) RETURNING id::text`, sessionID).Scan(&reminded); err != nil {
		t.Fatalf("insert a turn: %v", err)
	}
	if got := columns(); len(got) != 0 {
		t.Fatalf("columns %v exist at %d, want none", got, previousVersion)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(brokenContractMigration); err != nil {
		t.Fatalf("up to %d: %v", brokenContractMigration, err)
	}
	want := map[string]string{"reminder_of": "uuid/YES", "missing_artifact": "text/YES", "verdict_posted_at": "timestamp with time zone/YES"}
	if got := columns(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("columns after the up = %v, want %v", got, want)
	}
	var reminder, missing, posted any
	if err := db.QueryRowContext(ctx, `SELECT reminder_of, missing_artifact, verdict_posted_at FROM turns WHERE id = $1::uuid`, reminded).Scan(&reminder, &missing, &posted); err != nil {
		t.Fatal(err)
	}
	if reminder != nil || missing != nil || posted != nil {
		t.Fatalf("an existing turn reads %v, %v, %v after the up, want NULL: nothing is backfilled", reminder, missing, posted)
	}
	// Once per reminded turn, and never a review attempt.
	if _, err := db.ExecContext(ctx, `INSERT INTO turns (session_id, status, reminder_of) VALUES ($1::uuid, 'pending', $2::uuid)`, sessionID, reminded); err != nil {
		t.Fatalf("insert a follow-up: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO turns (session_id, status, reminder_of) VALUES ($1::uuid, 'pending', $2::uuid)`, sessionID, reminded); err == nil || !strings.Contains(err.Error(), "turns_one_reminder_per_turn") {
		t.Fatalf("a second follow-up of the same turn = %v, want refused by turns_one_reminder_per_turn", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO turns (session_id, status, reminder_of, is_review_attempt) VALUES ($1::uuid, 'pending', $1::uuid, true)`, sessionID); err == nil {
		t.Fatal("a follow-up that is a review attempt was accepted, want refused")
	}
	// The previous binary's turn statements name their columns, and run
	// against the new ones.
	if _, err := db.ExecContext(ctx, `INSERT INTO turns (session_id, status) VALUES ($1::uuid, 'pending')`, sessionID); err != nil {
		t.Fatalf("the previous binary's turn creation: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE turns SET missing_artifact = 'verdict', verdict_posted_at = now() WHERE id = $1::uuid`, reminded); err != nil {
		t.Fatalf("record the evidence: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(brokenContractMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", brokenContractMigration, err, brokenContractMigration)
	}
	_ = pdb.Close()

	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(brokenContractMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", brokenContractMigration, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT missing_artifact FROM turns WHERE id = $1::uuid`, reminded).Scan(&missing); err != nil || missing == nil {
		t.Fatalf("the turn's missing artifact after the up ran again = %v (%v), want its value kept", missing, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if got := columns(); len(got) != 0 {
		t.Fatalf("columns %v still exist after the down", got)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_broken_contract.down.sql", brokenContractMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(brokenContractMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", brokenContractMigration, err)
	}
}
