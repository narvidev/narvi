package reviewverdict

import "github.com/narvidev/narvi/internal/domain/review"

// ReadoutHeader is what a verdict's header shows beside its class (§26.1
// item 1): the reviewer's why-line, and the blockers the server named for
// the class. The posted comment renders both
// (reviewpost.RenderVerdictComment); review_verdicts keeps them (why_line
// and shippable_blockers, migrations/000203) so the Code review view and the
// session result show them too.
//
// Both are display data, read only where they are stored and served: no
// gate reads them. Auto-approval eligibility, the auto-merge worker and the
// decision inbox read Record.Verdict and Record.Context, and review triage
// the row's risk level, as they did before the columns existed
// (internal/app/reviewverdict's TestReadoutHeader_NoGateReadsIt scans the
// whole module against a short list of readers).
//
// The zero value is "not recorded": what a verdict stored before the
// migration, or by a binary that predates it, reads back as. It is never an
// empty why-line or an empty blocker list, which would claim the reviewer
// wrote nothing or the server named nothing.
type ReadoutHeader struct {
	// WhyLine is the reviewer's why-line as stored: trimmed, with the
	// write-path hardening every reviewer field of the row gets
	// (reviewpost.SanitizeWhyLine). Meaningful only when WhyLineRecorded.
	WhyLine string
	// WhyLineRecorded is false when the row holds no why-line.
	WhyLineRecorded bool
	// Blockers are the blockers of the ShippableAssessment that computed
	// the row's class, in review.ComputeShippable's parameter order: empty
	// for an auto verdict. Meaningful only when BlockersRecorded.
	Blockers []review.Blocker
	// BlockersRecorded is false when the row holds no blocker list, or one
	// that does not decode: an unreadable list reads as not recorded, never
	// as an empty one.
	BlockersRecorded bool
}
