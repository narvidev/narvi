package sessionactor

import (
	"context"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// TestRouterRatings_EverySeriesStartsAtZero: a replica exports each of the
// ratings' series before it has rated anything, so its first failure is an
// increase, not a series that appears at one.
func TestRouterRatings_EverySeriesStartsAtZero(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	if _, err := newOpsMetrics(provider.Meter(meterName)); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	series := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "model_router_ratings_total" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				mode, _ := dp.Attributes.Value("mode")
				outcome, _ := dp.Attributes.Value("outcome")
				series[mode.AsString()+" "+outcome.AsString()] = dp.Value
			}
		}
	}
	if want := 2 * len(modelrouter.RatingOutcomes()); len(series) != want {
		t.Errorf("%d series %v, want %d", len(series), series, want)
	}
	for name, n := range series {
		if n != 0 {
			t.Errorf("%s starts at %d", name, n)
		}
	}
}
