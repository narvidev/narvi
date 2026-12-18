package guard

// Status is what a guard's counts over the readout window say about it
// (technical plan §33.6).
type Status string

const (
	// StatusNotMeasured is too few cases to say anything: the host ran
	// fewer than the minimum, or the guard was evaluated in fewer.
	StatusNotMeasured Status = "not_measured"
	// StatusNeverEvaluated is a guard whose host ran at least the minimum
	// of cases and which was evaluated in none of them.
	StatusNeverEvaluated Status = "never_evaluated"
	// StatusNeverRefusing is a guard evaluated in at least the minimum
	// and refused in none.
	StatusNeverRefusing Status = "never_refusing"
	// StatusAlwaysRefusing is a guard evaluated in at least the minimum
	// and refused in every one.
	StatusAlwaysRefusing Status = "always_refusing"
	// StatusRefusing is a guard evaluated in at least the minimum and
	// refused in some.
	StatusRefusing Status = "refusing"
)

// The readout's parameters, the owner's decision of 2026-12-18: the
// collector's window, in days, and the minimum count of cases below which
// a guard is not measured. The window is a query's range, never a duration
// this code waits on.
const (
	ReadoutWindowDays   = 7
	ReadoutMinimumCases = 20
)

// Classify is a guard's status from its counts over a window: the cases its
// host ran, the cases it was evaluated in, and the cases it refused, with
// minimum the count below which nothing is said. A guard never evaluated
// is told from one never refusing, and both from one not measured, as
// §21.5 keeps a run that did not happen apart from a run that removed
// nothing.
func Classify(hostCases, evaluated, refused, minimum int) Status {
	switch {
	case hostCases < minimum:
		return StatusNotMeasured
	case evaluated == 0:
		return StatusNeverEvaluated
	case evaluated < minimum:
		return StatusNotMeasured
	case refused == 0:
		return StatusNeverRefusing
	case refused >= evaluated:
		return StatusAlwaysRefusing
	default:
		return StatusRefusing
	}
}
