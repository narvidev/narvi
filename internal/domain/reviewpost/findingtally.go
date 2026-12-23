package reviewpost

import (
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
)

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
	// SeverityRubric is the severity-rubric version the finding's latest
	// publication was rated under (§26.1): 0 when its turn's prompt
	// carried no rubric. Standing reads it: a low severity means optional
	// only when rated under the rubric.
	SeverityRubric int
	// RubricBlocking is whether a publication rated under the rubric ever
	// gave the finding medium or high (§26.1). It is never cleared, so
	// a later, lower rating does not release a finding that once blocked.
	RubricBlocking bool
	// RebuttedAt is when its latest rebuttal was recorded
	// (review_findings.rebutted_at), zero when none was. An acceptance
	// waives the dismissed findings rebutted at or before it, never one
	// rebutted after (autoapproval.UnnamedDismissedAfter).
	RebuttedAt time.Time
	// LastSeenHeadSHA is the head the finding's latest publication was
	// reviewed at (review_findings.last_seen_head_sha, §22.1.2's
	// amendment), "" when its turn recorded none: the head where it was
	// last raised, one baseline of a confirmation's code change.
	LastSeenHeadSHA string
	// RebuttedHeadSHA is the head its latest rebuttal recorded
	// (review_findings.rebutted_head_sha), "" when none: the other
	// baseline for a rebutted finding.
	RebuttedHeadSHA string
	// FixedHeadSHA is the head its fix reached
	// (review_findings.fixed_head_sha): the head of the verdict that
	// confirmed it fixed (FindingStatusFixed), or the commit
	// apply-suggestion made (FindingStatusFixApplied). "" for any other
	// status, and for a fix applied before its commit was recorded.
	FixedHeadSHA string
	// FixedAt is when that fix was recorded (review_findings.fixed_at), by
	// the database's clock as a turn's creation is: what tells a review that
	// had the fix before it from one already running when it landed
	// (RethinkInput). Zero for any other status, and for a fix recorded
	// before the column was.
	FixedAt time.Time
	// FirstSeenAt is when the finding was first published
	// (review_findings.first_seen_at).
	FirstSeenAt time.Time
	// RethinkAfterIdentity and RethinkAfterHeadSHA are the server's own
	// word on the finding's repair scope (review_findings.
	// rethink_after_identity, rethink_after_head_sha, §26.1): the earlier
	// finding whose fix its class came back after, and the head that fix
	// reached ("" when none was recorded). Set by the last verdict that
	// judged the finding (RethinkInput.Judges), "" when it escalated
	// nothing. The reviewer's own scope stays in Finding.RepairScope.
	// Display only: Standing reads neither.
	RethinkAfterIdentity string
	RethinkAfterHeadSHA  string
}

// OpenFindingTally is TallyOpenFindings' result: the open findings by
// severity, the count a verdict's class reads (review.OpenFindings) and the
// merge gate's, and how many of them are counter-review additions the
// server could not count as checked.
type OpenFindingTally struct {
	// Open counts, by severity, the author's blocking count (High, Medium,
	// Low: StandingBlocking) and, apart, the findings resting on what the
	// reviewer could not read (CouldNotRead: StandingCouldNotRead). Known
	// is always true: the tally is a count that was read.
	Open review.OpenFindings
	// UnverifiedAdditions counts the part of the author's blocking count
	// that is counter-review additions not counted as checked
	// (Finding.UnverifiedAddition) -- display only: they block merge
	// exactly like any other blocking finding (§26.5), and the inbox shows
	// them apart from its findings count, so it never exceeds Blocking.
	UnverifiedAdditions int
	// Dismissed lists, by identity hash in the store's order, the rebutted
	// findings (StandingDismissed). Nothing in Open or Blocking counts
	// them, and the verdict's class never reads them; the comment says
	// how many there are. nil when there are none.
	Dismissed []string
}

// Blocking is the author's blocking count, whatever the severities: the
// merge gate's open-findings count. A finding resting on what the reviewer
// could not read is not in it; it holds the pull request through the
// verdict's class instead.
func (t OpenFindingTally) Blocking() int {
	return t.Open.High + t.Open.Medium + t.Open.Low
}

// TallyOpenFindings is the one definition of "a pull request's open
// findings" (§26.1): every row counted by its standing (StoredFinding.
// Standing, §26.1) and its severity -- a blocking finding in the
// author's count, a finding resting on what the reviewer could not read
// apart, a suggestion, an optional finding or a resolved one nowhere, and
// a dismissed one in no count but listed by identity (Dismissed).
// A verdict's class reads it inside the verdict's own transaction, after
// the verdict's findings are upserted (BuildFindingsView, from the verdict
// endpoint), and the decision inbox and the merge path read it live
// (internal/app/reviewverdict.CountOpenFindings), so the class and
// eligibility cannot disagree about what is open. A severity it does not
// recognize counts as high, never as low (review/doc.go's
// fail-conservative policy). A row with no source recorded is never an
// unverified addition.
func TallyOpenFindings(rows []StoredFinding) OpenFindingTally {
	t := OpenFindingTally{Open: review.OpenFindings{Known: true}}
	for _, r := range rows {
		switch r.Standing() {
		case StandingBlocking:
			countSeverity(&t.Open.High, &t.Open.Medium, &t.Open.Low, r.Severity)
			if r.UnverifiedAddition() {
				t.UnverifiedAdditions++
			}
		case StandingCouldNotRead:
			countSeverity(&t.Open.CouldNotRead.High, &t.Open.CouldNotRead.Medium, &t.Open.CouldNotRead.Low, r.Severity)
		case StandingDismissed:
			t.Dismissed = append(t.Dismissed, r.IdentityHash)
		}
	}
	return t
}

// countSeverity adds one to the tier of severity: low, medium, or high for
// high and for a severity this package does not recognize.
func countSeverity(high, medium, low *int, severity review.RiskLevel) {
	switch severity {
	case review.RiskLevelLow:
		*low++
	case review.RiskLevelMedium:
		*medium++
	default:
		*high++
	}
}

// FindingsView is what a verdict's comment and class read about the pull
// request's findings (§26.1): the findings this verdict reported, those
// outside the author's blocking count, the findings still holding the pull
// request from earlier verdicts, and the tally itself. Only
// BuildFindingsView builds a complete one.
type FindingsView struct {
	// Reported is the verdict's own findings, as BuildFindings built them
	// and positions anchored them, in payload order.
	Reported []Finding
	// NotCounted holds, by IdentityHash, the stored row of each reported
	// finding outside the author's blocking count -- dismissed (rebutted
	// earlier), resolved (a fix already reaching the head), a suggestion,
	// optional, or resting on what the reviewer could not read -- so the
	// comment can mark it with its standing.
	NotCounted map[string]StoredFinding
	// CarriedOver is every stored finding that holds the pull request
	// (blocking, or resting on what the reviewer could not read) that this
	// verdict did not report, in the store's order (first seen first): the
	// open findings a re-review was told not to re-report -- those the
	// comment quotes.
	CarriedOver []StoredFinding
	// Withheld counts, by severity, the carried-over findings the comment
	// counts but does not quote (ForLiveDelivery): zero unless the view is
	// for a live delivery. Those resting on what the reviewer could not
	// read are counted apart, in Withheld.CouldNotRead (§26.1), so the
	// comment's line for them says a person decides them.
	Withheld review.OpenFindings
	// Tally is the count the verdict's class reads (VerdictInput.OpenFindings
	// takes Tally.Open).
	Tally OpenFindingTally
	// ConfirmedFixed is the findings this verdict confirmed fixed (§22.1.2,
	// DecideFindingStatuses), in the store's order, as stored after the
	// confirmation: the comment quotes them. On a live delivery only those
	// a live verdict reported are quoted (ForLiveDelivery); the rest are
	// counted in ConfirmedFixedWithheld.
	ConfirmedFixed []StoredFinding
	// ConfirmedFixedWithheld counts the confirmed findings a live comment
	// counts without quoting: zero unless the view is for a live delivery.
	ConfirmedFixedWithheld int
	// IgnoredOutcomes counts the outcomes the verdict stated that named no
	// finding its turn was given, or two (MatchOutcomes): they changed
	// nothing, and the comment says how many.
	IgnoredOutcomes int
	// Rethink is why the server asks for a rethink of a finding, by the
	// finding's identity hash (RethinkCauses): the comment's note on it
	// names the earlier finding instead of the reviewer's scope alone. nil
	// when no finding was escalated.
	Rethink map[string]RethinkCause
}

// BuildFindingsView builds the FindingsView for a verdict that reported
// reported, over stored, every review_findings row of the pull request read
// after reported was upserted. A reported finding with no stored row --
// which the endpoint's order never produces -- counts as open, since nothing
// has resolved it: the view never counts less than the verdict reported.
func BuildFindingsView(reported []Finding, stored []StoredFinding) FindingsView {
	view := FindingsView{Reported: reported}
	byHash := make(map[string]StoredFinding, len(stored))
	for _, s := range stored {
		byHash[s.IdentityHash] = s
	}
	rows := append([]StoredFinding(nil), stored...)
	reportedHashes := make(map[string]bool, len(reported))
	for _, f := range reported {
		reportedHashes[f.IdentityHash] = true
		row, ok := byHash[f.IdentityHash]
		if !ok {
			row = StoredFinding{Finding: f, Status: FindingStatusOpen}
			rows = append(rows, row)
		}
		if row.Standing() != StandingBlocking {
			if view.NotCounted == nil {
				view.NotCounted = make(map[string]StoredFinding)
			}
			view.NotCounted[f.IdentityHash] = row
		}
	}
	for _, s := range stored {
		if !reportedHashes[s.IdentityHash] && s.holds() {
			view.CarriedOver = append(view.CarriedOver, s)
		}
	}
	view.Tally = TallyOpenFindings(rows)
	return view
}

// holds reports whether s holds the pull request for anyone: its author
// (blocking) or a person (resting on what the reviewer could not read).
func (s StoredFinding) holds() bool {
	switch s.Standing() {
	case StandingBlocking, StandingCouldNotRead:
		return true
	default:
		return false
	}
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
// always shown. The earlier finding an escalated one names (Rethink) is
// named by its id alone when no live verdict reported it: its file is that
// finding's text.
func (v FindingsView) ForLiveDelivery() FindingsView {
	out := v
	out.CarriedOver = nil
	out.Withheld = review.OpenFindings{Known: true}
	for _, f := range v.CarriedOver {
		if f.LiveReported {
			out.CarriedOver = append(out.CarriedOver, f)
			continue
		}
		if f.Standing() == StandingCouldNotRead {
			countSeverity(&out.Withheld.CouldNotRead.High, &out.Withheld.CouldNotRead.Medium, &out.Withheld.CouldNotRead.Low, f.Severity)
			continue
		}
		countSeverity(&out.Withheld.High, &out.Withheld.Medium, &out.Withheld.Low, f.Severity)
	}
	out.ConfirmedFixed = nil
	for _, f := range v.ConfirmedFixed {
		if f.LiveReported {
			out.ConfirmedFixed = append(out.ConfirmedFixed, f)
			continue
		}
		out.ConfirmedFixedWithheld++
	}
	out.Rethink = nil
	for hash, cause := range v.Rethink {
		if !cause.LiveReported {
			cause.FilePath = ""
		}
		if out.Rethink == nil {
			out.Rethink = make(map[string]RethinkCause, len(v.Rethink))
		}
		out.Rethink[hash] = cause
	}
	return out
}
