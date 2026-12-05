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

// This file runs the turn_interruption migration through golang-migrate
// against real Postgres, in a database of its own migrated to the version
// before it. The up adds three nullable columns to every turn with no
// backfill, so a turn that exists when it runs reads never interrupted
// (technical plan §35.4); the previous binary's turn statements, which
// name their columns, run against them; the down drops them, guarded, and
// runs again once they are gone. It also pins the file's "Rolling back"
// section: the previous binary cannot boot on it, and forcing the version
// back keeps the columns and their values.

// turnInterruptionMigration is this migration's version.
const turnInterruptionMigration = 184

func TestMigrationTurnInterruption_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, turnInterruptionMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	columns := func() map[string]string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT column_name, data_type || '/' || is_nullable FROM information_schema.columns
			WHERE table_name = 'turns' AND column_name IN ('interrupted_gen', 'interrupted_at', 'interruption_reason')`)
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
	var sessionID, turnID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('web', '[]'::jsonb) RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert a session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status, dispatched_sandbox_gen) VALUES ($1::uuid, 'processing', 1) RETURNING id::text`, sessionID).Scan(&turnID); err != nil {
		t.Fatalf("insert a turn: %v", err)
	}
	interrupted := func() (gen any, reason any) {
		t.Helper()
		var g, r any
		if err := db.QueryRowContext(ctx, `SELECT interrupted_gen, interruption_reason FROM turns WHERE id = $1::uuid`, turnID).Scan(&g, &r); err != nil {
			t.Fatalf("read the turn's interruption: %v", err)
		}
		return g, r
	}
	if got := columns(); len(got) != 0 {
		t.Fatalf("columns %v exist at %d, want none", got, previousVersion)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(turnInterruptionMigration); err != nil {
		t.Fatalf("up to %d: %v", turnInterruptionMigration, err)
	}
	want := map[string]string{"interrupted_gen": "integer/YES", "interrupted_at": "timestamp with time zone/YES", "interruption_reason": "text/YES"}
	if got := columns(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("columns after the up = %v, want %v", got, want)
	}
	if g, r := interrupted(); g != nil || r != nil {
		t.Fatalf("an existing turn reads interrupted on %v for %v after the up, want NULL: nothing is backfilled", g, r)
	}
	// The previous binary's turn statements name their columns, and run
	// against the new ones.
	if _, err := db.ExecContext(ctx, `UPDATE turns SET status = 'processing', dispatched_sandbox_gen = 2, reenqueued_sandbox_gen = 2 WHERE id = $1::uuid`, turnID); err != nil {
		t.Fatalf("the previous binary's re-send: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO turns (session_id, status) VALUES ($1::uuid, 'pending')`, sessionID); err != nil {
		t.Fatalf("the previous binary's turn creation: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE turns SET interrupted_gen = 2, interrupted_at = now(), interruption_reason = 'sandbox_lifetime' WHERE id = $1::uuid`, turnID); err != nil {
		t.Fatalf("record an interruption: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(turnInterruptionMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", turnInterruptionMigration, err, turnInterruptionMigration)
	}
	_ = pdb.Close()

	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(turnInterruptionMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up to %d again: %v", turnInterruptionMigration, err)
	}
	if g, _ := interrupted(); g == nil {
		t.Fatal("the turn's interruption after the up ran again = NULL, want its value kept")
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	if got := columns(); len(got) != 0 {
		t.Fatalf("columns %v still exist after the down", got)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_turn_interruption.down.sql", turnInterruptionMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the columns are gone: %v", err)
	}
	if err := m.Migrate(turnInterruptionMigration); err != nil {
		t.Fatalf("up to %d after the down: %v", turnInterruptionMigration, err)
	}
	if g, r := interrupted(); g != nil || r != nil {
		t.Fatalf("the turn's interruption after a down and an up = %v, %v, want NULL", g, r)
	}
}
