//go:build integration

package httpapi

import sdkmetric "go.opentelemetry.io/otel/sdk/metric"

// GuardCountReader is the process's metric reader (gateMetrics), exported
// to this package's external tests: the guard case counters are built from
// the global meter provider (internal/app/guardcount), so they read through
// the one reader the process sets, whichever test set it first.
func GuardCountReader() *sdkmetric.ManualReader { return gateMetrics() }
