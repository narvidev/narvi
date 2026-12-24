// Package influence plans an influence measure and reads it (technical plan
// §52.5): whether removing units from one step's request changes the
// decision that step took.
//
// The caller replays the request and counts; this package decides which
// replays come next and what the counts say. A Measure asks for a baseline
// first, then for one mask removing every candidate, then for halves of
// whatever moved, down to one candidate:
//
//	m, err := influence.NewMeasure(influence.DefaultDesign(), len(candidates))
//	for masks := m.Next(); len(masks) > 0; masks = m.Next() {
//		// replay each mask, then m.Record(mask, reproduced) or m.Fail(mask, reason)
//	}
//	results := m.Results()
//
// Place ties each unit of the step's manifest to its bytes in the stored
// request, Candidates picks the units to remove, Arm writes the request to
// replay for a mask of them, and Original.TakenBy says whether a response
// took the recorded decision again.
//
// # The level is shared down the tree
//
// Which masks are sent depends on what the ones before them said, so a
// correction over a list fixed in advance does not apply. A mask is tested
// at FamilyLevel times its share of the candidates, and only once the mask
// it is half of has moved; a candidate alone that moves hands its share to
// the other half, which is Holm's step. Whatever the counts, the chance
// that any mask reads as moved while removing it changes nothing stays at
// most FamilyLevel:
//
//   - Take, on each path from the root, the first mask that changes nothing.
//     A mask is tested only after the ones above it moved, so any false move
//     needs one of these to move first.
//   - None of these holds another, so their shares add up to FamilyLevel at
//     most, and the chance that one of them moves is at most the sum of their
//     own chances. A sum of chances assumes nothing of how the tests depend
//     on each other, which matters here: they all share one baseline.
//   - A candidate alone hands its share on only once it moved. If that move
//     was right, its share was not counted in the sum; if it was false, the
//     error is already counted.
//
// This is hierarchical testing (Meinshausen, "Hierarchical testing of
// variable importance", Biometrika 95, 2008) with the hand-over of the
// inheritance procedure (Goeman and Finos, "The inheritance procedure:
// multiple testing of tree-structured hypotheses", Statistical Applications
// in Genetics and Molecular Biology 11, 2012).
//
// # What is exact
//
// Every probability is a sum over the outcomes a design can have, never a
// draw: Fisher's test, the power of a comparison, and the power of the whole
// path to a mask. Every function here is pure per §11: no I/O, no clock, no
// randomness.
package influence
