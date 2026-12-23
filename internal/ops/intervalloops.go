package ops

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

// This file is technical plan §51.5's check on the control plane's loops:
// a function that opens a ticker counts its ticks on worker_ticks_total, or
// is exempt with a reason, so a loop added later cannot stop in silence.

// IntervalLoop is one function that opens a ticker.
type IntervalLoop struct {
	// Key is "path/to/file.go:Func", Func with its receiver's type when it
	// has one ("Builder.Run"). It is what an exemption names.
	Key string
	// Workers are the platform.WorkerX constants, by name, the function
	// starts a tick counter for (platform.StartWorkerTicks).
	Workers []string
	// Counts is how many times the function counts a tick, on a counter
	// StartWorkerTicks returned.
	Counts int
}

// ScanIntervalLoops finds every function under roots, _test.go files left
// out, that calls time.NewTicker or time.Tick. A function literal is part
// of the function it is written in.
func ScanIntervalLoops(roots ...string) ([]IntervalLoop, error) {
	var out []IntervalLoop
	fset := token.NewFileSet()
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return fmt.Errorf("ops: parse %s: %w", path, err)
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				if loop, ok := intervalLoopIn(fn); ok {
					loop.Key = filepath.ToSlash(path) + ":" + funcName(fn)
					out = append(out, loop)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// intervalLoopIn reads fn's tickers and tick counting; false when it opens
// no ticker.
func intervalLoopIn(fn *ast.FuncDecl) (IntervalLoop, bool) {
	var loop IntervalLoop
	ticks := false
	counters := map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			// ticks := platform.StartWorkerTicks(ctx, platform.WorkerX)
			if len(n.Lhs) == 1 && len(n.Rhs) == 1 {
				if call, ok := n.Rhs[0].(*ast.CallExpr); ok && isSelector(call.Fun, "platform", "StartWorkerTicks") && len(call.Args) == 2 {
					if name, ok := n.Lhs[0].(*ast.Ident); ok {
						counters[name.Name] = true
					}
					if worker, ok := call.Args[1].(*ast.SelectorExpr); ok {
						loop.Workers = append(loop.Workers, worker.Sel.Name)
					}
				}
			}
		case *ast.CallExpr:
			if isSelector(n.Fun, "time", "NewTicker") || isSelector(n.Fun, "time", "Tick") {
				ticks = true
			}
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Count" {
				if x, ok := sel.X.(*ast.Ident); ok && counters[x.Name] {
					loop.Counts++
				}
			}
		}
		return true
	})
	return loop, ticks
}

// isSelector reports whether e is pkg.name.
func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg
}

// funcName is fn's name, with its receiver's type when it has one.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if name, ok := recv.(*ast.Ident); ok {
		return name.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// CheckIntervalLoops fails a loop that is neither counted nor exempt, one
// that starts a counter and never counts, a worker no loop counts or that
// two do, a name that is no worker, and an exemption that no longer names an
// uncounted loop or gives no real reason. workers are the declared
// constants' names; exempt maps a loop's Key to why it counts no tick.
func CheckIntervalLoops(loops []IntervalLoop, workers []string, exempt map[string]string) []string {
	var errs []string
	countedBy := map[string][]string{}
	uncounted := map[string]bool{}
	for _, l := range loops {
		if len(l.Workers) == 0 {
			uncounted[l.Key] = true
			if _, ok := exempt[l.Key]; !ok {
				errs = append(errs, fmt.Sprintf("%s opens a ticker and counts no tick: count it (platform.StartWorkerTicks), or exempt it with the reason it is no loop of the control plane's", l.Key))
			}
			continue
		}
		if l.Counts == 0 {
			errs = append(errs, fmt.Sprintf("%s starts a tick counter and never counts a tick", l.Key))
		}
		for _, w := range l.Workers {
			countedBy[w] = append(countedBy[w], l.Key)
		}
	}
	declared := map[string]bool{}
	for _, w := range workers {
		declared[w] = true
		switch by := countedBy[w]; len(by) {
		case 1:
		case 0:
			errs = append(errs, fmt.Sprintf("platform.%s is counted by no loop", w))
		default:
			errs = append(errs, fmt.Sprintf("platform.%s is counted by %s: one that stops would hide behind the others", w, strings.Join(by, " and ")))
		}
	}
	for w, by := range countedBy {
		if !declared[w] {
			errs = append(errs, fmt.Sprintf("%s counts platform.%s, which is no declared worker", strings.Join(by, " and "), w))
		}
	}
	for key, reason := range exempt {
		if !uncounted[key] {
			errs = append(errs, fmt.Sprintf("the exemption of %s is stale: no such loop, or it counts its ticks", key))
		}
		if len(reason) < minExemptionReasonLen {
			errs = append(errs, fmt.Sprintf("the exemption of %s needs a reason a reader can judge", key))
		}
	}
	sort.Strings(errs)
	return errs
}
