package postgres_test

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// This file keeps technical plan §40.3's amendment whole at the source: a
// session's last observable progress (sessions.progress_observed_at and its
// kind, migrations/000199) is written by exactly three writers, each a fact
// the server verifies itself -- a confirmed pull request created, its merge
// as the code host reports it, a person's act the session guard admitted.
// Nothing an agent reports about itself may move it, so a fourth writer, a
// query that writes the columns outside the two marks, or a writer that
// passes another kind fails here.

// setProgressObserved matches an assignment of either progress column in an
// UPDATE's SET list.
var setProgressObserved = regexp.MustCompile(`(?is)\bset\b.*\bprogress_observed_(at|kind)\s*=`)

// progressMarkQueries are the two sqlc queries allowed to write the mark.
var progressMarkQueries = map[string]bool{
	"MarkSessionProgress":             true,
	"MarkSessionsProgressForMergedPR": true,
}

// progressMarkSite is one place the mark may be written from: a file and
// the function in it, and for a writer the kind it must pass ("" for the
// stores, which pass their caller's on, and for the merge, whose kind is
// fixed in its SQL).
type progressMarkSite struct {
	file, fn, kind string
}

// progressMarkSites are the allowed callers of the two queries, by name: the
// two stores that wrap them, and the three writers.
var progressMarkSites = map[progressMarkSite]bool{
	{"internal/adapters/outbound/postgres/session_store.go", "MarkSessionProgress", ""}:                     true,
	{"internal/adapters/outbound/postgres/githubprsession_store.go", "MarkSessionsProgressForMergedPR", ""}: true,
	{"internal/app/turnguard/guard.go", "admit", "ProgressPersonResumed"}:                                   true,
	{"internal/app/sessionactor/pushpr.go", "recordPRArtifact", "ProgressPRCreated"}:                        true,
	{"internal/adapters/inbound/github/mergeoutcome.go", "captureMergeOutcome", ""}:                         true,
}

// TestProgressMarkWritersAreTheAllowedThree: the only queries that write a
// session's progress columns are MarkSessionProgress and
// MarkSessionsProgressForMergedPR, each moving the mark forward only
// (GREATEST); no production Go names the columns in a string, so no
// hand-written SQL writes them; and the two queries are reached only from
// their stores and from the three writers -- the session guard's admission
// of a person's act (person_resumed), the session actor's record of a
// confirmed new pull request (pr_created), and the GitHub ingress's merge
// capture (pr_merged) -- each passing its own kind.
func TestProgressMarkWritersAreTheAllowedThree(t *testing.T) {
	t.Parallel()

	root := moduleRootForTest(t)
	queries, err := filepath.Glob(filepath.Join(root, "internal", "adapters", "outbound", "postgres", "queries", "*.sql"))
	if err != nil || len(queries) == 0 {
		t.Fatalf("list the sqlc queries: %v (%d files)", err, len(queries))
	}
	writers := map[string]bool{}
	for _, path := range queries {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, block := range strings.Split(string(body), "-- name:") {
			if i == 0 {
				continue
			}
			sql := sqlComment.ReplaceAllString(block, "")
			if !setProgressObserved.MatchString(sql) {
				continue
			}
			name := strings.Fields(block)[0]
			if !progressMarkQueries[name] {
				t.Errorf("%s: query %q writes a session's progress mark: only MarkSessionProgress and MarkSessionsProgressForMergedPR may, so nothing but observable progress moves it (technical plan §40.3)", path, name)
				continue
			}
			writers[name] = true
			if !strings.Contains(sql, "GREATEST(") {
				t.Errorf("%s: %s sets the mark without GREATEST: a late or replayed signal would move the window back", path, name)
			}
		}
	}
	if len(writers) != len(progressMarkQueries) {
		t.Fatalf("found the writer queries %v, want both of %v: the scan is broken", writers, progressMarkQueries)
	}

	found := map[progressMarkSite]int{}
	productionGoFiles(t, func(rel string, fset *token.FileSet, file *ast.File) {
		for _, decl := range file.Decls {
			var fnName string
			if fn, ok := decl.(*ast.FuncDecl); ok {
				fnName = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if n.Kind == token.STRING && strings.Contains(n.Value, "progress_observed") {
						t.Errorf("%s: a string names a session's progress columns: only the sqlc queries MarkSessionProgress and MarkSessionsProgressForMergedPR write them (technical plan §40.3)", fset.Position(n.Pos()))
					}
				case *ast.CallExpr:
					name := calleeName(n)
					if !progressMarkQueries[name] {
						return true
					}
					kind := ""
					for _, arg := range n.Args {
						if sel, ok := arg.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Progress") {
							kind = sel.Sel.Name
						}
					}
					site := progressMarkSite{rel, fnName, kind}
					if !progressMarkSites[site] {
						t.Errorf("%s: %s called from %s with kind %q: a session's progress is marked only by its stores and the three writers, each with its own kind -- a confirmed pull request created, its merge, a person's act (technical plan §40.3)", fset.Position(n.Pos()), name, fnName, kind)
						return true
					}
					found[site]++
				case *ast.SelectorExpr:
					// A method value (store.MarkSessionProgress passed as a
					// func) would escape the call check above.
					if progressMarkQueries[n.Sel.Name] {
						if _, isCall := parentCallOf(decl, n); !isCall {
							t.Errorf("%s: %s taken as a value: call it, from an allowed writer", fset.Position(n.Pos()), n.Sel.Name)
						}
					}
				}
				return true
			})
		}
	})
	for site := range progressMarkSites {
		if found[site] != 1 {
			t.Errorf("%s's %s calls the mark %d times, want once: the scan is broken, or a writer was removed", site.file, site.fn, found[site])
		}
	}
}

// parentCallOf reports whether sel is the function of a call expression
// inside root.
func parentCallOf(root ast.Node, sel *ast.SelectorExpr) (*ast.CallExpr, bool) {
	var call *ast.CallExpr
	ast.Inspect(root, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && c.Fun == sel {
			call = c
			return false
		}
		return call == nil
	})
	return call, call != nil
}
