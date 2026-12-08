package reviewpost

import "github.com/narvidev/narvi/internal/domain/review"

// StoredFinding is one review_findings row as the open-findings tally reads
// it: the finding as last published, and its stored lifecycle status.
// Callers convert the store's rows into it (internal/app/reviewverdict's
// StoredFindingsFromRows); this package does no I/O.
type StoredFinding struct {
	Finding
	Status FindingStatus
	// LiveReported is whether a verdict that was not suppressed in shadow
	// ever published this finding (review_findings.live_seen_at, §30.8).
	// Display only: it decides whether a live comment may quote the
	// finding's text (FindingsView.ForLiveDelivery), never whether the
	// finding counts.
	LiveReported bool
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
// findings" (§26.1): every row whose status still blocks merge
// (FindingStatus.BlocksMerge, which has no other caller), counted by its
// severity. A verdict's class reads it inside the verdict's own
// transaction, after the verdict's findings are upserted (BuildFindingsView,
// from the verdict endpoint), and the decision inbox and the merge path
// read it live (internal/app/reviewverdict.CountOpenFindings), so the
// class and eligibility cannot disagree about what is open. A severity it
// does not recognize counts as high, never as low (review/doc.go's
// fail-conservative policy). A row with no source recorded is never an
// unverified addition.
func TallyOpenFindings(rows []StoredFinding) OpenFindingTally {
	t := OpenFindingTally{Open: review.OpenFindings{Known: true}}
	for _, r := range rows {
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
	// open findings a re-review was told not to re-report -- those the
	// comment quotes.
	CarriedOver []StoredFinding
	// Withheld counts, by severity, the carried-over findings the comment
	// counts but does not quote (ForLiveDelivery): zero unless the view is
	// for a live delivery.
	Withheld review.OpenFindings
	// Tally is the count the verdict's class reads (VerdictInput.OpenFindings
	// takes Tally.Open).
	Tally OpenFindingTally
}

// BuildFindingsView builds the FindingsView for a verdict that reported
// reported, over stored, every review_findings row of the pull request read
// after reported was upserted. A reported finding with no stored row --
// which the endpoint's order never produces -- counts as open, since nothing
// has resolved it: the view never counts less than the verdict reported.
func BuildFindingsView(reported []Finding, stored []StoredFinding) FindingsView {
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
	view.Tally = TallyOpenFindings(rows)
	return view
}

// ForLiveDelivery is the view for a comment that will be delivered live --
// its verdict not suppressed in shadow (§30.8). A carried-over finding no
// live verdict has reported (LiveReported false: recorded by shadow reviews
// only) is never quoted on a customer-visible surface: it leaves CarriedOver
// and is counted in Withheld by severity instead (an unrecognized severity
// as high, as the tally counts it), so the comment gives one line with
// those counts and no reviewer text. Nothing else changes: the tally, and
// with it the class, its blocker count and the risk label, still count
// every open finding, and a finding this verdict reported is its own text,
// always shown.
func (v FindingsView) ForLiveDelivery() FindingsView {
	out := v
	out.CarriedOver = nil
	out.Withheld = review.OpenFindings{Known: true}
	for _, f := range v.CarriedOver {
		if f.LiveReported {
			out.CarriedOver = append(out.CarriedOver, f)
			continue
		}
		switch f.Severity {
		case review.RiskLevelLow:
			out.Withheld.Low++
		case review.RiskLevelMedium:
			out.Withheld.Medium++
		default:
			out.Withheld.High++
		}
	}
	return out
}
