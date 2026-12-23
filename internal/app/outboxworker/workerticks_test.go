package outboxworker

import (
	"testing"

	"github.com/narvidev/narvi/internal/platform"
)

// TestStallWindowOutlastsATick: a tick counts when it ends, so the window
// WorkerStalled reads for this loop outlasts a whole batch of deliveries that
// each take their longest.
func TestStallWindowOutlastsATick(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	if window, longest := to.WorkerStallAfter(platform.WorkerOutbox), pumpBatchSize*to.OutboxDeliveryTimeout; window <= longest {
		t.Errorf("stalled after %v, within the %v one tick can take", window, longest)
	}
}
