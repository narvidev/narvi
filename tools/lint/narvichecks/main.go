// Command narvichecks runs Narvi's project-specific static-analysis checks
// (nakedgoroutine, notimeliteral, demotionsweep, execimportban,
// httpclientban, capabilityimportban, mcpimportban, nilhttpclient,
// reasoncoverage, traceimportban) as a golang.org/x/tools/go/analysis multichecker.
// Usage: go run ./tools/lint/narvichecks ./...
package main

import (
	"golang.org/x/tools/go/analysis/multichecker"

	"github.com/narvidev/narvi/tools/lint/narvichecks/capabilityimportban"
	"github.com/narvidev/narvi/tools/lint/narvichecks/demotionsweep"
	"github.com/narvidev/narvi/tools/lint/narvichecks/execimportban"
	"github.com/narvidev/narvi/tools/lint/narvichecks/httpclientban"
	"github.com/narvidev/narvi/tools/lint/narvichecks/mcpimportban"
	"github.com/narvidev/narvi/tools/lint/narvichecks/nakedgoroutine"
	"github.com/narvidev/narvi/tools/lint/narvichecks/nilhttpclient"
	"github.com/narvidev/narvi/tools/lint/narvichecks/notimeliteral"
	"github.com/narvidev/narvi/tools/lint/narvichecks/reasoncoverage"
	"github.com/narvidev/narvi/tools/lint/narvichecks/traceimportban"
)

func main() {
	multichecker.Main(
		capabilityimportban.Analyzer,
		demotionsweep.Analyzer,
		execimportban.Analyzer,
		httpclientban.Analyzer,
		mcpimportban.Analyzer,
		nakedgoroutine.Analyzer,
		nilhttpclient.Analyzer,
		notimeliteral.Analyzer,
		reasoncoverage.Analyzer,
		traceimportban.Analyzer,
	)
}
