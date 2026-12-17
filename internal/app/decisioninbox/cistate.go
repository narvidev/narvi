package decisioninbox

import (
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
)

// ciStateFrom maps the port's CI conclusion at a pull request's head onto
// the eligibility engine's CI state. Only success passes. Pending is CI
// still running; unknown is a read with nothing to go by (no check, or a
// cancelled one, or a degraded read, which CIConclusionDegraded names);
// any value this build does not know reads as not read, which fails
// closed.
func ciStateFrom(c ports.CIConclusion) autoapproval.CIState {
	switch c {
	case ports.CIConclusionSuccess:
		return autoapproval.CIPassed
	case ports.CIConclusionFailure:
		return autoapproval.CIFailed
	case ports.CIConclusionPending:
		return autoapproval.CIPending
	case ports.CIConclusionUnknown:
		return autoapproval.CINoResult
	default:
		return autoapproval.CIUnread
	}
}
