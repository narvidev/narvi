package review

// TestsCoverageState is the test-coverage sentinel's own assessed state for
// a PR (§8.2).
type TestsCoverageState string

// The three TestsCoverageState values. The zero value ("") is deliberately
// not one of them — see CoverageFloor for how an unrecognized value is
// handled.
const (
	// TestsCoverageStateAdequate is the coverage sentinel finding every
	// new/changed code path covered.
	TestsCoverageStateAdequate TestsCoverageState = "adequate"
	// TestsCoverageStateInsufficient is the coverage sentinel finding a
	// gap. Since the owner's decision of 2026-12-17 (§26.1) it raises no
	// floor of its own (see CoverageFloor).
	TestsCoverageStateInsufficient TestsCoverageState = "insufficient"
	// TestsCoverageStateSkipped is a DELIBERATE, already-made decision
	// that coverage assessment does not apply to this change (e.g. a
	// docs-only or config-only diff with no coverable code paths at all)
	// — categorically different from "nobody ever checked" (the zero
	// value): a considered "not applicable", not an absence of
	// information.
	TestsCoverageStateSkipped TestsCoverageState = "skipped"
)

// CoverageFloor is the coverage raise-only floor's single exported pure
// function (§8.2): given the test-coverage sentinel's own assessed
// state, it returns the MOST CONSERVATIVE Shippable value coverage alone
// ever forces. This function alone decides nothing about whether a PR
// ships — see ComputeShippable (shippable.go) for the actual composition;
// a floor may only ever be a lower bound a wider composition raises UP TO,
// never a value that composition lowers.
//
//   - TestsCoverageStateAdequate: ShippableAuto — coverage imposes no
//     floor of its own.
//   - TestsCoverageStateSkipped: ShippableAuto — a deliberate decision
//     that coverage does not apply here, not an absence of information;
//     treated identically to Adequate for this reason.
//   - TestsCoverageStateInsufficient: ShippableAuto (§26.1, the owner's
//     decision of 2026-12-17): a test gap alone never holds a pull
//     request. It used to force needs_human, and a gap the author cannot
//     close to the next review's satisfaction then held the pull request
//     round after round; the gap is reported instead as coverage findings
//     rated low, which are suggestions that leave the author's count
//     (reviewpost.StandingSuggestion), and the comment's appendix still
//     prints the state.
//   - the zero value or any other unrecognized TestsCoverageState:
//     ShippableNeedsHuman, FAILING CONSERVATIVE — an unassessed coverage
//     state is not an assessment at all: a caller that forgot the field, or
//     a value this build does not know. By doc.go's uniform
//     fail-conservative policy it never reads as auto, even though every
//     assessed state now does. A payload never carries one
//     (reviewpost.ValidateVerdictInput refuses it), so this branch is the
//     backstop for a caller, not a verdict's ordinary path.
func CoverageFloor(s TestsCoverageState) Shippable {
	switch s {
	case TestsCoverageStateAdequate, TestsCoverageStateSkipped, TestsCoverageStateInsufficient:
		return ShippableAuto
	default:
		return ShippableNeedsHuman
	}
}
