package postgres_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// fromVerdicts is a read of review_verdicts, and verdictReadEnd where
	// the rows it reads are ordered, cut or handed to an outer query: a
	// predicate past that point filters a pick already made.
	fromVerdicts   = regexp.MustCompile(`(?i)\b(?:from|join)\s+review_verdicts\b`)
	verdictReadEnd = regexp.MustCompile(`(?i)\border\s+by\b|\blimit\b|;`)
	keepsWhole     = regexp.MustCompile(`(?i)\band\s+\(((?:\w+\.)?)kind is null or ((?:\w+\.)?)kind = 'whole'\)`)
	sqlSpaces      = regexp.MustCompile(`\s+`)
)

// verdictReadersExempt are the queries that read review_verdicts and keep
// verdicts of every kind, each with why.
var verdictReadersExempt = map[string]string{
	"ExistsReviewVerdictForAttempt": "asks whether one attempt posted, by its id",
	"ListFindingStatementHistory":   "asks at which heads a finding was stated, which any verdict that reported it says",
}

// keepsWholeVerdicts reports whether every read of review_verdicts in sql,
// its comments stripped, keeps whole verdicts alone, before its rows are
// ordered or cut. reads is how many there are.
func keepsWholeVerdicts(sql string) (keeps bool, reads int) {
	sql = sqlSpaces.ReplaceAllString(sqlComment.ReplaceAllString(sql, ""), " ")
	found := fromVerdicts.FindAllStringIndex(sql, -1)
	for _, loc := range found {
		read := sql[loc[1]:]
		if end := verdictReadEnd.FindStringIndex(read); end != nil {
			read = read[:end[0]]
		}
		if !keepsWhole.MatchString(read) {
			return false, len(found)
		}
	}
	return true, len(found)
}

// TestVerdictReadersKeepWholeVerdicts keeps technical plan §21.1b's rule at
// the source: a narrowed or a delta verdict never stands for its pull
// request, so every sqlc query that reads review_verdicts for a pull request
// or a repository keeps whole verdicts alone. SQL assembled at run time is
// not seen.
func TestVerdictReadersKeepWholeVerdicts(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("queries", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("list the sqlc queries: %v (%d files)", err, len(files))
	}
	exempt, readers := map[string]bool{}, 0
	for _, path := range files {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, block := range strings.Split(string(body), "-- name:") {
			if i == 0 {
				continue
			}
			name := strings.Fields(block)[0]
			// The first line is the rest of the name's own comment.
			_, sql, _ := strings.Cut(block, "\n")
			keeps, reads := keepsWholeVerdicts(sql)
			if reads == 0 {
				continue
			}
			if why, ok := verdictReadersExempt[name]; ok {
				exempt[name] = true
				if keeps {
					t.Errorf("query %q is exempt (%s) but keeps whole verdicts alone: drop it from verdictReadersExempt", name, why)
				}
				continue
			}
			readers++
			if !keeps {
				t.Errorf("%s: query %q reads review_verdicts and may take a narrowed or a delta verdict for the pull request's (technical plan §21.1b): add AND (kind IS NULL OR kind = 'whole') beside its FROM", path, name)
			}
		}
	}
	if len(exempt) != len(verdictReadersExempt) {
		t.Errorf("exempt queries found: %v, want every one of %v", exempt, verdictReadersExempt)
	}
	if readers < 10 {
		t.Errorf("%d readers of verdicts found, want the 10 there are at least: the scan is broken", readers)
	}
}

// TestKeepsWholeVerdicts pins the shapes the guard accepts, and those it
// refuses.
func TestKeepsWholeVerdicts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql string
		keeps     bool
	}{
		{"beside its FROM", `SELECT * FROM review_verdicts WHERE pr_number = $1 AND (kind IS NULL OR kind = 'whole') ORDER BY created_at LIMIT 1;`, true},
		{"on an alias, over lines", "SELECT rv.* FROM review_verdicts rv\nLEFT JOIN turns t ON t.id = rv.attempt_id\nWHERE rv.pr_number = $1\n    AND (rv.kind IS NULL\n        OR rv.kind = 'whole')\nLIMIT 1;", true},
		{"absent", `SELECT * FROM review_verdicts WHERE pr_number = $1;`, false},
		{"in a comment", "SELECT * FROM review_verdicts WHERE pr_number = $1 -- AND (kind IS NULL OR kind = 'whole')\n;", false},
		{"after the pick", `SELECT * FROM (SELECT DISTINCT ON (pr_number) * FROM review_verdicts WHERE repo_full_name = $1 ORDER BY pr_number, created_at DESC) latest WHERE shippable = 'auto' AND (kind IS NULL OR kind = 'whole');`, false},
		{"one read of two", `SELECT EXISTS(SELECT 1 FROM review_verdicts WHERE pr_number = $1 AND (kind IS NULL OR kind = 'whole') LIMIT 1), EXISTS(SELECT 1 FROM review_verdicts WHERE pr_number = $2);`, false},
		{"dropping the verdicts before the column", `SELECT * FROM review_verdicts WHERE pr_number = $1 AND kind = 'whole';`, false},
	} {
		if keeps, reads := keepsWholeVerdicts(tc.sql); keeps != tc.keeps || reads == 0 {
			t.Errorf("%s: keeps %v of %d reads, want %v", tc.name, keeps, reads, tc.keeps)
		}
	}
}
