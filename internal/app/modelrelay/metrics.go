package modelrelay

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/modelrelay"
	"github.com/narvidev/narvi/internal/platform"
)

// The outcomes of a call, as model_relay_calls_total names them.
const (
	outcomeAnswered = "answered"
	outcomeUnbilled = "unbilled"
	outcomeReserved = "reserved"
)

// outcomeOf is the outcome of a call that ended as e says.
func outcomeOf(e modelrelay.Ending) string {
	switch {
	case e.Usage != nil:
		return outcomeAnswered
	case e.Unbilled:
		return outcomeUnbilled
	default:
		return outcomeReserved
	}
}

const meterName = "narvi/modelrelay"

var callsTotal = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter(meterName).Int64Counter(
		"model_relay_calls_total",
		metric.WithDescription("Count of every call the model relay (technical plan §45.5) reserved, once it ended, by model and outcome: \"answered\" (the provider finished its message, charged at its usage), \"unbilled\" (the provider refused it or was never reached, charged nothing), \"reserved\" (cut, or failed in a way that may have been billed: charged its whole reservation) and \"unrecorded\" (its end could not be written: it stays charged its reservation and counts for no pass)."),
		metric.WithUnit("{call}"),
	)
	if err != nil {
		platform.Logger(context.Background()).Error("modelrelay: construct model_relay_calls_total counter failed", "error", err)
	}
	return c
})

// countCall counts one call of model, "provider/model".
func countCall(ctx context.Context, model, outcome string) {
	if c := callsTotal(); c != nil {
		c.Add(ctx, 1, metric.WithAttributes(
			attribute.String("model", modelcatalog.MetricModel(agentruntime.Pi, model)), attribute.String("outcome", outcome)))
	}
}

var refusedTotal = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter(meterName).Int64Counter(
		"model_relay_refused_total",
		metric.WithDescription("Count of every request the model relay (technical plan §45.5) refused before any reservation, by reason (modelrelay.Reason): the request asks for something the relay does not forward (unknown_field, not_allowed, model_not_allowed, ...), its token opens no call (token_*), its attempt is at a bound (ceiling, ceiling_held, call_limit, calls_in_flight), or its replica sends it back (replica_full, shutting_down)."),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		platform.Logger(context.Background()).Error("modelrelay: construct model_relay_refused_total counter failed", "error", err)
	}
	return c
})

func countRefusal(ctx context.Context, reason modelrelay.Reason) {
	if c := refusedTotal(); c != nil {
		c.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", string(reason))))
	}
}
