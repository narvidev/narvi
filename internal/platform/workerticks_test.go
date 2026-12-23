package platform_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestWorkerStallAfter: every worker has an interval, and is read as stalled
// after a whole number of them, at least three and at least ten minutes: a
// shorter window would hold too few of the metrics' own collections.
func TestWorkerStallAfter(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	workers := platform.Workers()
	if len(workers) == 0 {
		t.Fatal("no workers")
	}
	for _, w := range workers {
		interval, stall := to.WorkerInterval(w), to.WorkerStallAfter(w)
		if interval <= 0 || stall%interval != 0 || stall < 3*interval || stall < 10*time.Minute {
			t.Errorf("%s ticks every %v and is stalled after %v, want a multiple of at least three intervals and ten minutes", w, interval, stall)
		}
	}
	if got := to.WorkerStallAfter("no_such_worker"); got != 0 {
		t.Errorf("an unknown worker stalls after %v, want 0", got)
	}
	if got, want := to.WorkerStallAfter(platform.WorkerTimerPump), 50*to.ActorHydrateTimeout; got <= want {
		t.Errorf("the timer pump is stalled after %v, within the %v one batch of slow hydrations can take", got, want)
	}
}

// TestStallThresholds: a turn is stuck only once its deadline and several
// redeliveries of its timer have passed, and the pump is behind only once
// it missed several ticks.
func TestStallThresholds(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	if got, want := to.TurnProcessingStuckAfter(), 65*time.Minute; got != want {
		t.Errorf("TurnProcessingStuckAfter() = %v, want %v", got, want)
	}
	if got, floor := to.TurnProcessingStuckAfter()-to.TurnDeadline, to.ActorLockServerReapTime()+2*to.TimerClaimDuration; got < floor {
		t.Errorf("the margin past TurnDeadline is %v, under the %v a session's move to another replica can take", got, floor)
	}
	if got, want := to.TimerPumpBehindAfter(), time.Minute; got != want {
		t.Errorf("TimerPumpBehindAfter() = %v, want %v", got, want)
	}
}

// TestWorkerTicks: a loop's start records zero ticks of either outcome, a
// tick counts under what it returned, and one its loop's own end cut short
// counts under neither.
func TestWorkerTicks(t *testing.T) {
	const worker = platform.WorkerDigest // no other test of this package ticks it
	attrs := func(outcome string) metrictest.Attrs {
		return metrictest.Attrs{"worker": string(worker), "outcome": outcome}
	}
	metrictest.Reader()
	if metrictest.Points(t, "worker_ticks_total", attrs("ok"))+metrictest.Points(t, "worker_ticks_total", attrs("error")) != 0 {
		t.Fatal("a series before the loop starts")
	}
	ctx, end := context.WithCancel(context.Background())
	ticks := platform.StartWorkerTicks(ctx, worker)
	for _, outcome := range []string{"ok", "error"} {
		if points, sum := metrictest.Points(t, "worker_ticks_total", attrs(outcome)), metrictest.Sum(t, "worker_ticks_total", attrs(outcome)); points != 1 || sum != 0 {
			t.Errorf("%s once the loop started: %d series holding %d, want one holding 0", outcome, points, sum)
		}
	}

	metrictest.Moved(t, "worker_ticks_total", attrs("ok"), func() { ticks.Count(ctx, nil) })
	metrictest.Moved(t, "worker_ticks_total", attrs("error"), func() { ticks.Count(ctx, errors.New("no database")) })
	end()
	metrictest.Moved(t, "worker_ticks_total", nil, func() { ticks.Count(ctx, ctx.Err()) })
	metrictest.Moved(t, "worker_ticks_total", attrs("ok"), func() { ticks.Count(ctx, nil) })
}
