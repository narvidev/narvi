package reviewpost

import (
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
)

// StoredFinding is one review_findings row as the open-findings tally reads
// it: the finding as last published, its stored lifecycle status, and the
// two moments the live era is judged by. Callers convert the store's rows
// into it (internal/app/reviewverdict's StoredFindingsFromRows); this
// package does no I/O.
type StoredFinding struct {
	Finding
	Status FindingStatus
	// RebuttalText is the maintainer's rebuttal, nil when there is none.
	RebuttalText *string
	// LastSeenAt is when a verdict last published this finding.
	LastSeenAt time.Time
	// RebuttedAt is when it was last rebutted, the zero time when never.
	RebuttedAt time.Time
}

// LiveEra is when a repository's live era began: its last promotion out of
// shadow (repo_settings.live_egress_promoted_at, §30.8). The zero value,
// for a repository in shadow now (never promoted, or demoted since), is no
// fence: every finding is part of the current era, whose output is
// suppressed anyway.
type LiveEra struct {
	Since time.Time
}

// contains reports whether t falls in the era: at or after its start, or
// any time when there is no fence.
func (e LiveEra) contains(t time.Time) bool {
	return e.Since.IsZero() || !t.Before(e.Since)
}

// InLiveEra returns rows as the repository's live era sees them (§30.8 and
// §26.1, docs/DECISIONS.md), in order. A finding last seen before the era
// began was written in shadow, and no verdict since has published it, so
// it is dropped: its text, severity and existence never reach a
// customer-visible surface after promotion -- not the comment, the
// blockers, the label, the formal review, the stored risk or a notice --
// and it counts for neither the class nor eligibility. A finding a live
// verdict publishes again is last seen inside the era and counts as any
// other. A rebuttal recorded before the era began resolves nothing in it:
// such a finding, once a live verdict publishes it again, reads as open,
// with its rebuttal dropped, so nothing on a customer-visible surface says
// it was ever answered (only rebutted can be set in shadow among the
// statuses that do not block merge: a sentinel fix is never spawned and a
// suggestion never applied for a shadow repository, §30.7). The tally,
// the findings view and the re-review prompt's already-answered block all
// read their rows through this one function.
func InLiveEra(rows []StoredFinding, era LiveEra) []StoredFinding {
	out := make([]StoredFinding, 0, len(rows))
	for _, r := range rows {
		if !era.contains(r.LastSeenAt) {
			continue
		}
		if r.Status == FindingStatusRebutted && !era.contains(r.RebuttedAt) {
			r.Status = FindingStatusOpen
			r.RebuttalText = nil
			r.RebuttedAt = time.Time{}
		}
		out = append(out, r)
	}
	return out
}

// OpenFindingTally is TallyOpenFindings' result: the open findings by
// severity, the count a verdict's class reads (review.OpenFindings) and the
// merge gate's, and how many of them are counter-review additions the
// server could not count as checked.
type OpenFindingTally struct {
	// Open counts every finding whose status still blocks merge, by its
	// severity. Known is always true: the tally is a count that was read.
	Open review.OpenFindings
	// UnverifiedAdditions counts the part of Open that is counter-review
	// additions not counted as checked (Finding.UnverifiedAddition) --
	// display only: they block merge exactly like any other open finding
	// (§26.5), and the inbox shows them apart from its findings count.
	UnverifiedAdditions int
}

// Blocking is every finding the tally counts, whatever its severity: the
// merge gate's count.
func (t OpenFindingTally) Blocking() int {
	return t.Open.High + t.Open.Medium + t.Open.Low
}

// TallyOpenFindings is the one definition of "a pull request's open
// findings" (§26.1): every row of the repository's live era (InLiveEra)
// whose status still blocks merge (FindingStatus.BlocksMerge, which has no
// other caller), counted by its severity. A verdict's class reads it inside the verdict's own
// transaction, after the verdict's findings are upserted (BuildFindingsView,
// from the verdict endpoint), and the decision inbox and the merge path
// read it live (internal/app/reviewverdict.CountOpenFindings), so the
// class and eligibility cannot disagree about what is open. A severity it
// does not recognize counts as high, never as low (review/doc.go's
// fail-conservative policy). A row with no source recorded is never an
// unverified addition.
func TallyOpenFindings(rows []StoredFinding, era LiveEra) OpenFindingTally {
	t := OpenFindingTally{Open: review.OpenFindings{Known: true}}
	for _, r := range InLiveEra(rows, era) {
		if !r.Status.BlocksMerge() {
			continue
		}
		switch r.Severity {
		case review.RiskLevelLow:
			t.Open.Low++
		case review.RiskLevelMedium:
			t.Open.Medium++
		default:
			// review.RiskLevelHigh, or a severity this tally does not
			// recognize.
			t.Open.High++
		}
		if r.UnverifiedAddition() {
			t.UnverifiedAdditions++
		}
	}
	return t
}

// FindingsView is what a verdict's comment and class read about the pull
// request's findings (§26.1): the findings this verdict reported, those
// the tally does not count, the findings still open from earlier verdicts,
// and the tally itself. Only BuildFindingsView builds a complete one.
type FindingsView struct {
	// Reported is the verdict's own findings, as BuildFindings built them
	// and positions anchored them, in payload order.
	Reported []Finding
	// NotCounted holds, by IdentityHash, the stored status of each
	// reported finding the tally does not count -- rebutted earlier, or a
	// fix already reaching the head -- so the comment can mark it.
	NotCounted map[string]FindingStatus
	// CarriedOver is every stored finding the tally counts that this
	// verdict did not report, in the store's order (first seen first): the
	// open findings a re-review was told not to re-report.
	CarriedOver []StoredFinding
	// Tally is the count the verdict's class reads (VerdictInput.OpenFindings
	// takes Tally.Open).
	Tally OpenFindingTally
}

// BuildFindingsView builds the FindingsView for a verdict that reported
// reported, over stored, every review_findings row of the pull request read
// after reported was upserted, as the repository's live era sees them
// (InLiveEra): a finding from before the era is neither counted nor carried
// over, and a rebuttal from before it marks nothing. A reported finding
// with no row in the era -- which the endpoint's order never produces --
// counts as open, since nothing has resolved it: the view never counts less
// than the verdict reported.
func BuildFindingsView(reported []Finding, stored []StoredFinding, era LiveEra) FindingsView {
	stored = InLiveEra(stored, era)
	view := FindingsView{Reported: reported}
	byHash := make(map[string]FindingStatus, len(stored))
	for _, s := range stored {
		byHash[s.IdentityHash] = s.Status
	}
	rows := append([]StoredFinding(nil), stored...)
	reportedHashes := make(map[string]bool, len(reported))
	for _, f := range reported {
		reportedHashes[f.IdentityHash] = true
		status, ok := byHash[f.IdentityHash]
		switch {
		case !ok:
			rows = append(rows, StoredFinding{Finding: f, Status: FindingStatusOpen})
		case !status.BlocksMerge():
			if view.NotCounted == nil {
				view.NotCounted = make(map[string]FindingStatus)
			}
			view.NotCounted[f.IdentityHash] = status
		}
	}
	for _, s := range stored {
		if !reportedHashes[s.IdentityHash] && s.Status.BlocksMerge() {
			view.CarriedOver = append(view.CarriedOver, s)
		}
	}
	// rows is already in the era; the zero era applies no second fence.
	view.Tally = TallyOpenFindings(rows, LiveEra{})
	return view
}
