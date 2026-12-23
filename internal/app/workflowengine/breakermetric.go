package workflowengine

// This file counts the circuit breaker's escalations (technical plan
// §25.9, §51.4). An escalation is a write of the caller's transaction, so
// its count is owed there and added once that transaction commits.

import (
	"context"
	"log/slog"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/domain/workflow"
	"github.com/narvidev/narvi/internal/platform"
)

const meterName = "narvi/workflowengine"

// breakerEscalationsTotal is resolved on first use, against the meter
// provider registered by then: this package has no constructor.
var breakerEscalationsTotal = sync.OnceValue(func() metric.Int64Counter {
	c, err := otel.Meter(meterName).Int64Counter(
		"workflow_breaker_escalations_total",
		metric.WithDescription("Workflow runs the circuit breaker sent to a person because a needs_fix edge kept firing (technical plan §25.9, §51.4), by lane: review, request, plan. Counted once the escalation has committed. A run escalated for another reason, an outcome with no edge or the session guard, is not counted."),
		metric.WithUnit("{run}"),
	)
	if err != nil {
		slog.Error("workflowengine: construct workflow_breaker_escalations_total counter failed", "error", err)
	}
	return c
})

// CommitCounts holds the counts a transaction owes until it commits: its
// Owe is Deps.OnCommit for a caller that has no such queue of its own. The
// caller runs Run once the commit has succeeded, and drops it otherwise.
type CommitCounts struct {
	counts []func(ctx context.Context)
}

// Owe queues count.
func (c *CommitCounts) Owe(count func(ctx context.Context)) { c.counts = append(c.counts, count) }

// Run adds what was owed.
func (c *CommitCounts) Run(ctx context.Context) {
	for _, count := range c.counts {
		count(ctx)
	}
}

// oweBreakerEscalation owes one escalation of a run of lane. Deps with no
// OnCommit is a wiring bug: the escalation stands and is not counted. A
// source test in internal/app/sessionactor keeps every caller wiring it.
func (d Deps) oweBreakerEscalation(ctx context.Context, lane workflow.Lane) {
	if d.OnCommit == nil {
		platform.Logger(ctx).Error("workflowengine: no commit queue is wired for this advance; its escalation is not counted")
		return
	}
	d.OnCommit(func(ctx context.Context) {
		breakerEscalationsTotal().Add(ctx, 1, metric.WithAttributes(attribute.String("lane", string(lane))))
	})
}
