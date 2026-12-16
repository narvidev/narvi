package reviewverdict

import (
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// gatePackages are the packages that decide whether a pull request may be
// approved or merged, or what the decision inbox asks of a person:
// auto-approval eligibility (domain/autoapproval and its caller,
// app/decisioninbox), the auto-merge worker (app/automerge), the freshness
// both read (app/reviewfreshness) and the decision inbox (domain and app
// decisioninbox, and httpapi's decisioninbox*.go, the route that serves it;
// the rest of httpapi serves the readout, which reads the header by
// design).
var gatePackages = []struct {
	pattern    string
	filePrefix string // empty: every production file of the package
}{
	{"./internal/domain/autoapproval", ""},
	{"./internal/domain/decisioninbox", ""},
	{"./internal/app/decisioninbox", ""},
	{"./internal/app/automerge", ""},
	{"./internal/app/reviewfreshness", ""},
	{"./internal/adapters/inbound/httpapi", "decisioninbox"},
}

// TestReadoutHeader_NoGateReadsIt pins that a verdict's stored header --
// its why-line and its blockers (§26.1 item 1, migrations/000203) -- is
// display data: no production file of a gate package names
// reviewverdict.Record.Header, the reviewverdict.ReadoutHeader type or any
// of its fields, or the review_verdicts row's WhyLine and ShippableBlockers
// columns. Eligibility, auto-merge and the inbox therefore read what they
// read before the columns existed, which the integration tests also show
// by answering the same with both columns empty
// (internal/app/decisioninbox and internal/app/automerge).
func TestReadoutHeader_NoGateReadsIt(t *testing.T) {
	root := moduleRootForTest(t)
	patterns := make([]string, len(gatePackages))
	for i, g := range gatePackages {
		patterns[i] = g.pattern
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  root,
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		t.Fatalf("load the gate packages: %v", err)
	}
	if len(pkgs) != len(gatePackages) {
		t.Fatalf("loaded %d packages, want %d", len(pkgs), len(gatePackages))
	}
	scanned := 0
	for _, p := range pkgs {
		for _, e := range p.Errors {
			t.Fatalf("%s does not type-check: %v", p.PkgPath, e)
		}
		prefix := ""
		for _, g := range gatePackages {
			if strings.HasSuffix(p.PkgPath, strings.TrimPrefix(g.pattern, ".")) {
				prefix = g.filePrefix
			}
		}
		for _, file := range p.Syntax {
			name := filepath.Base(p.Fset.Position(file.Pos()).Filename)
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			scanned++
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if sel, ok := p.TypesInfo.Selections[n]; ok {
						if what := forbiddenField(sel.Recv(), sel.Obj().Name()); what != "" {
							t.Errorf("%s reads %s: the readout header is display data, never a gate's input", p.Fset.Position(n.Pos()), what)
						}
					}
				case *ast.Ident:
					if tn, ok := p.TypesInfo.Uses[n].(*types.TypeName); ok && isNamed(tn.Type(), "internal/domain/reviewverdict", "ReadoutHeader") {
						t.Errorf("%s names reviewverdict.ReadoutHeader: the readout header is display data, never a gate's input", p.Fset.Position(n.Pos()))
					}
				}
				return true
			})
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no file: the gate package list no longer names anything")
	}
}

// forbiddenField names the header field a selection on recv reads, or ""
// when it reads none.
func forbiddenField(recv types.Type, field string) string {
	switch {
	case isNamed(recv, "internal/domain/reviewverdict", "Record") && field == "Header":
		return "reviewverdict.Record.Header"
	case isNamed(recv, "internal/domain/reviewverdict", "ReadoutHeader"):
		return "reviewverdict.ReadoutHeader." + field
	case isNamed(recv, "internal/adapters/outbound/postgres/sqlcgen", "ReviewVerdict") && (field == "WhyLine" || field == "ShippableBlockers"):
		return "the review_verdicts row's " + field
	}
	return ""
}

// isNamed reports whether t, or what it points to, is the named type name
// declared in the module package whose path ends in pkgSuffix.
func isNamed(t types.Type, pkgSuffix, name string) bool {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == name && strings.HasSuffix(named.Obj().Pkg().Path(), pkgSuffix)
}

// moduleRootForTest walks up from the test's directory to go.mod.
func moduleRootForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}
