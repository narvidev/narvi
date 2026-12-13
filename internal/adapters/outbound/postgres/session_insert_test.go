package postgres_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	// sessionStoreFile is the one non-test file allowed to name
	// sqlcgen.CreateSessionParams in a signature, and to call the sqlc
	// CreateSession query: SessionStore.Create, which resolves every
	// session's agent runtime through the store's offer.
	sessionStoreFile = "internal/adapters/outbound/postgres/session_store.go"
	// sessionCreateFile and sessionCreateFunc are the one place a
	// CreateSessionParams value is built and handed to SessionStore.Create:
	// httpapi.CreateSessionOnTx, which every creation path reaches.
	sessionCreateFile = "internal/adapters/inbound/httpapi/create.go"
	sessionCreateFunc = "CreateSessionOnTx"
	// httpapiImport is that function's package.
	httpapiImport = "github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
)

// plainSessionStores are the production files that build a SessionStore
// with postgres.NewSessionStore and no WithRuntimeOffer: stores that read
// and update sessions and never create one. Each is in a package httpapi
// depends on, so it cannot import httpapi and reach CreateSessionOnTx (the
// test checks it does not), and with no CreateSessionParams literal of its
// own (the test checks that too) it cannot call Create. Every other
// production store is the composition root's, built with the
// deployment's runtime offer.
var plainSessionStores = map[string]bool{
	"internal/app/sessionactor/registry.go":  true,
	"internal/app/turnguard/guard.go":        true,
	"internal/app/workflowengine/release.go": true,
}

// insertIntoSessions and copyIntoSessions match SQL that inserts or copies
// into the sessions table, quoted or schema-qualified or not.
var (
	insertIntoSessions = regexp.MustCompile(`(?i)\binsert\s+into\s+("?public"?\s*\.\s*)?"?sessions"?(\s|\(|$)`)
	copyIntoSessions   = regexp.MustCompile(`(?i)\bcopy\s+("?public"?\s*\.\s*)?"?sessions"?(\s|\(|$)`)
)

// writesSessions reports whether sql, its line comments stripped, inserts
// or copies into sessions.
func writesSessions(sql string) bool {
	sql = sqlComment.ReplaceAllString(sql, "")
	return insertIntoSessions.MatchString(sql) || copyIntoSessions.MatchString(sql)
}

// TestEverySessionInsertRecordsItsRuntime keeps technical plan §45.3's
// rule whole at the source: a session's agent runtime is resolved once,
// when its row is inserted, by SessionStore.Create on a store the
// composition root configured, so no creation path -- the API, an
// automation, a review, a sentinel fix, a child, or one added later -- can
// insert a session without it. In every non-test Go file of the module
// (generated sqlcgen code, testdata and node_modules aside):
//   - a sqlcgen.CreateSessionParams value appears only as the one
//     composite literal httpapi.CreateSessionOnTx hands straight to
//     Create, and the type is named otherwise only in session_store.go's
//     own signatures, where only SessionStore.Create calls the sqlc
//     CreateSession query;
//   - postgres.NewSessionStore without WithRuntimeOffer appears only in
//     plainSessionStores, none of whose packages imports httpapi;
//   - no string literal inserts or copies into sessions, and no
//     pgx.Identifier names the sessions table (pgx's CopyFrom).
//
// The sqlc queries and the migrations are scanned for any other statement
// that inserts or copies into sessions. SQL assembled at run time from
// pieces is not seen.
func TestEverySessionInsertRecordsItsRuntime(t *testing.T) {
	t.Parallel()

	root := moduleRootForTest(t)
	fset := token.NewFileSet()
	var scan sessionInsertScan
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "node_modules", "sqlcgen", ".git":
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
		scan.check(t, fset, filepath.ToSlash(rel), file)
		return nil
	})
	if err != nil {
		t.Fatalf("walk the module: %v", err)
	}
	// httpapi.CreateSessionOnTx is where every creation path inserts its
	// session. Anything but one literal there means the scan no longer
	// sees it.
	if scan.handed != 1 {
		t.Fatalf("found %d CreateSessionParams literals handed to Create in %s's %s, want 1: the scan is broken", scan.handed, sessionCreateFile, sessionCreateFunc)
	}
	var plain []string
	for file := range scan.plainStores {
		plain = append(plain, file)
	}
	sort.Strings(plain)
	if len(plain) != len(plainSessionStores) {
		t.Errorf("stores built without WithRuntimeOffer in %v, want exactly %d, in the files plainSessionStores names: a file that no longer builds one leaves the list", plain, len(plainSessionStores))
	}
	for file := range plainSessionStores {
		dir := filepath.Join(root, filepath.Dir(file))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				if path, _ := strconv.Unquote(imp.Path.Value); path == httpapiImport {
					t.Errorf("%s imports httpapi: a store built there without WithRuntimeOffer could reach %s and create a session with no runtime of the deployment's", filepath.ToSlash(filepath.Join(filepath.Dir(file), name)), sessionCreateFunc)
				}
			}
		}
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
			if !writesSessions(block) {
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
			t.Errorf("%s: query %q inserts or copies into sessions: only CreateSession may, run by SessionStore.Create, which records the session's agent runtime (technical plan §45.3)", path, name)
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
		if writesSessions(string(body)) {
			t.Errorf("%s: a migration inserts or copies into sessions: those sessions record no agent runtime (technical plan §45.3)", path)
		}
	}
}

// sessionInsertScan is what TestEverySessionInsertRecordsItsRuntime
// gathers across files: how many CreateSessionParams literals it found
// handed to Create where that is allowed, and which files build a store
// without WithRuntimeOffer.
type sessionInsertScan struct {
	handed      int
	plainStores map[string]bool
}

// check reports everything in file the rule
// TestEverySessionInsertRecordsItsRuntime states forbids, and gathers what
// the scan counts.
func (s *sessionInsertScan) check(t *testing.T, fset *token.FileSet, rel string, file *ast.File) {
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
	// configured are the NewSessionStore calls a WithRuntimeOffer call
	// takes as its receiver.
	configured := map[token.Pos]bool{}

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			switch {
			case rel == sessionStoreFile:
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
			case rel == sessionCreateFile && n.Name.Name == sessionCreateFunc && n.Recv == nil:
				ast.Inspect(n, func(m ast.Node) bool {
					call, ok := m.(*ast.CallExpr)
					if !ok {
						return true
					}
					if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Create" {
						return true
					}
					for _, arg := range call.Args {
						if lit, ok := arg.(*ast.CompositeLit); ok && namesCreateSessionParams(lit.Type) {
							approveIdents(lit.Type)
							s.handed++
						}
					}
					return true
				})
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithRuntimeOffer" {
				if inner, ok := sel.X.(*ast.CallExpr); ok {
					configured[inner.Pos()] = true
				}
			}
		}
		return true
	})

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if n.Name == "CreateSessionParams" && !approved[n.Pos()] {
				t.Errorf("%s: a CreateSessionParams value outside %s: every session must be inserted there, through SessionStore.Create on the store the composition root configured, which records its agent runtime (technical plan §45.3)", fset.Position(n.Pos()), sessionCreateFunc)
			}
		case *ast.CallExpr:
			if calls(n, "NewSessionStore") && !configured[n.Pos()] && rel != sessionStoreFile {
				if !plainSessionStores[rel] {
					t.Errorf("%s: a SessionStore built without WithRuntimeOffer: one that creates a session records OpenCode whatever the deployment's default runtime is, and refuses every runtime the deployment offers but OpenCode (technical plan §45.3) -- build it with WithRuntimeOffer, or hand it the composition root's store", fset.Position(n.Pos()))
				}
				if s.plainStores == nil {
					s.plainStores = map[string]bool{}
				}
				s.plainStores[rel] = true
			}
		case *ast.CompositeLit:
			if namesIdentifier(n.Type) {
				for _, elt := range n.Elts {
					if lit, ok := elt.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil && v == "sessions" {
							t.Errorf("%s: a pgx.Identifier naming the sessions table (CopyFrom): the sessions it writes record no agent runtime (technical plan §45.3) -- create them through SessionStore.Create", fset.Position(n.Pos()))
						}
					}
				}
			}
		case *ast.BasicLit:
			if n.Kind != token.STRING {
				return true
			}
			if sql, err := strconv.Unquote(n.Value); err == nil && writesSessions(sql) {
				t.Errorf("%s: raw SQL inserting or copying into sessions: the session records no agent runtime (technical plan §45.3) -- create it through SessionStore.Create", fset.Position(n.Pos()))
			}
		}
		return true
	})
}

// calls reports whether call calls a function or method named name, bare
// or package-qualified.
func calls(call *ast.CallExpr, name string) bool {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name == name
	case *ast.SelectorExpr:
		return fun.Sel.Name == name
	default:
		return false
	}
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

// namesIdentifier reports whether a composite literal's type is pgx's
// Identifier, bare or package-qualified.
func namesIdentifier(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "Identifier"
	case *ast.SelectorExpr:
		return e.Sel.Name == "Identifier"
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
