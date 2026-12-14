//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"testing"
)

// This file runs the unpriced step index migration
// (turn_step_costs_unpriced_session_idx) through golang-migrate against
// real Postgres, each test in a database of its own inside the shared
// container, migrated to the version before it first: up, down and up
// again; the paths an operator's own concurrent pre-build leaves behind (a
// valid index, kept with no lock taken on turn_step_costs; an INVALID one,
// rebuilt); and two migrators at once, which a fresh install of
// deploy/control-plane (replicas: 2) always has. What the index is for, and
// that the guard's read goes through it, is
// sessionguard_plan_integration_test.go's.

// unpricedStepsIndexMigration is the migration's version.
const unpricedStepsIndexMigration = 198

// wantUnpricedStepsIndexDef is pg_get_indexdef of the index the migration
// builds.
const wantUnpricedStepsIndexDef = "CREATE INDEX turn_step_costs_unpriced_session_idx ON public.turn_step_costs USING btree (session_id) " +
	"WHERE (cost_usd IS NULL)"

// unpricedStepsPrebuild is the operator's concurrent build, from the
// migration's own guidance.
const unpricedStepsPrebuild = `CREATE INDEX CONCURRENTLY IF NOT EXISTS turn_step_costs_unpriced_session_idx
	ON turn_step_costs (session_id) WHERE cost_usd IS NULL`

func unpricedStepsIndex(ctx context.Context, t *testing.T, db *sql.DB) (oid int64, valid bool, def string, found bool) {
	t.Helper()
	err := db.QueryRowContext(ctx,
		`SELECT indexrelid::bigint, indisvalid, pg_get_indexdef(indexrelid)
		 FROM pg_index WHERE indexrelid = to_regclass('turn_step_costs_unpriced_session_idx')`,
	).Scan(&oid, &valid, &def)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, "", false
	}
	if err != nil {
		t.Fatalf("read turn_step_costs_unpriced_session_idx: %v", err)
	}
	return oid, valid, def, true
}

func assertUnpricedStepsIndexBuilt(ctx context.Context, t *testing.T, db *sql.DB) int64 {
	t.Helper()
	oid, valid, def, found := unpricedStepsIndex(ctx, t, db)
	if !found {
		t.Fatal("turn_step_costs_unpriced_session_idx does not exist")
	}
	if !valid {
		t.Errorf("turn_step_costs_unpriced_session_idx is INVALID")
	}
	if def != wantUnpricedStepsIndexDef {
		t.Errorf("turn_step_costs_unpriced_session_idx = %q, want %q", def, wantUnpricedStepsIndexDef)
	}
	return oid
}

// unpricedStepsSeed stores a session with a processing turn and returns
// them, for step rows to name.
func unpricedStepsSeed(ctx context.Context, t *testing.T, db *sql.DB) (sessionID, turnID string) {
	t.Helper()
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status) VALUES ($1::uuid, 'processing') RETURNING id::text`, sessionID).Scan(&turnID); err != nil {
		t.Fatalf("insert turn: %v", err)
	}
	return sessionID, turnID
}

// TestMigrationTurnStepCostsUnpricedIdx_UpDownUp: the up builds the index
// over the rows already there -- the unpriced one in it, the priced one
// not -- the down drops it, and the up builds it again.
func TestMigrationTurnStepCostsUnpricedIdx_UpDownUp(t *testing.T) {
	ctx := context.Background()
	connStr, db := migrationTestDatabase(ctx, t, unpricedStepsIndexMigration-1)
	if _, _, _, found := unpricedStepsIndex(ctx, t, db); found {
		t.Fatal("turn_step_costs_unpriced_session_idx exists before the migration")
	}
	sessionID, turnID := unpricedStepsSeed(ctx, t, db)
	if _, err := db.ExecContext(ctx, `INSERT INTO turn_step_costs (session_id, turn_id, step_id, cost_usd)
		VALUES ($1::uuid, $2::uuid, 'priced', 0.25), ($1::uuid, $2::uuid, 'unpriced', NULL)`, sessionID, turnID); err != nil {
		t.Fatalf("store a priced and an unpriced step: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(unpricedStepsIndexMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	assertUnpricedStepsIndexBuilt(ctx, t, db)
	// The index's one page past its metapage is its root, a leaf while it
	// holds so few entries.
	if _, err := db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS pageinspect`); err != nil {
		t.Fatalf("create pageinspect, which reads the index's leaf: %v", err)
	}
	var entries int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM bt_page_items('turn_step_costs_unpriced_session_idx', 1)`).Scan(&entries); err != nil {
		t.Fatalf("read the index's leaf: %v", err)
	}
	if entries != 1 {
		t.Fatalf("the index holds %d entries over one priced and one unpriced step, want the unpriced one alone", entries)
	}

	// The down runs DROP INDEX CONCURRENTLY, which golang-migrate can send
	// only because the down file is a single statement.
	if err := m.Migrate(unpricedStepsIndexMigration - 1); err != nil {
		t.Fatalf("down: %v", err)
	}
	if _, _, _, found := unpricedStepsIndex(ctx, t, db); found {
		t.Error("turn_step_costs_unpriced_session_idx still exists after the down")
	}

	if err := m.Migrate(unpricedStepsIndexMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
	assertUnpricedStepsIndexBuilt(ctx, t, db)
	assertCleanVersion(t, connStr, unpricedStepsIndexMigration)
}

// TestMigrationTurnStepCostsUnpricedIdx_APrebuiltIndexIsKeptWithNoLock is
// the operator path the migration's comment gives for a large
// turn_step_costs table: build the index concurrently by hand before
// deploying. The migration then builds nothing -- the same index, by oid,
// survives it -- and takes no lock on turn_step_costs: it runs with a short
// lock_timeout while another transaction holds an uncommitted step cost,
// which a CREATE INDEX IF NOT EXISTS, queueing for its SHARE lock before
// seeing the index, would time out on.
func TestMigrationTurnStepCostsUnpricedIdx_APrebuiltIndexIsKeptWithNoLock(t *testing.T) {
	ctx := context.Background()
	connStr, db := migrationTestDatabase(ctx, t, unpricedStepsIndexMigration-1)
	if _, err := db.ExecContext(ctx, unpricedStepsPrebuild); err != nil {
		t.Fatalf("pre-build the index concurrently: %v", err)
	}
	prebuilt := assertUnpricedStepsIndexBuilt(ctx, t, db)

	sessionID, turnID := unpricedStepsSeed(ctx, t, db)
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err := writer.ExecContext(ctx, `INSERT INTO turn_step_costs (session_id, turn_id, step_id, cost_usd) VALUES ($1::uuid, $2::uuid, 'in-flight', NULL)`, sessionID, turnID); err != nil {
		t.Fatalf("a step cost in flight: %v", err)
	}

	u, err := url.Parse(connStr)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("lock_timeout", "2s")
	u.RawQuery = q.Encode()
	m, mdb := newMigrate(t, u.String())
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(unpricedStepsIndexMigration); err != nil {
		t.Fatalf("up with a step cost in flight: %v -- the migration waited for a lock on turn_step_costs", err)
	}
	if err := writer.Commit(); err != nil {
		t.Fatalf("the write in flight: %v", err)
	}
	if got := assertUnpricedStepsIndexBuilt(ctx, t, db); got != prebuilt {
		t.Errorf("turn_step_costs_unpriced_session_idx oid = %d after the migration, want the pre-built %d (not rebuilt)", got, prebuilt)
	}
	assertCleanVersion(t, connStr, unpricedStepsIndexMigration)
}

// TestMigrationTurnStepCostsUnpricedIdx_RebuildsAnInvalidLeftover: a
// concurrent build that fails leaves an INVALID index behind under its
// name, which a name check alone would keep and Postgres never plans with.
// The leftover here is a real one: a concurrent unique build under the same
// name that fails on a session's two unpriced steps. The migration drops it
// and builds the real index in its place.
func TestMigrationTurnStepCostsUnpricedIdx_RebuildsAnInvalidLeftover(t *testing.T) {
	ctx := context.Background()
	connStr, db := migrationTestDatabase(ctx, t, unpricedStepsIndexMigration-1)
	sessionID, turnID := unpricedStepsSeed(ctx, t, db)
	if _, err := db.ExecContext(ctx, `INSERT INTO turn_step_costs (session_id, turn_id, step_id, cost_usd)
		VALUES ($1::uuid, $2::uuid, 'a', NULL), ($1::uuid, $2::uuid, 'b', NULL)`, sessionID, turnID); err != nil {
		t.Fatalf("store two unpriced steps of one session: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE UNIQUE INDEX CONCURRENTLY turn_step_costs_unpriced_session_idx
		ON turn_step_costs (session_id) WHERE cost_usd IS NULL`); err == nil {
		t.Fatal("the failing concurrent build succeeded; the test needs it to fail")
	}
	leftover, valid, _, found := unpricedStepsIndex(ctx, t, db)
	if !found || valid {
		t.Fatalf("after the failed concurrent build: found %v, valid %v; want an INVALID leftover", found, valid)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(unpricedStepsIndexMigration); err != nil {
		t.Fatalf("up: %v", err)
	}
	if got := assertUnpricedStepsIndexBuilt(ctx, t, db); got == leftover {
		t.Errorf("turn_step_costs_unpriced_session_idx is still the INVALID leftover (oid %d)", got)
	}
	assertCleanVersion(t, connStr, unpricedStepsIndexMigration)
}

// TestMigrationTurnStepCostsUnpricedIdx_ConcurrentMigrators is a fresh
// install's boot: two control planes migrate at once, one waiting on
// golang-migrate's advisory lock while the other applies the migration.
// Both succeed and leave a valid index: the build is a plain one.
func TestMigrationTurnStepCostsUnpricedIdx_ConcurrentMigrators(t *testing.T) {
	ctx := context.Background()
	connStr, db := migrationTestDatabase(ctx, t, unpricedStepsIndexMigration-1)
	concurrentMigratorsUp(ctx, t, connStr, db, unpricedStepsIndexMigration)
	assertUnpricedStepsIndexBuilt(ctx, t, db)
}
