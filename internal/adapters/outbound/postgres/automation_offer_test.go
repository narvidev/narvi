package postgres_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// automationStoreSites are the non-test files known to build an
// AutomationStore: the control plane's one store, and the seed command's.
// The scan must find each, wrapped, or it no longer sees them.
var automationStoreSites = []string{
	"controlplane/serve.go",
	"internal/app/seed/deps.go",
}

// TestEveryAutomationStoreHoldsTheDeploymentsOffer: every AutomationStore
// a non-test file builds is built WithRuntimeOffer -- the expression
// postgres.NewAutomationStore(pool) is always the receiver of
// .WithRuntimeOffer(offer). AutomationStore.Create records the runtime an
// automation names, else its offer's default (technical plan §45.3,
// decision 13), so a store left on NewAutomationStore's built-in offer
// would record OpenCode for an automation naming none on a deployment
// whose default is pi, and refuse pi where the deployment offers it. Test
// files may build one bare: a test chooses its own offer.
func TestEveryAutomationStoreHoldsTheDeploymentsOffer(t *testing.T) {
	t.Parallel()

	root := moduleRootForTest(t)
	fset := token.NewFileSet()
	wrapped := map[string]bool{}
	var bare []string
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
		rel = filepath.ToSlash(rel)
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		// Every NewAutomationStore call that is the receiver of a called
		// .WithRuntimeOffer, then every NewAutomationStore call.
		withOffer := map[*ast.CallExpr]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithRuntimeOffer" {
				if inner, ok := sel.X.(*ast.CallExpr); ok && callsNewAutomationStore(inner) {
					withOffer[inner] = true
				}
			}
			return true
		})
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !callsNewAutomationStore(call) {
				return true
			}
			if withOffer[call] {
				wrapped[rel] = true
			} else {
				bare = append(bare, fset.Position(call.Pos()).String())
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk the module: %v", err)
	}
	sort.Strings(bare)
	for _, at := range bare {
		t.Errorf("%s: an AutomationStore built without WithRuntimeOffer: it would record the built-in default runtime, not the deployment's (technical plan §45.3)", at)
	}
	for _, site := range automationStoreSites {
		if !wrapped[site] {
			t.Errorf("%s builds no AutomationStore WithRuntimeOffer: the scan is broken, or the site moved and automationStoreSites must follow it", site)
		}
	}
}

// callsNewAutomationStore reports whether call is NewAutomationStore(...),
// qualified (postgres.NewAutomationStore) or not (inside package postgres).
func callsNewAutomationStore(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name == "NewAutomationStore"
	case *ast.Ident:
		return fun.Name == "NewAutomationStore"
	}
	return false
}
