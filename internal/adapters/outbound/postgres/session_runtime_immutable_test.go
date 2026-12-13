package postgres_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Each of these matches, anywhere in a statement (a CTE's included), one
// way to write rows of the sessions table that already exist, the table
// quoted or schema-qualified or not, aliased or not: an UPDATE of it, a
// MERGE into it, and an INSERT into it that an ON CONFLICT ... DO UPDATE
// turns into an upsert. agentRuntimeColumn is the column a session's
// runtime lives in.
var (
	updateSessions     = regexp.MustCompile(`(?is)\bupdate\s+(only\s+)?("?public"?\s*\.\s*)?"?sessions"?(\s|$)`)
	mergeSessions      = regexp.MustCompile(`(?is)\bmerge\s+into\s+(only\s+)?("?public"?\s*\.\s*)?"?sessions"?(\s|$)`)
	insertSessions     = regexp.MustCompile(`(?is)\binsert\s+into\s+("?public"?\s*\.\s*)?"?sessions"?(\s|\(|$)`)
	onConflictDoUpdate = regexp.MustCompile(`(?is)\bon\s+conflict\b.*\bdo\s+update\b`)
	agentRuntimeColumn = regexp.MustCompile(`(?i)\bagent_runtime\b`)
)

// writesExistingSessions reports whether sql, its line comments stripped,
// can change a row of sessions that already exists: it updates sessions,
// merges into it, or upserts into it.
func writesExistingSessions(sql string) bool {
	sql = sqlComment.ReplaceAllString(sql, "")
	return updateSessions.MatchString(sql) || mergeSessions.MatchString(sql) ||
		(insertSessions.MatchString(sql) && onConflictDoUpdate.MatchString(sql))
}

// mayChangeSessionsRuntime reports whether sql may change an existing
// session's runtime: it writes rows of sessions that already exist
// (writesExistingSessions) and names agent_runtime anywhere outside a
// comment -- in a SET, after a subquery, in a MERGE's action, in an
// upsert's insert or its DO UPDATE. It is broader than "assigns
// agent_runtime" on purpose: no SQL parser here tells a read from an
// assignment in every form a query can take, so a query that writes
// sessions and only reads or returns the column is refused too, and a
// query that needs to do so changes this test in the open. A plain INSERT
// (CreateSession's) creates a session and changes none, so it passes.
func mayChangeSessionsRuntime(sql string) bool {
	stripped := sqlComment.ReplaceAllString(sql, "")
	return writesExistingSessions(stripped) && agentRuntimeColumn.MatchString(stripped)
}

// TestMayChangeSessionsRuntime pins the rule TestNoQueryChangesASessionsRuntime
// scans with, so a query it should catch is never let through by a rule
// that stopped matching.
func TestMayChangeSessionsRuntime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sql  string
		want bool
	}{
		{"an update setting the runtime", "UPDATE sessions SET agent_runtime = $2 WHERE id = $1", true},
		{"among other columns, across lines", "UPDATE sessions\nSET status = $2,\n    agent_runtime = sqlc.arg(runtime)\nWHERE id = $1\nRETURNING *", true},
		{"quoted and schema-qualified, aliased", `update "public"."sessions" s set "agent_runtime" = 'pi' from turns t where t.session_id = s.id`, true},
		{"a row assignment", "UPDATE sessions SET (status, agent_runtime) = ($2, $3) WHERE id = $1", true},
		{"after ONLY", "UPDATE ONLY sessions SET agent_runtime = 'pi'", true},
		{"inside a CTE", "WITH moved AS (UPDATE sessions SET agent_runtime = 'pi' RETURNING id) SELECT count(*) FROM moved", true},
		{"after a SET with a subquery", "UPDATE sessions SET title = (SELECT t.prompt FROM turns t WHERE t.session_id = sessions.id LIMIT 1), agent_runtime = $3 WHERE id = $1", true},
		{"an upsert setting the runtime", "INSERT INTO sessions (id, title, agent_runtime) VALUES ($1, $2, $3) ON CONFLICT (create_idempotency_key) DO UPDATE SET agent_runtime = EXCLUDED.agent_runtime", true},
		{"an upsert naming the runtime in its insert alone", "INSERT INTO sessions (title, agent_runtime) VALUES ($1, sqlc.arg('agent_runtime'))\nON CONFLICT (created_by, create_idempotency_key) DO UPDATE SET title = EXCLUDED.title\nRETURNING *", true},
		{"a merge", "MERGE INTO sessions s USING (VALUES ($1::uuid, $2::text)) v(id, rt) ON s.id = v.id WHEN MATCHED THEN UPDATE SET agent_runtime = v.rt", true},
		{"the runtime only in an update's WHERE", "UPDATE sessions SET status = $2 WHERE agent_runtime = 'pi'", true},
		{"the runtime only returned by an update", "UPDATE sessions SET status = $2 WHERE id = $1 RETURNING agent_runtime", true},
		{"a plain insert, as CreateSession", "INSERT INTO sessions (title, agent_runtime)\nVALUES ($1, sqlc.arg('agent_runtime'))\nRETURNING *", false},
		{"an insert doing nothing on conflict", "INSERT INTO sessions (title, agent_runtime) VALUES ($1, $2) ON CONFLICT DO NOTHING", false},
		{"an update of another column", "UPDATE sessions SET status = $2 WHERE id = $1", false},
		{"another table's update reading the session's runtime", "UPDATE turns t SET runtime_name = s.agent_runtime FROM sessions s WHERE s.id = t.session_id", false},
		{"another table's runtime column", "UPDATE automations SET agent_runtime = $2 WHERE id = $1", false},
		{"a table whose name starts with sessions", "UPDATE sessions_archive SET agent_runtime = 'pi'", false},
		{"a read", "SELECT agent_runtime FROM sessions WHERE id = $1", false},
		{"commented out", "-- UPDATE sessions SET agent_runtime = 'pi'\nSELECT 1", false},
		{"the runtime only in a comment", "-- agent_runtime is never set here\nUPDATE sessions SET status = $2 WHERE id = $1", false},
	} {
		if got := mayChangeSessionsRuntime(tc.sql); got != tc.want {
			t.Errorf("%s: mayChangeSessionsRuntime(%q) = %v, want %v", tc.name, tc.sql, got, tc.want)
		}
	}
}

// TestNoQueryChangesASessionsRuntime keeps technical plan §45.3's "a
// session's runtime never changes" whole at the source: a session's
// agent_runtime is resolved once, by SessionStore.Create
// (TestEverySessionInsertRecordsItsRuntime), and no sqlc query that can
// change an existing session -- an UPDATE, a MERGE or an upsert -- names
// it (mayChangeSessionsRuntime). The one exception the plan names,
// OpenCode's removal (§45.3), adds its own query and changes this test
// with it, in the open. It scans every query in queries/*.sql; it also
// requires that the scan sees the queries that do write existing
// sessions, so a broken split or rule cannot pass it by seeing nothing.
func TestNoQueryChangesASessionsRuntime(t *testing.T) {
	t.Parallel()
	root := moduleRootForTest(t)
	queries, err := filepath.Glob(filepath.Join(root, "internal", "adapters", "outbound", "postgres", "queries", "*.sql"))
	if err != nil || len(queries) == 0 {
		t.Fatalf("list the sqlc queries: %v (%d files)", err, len(queries))
	}
	writes := 0
	for _, path := range queries {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, block := range strings.Split(string(body), "-- name:") {
			if i == 0 {
				continue
			}
			name := strings.Fields(block)[0]
			if writesExistingSessions(block) {
				writes++
			}
			if mayChangeSessionsRuntime(block) {
				t.Errorf("%s: query %q writes existing sessions and names agent_runtime: a session's runtime is resolved once, when it is created, and never changed (technical plan §45.3)", filepath.Base(path), name)
			}
		}
	}
	if writes == 0 {
		t.Fatal("found no query writing existing sessions: the scan is broken")
	}
}
