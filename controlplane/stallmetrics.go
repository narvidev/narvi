package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// stallReader is what registerStallMetrics reads: postgres.StallStore.
type stallReader interface {
	Ages(ctx context.Context) (sqlcgen.GetStallAgesRow, error)
}

// registerStallMetrics registers the two gauges technical plan §51.5 reads
// from Postgres at each collection, under timeout: the age of the oldest
// processing turn, and of the oldest due timer no pump has claimed. A read
// that fails, or that timeout cuts, records neither (§21.5's rule: what was
// not measured is not a zero): a 0 would say that nothing is stuck exactly
// when nobody can tell. Every replica reads the same rows, so every replica
// reports the same ages. The returned func unregisters the callback.
func registerStallMetrics(meter metric.Meter, stalls stallReader, timeout time.Duration, logger *slog.Logger) (func(), error) {
	turnProcessing, err := meter.Float64ObservableGauge(
		"turn_processing_oldest_seconds",
		metric.WithDescription("Age of the oldest turn processing, in seconds since it was first dispatched; 0 when none is. turn_deadline ends a turn at TurnDeadline, so an age well past it is a turn nothing ends. Read from Postgres at each collection by every replica, so take the maximum, never the sum; a read that fails records nothing."),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, fmt.Errorf("controlplane: construct turn_processing_oldest_seconds gauge: %w", err)
	}
	timerDue, err := meter.Float64ObservableGauge(
		"session_timer_due_oldest_seconds",
		metric.WithDescription("How long the oldest due session timer has waited for a timer pump to claim it, in seconds; 0 when none is due. A pump claims a due timer within TimerPumpInterval. Read from Postgres at each collection by every replica, so take the maximum, never the sum; a read that fails records nothing."),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, fmt.Errorf("controlplane: construct session_timer_due_oldest_seconds gauge: %w", err)
	}

	registration, err := meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		readCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		ages, err := stalls.Ages(readCtx)
		if err != nil {
			logger.Warn("narvi control-plane: could not read the oldest processing turn and the oldest due timer; this collection records neither", "error", err)
			return nil
		}
		o.ObserveFloat64(turnProcessing, ages.TurnProcessing)
		o.ObserveFloat64(timerDue, ages.TimerDue)
		return nil
	}, turnProcessing, timerDue)
	if err != nil {
		return nil, fmt.Errorf("controlplane: register the stall metrics callback: %w", err)
	}
	return func() { _ = registration.Unregister() }, nil
}
