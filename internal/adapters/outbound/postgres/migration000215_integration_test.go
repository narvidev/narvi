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

// requestStoreMigration is request_store's version.
const requestStoreMigration = 215

// TestMigrationRequestStore_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§52.4): every existing repository reads off and
// every existing turn stores nothing; the constraints keep a row's shape
// (a stored step carries its sealed layout and key, a chunk its place
// within its count, a nonce its 12 bytes); the previous binary cannot boot
// on it; running the up again keeps the values; the down drops the tables
// and columns, and runs again.
func TestMigrationRequestStore_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, requestStoreMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	var sessionID, turnID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id`).Scan(&sessionID); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status, prompt) VALUES ($1, 'pending', 'x') RETURNING id`, sessionID).Scan(&turnID); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO repo_settings (repo_full_name) VALUES ('acme/app')`); err != nil {
		t.Fatalf("insert repo settings: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(requestStoreMigration); err != nil {
		t.Fatalf("up to %d: %v", requestStoreMigration, err)
	}
	var repoOn, turnStores bool
	var turnRepos *string
	var turnBytes int64
	if err := db.QueryRowContext(ctx, `SELECT request_store_enabled FROM repo_settings WHERE repo_full_name = 'acme/app'`).Scan(&repoOn); err != nil || repoOn {
		t.Fatalf("an existing repository's request_store_enabled = %v (err %v), want false", repoOn, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT request_store, request_store_repos::text, request_store_bytes FROM turns WHERE id = $1`, turnID).Scan(&turnStores, &turnRepos, &turnBytes); err != nil || turnStores || turnRepos != nil || turnBytes != 0 {
		t.Fatalf("an existing turn reads store %v, repos %v, bytes %d (err %v); want false, NULL, 0", turnStores, turnRepos, turnBytes, err)
	}

	nonce := `'\x000102030405060708090a0b'::bytea`
	digest := "'" + strings.Repeat("a", 64) + "'"
	key := "'" + strings.Repeat("b", 16) + "'"
	for _, tc := range []struct{ name, stmt string }{
		{"a digest that is not an HMAC's hex", `INSERT INTO turn_request_segments (turn_id, digest, chunk, chunks, key_id, nonce, ciphertext, bytes) VALUES ($1, 'x', 0, 1, ` + key + `, ` + nonce + `, 'c', 1)`},
		{"a chunk past its count", `INSERT INTO turn_request_segments (turn_id, digest, chunk, chunks, key_id, nonce, ciphertext, bytes) VALUES ($1, ` + digest + `, 1, 1, ` + key + `, ` + nonce + `, 'c', 1)`},
		{"a nonce of 8 bytes", `INSERT INTO turn_request_segments (turn_id, digest, chunk, chunks, key_id, nonce, ciphertext, bytes) VALUES ($1, ` + digest + `, 0, 1, ` + key + `, '\x0001020304050607'::bytea, 'c', 1)`},
		{"a key id that is not 16 hex characters", `INSERT INTO turn_request_segments (turn_id, digest, chunk, chunks, key_id, nonce, ciphertext, bytes) VALUES ($1, ` + digest + `, 0, 1, 'k', ` + nonce + `, 'c', 1)`},
		{"a stored step with no sealed layout", `INSERT INTO turn_step_requests (session_id, step_id, turn_id, state) SELECT session_id, 's1', id, 'stored' FROM turns WHERE id = $1`},
		{"a step not stored that carries a sealed layout", `INSERT INTO turn_step_requests (session_id, step_id, turn_id, state, key_id, nonce, sealed) SELECT session_id, 's2', id, 'incomplete', ` + key + `, ` + nonce + `, 'x' FROM turns WHERE id = $1`},
		{"a state that is not a word", `INSERT INTO turn_step_requests (session_id, step_id, turn_id, state) SELECT session_id, 's3', id, 'Not Stored' FROM turns WHERE id = $1`},
		{"a served credential of gen 0", `INSERT INTO sandbox_gen_credentials (session_id, gen, provider, credential_id, scope) SELECT session_id, 0, 'anthropic', gen_random_uuid(), 'global' FROM turns WHERE id = $1`},
	} {
		if _, err := db.ExecContext(ctx, tc.stmt, turnID); err == nil {
			t.Errorf("%s: accepted, want refused", tc.name)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO turn_request_segments (turn_id, digest, chunk, chunks, key_id, nonce, ciphertext, bytes) VALUES ($1, `+digest+`, 0, 1, `+key+`, `+nonce+`, 'c', 1)`, turnID); err != nil {
		t.Fatalf("a chunk: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO turn_step_requests (session_id, step_id, turn_id, state, key_id, nonce, sealed, request_bytes) SELECT session_id, 's1', id, 'stored', `+key+`, `+nonce+`, 'x', 1 FROM turns WHERE id = $1`, turnID); err != nil {
		t.Fatalf("a stored step: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(requestStoreMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", requestStoreMigration, err, requestStoreMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(requestStoreMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM turn_request_segments) + (SELECT count(*) FROM turn_step_requests)`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("after the up ran again: %d rows (err %v), want the values kept", rows, err)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND column_name LIKE 'request_store%'`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM unnest(ARRAY['turn_request_segments', 'turn_step_requests', 'sandbox_gen_credentials']) AS n WHERE to_regclass(n) IS NOT NULL`).Scan(&tables); err != nil {
		t.Fatalf("look up the tables: %v", err)
	}
	if columns != 0 || tables != 0 {
		t.Fatalf("after the down: %d request_store columns, %d tables; want none", columns, tables)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_request_store.down.sql", requestStoreMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(requestStoreMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
