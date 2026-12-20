//go:build integration

// This package's integration suite has ~24 test functions across 3
// files carrying the "integration" build tag (client_test.go,
// dispatch_test.go, sandbox_test.go -- named without the usual
// "_integration_test.go" suffix, but gated the same way), and before
// this file, every one of those spun up its OWN brand-new throwaway
// Postgres container via testcontainers-go (integration_helpers_test.go's
// own newTestPool, shared by all 3 files). Even at a healthy ~1-3s per
// container start, that is real container-churn overhead across every
// test run, before any actual test logic runs.
//
// This mirrors, package-for-package, internal/adapters/inbound/httpapi's
// own perf/httpapi-integration-container-reuse fix (see that package's
// own sharedpool_integration_test.go for the original, more heavily
// documented precedent this file follows): exactly one container/pool
// for the WHOLE test binary instead of one per test, exposed via
// IntegrationTestPool/IntegrationTestPoolAndConnStr (below), with
// per-test isolation preserved via a full TRUNCATE + seed-data restore
// registered as t.Cleanup rather than relying on unique IDs alone.
//
// # Why this is safe against this package's own async Actor background work
//
// This package's tests construct a real sessionactor.Registry in
// dispatch_test.go (1 test) and sandbox_test.go (6 tests) via
// sessionactor.NewRegistry, and client_test.go (17 tests, including
// TestClientHandler_LiveBroadcast, which drives a real Actor.Send)
// reaches the registry the same way. Every call site follows the same
// order httpapi's own tests rely on: `pool := newTestPool(t)` first,
// `registry, _ := sessionactor.NewRegistry(ctx, pool, ...)` second,
// `t.Cleanup(func() { _ = registry.Shutdown() })` third -- so Go's LIFO
// t.Cleanup ordering guarantees registry.Shutdown() (a synchronous,
// fully-draining wait) always finishes before this file's own
// truncate-and-restore cleanup ever runs. This package's own
// non-integration-tagged sibling files (commander_test.go,
// client_unit_test.go, hub_test.go, token_test.go -- compiled into the
// SAME test binary when built with -tags=integration, since they carry
// no build tag at all) use t.Parallel(), but none of them touch the
// pool/registry/DB in any way (pure in-memory Hub/SandboxRegistry/token
// tests via bare httptest.Server/loopback WS connections) -- verified
// directly -- so they pose no risk to the shared-container truncate/
// restore cycle. No integration-tagged file in this package calls
// t.Parallel() (verified).
//
// # Why a full TRUNCATE, not per-test unique IDs alone
//
// Same rationale as httpapi's own version, for consistency across this
// repo's now-common pattern, even though this package's own tests were
// not found to rely on any unscoped whole-table assertion specifically
// (countEvents, integration_helpers_test.go, is always scoped by
// sessionID+eventType) -- reproducing exactly what a fresh container
// already guaranteed (a byte-for-byte-empty, freshly-migrated database
// at the start of every test) via TRUNCATE avoids having to keep
// re-auditing every future test added to this package for that same
// risk. prepareDatabaseReset (below) also restores any migration-seeded
// row (e.g. prompt_templates' one seed row, migrations/000033_intent_
// classifier.up.sql), so this keeps working unchanged even if a future
// migration seeds a different/additional table.
//
// # One deliberate exception: TestClientHandler_TokenLookupBackendError
//
// That test (client_test.go) needs a REAL *pgxpool.Pool it can
// deliberately pgxpool.Pool.Close() itself, mid-test, to force every
// subsequent query through it to fail with a genuine backend error (not
// ErrNoRows) -- proving a backend lookup failure is reported as
// websocket.StatusInternalError, never mistaken for 4001 re-auth. This
// is fundamentally incompatible with the shared pool every OTHER test in
// this binary depends on: closing THAT pool would take down the rest of
// the suite (caught directly here, during this file's own verification,
// as a cascade of "closed pool" failures across every test that ran
// after it). newDedicatedTestPool (below) gives that one test its own
// throwaway container instead, via the exact same startSharedTestContainer/
// runMigrations helpers this file's own TestMain uses, just invoked a
// second time -- mirrors internal/app/sessionactor's own newTestPoolPair
// precedent (resilience_killpod_integration_test.go), which keeps its own
// dedicated, killable container for the identical reason.
package wshub_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	migratepg "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"golang.org/x/sync/errgroup"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/migrations"
)

// sharedPool/sharedConnStr are set exactly once, by TestMain below,
// before any test in this binary runs, and never mutated again.
// truncateStatement/restoreStatements are computed once in the same
// place -- see prepareDatabaseReset's own doc comment.
var (
	sharedPool        *pgxpool.Pool
	sharedConnStr     string
	truncateStatement string
	restoreStatements []string
)

// TestMain replaces this package's old per-test container lifecycle with
// a single one for the whole binary -- see this file's own top doc
// comment for the full container-reuse story. This package had no
// existing TestMain before this change (verified), so there is no merge
// concern here.
func TestMain(m *testing.M) {
	ctx := context.Background()

	container, connStr, err := startSharedTestContainer(ctx)
	if err != nil {
		log.Fatalf("wshub: start shared integration-test container: %v", err)
	}

	if err := runMigrations(connStr); err != nil {
		log.Fatalf("wshub: run migrations against shared integration-test container: %v", err)
	}

	pool, err := narvipg.NewPool(ctx, connStr)
	if err != nil {
		log.Fatalf("wshub: open shared integration-test pool: %v", err)
	}

	if err := prepareDatabaseReset(ctx, pool); err != nil {
		log.Fatalf("wshub: prepare shared integration-test database reset: %v", err)
	}

	sharedPool = pool
	sharedConnStr = connStr

	code := m.Run()

	pool.Close()
	if err := testcontainers.TerminateContainer(container); err != nil {
		log.Printf("wshub: terminate shared integration-test container: %v", err)
	}
	os.Exit(code)
}

// startSharedTestContainer is this package's own former newTestPool's
// identical container-start logic, run exactly once now instead of once
// per test -- including the SAME hardening (an independent watchdog
// raced against the startup call itself, not relying solely on context
// cancellation) that copy already carried, for the exact reasons
// documented at its own original call site (CI runs 30831633470/
// 30834918806: a stalled CI-runner Docker daemon that did not honor
// context cancellation even one layer inside testcontainers-go's own
// wait strategy).
func startSharedTestContainer(ctx context.Context) (*tcpostgres.PostgresContainer, string, error) {
	startCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	const containerStartWatchdog = 2*time.Minute + 15*time.Second
	type containerStartResult struct {
		container *tcpostgres.PostgresContainer
		err       error
	}
	startCh := make(chan containerStartResult, 1)
	var startGroup errgroup.Group
	startGroup.Go(func() error {
		container, err := tcpostgres.Run(startCtx, "postgres:17-alpine",
			tcpostgres.WithDatabase("narvi_test"),
			tcpostgres.WithUsername("narvi"),
			tcpostgres.WithPassword("narvi"),
			tcpostgres.BasicWaitStrategies(),
		)
		startCh <- containerStartResult{container: container, err: err}
		return nil
	})

	var container *tcpostgres.PostgresContainer
	var err error
	select {
	case res := <-startCh:
		container, err = res.container, res.err
		if err != nil {
			return nil, "", fmt.Errorf("start postgres container: %w", err)
		}
	case <-time.After(containerStartWatchdog):
		return nil, "", fmt.Errorf("start postgres container: tcpostgres.Run did not return within %s -- Docker daemon likely "+
			"stalled without honoring context cancellation (see this function's own doc comment)", containerStartWatchdog)
	}

	connStr, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, "", fmt.Errorf("connection string: %w", err)
	}
	return container, connStr, nil
}

// runMigrations is this package's former per-test migration-running
// logic, now run exactly once against the shared container above.
func runMigrations(connStr string) error {
	migrateDB, err := sql.Open("pgx", connStr)
	if err != nil {
		return fmt.Errorf("sql.Open: %w", err)
	}
	defer func() { _ = migrateDB.Close() }()

	dbDriver, err := migratepg.WithInstance(migrateDB, &migratepg.Config{})
	if err != nil {
		return fmt.Errorf("migratepg.WithInstance: %w", err)
	}
	srcDriver, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return fmt.Errorf("iofs.New: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", srcDriver, "pgx", dbDriver)
	if err != nil {
		return fmt.Errorf("migrate.NewWithInstance: %w", err)
	}
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("migrate up: %w", err)
	}
	return nil
}

// prepareDatabaseReset runs once, immediately after migrating, and
// computes the two pieces every per-test reset (resetSharedTestDatabase,
// below) needs: truncateStatement, a single `TRUNCATE TABLE ...
// RESTART IDENTITY CASCADE` naming every real table migrations created
// (discovered from pg_tables, not hand-maintained, so this never drifts
// out of sync with the schema -- CASCADE lets one statement handle every
// FK relationship among them regardless of order); and restoreStatements,
// one `INSERT INTO t SELECT * FROM __seed_snapshot_t` for every table
// that already had at least one row at this point (prompt_templates,
// migrations/000033, plus §25.4's FK-dependent workflow seed rows,
// migrations/000057), restored in FK-dependency order
// (orderTablesForSeedRestore, below) -- each
// backed by a literal `CREATE TABLE __seed_snapshot_t AS TABLE t` copy
// taken here, once, of that pristine post-migration data. schema_
// migrations (golang-migrate's own bookkeeping table) is deliberately
// excluded from both: it must survive untouched, and is never re-applied
// within this same test binary's lifetime anyway.
func prepareDatabaseReset(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx, `
		SELECT tablename FROM pg_tables
		WHERE schemaname = 'public' AND tablename <> 'schema_migrations'
		ORDER BY tablename`)
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("scan tablename: %w", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate tables: %w", err)
	}
	if len(tables) == 0 {
		return fmt.Errorf("no tables found after migrating -- pg_tables query is likely wrong")
	}

	quoted := make([]string, len(tables))
	for i, name := range tables {
		quoted[i] = pgx.Identifier{name}.Sanitize()
	}
	truncateStatement = fmt.Sprintf("TRUNCATE TABLE %s RESTART IDENTITY CASCADE", strings.Join(quoted, ", "))

	restoreOrder, err := orderTablesForSeedRestore(ctx, pool, tables)
	if err != nil {
		return err
	}

	restoreStatements = nil
	for _, name := range restoreOrder {
		quotedName := pgx.Identifier{name}.Sanitize()
		var hasRows bool
		if err := pool.QueryRow(ctx, fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s LIMIT 1)", quotedName)).Scan(&hasRows); err != nil {
			return fmt.Errorf("check %s for seed rows: %w", name, err)
		}
		if !hasRows {
			continue
		}
		snapshotName := pgx.Identifier{"__seed_snapshot_" + name}.Sanitize()
		if _, err := pool.Exec(ctx, fmt.Sprintf("CREATE TABLE %s AS TABLE %s", snapshotName, quotedName)); err != nil {
			return fmt.Errorf("snapshot seed data for %s: %w", name, err)
		}
		restoreStatements = append(restoreStatements, fmt.Sprintf("INSERT INTO %s SELECT * FROM %s", quotedName, snapshotName))
	}
	return nil
}

// orderTablesForSeedRestore returns tables reordered parents-first over
// pg_constraint's FOREIGN KEY edges (Kahn's algorithm, with the incoming
// pg_tables name order as the deterministic tie-break), so the
// seed-restore INSERTs above only ever insert a child row after the
// parent rows it references already exist. The plain alphabetical order
// this replaces was only ever correct while prompt_templates (FK-free)
// was the sole migration-seeded table -- migrations/000057_workflows.
// up.sql is the first to seed FK-DEPENDENT rows, and workflow_bindings
// sorts alphabetically BEFORE the workflow_definitions rows it
// references, so an unordered restore would violate that FK on every
// reset. Self-referencing FKs are ignored (a table's own rows restore
// in one statement, whose FK checks run at statement end, so
// intra-table parents are always visible); a genuine cross-table FK
// cycle (none exists in this schema) falls back to name order for
// whatever remains rather than failing the whole suite.
func orderTablesForSeedRestore(ctx context.Context, pool *pgxpool.Pool, tables []string) ([]string, error) {
	rows, err := pool.Query(ctx, `
		SELECT con.conrelid::regclass::text, con.confrelid::regclass::text
		FROM pg_constraint con
		WHERE con.contype = 'f'
		  AND con.connamespace = 'public'::regnamespace
		  AND con.conrelid <> con.confrelid`)
	if err != nil {
		return nil, fmt.Errorf("list foreign-key edges: %w", err)
	}
	defer rows.Close()

	inSet := make(map[string]bool, len(tables))
	for _, name := range tables {
		inSet[name] = true
	}
	parents := make(map[string]map[string]bool, len(tables))
	for rows.Next() {
		var child, parent string
		if err := rows.Scan(&child, &parent); err != nil {
			return nil, fmt.Errorf("scan foreign-key edge: %w", err)
		}
		if !inSet[child] || !inSet[parent] {
			continue
		}
		if parents[child] == nil {
			parents[child] = make(map[string]bool)
		}
		parents[child][parent] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate foreign-key edges: %w", err)
	}

	ordered := make([]string, 0, len(tables))
	placed := make(map[string]bool, len(tables))
	remaining := append([]string(nil), tables...)
	for len(remaining) > 0 {
		var deferred []string
		progressed := false
		for _, name := range remaining {
			ready := true
			for parent := range parents[name] {
				if !placed[parent] {
					ready = false
					break
				}
			}
			if ready {
				ordered = append(ordered, name)
				placed[name] = true
				progressed = true
			} else {
				deferred = append(deferred, name)
			}
		}
		if !progressed {
			ordered = append(ordered, deferred...)
			break
		}
		remaining = deferred
	}
	return ordered, nil
}

// IntegrationTestPool returns this whole test binary's ONE shared
// Postgres pool (started once by TestMain above) and registers a
// t.Cleanup that resets the database back to the exact same pristine,
// freshly-migrated state a brand-new per-test container used to provide
// -- see this file's own top doc comment for why this is safe against
// this package's own async sessionactor.Actor background work, and why a
// full reset (rather than relying on unique IDs alone) is the right
// tradeoff for this specific package's own existing tests.
func IntegrationTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := IntegrationTestPoolAndConnStr(t)
	return pool
}

// IntegrationTestPoolAndConnStr is IntegrationTestPool plus the shared
// container's raw connection string, for the rare test that needs to
// open its OWN differently-configured pool against the same database
// rather than reuse the shared-default pool.
func IntegrationTestPoolAndConnStr(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	if sharedPool == nil {
		t.Fatal("wshub: IntegrationTestPoolAndConnStr called before TestMain finished setting up the shared pool")
	}
	// Registered before any caller can possibly construct its own
	// sessionactor.Registry (every call site in this package obtains its
	// pool first) -- see this file's own top doc comment for why that
	// ordering, combined with Go's own LIFO t.Cleanup semantics, is what
	// makes this safe.
	t.Cleanup(func() { resetSharedTestDatabase(t) })
	return sharedPool, sharedConnStr
}

// resetSharedTestDatabase truncates every real table and restores
// whatever pristine seed data prepareDatabaseReset snapshotted -- see
// that function's own doc comment.
func resetSharedTestDatabase(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := truncateSharedTestDatabase(ctx, t); err != nil {
		t.Fatalf("wshub: reset shared integration-test database (truncate): %v", err)
	}
	for _, stmt := range restoreStatements {
		if _, err := sharedPool.Exec(ctx, stmt); err != nil {
			t.Fatalf("wshub: reset shared integration-test database (restore seed data): %v", err)
		}
	}
}

// truncateSharedTestDatabase runs truncateStatement, and again when
// Postgres picks it as a deadlock's victim. Registry.Shutdown cancels its
// actors and returns once their goroutines end, but a backend whose
// statement that cancel cut can still be finishing it, holding its
// transaction's locks and asking for more; the TRUNCATE, locking every
// table in name order, can then close a cycle with it. Postgres aborts
// one side after deadlock_timeout; that backend then ends, and the next
// attempt goes through. Any other error is returned at once.
func truncateSharedTestDatabase(ctx context.Context, t *testing.T) error {
	t.Helper()
	const (
		attempts         = 5
		deadlockDetected = "40P01"
	)
	var err error
	for i := range attempts {
		if _, err = sharedPool.Exec(ctx, truncateStatement); err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != deadlockDetected {
			return err
		}
		t.Logf("reset shared integration-test database: the truncate was a deadlock's victim (attempt %d of %d), trying again", i+1, attempts)
	}
	return err
}

// newDedicatedTestPool spins up its OWN throwaway Postgres container
// (running every embedded migration up), independent of the shared one
// TestMain starts for every other test in this binary, and returns a
// ready *pgxpool.Pool -- t.Cleanup tears down both the pool and the
// container. See this file's own top doc comment ("One deliberate
// exception") for why exactly one test in this package
// (TestClientHandler_TokenLookupBackendError, client_test.go) needs
// this instead of IntegrationTestPool/newTestPool: it deliberately
// closes its own pool mid-test to force a real backend error, which
// would take down the shared pool (and therefore every other test in
// the binary) if it were the shared one.
func newDedicatedTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	container, connStr, err := startSharedTestContainer(ctx)
	if err != nil {
		t.Fatalf("wshub: start dedicated integration-test container: %v", err)
	}
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Errorf("terminate dedicated container: %v", err)
		}
	})

	if err := runMigrations(connStr); err != nil {
		t.Fatalf("wshub: run migrations against dedicated integration-test container: %v", err)
	}

	pool, err := narvipg.NewPool(ctx, connStr)
	if err != nil {
		t.Fatalf("wshub: open dedicated integration-test pool: %v", err)
	}
	t.Cleanup(pool.Close)

	return pool
}
