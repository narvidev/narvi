// Package metrictest reads, in a test, the counters production code records
// on the global meter provider. A test binary shares one provider, so an
// assertion is a delta around what the test does (Moved), and a test that
// reads one does not run in parallel with another that moves the same
// counter.
//
// A package that installs a provider of its own reads that one instead
// (SumFrom): an instrument belongs to the provider that was global when it
// was made.
package metrictest

import (
	"context"
	"sync"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Attrs are the attributes a data point must carry; it may carry others.
type Attrs map[string]string

// Reader installs, once per test binary, a global meter provider, and
// returns its reader.
var Reader = sync.OnceValue(func() *sdkmetric.ManualReader {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	return reader
})

// Sum is what the int64 counter name holds over the data points carrying
// want.
func Sum(t testing.TB, name string, want Attrs) int64 {
	t.Helper()
	return SumFrom(t, Reader(), name, want)
}

// SumFrom is Sum on another provider's reader.
func SumFrom(t testing.TB, reader sdkmetric.Reader, name string, want Attrs) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is a %T, want an int64 counter", name, m.Data)
			}
			for _, dp := range sum.DataPoints {
				if carries(dp.Attributes, want) {
					total += dp.Value
				}
			}
		}
	}
	return total
}

func carries(set attribute.Set, want Attrs) bool {
	for k, v := range want {
		if got, ok := set.Value(attribute.Key(k)); !ok || got.AsString() != v {
			return false
		}
	}
	return true
}

// Points is how many data points of the int64 counter name carry want: 0
// when nothing has recorded one yet, a recorded zero being a point.
func Points(t testing.TB, name string, want Attrs) int {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := Reader().Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	points := 0
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != name || !ok {
				continue
			}
			for _, dp := range sum.DataPoints {
				if carries(dp.Attributes, want) {
					points++
				}
			}
		}
	}
	return points
}

// Moved fails t unless do moves name by one under want, and by one in all.
// A nil want is a counter do must not move.
func Moved(t testing.TB, name string, want Attrs, do func()) {
	t.Helper()
	before, all := Sum(t, name, want), Sum(t, name, nil)
	do()
	if want == nil {
		if got := Sum(t, name, nil) - all; got != 0 {
			t.Errorf("%s moved by %d, want it untouched", name, got)
		}
		return
	}
	if got := Sum(t, name, want) - before; got != 1 {
		t.Errorf("%s%v moved by %d, want 1", name, want, got)
	}
	if got := Sum(t, name, nil) - all; got != 1 {
		t.Errorf("%s moved by %d in all, want 1", name, got)
	}
}
