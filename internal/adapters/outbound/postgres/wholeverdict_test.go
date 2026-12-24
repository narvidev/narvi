package postgres_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	// namesVerdicts is any mention of review_verdicts, readsVerdicts a read
	// of it with the word after it, its alias or the next clause, and
	// writesVerdicts a write to it.
	namesVerdicts  = regexp.MustCompile(`(?i)\breview_verdicts\b`)
	readsVerdicts  = regexp.MustCompile(`(?i)\b(?:from|join) (review_verdicts)\b(?: (?:as )?(\w+))?`)
	writesVerdicts = regexp.MustCompile(`(?i)\b(?:insert into|update) review_verdicts\b`)
	// verdictReadEnd is where the rows a read takes are ordered, cut or
	// handed to an outer query, or the next read starts: a predicate past
	// that point filters a pick already made, or another read's rows.
	verdictReadEnd = regexp.MustCompile(`(?i)\border by\b|\blimit\b|;|\b(?:from|join) review_verdicts\b`)
	keepsWhole     = regexp.MustCompile(`(?i)\band \((?:(\w+)\.)?kind is null or (?:(\w+)\.)?kind = 'whole'\)`)
	// picksInSelect is a pick no ORDER BY or LIMIT outside its parentheses
	// shows: a window function or an aggregate.
	picksInSelect = regexp.MustCompile(`(?i)\bover ?\(|\b(?:max|min|count|sum|avg|array_agg|string_agg|jsonb?_agg|bool_and|bool_or|every) ?\(`)
	sqlSpaces     = regexp.MustCompile(`\s+`)
)

// verdictReadersExempt are the queries that read review_verdicts and keep
// verdicts of every kind, each with why.
var verdictReadersExempt = map[string]string{
	"ExistsReviewVerdictForAttempt":       "asks whether one attempt posted, by its id",
	"ListFindingStatementHistory":         "asks at which heads a finding was stated, which any verdict that reported it says",
	"ExistsReviewVerdictRankingAtOrAbove": "asks whether a newer request already judged the pull request, which a question's verdict did",
}

// keepsWholeVerdicts reports whether every read of review_verdicts in sql,
// its comments stripped, keeps whole verdicts alone, before its rows are
// ordered, cut, ranked or aggregated. reads is how many there are, with
// every other mention of the table that is no write: a read in a shape this
// guard does not know is refused.
func keepsWholeVerdicts(sql string) (keeps bool, reads int) {
	sql = sqlSpaces.ReplaceAllString(sqlComment.ReplaceAllString(sql, ""), " ")
	found := readsVerdicts.FindAllStringSubmatchIndex(sql, -1)
	reads = len(namesVerdicts.FindAllString(sql, -1)) - len(writesVerdicts.FindAllString(sql, -1))
	if len(found) != reads {
		return false, reads
	}
	for _, loc := range found {
		word := ""
		if loc[4] >= 0 {
			word = sql[loc[4]:loc[5]]
		}
		read := sql[loc[3]:]
		if end := verdictReadEnd.FindStringIndex(read); end != nil {
			read = read[:end[0]]
		}
		kept := keepsWhole.FindStringSubmatch(read)
		if kept == nil || kept[1] != kept[2] || kept[1] != "" && kept[1] != word {
			return false, reads
		}
	}
	return reads == 0 || !picksInSelect.MatchString(sql), reads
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
	if readers < 9 {
		t.Errorf("%d readers of verdicts found, want the 9 there are at least: the scan is broken", readers)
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
		{"in the second read alone", `SELECT * FROM review_verdicts a WHERE a.pr_number = $1 UNION ALL SELECT * FROM review_verdicts b WHERE b.pr_number = $2 AND (b.kind IS NULL OR b.kind = 'whole');`, false},
		{"on another table's kind", `SELECT rv.* FROM review_verdicts rv JOIN outbox o ON o.session_id = rv.session_id WHERE rv.pr_number = $1 AND (o.kind IS NULL OR o.kind = 'whole');`, false},
		{"on two tables' kinds", `SELECT rv.* FROM review_verdicts rv JOIN outbox o ON o.session_id = rv.session_id WHERE rv.pr_number = $1 AND (rv.kind IS NULL OR o.kind = 'whole');`, false},
		{"after a rank", `SELECT * FROM (SELECT *, row_number() OVER (PARTITION BY pr_number) AS n FROM review_verdicts WHERE repo_full_name = $1 AND (kind IS NULL OR kind = 'whole')) r WHERE n = 1;`, false},
		{"beside an aggregate", `SELECT max(created_at) FROM review_verdicts WHERE pr_number = $1 AND (kind IS NULL OR kind = 'whole');`, false},
		{"a read in a comma join", `SELECT rv.* FROM turns t, review_verdicts rv WHERE rv.attempt_id = t.id AND (rv.kind IS NULL OR rv.kind = 'whole');`, false},
		{"a read of the schema's table", `SELECT * FROM public.review_verdicts WHERE pr_number = $1 AND (kind IS NULL OR kind = 'whole');`, false},
		{"a read of the quoted table", `SELECT * FROM "review_verdicts" WHERE pr_number = $1 AND (kind IS NULL OR kind = 'whole');`, false},
	} {
		if keeps, reads := keepsWholeVerdicts(tc.sql); keeps != tc.keeps || reads == 0 {
			t.Errorf("%s: keeps %v of %d reads, want %v", tc.name, keeps, reads, tc.keeps)
		}
	}
}
