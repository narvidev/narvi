package imagebuild

import (
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
)

// TestStallWindowOutlastsATick: a tick counts when it ends, so the window
// WorkerStalled reads for each of this package's loops outlasts a whole
// batch of builds that each take their longest: the refresh rebuilds, one
// image after the other, as the build pump builds.
func TestStallWindowOutlastsATick(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	for worker, batch := range map[platform.Worker]time.Duration{platform.WorkerImageBuild: pumpBatchSize, platform.WorkerImageRefresh: refreshBatchSize} {
		if window, longest := to.WorkerStallAfter(worker), batch*to.ProviderHTTPClientTimeout; window <= longest {
			t.Errorf("%s is stalled after %v, within the %v one tick can take", worker, window, longest)
		}
	}
}
