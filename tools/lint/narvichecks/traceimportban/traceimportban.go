// Package traceimportban implements the structural half of technical plan
// §52.9's rule that a step's manifest and its stored request never leave
// the system: nothing a manifest holds (paths, git ids, HMACs of content),
// nor a stored request's bytes, may reach a turn's exported facts, the
// OTel projection or the cursor feed (§46.5). It holds an ALLOW-LIST per
// banned package. The trace's domain package,
// internal/domain/decisiontrace, may be imported by the composition root,
// the store that writes and reads the tables, the session actor that
// records a manifest, the HTTP adapter that serves a turn's steps to a
// session's reader, pi's adapter in the sandbox agent, which builds each
// step's manifest and sends it to the control plane as the step_manifest
// event (technical plan §52.2), the one path a manifest takes into the
// system, the request store (§52.4), and the influence measure's package,
// which ties a manifest's units to the bytes of a stored request (§52.5). The request store,
// internal/app/requeststore, may be imported by the composition root, the
// HTTP adapter that turns it on and off and serves a step's request, and
// the session actor that writes what a turn sends. The influence measure's
// package, internal/domain/influence (technical plan §52.5), holds what a
// measure found on one step's decision; nothing imports it yet. Any other
// importer -- a
// projection, a feed, an exporter, the MCP bridge -- is reported, so a new
// path out of the system is a reviewed change to these lists, never a
// quiet import.
//
// The lists are of Go import paths, matched exactly (capabilityimportban's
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

const doc = `report an import of the decision trace's domain package, of the
request store or of the influence measure outside the packages allowed to hold
a step's manifest, its stored request or what a measure found on it

Technical plan §52.9: a step's manifest names paths and carries HMACs of
content, a stored request holds a step's provider request, and a measure says
what weighed on a step's decision; all are read by a session's reader through
their own routes and are never projected, exported or fed out (§46.5). Importing
github.com/narvidev/narvi/internal/domain/decisiontrace is allowed only
in controlplane, internal/adapters/outbound/postgres,
internal/app/sessionactor, internal/adapters/inbound/httpapi,
internal/adapters/outbound/pi (which builds the manifest it sends),
internal/app/requeststore, internal/domain/influence and the package itself;
importing
github.com/narvidev/narvi/internal/app/requeststore only in controlplane,
internal/adapters/inbound/httpapi, internal/app/sessionactor and the
package itself; importing
github.com/narvidev/narvi/internal/domain/influence only in the package
itself; all in _test.go files. A new consumer is added to an allow-list by a
reviewed change, never by an import.`

// Analyzer reports any import of a banned package from a package outside
// its allow-list.
var Analyzer = &analysis.Analyzer{
	Name: "traceimportban",
	Doc:  doc,
	Run:  run,
}

const (
	tracePath     = "github.com/narvidev/narvi/internal/domain/decisiontrace"
	storePath     = "github.com/narvidev/narvi/internal/app/requeststore"
	influencePath = "github.com/narvidev/narvi/internal/domain/influence"
)

// allowedImporters are, for each banned package, the only packages that
// may import it.
var allowedImporters = map[string]map[string]bool{
	tracePath: {
		"github.com/narvidev/narvi/controlplane":                        true,
		"github.com/narvidev/narvi/internal/adapters/outbound/postgres": true,
		"github.com/narvidev/narvi/internal/app/sessionactor":           true,
		"github.com/narvidev/narvi/internal/adapters/inbound/httpapi":   true,
		"github.com/narvidev/narvi/internal/adapters/outbound/pi":       true,
		storePath:     true,
		influencePath: true,
		tracePath:     true,
	},
	storePath: {
		"github.com/narvidev/narvi/controlplane":                      true,
		"github.com/narvidev/narvi/internal/adapters/inbound/httpapi": true,
		"github.com/narvidev/narvi/internal/app/sessionactor":         true,
		storePath: true,
	},
	influencePath: {influencePath: true},
}

func run(pass *analysis.Pass) (any, error) {
	// The synthetic test binary package links the tested package by its
	// plain path; that is the toolchain testing the package, not a consumer.
	if pass.Pkg.Name() == "main" && strings.HasSuffix(pass.Pkg.Path(), ".test") {
		return nil, nil
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(filepath.Base(pass.Fset.Position(file.Pos()).Filename), "_test.go") {
			continue
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			allowed, banned := allowedImporters[path]
			if !banned || allowed[pass.Pkg.Path()] {
				continue
			}
			pass.Reportf(imp.Pos(), "importing %q is allowed only in the packages that record, serve or measure a step's manifest or its stored request (technical plan §52.9): none of it is ever projected, exported or fed out (§46.5); add a reviewed entry to traceimportban's allow-list instead", path)
		}
	}
	return nil, nil
}
