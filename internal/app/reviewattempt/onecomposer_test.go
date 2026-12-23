package reviewattempt_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/narvidev/narvi/"

// steps are what composing a review attempt is made of, by package and
// function, and the production files allowed to call each: this package's
// composer, and the few others named with what they call it for.
var steps = map[string]map[string][]string{
	module + "internal/app/reviewtriage": {"ComputeDecision": {composer}},
	module + "internal/app/reviewcontext": {
		"Fetch":                      {composer, "internal/app/releasereview/compositiondispatch.go"}, // a release's composition review
		"FetchAlreadyAnswered":       {composer},
		"FetchFalsePositivePatterns": {composer},
		"FetchPriorArchDecisions":    {composer},
		"PrependReviewBlocks":        {composer},
		"ComposeReviewTurnPrompt":    {composer, "internal/evalbench/liveprompt.go"}, // the bench sends and hashes it
	},
	module + "internal/domain/review":       {"RenderTurnPrompt": {"internal/app/reviewcontext/prompt.go", "internal/evalbench/replay.go"}}, // the composition itself; the bench's facts
	module + "internal/domain/reviewtriage": {"ModelAndEffort": {composer, "internal/app/runtimereferences/report.go"}},                     // the models a deployment names
}

const composer = "internal/app/reviewattempt/reviewattempt.go"

// TestNoLaneComposesItsOwn keeps the review lanes, a new one included, on
// this package's composer, so the same pull request and words give the same
// attempt whichever lane asked. A package is known by its import path,
// whatever name the file gives it.
func TestNoLaneComposesItsOwn(t *testing.T) {
	callers := map[string][]string{}
	root := filepath.Join("..", "..", "..")
	for _, top := range []string{"internal", "controlplane", "cmd", "extension"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			for _, call := range stepsIn(t, path, src) {
				if !slices.Contains(callers[call], file) {
					callers[call] = append(callers[call], file)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for pkg, functions := range steps {
		for function, want := range functions {
			call := pkg + "." + function
			slices.Sort(callers[call])
			slices.Sort(want)
			if !slices.Equal(callers[call], want) {
				t.Errorf("%s is used by %v, want %v alone", call, callers[call], want)
			}
		}
	}
}

// TestStepsIn pins that a step is seen through an import's alias, a dot
// import and a function value, and that a name of another package is not one.
func TestStepsIn(t *testing.T) {
	src := `package lane

import (
	"context"

	rc "` + module + `internal/app/reviewcontext"
	. "` + module + `internal/domain/review"
	"example.com/reviewtriage"
)

var fetch = rc.Fetch

func compose() {
	RenderTurnPrompt("", PreFetchedContext{})
	reviewtriage.ComputeDecision(context.Background())
}
`
	want := []string{module + "internal/app/reviewcontext.Fetch", module + "internal/domain/review.RenderTurnPrompt"}
	if got := stepsIn(t, "lane.go", []byte(src)); !slices.Equal(got, want) {
		t.Errorf("stepsIn = %v, want %v", got, want)
	}
}

// stepsIn is each step src uses, in source order, by its package's path.
func stepsIn(t *testing.T, path string, src []byte) []string {
	t.Helper()
	var named bool
	for _, functions := range steps {
		for function := range functions {
			named = named || bytes.Contains(src, []byte(function))
		}
	}
	if !named {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	names, dots := map[string]string{}, []string{}
	for _, spec := range file.Imports {
		imported, _ := strconv.Unquote(spec.Path.Value)
		switch {
		case steps[imported] == nil:
		case spec.Name == nil:
			names[filepath.Base(imported)] = imported
		case spec.Name.Name == ".":
			dots = append(dots, imported)
		default:
			names[spec.Name.Name] = imported
		}
	}
	var out []string
	use := func(pkg, function string) {
		if _, step := steps[pkg][function]; step {
			out = append(out, pkg+"."+function)
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok && names[x.Name] != "" {
				use(names[x.Name], n.Sel.Name)
			}
		case *ast.Ident:
			for _, pkg := range dots {
				use(pkg, n.Name)
			}
		}
		return true
	})
	return out
}
