package postgres_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// sessionStoreFile is the one non-test file allowed to name
// sqlcgen.CreateSessionParams in a signature, and to call the sqlc
// CreateSession query: SessionStore.Create, which records the store's
// agent runtime on every session it inserts.
const sessionStoreFile = "internal/adapters/outbound/postgres/session_store.go"

// insertIntoSessions matches SQL that inserts into the sessions table,
// quoted or schema-qualified or not.
var insertIntoSessions = regexp.MustCompile(`(?i)\binsert\s+into\s+("?public"?\s*\.\s*)?"?sessions"?(\s|\(|$)`)

// insertsIntoSessions reports whether sql, its line comments stripped,
// inserts into sessions.
func insertsIntoSessions(sql string) bool {
	return insertIntoSessions.MatchString(sqlComment.ReplaceAllString(sql, ""))
}

// TestEverySessionInsertRecordsItsRuntime keeps technical plan §45.3's
// rule whole at the source: a session's agent runtime is resolved once,
// when its row is inserted, by SessionStore.Create, so no creation path --
// the API, an automation, a review, a sentinel fix, a child, or one added
// later -- can insert a session without it. In every non-test Go file of
// the module (generated sqlcgen code aside), a sqlcgen.CreateSessionParams
// value may appear only as a composite literal handed straight to a Create
// call, the only method that takes one, and the type may be named
// otherwise only in session_store.go's own signatures; there, only
// SessionStore.Create calls the sqlc CreateSession query. A Go string
// literal that inserts into sessions fails too, and the sqlc queries and
// the migrations are scanned for any other statement that does. SQL
// assembled at run time from pieces is not seen.
func TestEverySessionInsertRecordsItsRuntime(t *testing.T) {
	t.Parallel()

	root := moduleRootForTest(t)
	fset := token.NewFileSet()
	handed := 0
	for _, top := range []string{"internal", "controlplane", "cmd", "extension"} {
		dir := filepath.Join(root, top)
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "node_modules" || d.Name() == "sqlcgen" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			handed += checkSessionInserts(t, fset, filepath.ToSlash(rel), file)
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", top, err)
		}
	}
	// httpapi.CreateSessionOnTx is where every creation path inserts its
	// session. None found means the scan no longer sees it.
	if handed < 1 {
		t.Fatalf("found %d CreateSessionParams literals handed to Create, want at least 1: the scan is broken", handed)
	}

	queries, err := filepath.Glob(filepath.Join(root, "internal", "adapters", "outbound", "postgres", "queries", "*.sql"))
	if err != nil || len(queries) == 0 {
		t.Fatalf("list the sqlc queries: %v (%d files)", err, len(queries))
	}
	createSession := 0
	for _, path := range queries {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, block := range strings.Split(string(body), "-- name:") {
			if !insertsIntoSessions(block) {
				continue
			}
			name := ""
			if i > 0 {
				name = strings.Fields(block)[0]
			}
			if name == "CreateSession" {
				createSession++
				continue
			}
			t.Errorf("%s: query %q inserts into sessions: only CreateSession may, run by SessionStore.Create, which records the session's agent runtime (technical plan §45.3)", path, name)
		}
	}
	if createSession != 1 {
		t.Fatalf("found %d CreateSession queries inserting into sessions, want 1: the scan is broken", createSession)
	}
	migrations, err := filepath.Glob(filepath.Join(root, "migrations", "*.sql"))
	if err != nil || len(migrations) == 0 {
		t.Fatalf("list the migrations: %v (%d files)", err, len(migrations))
	}
	for _, path := range migrations {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if insertsIntoSessions(string(body)) {
			t.Errorf("%s: a migration inserts into sessions: those sessions record no agent runtime (technical plan §45.3)", path)
		}
	}
}

// checkSessionInserts reports every mention of CreateSessionParams, and
// every call of the sqlc CreateSession query, that file does not own under
// the rule TestEverySessionInsertRecordsItsRuntime states, and returns how
// many literals it found handed to Create.
func checkSessionInserts(t *testing.T, fset *token.FileSet, rel string, file *ast.File) int {
	t.Helper()
	approved := map[token.Pos]bool{}
	approveIdents := func(n ast.Node) {
		ast.Inspect(n, func(m ast.Node) bool {
			if id, ok := m.(*ast.Ident); ok && id.Name == "CreateSessionParams" {
				approved[id.Pos()] = true
			}
			return true
		})
	}

	handed := 0
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if rel != sessionStoreFile {
				return true
			}
			approveIdents(n.Type)
			isCreate := n.Name.Name == "Create" && n.Recv != nil && len(n.Recv.List) == 1 && receiverNamed(n.Recv.List[0].Type, "SessionStore")
			ast.Inspect(n, func(m ast.Node) bool {
				if call, ok := m.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "CreateSession" && !isCreate {
						t.Errorf("%s: %s calls the sqlc CreateSession query: only SessionStore.Create may, which records the session's agent runtime (technical plan §45.3)", fset.Position(call.Pos()), n.Name.Name)
					}
				}
				return true
			})
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Create" {
				return true
			}
			for _, arg := range n.Args {
				if lit, ok := arg.(*ast.CompositeLit); ok && namesCreateSessionParams(lit.Type) {
					approveIdents(lit.Type)
					handed++
				}
			}
		}
		return true
	})

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if n.Name == "CreateSessionParams" && !approved[n.Pos()] {
				t.Errorf("%s: a CreateSessionParams value outside SessionStore.Create: every session must be inserted by SessionStore.Create, which records its agent runtime (technical plan §45.3) -- hand the literal straight to it", fset.Position(n.Pos()))
			}
		case *ast.BasicLit:
			if n.Kind != token.STRING {
				return true
			}
			if sql, err := strconv.Unquote(n.Value); err == nil && insertsIntoSessions(sql) {
				t.Errorf("%s: raw SQL inserting into sessions: the session records no agent runtime (technical plan §45.3) -- create it through SessionStore.Create", fset.Position(n.Pos()))
			}
		}
		return true
	})
	return handed
}

// namesCreateSessionParams reports whether a composite literal's type is
// CreateSessionParams, bare or package-qualified.
func namesCreateSessionParams(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "CreateSessionParams"
	case *ast.SelectorExpr:
		return e.Sel.Name == "CreateSessionParams"
	default:
		return false
	}
}

// receiverNamed reports whether a method receiver's type is name or a
// pointer to it.
func receiverNamed(expr ast.Expr, name string) bool {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}
