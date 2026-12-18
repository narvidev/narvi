// Package guard is the registry of every guard this system runs (technical
// plan §33.6): each verdict floor ComputeShippable composes, each merge
// criterion AssessMerge lists, each bound the session guard applies, and the
// two operator switches, the autonomy freeze and the rollout cohort gate.
//
// A guard is named once here, with the host operation that evaluates it,
// its closed set of reasons, the event counter it already has, how its
// cases are counted and how its readout is shown. The package is pure: it
// reads the domain's own results (review.ShippableAssessment,
// autoapproval.MergeAssessment, sessionguard.Decide's facts) and turns them
// into Outcomes, which guard was evaluated and which refused and why; it
// counts nothing and writes nothing. internal/ops.ScanGuardRegistry keeps
// the registry and the code in step: a floor, a criterion or a bound the
// domain declares without an entry here, or one produced outside the
// functions registered to produce it, fails the build.
//
// What a refusal is:
//
//   - A floor refuses when its own level ranks above the model's baseline,
//     the class the reported risk alone gives
//     (review.ShippableAssessment.AboveBaseline). Every such floor refuses,
//     not only the highest; the risk level is the baseline, never a guard.
//   - A criterion refuses when it is listed unmet, not waived, and its kind
//     is not waiting: CI still running has refused nothing yet. A fact that
//     could not be read is a refusal, reason unread, since the merge path
//     fails closed on it.
//   - A session bound refuses when sessionguard.Decide refuses for its
//     reason.
//
// A guard is evaluated in a case only when its host actually read it: the
// counter-review floor on a light review, the spend cap of a session with
// no cap, the criteria after an exclusion, are not evaluated. That is what
// tells a guard that never refuses from one whose path the code stopped
// taking.
package guard
