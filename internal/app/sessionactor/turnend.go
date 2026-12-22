package sessionactor

// This file counts what technical plan §51.3 asks an alert to read: a
// turn's end on turn_end_total and a turn's spend on turn_spend_usd_total
// and turn_unpriced_steps_total. Every count is owed by a write inside a
// transact attempt and added only once that attempt has committed
// (owedOnCommit): a transaction that rolls back, or one transact retries,
// counts nothing, as every other counter of this package that follows a
// write (turn_artifact_end_total, turn_interruption_total).
//
// Every way a turn ends goes through turnWriter.End (turnstatus.go), which
// owes its count; the spend is owed by recordStepFinishCost (stepcost.go)
// only for the record that claimed its step, so a step a reconnect replays
// is counted once (§33.3's second rule).

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// The runtime attribute of a turn that names no runtime this release
// knows: none for a turn never dispatched (turns.runtime_name is stamped
// at dispatch), other for a name it does not know.
const (
	metricRuntimeNone  = "none"
	metricRuntimeOther = "other"
)

// metricRuntime is the runtime attribute of a turn whose recorded runtime
// is name (turns.runtime_name): a runtime this release knows, as it is
// named, and otherwise metricRuntimeNone or metricRuntimeOther, so the
// attribute stays one closed list (§51.7).
func metricRuntime(name *string) string {
	switch {
	case name == nil || *name == "":
		return metricRuntimeNone
	case agentruntime.Known(agentruntime.Name(*name)):
		return *name
	default:
		return metricRuntimeOther
	}
}

// owedOnCommit queues count, run once the current transact attempt has
// committed and dropped on any other way out of it (transact, actor.go).
func (a *Actor) owedOnCommit(count func(ctx context.Context)) {
	a.committedCounts = append(a.committedCounts, count)
}

// countCommitted runs the counts the attempt that just committed owes, in
// the order they were owed, and forgets them.
func (a *Actor) countCommitted(ctx context.Context) {
	counts := a.committedCounts
	a.committedCounts = nil
	for _, count := range counts {
		count(ctx)
	}
}

// oweTurnEnd owes turn_end_total one end: outcome the terminal state,
// reason turn.EndMetricReason's, runtime the turn's recorded runtime.
func (a *Actor) oweTurnEnd(outcome, reason string, runtime *string) {
	if a.opsMetrics.turnEnd == nil {
		return
	}
	attrs := metric.WithAttributes(
		attribute.String("outcome", outcome),
		attribute.String("reason", reason),
		attribute.String("runtime", metricRuntime(runtime)),
	)
	a.owedOnCommit(func(ctx context.Context) { a.opsMetrics.turnEnd.Add(ctx, 1, attrs) })
}

// oweTurnSpend owes turn_spend_usd_total one priced step's usd, on the
// turn's runtime and the model it ran on as a metric carries it
// (modelcatalog.MetricModel).
func (a *Actor) oweTurnSpend(usd float64, runtime *string, model string) {
	if a.opsMetrics.turnSpend == nil {
		return
	}
	runtimeAttr := metricRuntime(runtime)
	attrs := metric.WithAttributes(
		attribute.String("runtime", runtimeAttr),
		attribute.String("model", modelcatalog.MetricModel(agentruntime.Name(runtimeAttr), model)),
	)
	a.owedOnCommit(func(ctx context.Context) { a.opsMetrics.turnSpend.Add(ctx, usd, attrs) })
}

// oweUnpricedStep owes turn_unpriced_steps_total one step, on the turn's
// runtime.
func (a *Actor) oweUnpricedStep(runtime *string) {
	if a.opsMetrics.turnUnpricedSteps == nil {
		return
	}
	attrs := metric.WithAttributes(attribute.String("runtime", metricRuntime(runtime)))
	a.owedOnCommit(func(ctx context.Context) { a.opsMetrics.turnUnpricedSteps.Add(ctx, 1, attrs) })
}
