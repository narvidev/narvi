// Package traceimportban implements the structural half of technical plan
// §52.9's rule that a step's manifest never leaves the system: nothing a
// manifest holds (paths, git ids, HMACs of content) may reach a turn's
// exported facts, the OTel projection or the cursor feed (§46.5). It is an
// ALLOW-LIST of the packages that may import the trace's domain package,
// internal/domain/decisiontrace: the composition root, the store that
// writes and reads the table, the session actor that records a manifest,
// the HTTP adapter that serves a turn's steps to a session's reader, and
// pi's adapter in the sandbox agent, which builds each step's manifest and
// sends it to the control plane as the step_manifest event (technical
// plan §52.2), the one path a manifest takes into the system. Any other
// importer -- a projection, a feed, an exporter, the MCP bridge --
// is reported, so a new path out of the system is a reviewed change to
// this list, never a quiet import.
//
// The list is of Go import paths, matched exactly (capabilityimportban's
// reasoning: a package path is a property of the code, a filename a
// property of the machine). _test.go files are exempt: a test that builds
// a manifest is not a production path out.
package traceimportban

import (
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const doc = `report an import of the decision trace's domain package outside the
packages allowed to hold a step's manifest

Technical plan §52.9: a step's manifest names paths and carries HMACs of
content; it is read by a session's reader through its own route and is
never projected, exported or fed out (§46.5). Importing
github.com/narvidev/narvi/internal/domain/decisiontrace is allowed only
in controlplane, internal/adapters/outbound/postgres,
internal/app/sessionactor, internal/adapters/inbound/httpapi,
internal/adapters/outbound/pi (which builds the manifest it sends) and the
package itself, and in _test.go files. A new consumer is added to the
allow-list by a reviewed change, never by an import.`

// Analyzer reports any import of the trace's domain package from a
// package outside the allow-list.
var Analyzer = &analysis.Analyzer{
	Name: "traceimportban",
	Doc:  doc,
	Run:  run,
}

const bannedImportPath = "github.com/narvidev/narvi/internal/domain/decisiontrace"

// allowedPackages are the only packages that may import bannedImportPath.
var allowedPackages = map[string]bool{
	"github.com/narvidev/narvi/controlplane":                        true,
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres": true,
	"github.com/narvidev/narvi/internal/app/sessionactor":           true,
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi":   true,
	"github.com/narvidev/narvi/internal/adapters/outbound/pi":       true,
	bannedImportPath: true,
}

func run(pass *analysis.Pass) (any, error) {
	// The synthetic test binary package links the tested package by its
	// plain path; that is the toolchain testing the package, not a consumer.
	if pass.Pkg.Name() == "main" && strings.HasSuffix(pass.Pkg.Path(), ".test") {
		return nil, nil
	}
	if allowedPackages[pass.Pkg.Path()] {
		return nil, nil
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(filepath.Base(pass.Fset.Position(file.Pos()).Filename), "_test.go") {
			continue
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil || path != bannedImportPath {
				continue
			}
			pass.Reportf(imp.Pos(), "importing %q is allowed only in the packages that record and serve a step's manifest (technical plan §52.9): a manifest is never projected, exported or fed out (§46.5); add a reviewed entry to traceimportban's allow-list instead", path)
		}
	}
	return nil, nil
}
