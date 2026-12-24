package traceimportban_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/narvidev/narvi/tools/lint/narvichecks/traceimportban"
)

// TestAnalyzer proves the analyzer fires on an import of the trace's
// domain package, of the request store or of the influence measure from a
// stand-in for the OTel projection and the cursor feed
// (internal/app/turnfacts) and from the MCP bridge, on an import of the
// request store from the store and pi's adapter, and stays silent in every allowed package (pi's adapter, which
// builds the manifest it sends, and the request store among them) and in
// a _test.go file (package "d").
func TestAnalyzer(t *testing.T) {
	testdata := analysistest.TestData()
	analysistest.Run(t, testdata, traceimportban.Analyzer,
		"github.com/narvidev/narvi/internal/app/turnfacts",
		"github.com/narvidev/narvi/internal/adapters/inbound/mcp",
		"github.com/narvidev/narvi/internal/app/sessionactor",
		"github.com/narvidev/narvi/internal/adapters/outbound/postgres",
		"github.com/narvidev/narvi/internal/adapters/inbound/httpapi",
		"github.com/narvidev/narvi/internal/adapters/outbound/pi",
		"github.com/narvidev/narvi/internal/app/requeststore",
		"github.com/narvidev/narvi/internal/domain/influence",
		"github.com/narvidev/narvi/controlplane",
		"github.com/narvidev/narvi/d",
	)
}
