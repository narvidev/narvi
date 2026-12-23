package requeststore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/platform"
)

// sweepBatchTurns bounds the turns one transaction of the sweep deletes;
// a pass repeats batches until one comes back short.
const sweepBatchTurns = 100

// Sweeper deletes stored requests past their retention (technical plan
// §52.4): every segment and step row of each turn that ended more than
// RequestStoreRetention ago, or was created that long ago without an end,
// a turn's rows together. The manifests stay.
type Sweeper struct {
	pool     *pgxpool.Pool
	store    *postgres.RequestStore
	timeouts platform.Timeouts
	now      func() time.Time
	swept    metric.Int64Counter
}

// NewSweeper builds the Sweeper.
func NewSweeper(pool *pgxpool.Pool, store *postgres.RequestStore, timeouts platform.Timeouts, now func() time.Time) (*Sweeper, error) {
	swept, err := otel.Meter("narvi/requeststore").Int64Counter(
		"request_store_turns_swept",
		metric.WithDescription("Turns whose stored provider requests the request store's sweep deleted past their retention."),
		metric.WithUnit("{turn}"),
	)
	if err != nil {
		return nil, fmt.Errorf("requeststore: construct request_store_turns_swept counter: %w", err)
	}
	return &Sweeper{pool: pool, store: store, timeouts: timeouts, now: now, swept: swept}, nil
}

// Run sweeps every RequestStoreSweepInterval until ctx is done, logging a
// pass that fails and going on. Started once per process, in the caller's
// errgroup.
func (s *Sweeper) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.timeouts.RequestStoreSweepInterval)
	defer ticker.Stop()
	ticks := platform.StartWorkerTicks(ctx, platform.WorkerRequestStoreSweep)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			_, err := s.SweepOnce(ctx)
			if err != nil {
				platform.Logger(ctx).Error("requeststore: sweep failed", "error", err)
			}
			ticks.Count(ctx, err)
		}
	}
}

// SweepOnce runs one pass and returns the turns it swept.
func (s *Sweeper) SweepOnce(ctx context.Context) (int, error) {
	cutoff := pgtype.Timestamptz{Time: s.now().Add(-s.timeouts.RequestStoreRetention), Valid: true}
	total := 0
	for {
		n, err := s.sweepBatch(ctx, cutoff)
		total += n
		if err != nil {
			return total, err
		}
		if n < sweepBatchTurns {
			return total, nil
		}
	}
}

func (s *Sweeper) sweepBatch(ctx context.Context, cutoff pgtype.Timestamptz) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("requeststore: sweep: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	store := s.store.WithTx(tx)
	turns, err := store.ListExpiredTurns(ctx, cutoff, sweepBatchTurns)
	if err != nil {
		return 0, fmt.Errorf("requeststore: sweep: list expired turns: %w", err)
	}
	if len(turns) == 0 {
		return 0, nil
	}
	segments, steps, err := store.DeleteTurns(ctx, turns)
	if err != nil {
		return 0, fmt.Errorf("requeststore: sweep: delete: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("requeststore: sweep: commit: %w", err)
	}
	s.swept.Add(ctx, int64(len(turns)))
	platform.Logger(ctx).Info("requeststore: swept expired requests",
		"turns", len(turns), "segment_rows", segments, "step_rows", steps)
	return len(turns), nil
}
