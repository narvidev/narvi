package reviewverdict

import (
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// headerReaders are the only production files of the module allowed to
// read a verdict's stored header (§26.1 item 1, migrations/000203): the
// files that store it, convert it and serve it for display. Every entry
// must read it -- an entry that no longer does fails the test, so the list
// stays the list of real readers.
var headerReaders = map[string]string{
	// The domain record declares its Header field.
	"internal/domain/reviewverdict/record.go": "declares Record.Header",
	// The generated store scans the two columns into the row.
	"internal/adapters/outbound/postgres/sqlcgen/reviewverdicts.sql.go": "scans why_line and shippable_blockers",
	// The row-to-Record conversion.
	"internal/app/reviewverdict/convert.go": "reads the columns into Record.Header",
	// The two wire shapes that display it.
	"internal/adapters/inbound/httpapi/reviewreadout.go": "serves it on ReviewReadoutVerdict",
	"internal/adapters/inbound/httpapi/sessionresult.go": "serves it on SessionOutcomeVerdict",
}

// TestReadoutHeader_NoGateReadsIt pins that a verdict's stored header --
// its why-line and its blockers -- is display data, read only where it is
// stored and served. It type-checks every production package of the
// module and fails on any file outside headerReaders that selects
// reviewverdict.Record.Header or a field of reviewverdict.ReadoutHeader,
// names the ReadoutHeader type, selects the review_verdicts row's WhyLine
// or ShippableBlockers, or hands a Record or a ReadoutHeader whole to
// encoding/json or reflect.DeepEqual, which would read the header without
// naming it. So auto-approval eligibility, the auto-merge worker, the
// decision inbox, review triage and every later reader read what they
// read before the columns existed; the integration tests also show the
// first three answering the same with both columns empty
// (internal/app/decisioninbox and internal/app/automerge).
func TestReadoutHeader_NoGateReadsIt(t *testing.T) {
	root := moduleRootForTest(t)
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  root,
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		t.Fatalf("load the module: %v", err)
	}
	var loadErrs []string
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			loadErrs = append(loadErrs, e.Error())
		}
	})
	if len(loadErrs) > 0 {
		t.Fatalf("the module does not type-check: %s", strings.Join(loadErrs, "; "))
	}

	hits := map[string]int{}
	scanned := 0
	for _, p := range pkgs {
		for _, file := range p.Syntax {
			abs := p.Fset.Position(file.Pos()).Filename
			rel, err := filepath.Rel(root, abs)
			if err != nil {
				t.Fatal(err)
			}
			rel = filepath.ToSlash(rel)
			scanned++
			report := func(n ast.Node, what string) {
				if _, ok := headerReaders[rel]; ok {
					hits[rel]++
					return
				}
				t.Errorf("%s %s: the readout header is display data, read only where it is stored and served (headerReaders)", p.Fset.Position(n.Pos()), what)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if sel, ok := p.TypesInfo.Selections[n]; ok {
						if what := forbiddenField(sel.Recv(), sel.Obj().Name()); what != "" {
							report(n, "reads "+what)
						}
					}
				case *ast.Ident:
					if tn, ok := p.TypesInfo.Uses[n].(*types.TypeName); ok && isNamed(tn.Type(), "internal/domain/reviewverdict", "ReadoutHeader") {
						report(n, "names reviewverdict.ReadoutHeader")
					}
				case *ast.CallExpr:
					if callee := wholeValueReader(p.TypesInfo, n); callee != "" {
						for _, arg := range n.Args {
							if carriesHeader(p.TypesInfo.TypeOf(arg)) {
								report(n, "hands a whole verdict record to "+callee)
							}
						}
					}
				}
				return true
			})
		}
	}
	if scanned < 1000 {
		t.Fatalf("scanned %d files: the module load no longer reaches the production code", scanned)
	}
	var stale []string
	for file, why := range headerReaders {
		if hits[file] == 0 {
			stale = append(stale, file+" ("+why+")")
		}
	}
	sort.Strings(stale)
	for _, s := range stale {
		t.Errorf("headerReaders lists %s, which no longer reads the header: drop it", s)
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

// wholeValueReader names the call when it reads every field of its
// arguments without naming one -- encoding/json's Marshal and
// MarshalIndent, reflect.DeepEqual -- or returns "".
func wholeValueReader(info *types.Info, call *ast.CallExpr) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	fn, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	switch name := fn.Pkg().Path() + "." + fn.Name(); name {
	case "encoding/json.Marshal", "encoding/json.MarshalIndent", "reflect.DeepEqual":
		return name
	}
	return ""
}

// carriesHeader reports whether t is a Record or a ReadoutHeader, or a
// pointer, slice, array or map of one.
func carriesHeader(t types.Type) bool {
	for t != nil {
		if isNamed(t, "internal/domain/reviewverdict", "Record") || isNamed(t, "internal/domain/reviewverdict", "ReadoutHeader") {
			return true
		}
		switch u := t.(type) {
		case *types.Pointer:
			t = u.Elem()
		case *types.Slice:
			t = u.Elem()
		case *types.Array:
			t = u.Elem()
		case *types.Map:
			t = u.Elem()
		default:
			return false
		}
	}
	return false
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
