package platform

// This file counts the ticks of the loops the control plane runs on an
// interval (technical plan §51.5). Such a loop logs a tick that fails and
// goes on, and one that stopped, or that hangs inside a tick, says nothing
// at all: the outbox no longer drains, the timers no longer fire, and only
// their effects tell. A count per finished tick makes the silence readable.
//
// internal/ops fails a loop of the control plane that opens a ticker and
// counts no tick (TestEveryIntervalLoopCountsItsTicks), and an alert whose
// windows are not these (TestStallAlertsReadTheShippedTimeouts).

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// workerMeterName is this file's meter (§5.3: one per subsystem).
const workerMeterName = "narvi/workers"

// Worker is one loop the control plane runs on an interval, the attribute
// of worker_ticks_total.
type Worker string

// Every Worker. Each is counted by exactly one loop.
const (
	WorkerTimerPump           Worker = "timer_pump"
	WorkerActorLockProbe      Worker = "actor_lock_probe"
	WorkerExpiredCredentials  Worker = "expired_credentials"
	WorkerReconciler          Worker = "reconciler"
	WorkerImageBuild          Worker = "image_build"
	WorkerImageRefresh        Worker = "image_refresh"
	WorkerOutbox              Worker = "outbox"
	WorkerReleaseReview       Worker = "release_review"
	WorkerAutomationFanOut    Worker = "automation_fan_out"
	WorkerAutomationReconcile Worker = "automation_reconcile"
	WorkerAutomationSweep     Worker = "automation_sweep"
	WorkerAutomationTriggers  Worker = "automation_triggers"
	WorkerAutoMerge           Worker = "auto_merge"
	WorkerWorkflowRelease     Worker = "workflow_release"
	WorkerModelProbe          Worker = "model_probe"
	WorkerDigest              Worker = "digest"
	WorkerUploadSweep         Worker = "upload_sweep"
	WorkerRequestStoreSweep   Worker = "request_store_sweep"
	WorkerChatGPTRefresh      Worker = "chatgpt_refresh"
)

// workerCadence is how often a worker ticks, and after how many of its
// intervals without a successful tick it is stalled.
type workerCadence struct {
	interval   func(Timeouts) time.Duration
	stallTicks int
}

// workerCadences is every Worker's. A stall is never under three intervals
// nor ten minutes. Where a tick makes a bounded batch of slow outside calls
// one after the other -- the outbox's deliveries, the release review's
// checks, the image builder's builds and rebuilds, auto-merge's candidates,
// the timer pump's hydrations -- it is also longer than that batch at its
// slowest, which those packages' own tests hold against this table. The
// other ticks are database work and short provider calls, with no such
// bound: their windows are chosen.
var workerCadences = map[Worker]workerCadence{
	WorkerTimerPump:           {func(t Timeouts) time.Duration { return t.TimerPumpInterval }, 120},
	WorkerActorLockProbe:      {func(t Timeouts) time.Duration { return t.ActorLockProbeInterval }, 60},
	WorkerExpiredCredentials:  {func(t Timeouts) time.Duration { return t.ExpiredCredentialCleanupInterval }, 3},
	WorkerReconciler:          {func(t Timeouts) time.Duration { return t.ReconcilerInterval }, 30},
	WorkerImageBuild:          {func(t Timeouts) time.Duration { return t.ImageBuildPumpInterval }, 120},
	WorkerImageRefresh:        {func(t Timeouts) time.Duration { return t.ImageRefreshCheckInterval }, 12},
	WorkerOutbox:              {func(t Timeouts) time.Duration { return t.OutboxPumpInterval }, 120},
	WorkerReleaseReview:       {func(t Timeouts) time.Duration { return t.ReleaseManifestCheckPumpInterval }, 120},
	WorkerAutomationFanOut:    {func(t Timeouts) time.Duration { return t.AutomationEnginePumpInterval }, 10},
	WorkerAutomationReconcile: {func(t Timeouts) time.Duration { return t.AutomationEnginePumpInterval }, 10},
	WorkerAutomationSweep:     {func(t Timeouts) time.Duration { return t.AutomationSweepInterval }, 10},
	WorkerAutomationTriggers:  {func(t Timeouts) time.Duration { return t.AutomationEnginePumpInterval }, 10},
	WorkerAutoMerge:           {func(t Timeouts) time.Duration { return t.AutoMergePumpInterval }, 60},
	WorkerWorkflowRelease:     {func(t Timeouts) time.Duration { return t.AutonomyFreezeRecheckInterval }, 10},
	WorkerModelProbe:          {func(t Timeouts) time.Duration { return t.AddedModelProbePumpInterval }, 20},
	WorkerDigest:              {func(t Timeouts) time.Duration { return t.DigestPumpInterval }, 6},
	WorkerUploadSweep:         {func(t Timeouts) time.Duration { return t.UploadAbandonmentSweepInterval }, 3},
	WorkerRequestStoreSweep:   {func(t Timeouts) time.Duration { return t.RequestStoreSweepInterval }, 3},
	WorkerChatGPTRefresh:      {func(t Timeouts) time.Duration { return t.ChatGPTOAuthRefreshPumpInterval }, 3},
}

// Workers is every Worker, sorted.
func Workers() []Worker {
	out := make([]Worker, 0, len(workerCadences))
	for w := range workerCadences {
		out = append(out, w)
	}
	slices.Sort(out)
	return out
}

// WorkerInterval is how often w ticks.
func (t Timeouts) WorkerInterval(w Worker) time.Duration {
	c, ok := workerCadences[w]
	if !ok {
		return 0
	}
	return c.interval(t)
}

// WorkerStallAfter is how long w may go without a successful tick before
// WorkerStalled reads it as stalled: a multiple of its interval.
func (t Timeouts) WorkerStallAfter(w Worker) time.Duration {
	return t.WorkerInterval(w) * time.Duration(workerCadences[w].stallTicks)
}

// The outcomes of a tick.
const (
	workerTickOK    = "ok"
	workerTickError = "error"
)

// WorkerTicks counts one loop's ticks.
type WorkerTicks struct {
	worker Worker
	total  metric.Int64Counter
}

// StartWorkerTicks returns the counter of w's loop, called once as the loop
// starts, against the meter provider registered by then. It records zero
// ticks of either outcome, so a loop that never finishes one has a series
// that says so, rather than none.
func StartWorkerTicks(ctx context.Context, w Worker) WorkerTicks {
	total, err := otel.Meter(workerMeterName).Int64Counter(
		"worker_ticks_total",
		metric.WithDescription("Ticks finished by the loops the control plane runs on an interval (technical plan §51.5), by worker (one closed list, internal/platform.Workers) and outcome: ok, or error when the tick as a whole failed. One item's failure inside a tick is that item's, and leaves the tick ok. A tick counts when it ends, so a loop that hangs inside one counts nothing. Each replica runs and counts its own loops, from zero at its start."),
		metric.WithUnit("{tick}"),
	)
	if err != nil {
		slog.Error("platform: construct worker_ticks_total counter failed", "worker", string(w), "error", err)
	}
	t := WorkerTicks{worker: w, total: total}
	t.add(ctx, workerTickOK, 0)
	t.add(ctx, workerTickError, 0)
	return t
}

// Count counts a tick that ended with err. A tick cut short by the loop's
// own end, ctx being done, is neither.
func (t WorkerTicks) Count(ctx context.Context, err error) {
	switch {
	case err == nil:
		t.add(ctx, workerTickOK, 1)
	case ctx.Err() == nil:
		t.add(ctx, workerTickError, 1)
	}
}

func (t WorkerTicks) add(ctx context.Context, outcome string, n int64) {
	t.total.Add(ctx, n, metric.WithAttributes(
		attribute.String("worker", string(t.worker)),
		attribute.String("outcome", outcome),
	))
}
