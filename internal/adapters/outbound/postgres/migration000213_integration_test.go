//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/migrations"
)

// findingOutcomesMigration is review_finding_outcomes' version.
const findingOutcomesMigration = 213

// TestMigrationReviewFindingOutcomes_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§22.1.2's amendment): a turn and a history row
// that exist before it read NULL, a set never recorded and no outcome; the
// previous binary's inserts, naming neither column, do the same; an empty
// set and NULL stay apart; an answered row needs no constraint change; the
// previous binary cannot boot on it; running the up again keeps the values;
// the down drops both columns, guarded, keeping the rows, and runs again.
func TestMigrationReviewFindingOutcomes_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, findingOutcomesMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	var sessionID string
	if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source, repos) VALUES ('github', '[]'::jsonb) RETURNING id::text`).Scan(&sessionID); err != nil {
		t.Fatalf("insert the session: %v", err)
	}
	insertTurn := func() string {
		t.Helper()
		var id string
		if err := db.QueryRowContext(ctx, `INSERT INTO turns (session_id, status, is_review_attempt) VALUES ($1::uuid, 'completed', true) RETURNING id::text`, sessionID).Scan(&id); err != nil {
			t.Fatalf("insert a turn: %v", err)
		}
		return id
	}
	var verdictID string
	if err := db.QueryRowContext(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
		VALUES ('acme/migration-213', 1, 'sha-existing', 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING id::text`).Scan(&verdictID); err != nil {
		t.Fatalf("insert the verdict: %v", err)
	}
	insertHistory := func(hash, presence string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity) VALUES ($1::uuid, $2, $3, 'high')`, verdictID, hash, presence); err != nil {
			t.Fatalf("insert the history row %s: %v", hash, err)
		}
	}
	existingTurn := insertTurn()
	insertHistory("existing", "reported")

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(findingOutcomesMigration); err != nil {
		t.Fatalf("up to %d: %v", findingOutcomesMigration, err)
	}
	given := func(turnID string) (set string, isNull bool) {
		t.Helper()
		var s *string
		if err := db.QueryRowContext(ctx, `SELECT review_given_findings::text FROM turns WHERE id = $1::uuid`, turnID).Scan(&s); err != nil {
			t.Fatalf("read the given set of %s: %v", turnID, err)
		}
		if s == nil {
			return "", true
		}
		return *s, false
	}
	outcome := func(hash string) *string {
		t.Helper()
		var o *string
		if err := db.QueryRowContext(ctx, `SELECT outcome FROM review_verdict_findings WHERE verdict_id = $1::uuid AND identity_hash = $2`, verdictID, hash).Scan(&o); err != nil {
			t.Fatalf("read the outcome of %s: %v", hash, err)
		}
		return o
	}
	if _, isNull := given(existingTurn); !isNull {
		t.Error("after the up, the existing turn records a given set; want NULL")
	}
	if o := outcome("existing"); o != nil {
		t.Errorf("after the up, the existing history row reads outcome %q; want NULL", *o)
	}
	previousTurn := insertTurn()
	insertHistory("previous-binary", "carried_over")
	if _, isNull := given(previousTurn); !isNull {
		t.Error("the previous binary's turn records a given set; want NULL")
	}
	if o := outcome("previous-binary"); o != nil {
		t.Errorf("the previous binary's history row reads outcome %q; want NULL", *o)
	}

	if _, err := db.ExecContext(ctx, `UPDATE turns SET review_given_findings = '{}' WHERE id = $1::uuid`, existingTurn); err != nil {
		t.Fatalf("record an empty set: %v", err)
	}
	if set, isNull := given(existingTurn); isNull || set != "{}" {
		t.Errorf("an empty set reads %q (NULL %v); want {} apart from NULL", set, isNull)
	}
	if _, err := db.ExecContext(ctx, `UPDATE turns SET review_given_findings = ARRAY['h1', 'h2'] WHERE id = $1::uuid`, existingTurn); err != nil {
		t.Fatalf("record a set: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity, outcome) VALUES ($1::uuid, 'answered', 'answered', 'medium', 'fixed')`, verdictID); err != nil {
		t.Fatalf("an answered row with an outcome was refused: %v", err)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(findingOutcomesMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", findingOutcomesMigration, err, findingOutcomesMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(findingOutcomesMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if set, _ := given(existingTurn); set != "{h1,h2}" {
		t.Errorf("running the up again changed a recorded set to %q; want {h1,h2} kept", set)
	}
	if o := outcome("answered"); o == nil || *o != "fixed" {
		t.Errorf("running the up again changed a recorded outcome to %v; want fixed kept", o)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	for _, c := range []struct{ table, column string }{{"turns", "review_given_findings"}, {"review_verdict_findings", "outcome"}} {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`, c.table, c.column).Scan(&n); err != nil {
			t.Fatalf("count columns: %v", err)
		}
		if n != 0 {
			t.Errorf("after the down, %s.%s remains", c.table, c.column)
		}
	}
	var turns, rows int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM turns WHERE session_id = $1::uuid), (SELECT count(*) FROM review_verdict_findings WHERE verdict_id = $2::uuid)`, sessionID, verdictID).Scan(&turns, &rows); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	if turns != 2 || rows != 3 {
		t.Errorf("after the down, %d turns and %d history rows; want 2 and 3 kept", turns, rows)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_review_finding_outcomes.down.sql", findingOutcomesMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once the columns are gone: %v", err)
	}
	if err := m.Migrate(findingOutcomesMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}

// TestCreateTurn_RecordsTheGivenSet pins the store's turn insert
// (§22.1.2's amendment): the set a review lane passes is recorded in its
// order, an empty set as an empty array, and no set (every other caller)
// as NULL; each reads back as it was written.
func TestCreateTurn_RecordsTheGivenSet(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	session, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub, Repos: []byte(`[]`)})
	if err != nil {
		t.Fatalf("create the session: %v", err)
	}
	for _, tc := range []struct {
		name   string
		given  []string
		isNull bool
	}{
		{"a set, in its order", []string{"h2", "h1"}, false},
		{"an empty set", []string{}, false},
		{"no set", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted, ReviewGivenFindings: tc.given})
			if err != nil {
				t.Fatalf("create the turn: %v", err)
			}
			read, err := turns.Get(ctx, created.ID)
			if err != nil {
				t.Fatalf("read the turn: %v", err)
			}
			for _, got := range [][]string{created.ReviewGivenFindings, read.ReviewGivenFindings} {
				if (got == nil) != tc.isNull || !slices.Equal(got, tc.given) {
					t.Errorf("given set = %#v, want %#v", got, tc.given)
				}
			}
		})
	}
}
