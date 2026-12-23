package controlplane

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// stallFunc is a stallReader made of a function.
type stallFunc func(ctx context.Context) (sqlcgen.GetStallAgesRow, error)

func (f stallFunc) Ages(ctx context.Context) (sqlcgen.GetStallAgesRow, error) { return f(ctx) }

// stallGauges reads every float64 gauge reader holds, by name.
func stallGauges(t *testing.T, reader *sdkmetric.ManualReader) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			g, ok := m.Data.(metricdata.Gauge[float64])
			if !ok || len(g.DataPoints) != 1 || g.DataPoints[0].Attributes.Len() != 0 {
				t.Fatalf("%s = %+v, want one gauge point with no attribute", m.Name, m.Data)
			}
			out[m.Name] = g.DataPoints[0].Value
		}
	}
	return out
}

// TestRegisterStallMetrics: both ages are what the read answers, a zero
// included; a read that fails, or outlasts its bound, records neither, never
// a zero, and says so in the log; and nothing is reported once
// unregistered.
func TestRegisterStallMetrics(t *testing.T) {
	t.Parallel()

	const timeout = 50 * time.Millisecond
	for _, tc := range []struct {
		name string
		read stallFunc
		want map[string]float64
	}{
		{"both read", func(context.Context) (sqlcgen.GetStallAgesRow, error) {
			return sqlcgen.GetStallAgesRow{TurnProcessing: 4000.5, TimerDue: 7}, nil
		}, map[string]float64{"turn_processing_oldest_seconds": 4000.5, "session_timer_due_oldest_seconds": 7}},
		{"nothing to age", func(context.Context) (sqlcgen.GetStallAgesRow, error) {
			return sqlcgen.GetStallAgesRow{}, nil
		}, map[string]float64{"turn_processing_oldest_seconds": 0, "session_timer_due_oldest_seconds": 0}},
		{"the read fails", func(context.Context) (sqlcgen.GetStallAgesRow, error) {
			return sqlcgen.GetStallAgesRow{}, errors.New("no database")
		}, nil},
		{"the read outlasts its bound", func(ctx context.Context) (sqlcgen.GetStallAgesRow, error) {
			select {
			case <-ctx.Done():
				return sqlcgen.GetStallAgesRow{}, ctx.Err()
			case <-time.After(20 * timeout):
				return sqlcgen.GetStallAgesRow{TurnProcessing: 1, TimerDue: 1}, nil
			}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reader := sdkmetric.NewManualReader()
			provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
			var logs bytes.Buffer
			unregister, err := registerStallMetrics(provider.Meter(meterName), tc.read, timeout, slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil {
				t.Fatalf("registerStallMetrics: %v", err)
			}

			got := stallGauges(t, reader)
			if len(got) != len(tc.want) {
				t.Errorf("recorded %v, want %v", got, tc.want)
			}
			for name, want := range tc.want {
				if v, ok := got[name]; !ok || v != want {
					t.Errorf("%s = %v (recorded %v), want %v", name, v, ok, want)
				}
			}
			if warned := strings.Contains(logs.String(), "level=WARN"); warned != (tc.want == nil) {
				t.Errorf("logged %q", logs.String())
			}

			unregister()
			if after := stallGauges(t, reader); len(after) != 0 {
				t.Errorf("after unregister, still reported %v", after)
			}
		})
	}
}

// TestServeRegistersTheObservableMetrics: the control plane registers the
// gauges it reads at collection, the stall ages only once the migrations
// have run, since their read names tables a first boot has not made yet.
func TestServeRegistersTheObservableMetrics(t *testing.T) {
	t.Parallel()

	file, err := parser.ParseFile(token.NewFileSet(), "serve.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			switch name := types.ExprString(call.Fun); name {
			case "registerPoolMetrics", "applyMigrations", "registerStallMetrics":
				calls = append(calls, name)
			}
		}
		return true
	})
	if want := []string{"registerPoolMetrics", "applyMigrations", "registerStallMetrics"}; !slices.Equal(calls, want) {
		t.Errorf("serve.go calls %v, want %v, in that order", calls, want)
	}
}
