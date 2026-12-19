package traceimportban_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/narvidev/narvi/tools/lint/narvichecks/traceimportban"
)

// TestAnalyzer proves the analyzer fires on an import of the trace's
// domain package from a stand-in for the OTel projection and the cursor
// feed (internal/app/turnfacts) and from the MCP bridge, and stays silent
// in every allowed package (pi's adapter, which builds the manifest it
// sends, among them) and in a _test.go file (package "d").
func TestAnalyzer(t *testing.T) {
	testdata := analysistest.TestData()
	analysistest.Run(t, testdata, traceimportban.Analyzer,
		"github.com/narvidev/narvi/internal/app/turnfacts",
		"github.com/narvidev/narvi/internal/adapters/inbound/mcp",
		"github.com/narvidev/narvi/internal/app/sessionactor",
		"github.com/narvidev/narvi/internal/adapters/outbound/postgres",
		"github.com/narvidev/narvi/internal/adapters/inbound/httpapi",
		"github.com/narvidev/narvi/internal/adapters/outbound/pi",
		"github.com/narvidev/narvi/controlplane",
		"github.com/narvidev/narvi/d",
	)
}
