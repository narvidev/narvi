//go:build integration

package controlplane

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/platform/metrictest"
)

// TestRun_EveryWorkerCountsItsTicks runs the whole control plane with every
// loop ticking fast: each worker counts ticks that succeed, and, once
// Postgres is gone, ticks that fail and none that succeed any more. The two
// loops that only act while GitHub outbound is on read its switch first,
// and one that cannot be read counts as off: their tick then does nothing,
// which is no failure of theirs (PlatformSwitchUnreadableAny fires).
func TestRun_EveryWorkerCountsItsTicks(t *testing.T) {
	metrictest.Reader()
	setRequiredEnv(t)
	var providerDown atomic.Bool
	sandboxes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if providerDown.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"sandboxes": []}`)
	}))
	t.Cleanup(sandboxes.Close)
	t.Setenv("NARVI_MODAL_BASE_URL", sandboxes.URL)
	for name, value := range map[string]string{ // the upload sweep runs only with an object store
		"NARVI_OBJECT_STORE_ENDPOINT": "http://127.0.0.1:9", "NARVI_OBJECT_STORE_REGION": "us-east-1", "NARVI_OBJECT_STORE_BUCKET": "narvi-worker-ticks",
		"NARVI_OBJECT_STORE_ACCESS_KEY_ID": "test-access-key-id", "NARVI_OBJECT_STORE_SECRET_ACCESS_KEY": "test-secret-access-key",
	} {
		t.Setenv(name, value)
	}
	direct, connStr := newTestPool(t)
	relay, relayed := relayTo(t, connStr)
	t.Setenv("NARVI_DATABASE_URL", relayed)
	cfg, err := platform.Load()
	if err != nil {
		t.Fatalf("platform.Load: %v", err)
	}
	const tick = 100 * time.Millisecond
	for _, interval := range []*time.Duration{
		&cfg.Timeouts.TimerPumpInterval, &cfg.Timeouts.ActorLockProbeInterval, &cfg.Timeouts.ExpiredCredentialCleanupInterval,
		&cfg.Timeouts.ReconcilerInterval, &cfg.Timeouts.ImageBuildPumpInterval, &cfg.Timeouts.ImageRefreshCheckInterval,
		&cfg.Timeouts.OutboxPumpInterval, &cfg.Timeouts.ReleaseManifestCheckPumpInterval, &cfg.Timeouts.AutomationEnginePumpInterval,
		&cfg.Timeouts.AutomationSweepInterval, &cfg.Timeouts.AutoMergePumpInterval, &cfg.Timeouts.AutonomyFreezeRecheckInterval,
		&cfg.Timeouts.AddedModelProbePumpInterval, &cfg.Timeouts.DigestPumpInterval, &cfg.Timeouts.UploadAbandonmentSweepInterval,
		&cfg.Timeouts.RequestStoreSweepInterval, &cfg.Timeouts.ChatGPTOAuthRefreshPumpInterval,
	} {
		*interval = tick
	}
	for _, w := range platform.Workers() {
		if got := cfg.Timeouts.WorkerInterval(w); got != tick {
			t.Fatalf("%s ticks every %v here: shorten the interval it reads too", w, got)
		}
	}
	pool, err := narvipg.NewPool(context.Background(), relayed)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)
	app, err := Build(context.Background(), cfg, pool)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	ticks := func(w platform.Worker, outcome string) int64 {
		return metrictest.Sum(t, "worker_ticks_total", metrictest.Attrs{"worker": string(w), "outcome": outcome})
	}
	reads := map[platform.Worker]int64{}
	fails := map[platform.Worker]int64{}
	for _, w := range platform.Workers() {
		reads[w], fails[w] = ticks(w, "ok"), ticks(w, "error")
	}
	// all waits until every worker but skip has counted past from.
	all := func(outcome string, from map[platform.Worker]int64, skip map[platform.Worker]bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for _, w := range platform.Workers() {
			for !skip[w] && ticks(w, outcome) == from[w] {
				if time.Now().After(deadline) {
					t.Errorf("%s has counted no %s tick", w, outcome)
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}

	runCtx, stop := context.WithCancel(context.Background())
	var running errgroup.Group
	running.Go(func() error { return app.Run(runCtx, "127.0.0.1:0") })
	t.Cleanup(func() {
		stop()
		if err := running.Wait(); err != nil {
			t.Errorf("Run = %v, want a clean shutdown", err)
		}
	})
	all("ok", reads, nil)

	// The reconciler's tick is two passes, and fails when either does.
	allButReconciler := map[platform.Worker]bool{}
	for _, w := range platform.Workers() {
		allButReconciler[w] = w != platform.WorkerReconciler
	}
	providerDown.Store(true)
	all("error", fails, allButReconciler)
	providerDown.Store(false)
	waitFor(t, 10*time.Second, "the reconciler to recover", func() bool {
		before := ticks(platform.WorkerReconciler, "ok")
		time.Sleep(2 * tick)
		return ticks(platform.WorkerReconciler, "ok") > before
	})
	fails[platform.WorkerReconciler] = ticks(platform.WorkerReconciler, "error")
	if _, err := direct.Exec(context.Background(), `ALTER TABLE sandboxes RENAME COLUMN demotion_terminate_requested_at TO away`); err != nil {
		t.Fatal(err)
	}
	all("error", fails, allButReconciler)
	if _, err := direct.Exec(context.Background(), `ALTER TABLE sandboxes RENAME COLUMN away TO demotion_terminate_requested_at`); err != nil {
		t.Fatal(err)
	}
	for _, w := range platform.Workers() {
		fails[w] = ticks(w, "error")
	}

	relay.cut()
	actOnlyWhileOn := map[platform.Worker]bool{platform.WorkerAutoMerge: true, platform.WorkerReleaseReview: true}
	all("error", fails, actOnlyWhileOn)
	for _, w := range platform.Workers() {
		reads[w] = ticks(w, "ok")
	}
	time.Sleep(10 * tick)
	for _, w := range platform.Workers() {
		// The lock probe's tick redials when no connection is open, and that
		// dial's failure is counted by the tick that finds it.
		if moved := ticks(w, "ok") - reads[w]; moved != 0 && !actOnlyWhileOn[w] && w != platform.WorkerActorLockProbe {
			t.Errorf("%s counted %d successful ticks with no database", w, moved)
		}
	}
}
