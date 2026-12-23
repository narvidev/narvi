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

// modelRelayLedgerMigration is model_relay_ledger's version.
const modelRelayLedgerMigration = 228

// TestMigrationModelRelayLedger_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated to
// the version before it (§45.5): the constraints keep a row's shape (a token
// is stored as a sha256 and nothing else, one attempt per turn, an ended call
// carries its cost and its end, an open one neither); the previous binary
// cannot boot on it; running the up again keeps the rows; the down drops the
// tables, keeps the turn, and runs again.
func TestMigrationModelRelayLedger_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, modelRelayLedgerMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	var turnID string
	if err := db.QueryRowContext(ctx, `
		WITH s AS (INSERT INTO sessions (spawn_source) VALUES ('github') RETURNING id)
		INSERT INTO turns (session_id, status, prompt) SELECT id, 'processing', 'x' FROM s RETURNING id`).Scan(&turnID); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(modelRelayLedgerMigration); err != nil {
		t.Fatalf("up to %d: %v", modelRelayLedgerMigration, err)
	}

	const (
		scope = `INSERT INTO model_relay_scopes (turn_id, models, ceiling_micros, expires_at) VALUES ($1, ARRAY['a/b'], 1, now())`
		of    = ` FROM model_relay_scopes WHERE turn_id = $1`
		call  = `INSERT INTO model_relay_calls (scope_id, issuance, pass, model, started_at, `
	)
	hash := "'" + strings.Repeat("a", 64) + "'"
	token := `INSERT INTO model_relay_tokens (token_hash, scope_id, issuance, pass) SELECT `
	for _, stmt := range []string{
		scope,
		token + hash + `, id, 1, 'primary'` + of,
		call + `reserved_micros) SELECT id, 1, 'primary', 'a/b', now(), 1` + of,
		call + `reserved_micros, state, cost_micros, ended_at) SELECT id, 1, 'primary', 'a/b', now(), 1, 'answered', 0, now()` + of,
	} {
		if _, err := db.ExecContext(ctx, stmt, turnID); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	for _, tc := range []struct{ name, stmt string }{
		{"a second attempt of the turn", scope},
		{"an attempt with no model", `UPDATE model_relay_scopes SET models = '{}' WHERE turn_id = $1`},
		{"an attempt with no ceiling", `UPDATE model_relay_scopes SET ceiling_micros = 0 WHERE turn_id = $1`},
		{"a charge below zero", `UPDATE model_relay_scopes SET charged_micros = -1 WHERE turn_id = $1`},
		{"another kind", `UPDATE model_relay_scopes SET kind = 'other' WHERE turn_id = $1`},
		{"a token in place of its hash", token + `'` + strings.Repeat("Zx_-", 10) + `abc', id, 2, 'primary'` + of},
		{"a token's hash twice", token + hash + `, id, 2, 'primary'` + of},
		{"two tokens of one pass", token + `'` + strings.Repeat("b", 64) + `', id, 1, 'primary'` + of},
		{"a call with no reservation", call + `reserved_micros) SELECT id, 1, 'primary', 'a/b', now(), 0` + of},
		{"a state of no call", call + `reserved_micros, state, cost_micros, ended_at) SELECT id, 1, 'primary', 'a/b', now(), 1, 'lost', 0, now()` + of},
		{"an open call with a cost", call + `reserved_micros, cost_micros) SELECT id, 1, 'primary', 'a/b', now(), 1, 1` + of},
		{"an open call with an end", call + `reserved_micros, ended_at) SELECT id, 1, 'primary', 'a/b', now(), 1, now()` + of},
		{"an ended call with no cost", call + `reserved_micros, state, ended_at) SELECT id, 1, 'primary', 'a/b', now(), 1, 'failed', now()` + of},
		{"an ended call with no end", call + `reserved_micros, state, cost_micros) SELECT id, 1, 'primary', 'a/b', now(), 1, 'failed', 1` + of},
		{"a cost below zero", call + `reserved_micros, state, cost_micros, ended_at) SELECT id, 1, 'primary', 'a/b', now(), 1, 'failed', -1, now()` + of},
	} {
		if _, err := db.ExecContext(ctx, tc.stmt, turnID); err == nil {
			t.Errorf("%s: accepted, want refused", tc.name)
		} else if strings.Contains(err.Error(), "SQLSTATE 42") {
			t.Errorf("%s: the statement itself is wrong: %v", tc.name, err)
		}
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(modelRelayLedgerMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", modelRelayLedgerMigration, err, modelRelayLedgerMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(modelRelayLedgerMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM model_relay_scopes) + (SELECT count(*) FROM model_relay_tokens) + (SELECT count(*) FROM model_relay_calls)`).Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("after the up ran again: %d rows (err %v), want the 4 kept", rows, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var tables, turns int
	if err := db.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM pg_tables WHERE schemaname = current_schema() AND tablename LIKE 'model\_relay\_%'),
		       (SELECT count(*) FROM turns)`).Scan(&tables, &turns); err != nil || tables != 0 || turns != 1 {
		t.Fatalf("after the down: %d ledger tables, %d turns (err %v); want 0 and 1", tables, turns, err)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_model_relay_ledger.down.sql", modelRelayLedgerMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(modelRelayLedgerMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
