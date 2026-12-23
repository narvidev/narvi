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

// sessionRoutingLabelMigration is the session routing label's version.
const sessionRoutingLabelMigration = 220

// TestMigrationSessionRoutingLabel_UpAndDown runs the migration through
// golang-migrate against real Postgres, in a database of its own migrated
// to the version before it (§50.6): existing rows read unlabelled; the
// readout's two indexes exist; a label needs its instant, a level, and a
// stated distribution on its row; deleting the labelling user keeps the
// label and forgets who; the previous binary cannot boot on it; running the
// up again keeps the labels and builds nothing twice; the down drops the
// indexes and the columns, and runs again.
func TestMigrationSessionRoutingLabel_UpAndDown(t *testing.T) {
	ctx := context.Background()
	previousVersion := versionBefore(t, sessionRoutingLabelMigration)
	connStr, db := migrationTestDatabase(ctx, t, previousVersion)

	session := func() string {
		t.Helper()
		var id string
		if err := db.QueryRowContext(ctx, `INSERT INTO sessions (spawn_source) VALUES ('web') RETURNING id`).Scan(&id); err != nil {
			t.Fatalf("insert session: %v", err)
		}
		return id
	}
	rated, unrated := session(), session()
	if _, err := db.ExecContext(ctx, `INSERT INTO session_routing (session_id, mode, rater_model, rating_started_at, answered_at, answer, latency_ms, raw_distribution)
		VALUES ($1, 'shadow', 'anthropic/rater-small', now(), now(), 'answered', 10, '{"XS": 1, "S": 0, "M": 0, "L": 0, "XL": 0}')`, rated); err != nil {
		t.Fatalf("seed a rated session: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO session_routing (session_id, mode, reason, decided_at) VALUES ($1, 'shadow', 'review', now())`, unrated); err != nil {
		t.Fatalf("seed a session not routed: %v", err)
	}
	var userID string
	if err := db.QueryRowContext(ctx, `INSERT INTO users (primary_email, display_name, role) VALUES ('m218@example.com', 'Labeller', 'admin') RETURNING id::text`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	m, mdb := newMigrate(t, connStr)
	defer func() { _ = mdb.Close() }()
	if err := m.Migrate(sessionRoutingLabelMigration); err != nil {
		t.Fatalf("up to %d: %v", sessionRoutingLabelMigration, err)
	}
	var unlabelled int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM session_routing WHERE label_level IS NULL AND labelled_at IS NULL AND labelled_by IS NULL`).Scan(&unlabelled); err != nil || unlabelled != 2 {
		t.Fatalf("after the up: %d unlabelled rows (err %v), want 2", unlabelled, err)
	}
	indexes := func() []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT indexdef FROM pg_indexes WHERE tablename = 'session_routing' AND indexname IN ('session_routing_parameters_considered_idx', 'session_routing_labelled_considered_idx') ORDER BY indexname`)
		if err != nil {
			t.Fatalf("read the indexes: %v", err)
		}
		defer func() { _ = rows.Close() }()
		var out []string
		for rows.Next() {
			var def string
			if err := rows.Scan(&def); err != nil {
				t.Fatalf("scan an index: %v", err)
			}
			out = append(out, def)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the indexes: %v", err)
		}
		return out
	}
	if got := indexes(); len(got) != 2 || !strings.Contains(got[0], "(considered_at, session_id) WHERE (label_level IS NOT NULL)") || !strings.Contains(got[1], "(parameters_id, considered_at, session_id)") {
		t.Fatalf("after the up: indexes %q, want the labelled sessions' partial one and the version's", got)
	}
	for _, tc := range []struct {
		name, sql, constraint string
		args                  []any
	}{
		{"a label with no instant", `UPDATE session_routing SET label_level = 'M' WHERE session_id = $1`, "session_routing_label_shape", []any{rated}},
		{"an instant with no label", `UPDATE session_routing SET labelled_at = now() WHERE session_id = $1`, "session_routing_label_shape", []any{rated}},
		{"a level that is none", `UPDATE session_routing SET label_level = 'XXL', labelled_at = now() WHERE session_id = $1`, "session_routing_label_level_known", []any{rated}},
		{"a label on a session with no stated distribution", `UPDATE session_routing SET label_level = 'M', labelled_at = now() WHERE session_id = $1`, "session_routing_label_rated", []any{unrated}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(ctx, tc.sql, tc.args...); err == nil || !strings.Contains(err.Error(), tc.constraint) {
				t.Fatalf("%s: %v, want a refusal by %s", tc.name, err, tc.constraint)
			}
		})
	}
	if _, err := db.ExecContext(ctx, `UPDATE session_routing SET label_level = 'M', labelled_at = now(), labelled_by = $2 WHERE session_id = $1`, rated, userID); err != nil {
		t.Fatalf("label a rated session: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, userID); err != nil {
		t.Fatalf("delete the labeller: %v", err)
	}
	label := func() (level string, byNull bool) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT label_level, labelled_by IS NULL FROM session_routing WHERE session_id = $1`, rated).Scan(&level, &byNull); err != nil {
			t.Fatalf("read the label: %v", err)
		}
		return level, byNull
	}
	if level, byNull := label(); level != "M" || !byNull {
		t.Fatalf("after the labeller's deletion: label %q, labelled_by null %v; want M kept, who forgotten", level, byNull)
	}

	previous, pdb := previousBinaryMigrate(t, connStr, int(previousVersion))
	if err := previous.Up(); err == nil || !strings.Contains(err.Error(), fmt.Sprint(sessionRoutingLabelMigration)) {
		t.Fatalf("the previous binary's boot on %d = %v, want a refusal naming %d", sessionRoutingLabelMigration, err, sessionRoutingLabelMigration)
	}
	_ = pdb.Close()
	if err := m.Force(int(previousVersion)); err != nil {
		t.Fatalf("force %d: %v", previousVersion, err)
	}
	if err := m.Migrate(sessionRoutingLabelMigration); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("up again: %v", err)
	}
	if level, _ := label(); level != "M" {
		t.Fatalf("after the up ran again: label %q, want M kept", level)
	}
	var constraints int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_constraint WHERE conname IN ('session_routing_label_shape', 'session_routing_label_rated')`).Scan(&constraints); err != nil || constraints != 2 {
		t.Fatalf("after the up ran again: %d label constraints (err %v), want 2, not doubled", constraints, err)
	}
	if got := indexes(); len(got) != 2 {
		t.Fatalf("after the up ran again: indexes %q, want the 2", got)
	}

	if err := m.Migrate(previousVersion); err != nil {
		t.Fatalf("down to %d: %v", previousVersion, err)
	}
	var columns int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'session_routing' AND column_name IN ('label_level', 'labelled_at', 'labelled_by')`).Scan(&columns); err != nil {
		t.Fatalf("count columns: %v", err)
	}
	if columns != 0 {
		t.Fatalf("after the down: %d label columns, want none", columns)
	}
	if got := indexes(); len(got) != 0 {
		t.Fatalf("after the down: indexes %q, want none", got)
	}
	down, err := fs.ReadFile(migrations.FS, fmt.Sprintf("%06d_session_routing_label.down.sql", sessionRoutingLabelMigration))
	if err != nil {
		t.Fatalf("read the down: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("the down, run again once everything is gone: %v", err)
	}
	if err := m.Migrate(sessionRoutingLabelMigration); err != nil {
		t.Fatalf("up after the down: %v", err)
	}
}
