package postgres_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// updateSessions matches the head of a statement that updates the sessions
// table, quoted or schema-qualified or not, aliased or not; setClause is
// the assignments that follow its SET, up to the first FROM, WHERE or
// RETURNING (or the statement's end); agentRuntimeColumn is the column a
// session's runtime lives in.
var (
	updateSessions     = regexp.MustCompile(`(?is)\bupdate\s+(only\s+)?("?public"?\s*\.\s*)?"?sessions"?(\s|$)`)
	setClause          = regexp.MustCompile(`(?is)\bset\b(.*?)(\bfrom\b|\bwhere\b|\breturning\b|;|$)`)
	agentRuntimeColumn = regexp.MustCompile(`(?i)\bagent_runtime\b`)
)

// changesSessionsRuntime reports whether sql, its line comments stripped,
// updates sessions and assigns agent_runtime in that update's SET.
func changesSessionsRuntime(sql string) bool {
	sql = sqlComment.ReplaceAllString(sql, "")
	loc := updateSessions.FindStringIndex(sql)
	if loc == nil {
		return false
	}
	set := setClause.FindStringSubmatch(sql[loc[1]:])
	return set != nil && agentRuntimeColumn.MatchString(set[1])
}

// TestChangesSessionsRuntime pins the matcher TestNoQueryChangesASessionsRuntime
// scans with, so a query it should catch is never let through by a matcher
// that stopped matching.
func TestChangesSessionsRuntime(t *testing.T) {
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
		{"after a CTE", "WITH x AS (SELECT 1) UPDATE sessions SET agent_runtime = 'pi'", true},
		{"an update of another column", "UPDATE sessions SET status = $2 WHERE id = $1", false},
		{"the runtime only in the WHERE", "UPDATE sessions SET status = $2 WHERE agent_runtime = 'pi'", false},
		{"the runtime only returned", "UPDATE sessions SET status = $2 WHERE id = $1 RETURNING agent_runtime", false},
		{"another table's runtime", "UPDATE turns SET runtime_name = $2 WHERE id = $1", false},
		{"a table whose name starts with sessions", "UPDATE sessions_archive SET agent_runtime = 'pi'", false},
		{"a read", "SELECT agent_runtime FROM sessions WHERE id = $1", false},
		{"commented out", "-- UPDATE sessions SET agent_runtime = 'pi'\nSELECT 1", false},
	} {
		if got := changesSessionsRuntime(tc.sql); got != tc.want {
			t.Errorf("%s: changesSessionsRuntime(%q) = %v, want %v", tc.name, tc.sql, got, tc.want)
		}
	}
}

// TestNoQueryChangesASessionsRuntime keeps technical plan §45.3's "a
// session's runtime never changes" whole at the source: a session's
// agent_runtime is resolved once, by SessionStore.Create
// (TestEverySessionInsertRecordsItsRuntime), and no sqlc query updates it
// afterwards. The one exception the plan names, OpenCode's removal
// (§45.3), adds its own query and changes this test with it, in the open.
// It scans every query in queries/*.sql; it also requires that the scan
// sees the queries that do update sessions, so a broken split or matcher
// cannot pass it by seeing nothing.
func TestNoQueryChangesASessionsRuntime(t *testing.T) {
	t.Parallel()
	root := moduleRootForTest(t)
	queries, err := filepath.Glob(filepath.Join(root, "internal", "adapters", "outbound", "postgres", "queries", "*.sql"))
	if err != nil || len(queries) == 0 {
		t.Fatalf("list the sqlc queries: %v (%d files)", err, len(queries))
	}
	updates := 0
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
			if updateSessions.MatchString(sqlComment.ReplaceAllString(block, "")) {
				updates++
			}
			if changesSessionsRuntime(block) {
				t.Errorf("%s: query %q changes sessions.agent_runtime: a session's runtime is resolved once, when it is created, and never changed (technical plan §45.3)", filepath.Base(path), name)
			}
		}
	}
	if updates == 0 {
		t.Fatal("found no query updating sessions: the scan is broken")
	}
}
