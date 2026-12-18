//go:build integration

package github

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"
)

// TestTruncateSharedTestDatabase_TriesAgainAfterADeadlock: a transaction
// holding the last table truncateStatement names, then asking for the
// first while the TRUNCATE holds it and waits for the last, closes a
// deadlock, as an actor's backend still finishing a cancelled statement
// does. The transaction waits longer before checking for deadlocks, so
// the TRUNCATE is the victim; it goes through on its next attempt, once
// the transaction ends.
func TestTruncateSharedTestDatabase_TriesAgainAfterADeadlock(t *testing.T) {
	pool := IntegrationTestPool(t)
	ctx := context.Background()
	names := strings.Split(strings.TrimSuffix(strings.TrimPrefix(truncateStatement, "TRUNCATE TABLE "), " RESTART IDENTITY CASCADE"), ", ")
	if len(names) < 2 {
		t.Fatalf("truncateStatement names %d tables, want at least two", len(names))
	}
	first, last := names[0], names[len(names)-1]

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET LOCAL deadlock_timeout = '30s'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE "+last+" IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}

	var g errgroup.Group
	g.Go(func() error { return truncateSharedTestDatabase(ctx, t) })

	waiting := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
			WHERE NOT l.granted AND a.query LIKE 'TRUNCATE TABLE %')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
	}
	if !waiting {
		t.Fatal("the TRUNCATE never waited for the transaction's lock")
	}

	if _, err := tx.Exec(ctx, "LOCK TABLE "+first+" IN ACCESS SHARE MODE"); err != nil {
		t.Fatalf("the transaction's second lock: %v; want the TRUNCATE to be the deadlock's victim", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.Wait(); err != nil {
		t.Fatalf("truncateSharedTestDatabase = %v, want it through on its next attempt", err)
	}
}
