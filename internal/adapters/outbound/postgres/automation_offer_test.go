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

// automationStoreFile is the one non-test file allowed to call the sqlc
// CreateAutomation query: AutomationStore.Create, which resolves every
// automation's agent runtime through the store's offer.
const automationStoreFile = "internal/adapters/outbound/postgres/automation_store.go"

// automationStoreSites are the non-test files known to build an
// AutomationStore: the control plane's one store, and the seed command's.
// The scan must find each, wrapped, or it no longer sees them.
var automationStoreSites = []string{
	"controlplane/serve.go",
	"internal/app/seed/deps.go",
}

var (
	insertIntoAutomations = regexp.MustCompile(`(?i)\binsert\s+into\s+("?public"?\s*\.\s*)?"?automations"?(\s|\(|$)`)
	copyIntoAutomations   = regexp.MustCompile(`(?i)\bcopy\s+("?public"?\s*\.\s*)?"?automations"?(\s|\(|$)`)
)

// writesAutomations reports whether sql inserts or copies into the
// automations table, comments aside.
func writesAutomations(sql string) bool {
	sql = sqlComment.ReplaceAllString(sql, "")
	return insertIntoAutomations.MatchString(sql) || copyIntoAutomations.MatchString(sql)
}

// automationInsertScan is what TestEveryAutomationInsertRecordsTheDeploymentsRuntime
// gathers across files: the files that build an AutomationStore
// WithRuntimeOffer, and how many sqlc CreateAutomation calls it found
// where they are allowed.
type automationInsertScan struct {
	wrapped     map[string]bool
	createCalls int
}

// check returns every place in file, at rel from the module root, that
// could create an automation without the deployment's runtime offer:
//   - an AutomationStore built without WithRuntimeOffer (NewAutomationStore
//     not the receiver of a called .WithRuntimeOffer), which would record
//     the built-in default runtime;
//   - a call of the sqlc CreateAutomation query (the method of that name
//     taking a context and its params) anywhere but AutomationStore.Create,
//     which resolves the runtime through the store's offer;
//   - raw SQL inserting or copying into automations;
//   - a pgx.Identifier naming the automations table (CopyFrom).
func (s *automationInsertScan) check(fset *token.FileSet, rel string, file *ast.File) []string {
	var found []string
	withOffer := map[*ast.CallExpr]bool{}
	allowedCreate := map[*ast.CallExpr]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if rel == automationStoreFile && n.Name.Name == "Create" && n.Recv != nil && len(n.Recv.List) == 1 && receiverNamed(n.Recv.List[0].Type, "AutomationStore") {
				ast.Inspect(n, func(m ast.Node) bool {
					if call, ok := m.(*ast.CallExpr); ok && callsCreateAutomationQuery(call) {
						allowedCreate[call] = true
					}
					return true
				})
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithRuntimeOffer" {
				if inner, ok := sel.X.(*ast.CallExpr); ok && calls(inner, "NewAutomationStore") {
					withOffer[inner] = true
				}
			}
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if calls(n, "NewAutomationStore") {
				if withOffer[n] {
					if s.wrapped == nil {
						s.wrapped = map[string]bool{}
					}
					s.wrapped[rel] = true
				} else {
					found = append(found, fset.Position(n.Pos()).String()+": an AutomationStore built without WithRuntimeOffer: it would record the built-in default runtime, not the deployment's (technical plan §45.3)")
				}
			}
			if callsCreateAutomationQuery(n) {
				if allowedCreate[n] {
					s.createCalls++
				} else {
					found = append(found, fset.Position(n.Pos()).String()+": a call of the sqlc CreateAutomation query outside AutomationStore.Create: the automation would record no runtime of the deployment's (technical plan §45.3) -- create it through an AutomationStore built WithRuntimeOffer")
				}
			}
		case *ast.CompositeLit:
			if namesIdentifier(n.Type) {
				for _, elt := range n.Elts {
					if lit, ok := elt.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil && v == "automations" {
							found = append(found, fset.Position(n.Pos()).String()+": a pgx.Identifier naming the automations table (CopyFrom): the automations it writes record no runtime of the deployment's (technical plan §45.3)")
						}
					}
				}
			}
		case *ast.BasicLit:
			if n.Kind != token.STRING {
				return true
			}
			if sql, err := strconv.Unquote(n.Value); err == nil && writesAutomations(sql) {
				found = append(found, fset.Position(n.Pos()).String()+": raw SQL inserting or copying into automations: the automation records no runtime of the deployment's (technical plan §45.3) -- create it through an AutomationStore built WithRuntimeOffer")
			}
		}
		return true
	})
	return found
}

// callsCreateAutomationQuery reports whether call is the sqlc
// CreateAutomation query: a method of that name called with a context and
// its params. httpapi.CreateAutomation, the handler constructor, is not
// it: it takes the automation and session stores, two arguments too, so
// it is told apart by its package qualifier.
func callsCreateAutomationQuery(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "CreateAutomation" || len(call.Args) != 2 {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return !ok || pkg.Name != "httpapi"
}

// TestEveryAutomationInsertRecordsTheDeploymentsRuntime: no non-test file
// can create an automation without the deployment's runtime offer
// (technical plan §45.3, decision 13). AutomationStore.Create records the
// runtime an automation names, else its offer's default, so every
// AutomationStore a non-test file builds is built WithRuntimeOffer, the
// sqlc CreateAutomation query is called only by AutomationStore.Create,
// no raw SQL or CopyFrom writes automations, and no sqlc query but
// CreateAutomation, and no migration, inserts into it. A store left on
// NewAutomationStore's built-in offer, or an insert around the store,
// would record OpenCode for an automation naming none on a deployment
// whose default is pi. Test files may do either: a test chooses its own
// offer.
func TestEveryAutomationInsertRecordsTheDeploymentsRuntime(t *testing.T) {
	t.Parallel()

	root := moduleRootForTest(t)
	fset := token.NewFileSet()
	var scan automationInsertScan
	var found []string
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
		found = append(found, scan.check(fset, filepath.ToSlash(rel), file)...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk the module: %v", err)
	}
	sort.Strings(found)
	for _, f := range found {
		t.Error(f)
	}
	for _, site := range automationStoreSites {
		if !scan.wrapped[site] {
			t.Errorf("%s builds no AutomationStore WithRuntimeOffer: the scan is broken, or the site moved and automationStoreSites must follow it", site)
		}
	}
	if scan.createCalls != 1 {
		t.Errorf("found %d sqlc CreateAutomation calls in AutomationStore.Create, want 1: the scan is broken", scan.createCalls)
	}

	queries, err := filepath.Glob(filepath.Join(root, "internal", "adapters", "outbound", "postgres", "queries", "*.sql"))
	if err != nil || len(queries) == 0 {
		t.Fatalf("list the sqlc queries: %v (%d files)", err, len(queries))
	}
	createAutomation := 0
	for _, path := range queries {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, block := range strings.Split(string(body), "-- name:") {
			if !writesAutomations(block) {
				continue
			}
			name := ""
			if i > 0 {
				name = strings.Fields(block)[0]
			}
			if name == "CreateAutomation" {
				createAutomation++
				continue
			}
			t.Errorf("%s: query %q inserts or copies into automations: only CreateAutomation may, run by AutomationStore.Create, which records the automation's runtime (technical plan §45.3)", path, name)
		}
	}
	if createAutomation != 1 {
		t.Errorf("found %d CreateAutomation queries inserting into automations, want 1: the scan is broken", createAutomation)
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
		if writesAutomations(string(body)) {
			t.Errorf("%s: a migration inserts or copies into automations: those automations record no runtime of the deployment's (technical plan §45.3)", path)
		}
	}
}

// TestAutomationInsertScan: the scan refuses each way around the store and
// lets the store's own insert, a store built WithRuntimeOffer, the
// handler constructor of the same name and reads of automations through.
func TestAutomationInsertScan(t *testing.T) {
	t.Parallel()
	const elsewhere = "internal/app/somewhere/thing.go"
	for _, tc := range []struct {
		name    string
		rel     string
		src     string
		refused []string
	}{
		{name: "the store's own insert", rel: automationStoreFile, src: `package postgres
func (s *AutomationStore) Create(ctx context.Context, arg sqlcgen.CreateAutomationParams) (sqlcgen.Automation, error) {
	return s.q.CreateAutomation(ctx, arg)
}`},
		{name: "a store built with the offer", rel: elsewhere, src: `package somewhere
func build(pool *pgxpool.Pool, offer agentruntime.Offer) *postgres.AutomationStore {
	return postgres.NewAutomationStore(pool).WithRuntimeOffer(offer)
}`},
		{name: "the handler constructor of the same name", rel: elsewhere, src: `package somewhere
func mount(r chi.Router, automations *postgres.AutomationStore) { r.Post("/", httpapi.CreateAutomation(automations)) }`},
		{name: "reads and other tables", rel: elsewhere, src: "package somewhere\n" +
			"const a = `SELECT * FROM automations WHERE id = $1`\n" +
			"const b = `INSERT INTO automation_runs (invocation_id) VALUES ($1)`\n" +
			"const c = `INSERT INTO automation_invocations (automation_id) VALUES ($1)`\n" +
			"const d = `-- INSERT INTO automations is how a test seeds one\nSELECT 1`\n"},
		{name: "a bare store", rel: elsewhere, src: `package somewhere
func build(pool *pgxpool.Pool) *postgres.AutomationStore { return postgres.NewAutomationStore(pool) }`,
			refused: []string{"built without WithRuntimeOffer"}},
		{name: "the sqlc query called directly", rel: elsewhere, src: `package somewhere
func insert(ctx context.Context, pool *pgxpool.Pool, arg sqlcgen.CreateAutomationParams) {
	_, _ = sqlcgen.New(pool).CreateAutomation(ctx, arg)
}`,
			refused: []string{"sqlc CreateAutomation query outside AutomationStore.Create"}},
		{name: "the sqlc query called by another store method", rel: automationStoreFile, src: `package postgres
func (s *AutomationStore) Import(ctx context.Context, arg sqlcgen.CreateAutomationParams) (sqlcgen.Automation, error) {
	return s.q.CreateAutomation(ctx, arg)
}`,
			refused: []string{"sqlc CreateAutomation query outside AutomationStore.Create"}},
		{name: "raw SQL", rel: elsewhere, src: "package somewhere\n" +
			"const a = `INSERT INTO automations (name, repos) VALUES ($1, $2)`\n" +
			"const b = \"insert into public.\\\"automations\\\"(name) values ($1)\"\n" +
			"const c = `COPY automations FROM STDIN`\n",
			refused: []string{"raw SQL inserting or copying into automations", "raw SQL inserting or copying into automations", "raw SQL inserting or copying into automations"}},
		{name: "CopyFrom", rel: elsewhere, src: `package somewhere
func copyIn(ctx context.Context, conn *pgx.Conn) { _, _ = conn.CopyFrom(ctx, pgx.Identifier{"automations"}, nil, nil) }`,
			refused: []string{"pgx.Identifier naming the automations table"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "case.go", tc.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			var scan automationInsertScan
			found := scan.check(fset, tc.rel, file)
			if len(found) != len(tc.refused) {
				t.Fatalf("refused %d (%q), want %d (%q)", len(found), found, len(tc.refused), tc.refused)
			}
			for i, want := range tc.refused {
				if !strings.Contains(found[i], want) {
					t.Errorf("refusal %d %q does not say %q", i, found[i], want)
				}
			}
		})
	}
}
