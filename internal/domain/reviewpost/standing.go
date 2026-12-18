package reviewpost

import "github.com/narvidev/narvi/internal/domain/review"

// Standing is what one stored finding holds (§26.1): the pull request
// for its author, the pull request for a person, or nothing. It is the one
// answer every reader takes: the tally a verdict's class reads
// (TallyOpenFindings, from BuildFindingsView inside the verdict's
// transaction), the live count eligibility reads on the decision inbox, a
// person's Merge click and the auto-merge worker
// (internal/app/reviewverdict.CountOpenFindings, into
// autoapproval.AssessMerge's open-findings criterion), and the comment's
// notes. A finding's standing is a function of the finding, where
// FindingStatus.BlocksMerge is a function of its status alone.
type Standing string

// The six Standing values.
const (
	// StandingBlocking is a finding in the author's blocking count: it
	// holds the pull request until it is fixed or rebutted, and it raises
	// the verdict's class and risk.
	StandingBlocking Standing = "blocking"
	// StandingCouldNotRead is an open finding whose claim rests on what
	// the reviewer could not read (Finding.CouldNotRead): it leaves the
	// author's count, keeps its severity, and holds the pull request for
	// a person through its own blocker (review.ShippableInputCouldNotRead).
	StandingCouldNotRead Standing = "could_not_read"
	// StandingOptional is an open low finding rated under the severity
	// rubric (StoredFinding.SeverityRubric) and never published at medium
	// or high under it (StoredFinding.RubricBlocking): optional, holding
	// nothing (the owner's decisions of 2026-12-17).
	StandingOptional Standing = "optional"
	// StandingSuggestion is an open coverage finding (SentinelKindCoverage)
	// rated exactly low, and never rated above low by a publication under
	// the severity rubric: a test that may help, holding nothing, and still
	// the input of the optional sentinel auto-fix (§17). A coverage finding
	// rated anything else is not a suggestion: the reviewing model chooses
	// the kind, and under the rubric a coverage finding is always low, so a
	// higher rating reads as a defect labelled coverage and keeps blocking
	// (the owner's decision of 2026-12-17, after review).
	StandingSuggestion Standing = "suggestion"
	// StandingResolved is a finding whose status no longer blocks merge
	// (FindingStatus.BlocksMerge) because a fix reached the head, or is
	// owned by the path that will land it.
	StandingResolved Standing = "resolved"
	// StandingDismissed is a rebutted finding (FindingStatusRebutted) that
	// would hold the pull request were it open -- blocking, or resting on
	// what the reviewer could not read: a person answered it, and it is out
	// of the author's count as a resolved one is, though nothing showed the
	// defect gone. The tally lists it apart, by identity
	// (OpenFindingTally.Dismissed); the verdict's class does not read it,
	// and the merge criterion dismissed_findings keeps the pull request
	// from the auto-merge worker until a person's click names it. A
	// rebutted finding that would hold nothing open (optional, or a
	// suggestion) keeps that standing and holds nothing (the owner's
	// decision of 2026-12-18). It stays dismissed while its status is
	// rebutted: a push alone changes nothing (docs/DECISIONS.md).
	StandingDismissed Standing = "dismissed"
)

// rubricRatedFrom is the first severity-rubric version (§26.1). A
// publication whose turn's prompt carried no rubric records 0, and its low
// severity means nothing stable, so it keeps blocking.
const rubricRatedFrom = 1

// RatedBlockingUnderRubric reports whether one publication of a finding --
// at severity, by a turn whose prompt carried severity-rubric version
// rubric -- rates it blocking under the rubric: rated under it, and at any
// severity but low (an unrecognized one included, as the tally counts it
// high). The verdict endpoint ORs it into review_findings.rubric_blocking
// and never clears it, which is what makes blocking sticky
// (StoredFinding.RubricBlocking): a later publication rating the same
// finding low does not release it.
func RatedBlockingUnderRubric(severity review.RiskLevel, rubric int) bool {
	return rubric >= rubricRatedFrom && severity != review.RiskLevelLow
}

// Standing decides what f holds. The order is the precedence:
//
//   - for a rebutted finding, the standing it would have open, dismissed
//     in place of blocking or could_not_read: a rebuttal of a finding that
//     held something holds the worker, and one of a finding that held
//     nothing (optional, a suggestion) leaves it holding nothing;
//   - resolved for every other status that no longer blocks merge,
//     whatever else it says;
//   - suggestion, for a coverage finding rated exactly low that no
//     rubric-rated publication ever rated higher: a test gap alone never
//     holds a pull request, and such a finding naming what the reviewer
//     could not read is still only a suggestion. The kind is the reviewing
//     model's choice, so it is trusted only with the one severity the
//     rubric gives a coverage gap, and never against the sticky flag: a
//     coverage finding rated medium, high or anything else, or rated low
//     after a rubric-rated publication rated it higher, falls through and
//     is judged like any other finding, its kind opening no way out of the
//     author's count;
//   - could_not_read, when it names what the reviewer could not read;
//   - optional, for a severity of exactly low, rated under the rubric, and
//     never published at medium or high under it: a later, lower rating
//     never releases a finding that once blocked (blocking is sticky);
//   - blocking otherwise, an unrecognized severity included.
func (f StoredFinding) Standing() Standing {
	switch {
	case f.Status == FindingStatusRebutted:
		open := f
		open.Status = FindingStatusOpen
		switch standing := open.Standing(); standing {
		case StandingBlocking, StandingCouldNotRead:
			return StandingDismissed
		default:
			return standing
		}
	case !f.Status.BlocksMerge():
		return StandingResolved
	case f.SentinelKind != nil && *f.SentinelKind == SentinelKindCoverage && f.Severity == review.RiskLevelLow && !f.RubricBlocking:
		return StandingSuggestion
	case f.CouldNotRead != nil:
		return StandingCouldNotRead
	case f.Severity == review.RiskLevelLow && f.SeverityRubric >= rubricRatedFrom && !f.RubricBlocking:
		return StandingOptional
	default:
		return StandingBlocking
	}
}
