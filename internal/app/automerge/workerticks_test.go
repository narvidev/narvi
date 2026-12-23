package automerge

import (
	"testing"

	"github.com/narvidev/narvi/internal/platform"
)

// TestStallWindowOutlastsATick: a tick counts when it ends, so the window
// WorkerStalled reads for this loop outlasts one repository's whole batch of
// candidates, taken one after the other, each of whose reads and merge take
// their longest. Repositories run at the same time.
func TestStallWindowOutlastsATick(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	candidate := 2*(to.GitHubGetOpenPRTimeout+to.DecisionInboxResolveBranchSHATimeout+to.DecisionInboxIsAncestorTimeout) +
		to.DecisionInboxRequiredChecksTimeout + to.DecisionInboxResolveAppIDTimeout + to.GitHubMergePRTimeout
	if window, longest := to.WorkerStallAfter(platform.WorkerAutoMerge), maxCandidatesPerRepoPerTick*candidate; window <= longest {
		t.Errorf("stalled after %v, within the %v one tick can take", window, longest)
	}
}
