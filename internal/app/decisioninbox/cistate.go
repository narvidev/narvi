package decisioninbox

import (
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
)

// ciStateFrom maps the port's CI conclusion at a pull request's head onto
// the eligibility engine's CI state. Only success passes. The port's
// unknown is a complete read with nothing to go by (or, until the port
// reports CI still running on its own, a running check); any value this
// build does not know reads as not read, which fails closed.
func ciStateFrom(c ports.CIConclusion) autoapproval.CIState {
	switch c {
	case ports.CIConclusionSuccess:
		return autoapproval.CIPassed
	case ports.CIConclusionFailure:
		return autoapproval.CIFailed
	case ports.CIConclusionUnknown:
		return autoapproval.CINoResult
	default:
		return autoapproval.CIUnread
	}
}
