package reviewpost_test

import (
	"reflect"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestVerdictFindings pins one verdict's history rows (§21.5): one per
// reported finding, in payload order, with the payload's severity, source
// and addition check and the stored status and standing the tally read;
// then one per carried-over finding (blocking or resting on what the
// reviewer could not read), in the store's order, with its stored
// severity, status and standing and no source; a stored finding neither
// reported nor held has no row; a reported finding with no stored row (a
// delta verdict) has no status or standing; an identity reported twice is
// recorded once; first publication is what the upserts reported.
func TestVerdictFindings(t *testing.T) {
	reported := func(hash string, severity review.RiskLevel, source reviewpost.FindingSource, check reviewpost.AdditionCheck) reviewpost.Finding {
		return reviewpost.Finding{IdentityHash: hash, Severity: severity, FilePath: hash + ".go", Description: "finding " + hash, Source: source, AdditionCheck: check}
	}
	couldNotRead := stored("f6", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", "")
	couldNotRead.CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadDependencySource, Reference: "example.com/client@v1.4.0"}
	optional := stored("f7", reviewpost.FindingStatusOpen, review.RiskLevelLow, reviewpost.FindingSourcePrimary, "")
	optional.SeverityRubric = 2
	storedRows := []reviewpost.StoredFinding{
		stored("f1", reviewpost.FindingStatusOpen, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
		stored("f2", reviewpost.FindingStatusOpen, review.RiskLevelMedium, reviewpost.FindingSourcePrimary, ""),
		stored("f3", reviewpost.FindingStatusOpen, review.RiskLevelHigh, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound),
		stored("f4", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
		stored("f5", reviewpost.FindingStatusFixRecorded, review.RiskLevelMedium, reviewpost.FindingSourcePrimary, ""),
		couldNotRead,
		optional,
		stored("f8", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
	}
	payload := []reviewpost.Finding{
		reported("f1", review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
		reported("f2", review.RiskLevelMedium, reviewpost.FindingSourcePrimary, ""),
		reported("f3", review.RiskLevelHigh, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound),
		reported("f4", review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
		reported("f9", review.RiskLevelLow, "", ""),
		reported("f1", review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
	}
	view := reviewpost.BuildFindingsView(payload, storedRows)
	got := reviewpost.VerdictFindings(view, storedRows, map[string]bool{"f1": true}, false, nil)

	status := func(s reviewpost.FindingStatus) *reviewpost.FindingStatus { return &s }
	standing := func(s reviewpost.Standing) *reviewpost.Standing { return &s }
	want := []reviewpost.VerdictFinding{
		{IdentityHash: "f1", Presence: reviewpost.PresenceReported, Severity: review.RiskLevelHigh, Status: status(reviewpost.FindingStatusOpen), Standing: standing(reviewpost.StandingBlocking), Source: reviewpost.FindingSourcePrimary, FirstPublication: true},
		{IdentityHash: "f2", Presence: reviewpost.PresenceReported, Severity: review.RiskLevelMedium, Status: status(reviewpost.FindingStatusOpen), Standing: standing(reviewpost.StandingBlocking), Source: reviewpost.FindingSourcePrimary},
		{IdentityHash: "f3", Presence: reviewpost.PresenceReported, Severity: review.RiskLevelHigh, Status: status(reviewpost.FindingStatusOpen), Standing: standing(reviewpost.StandingBlocking), Source: reviewpost.FindingSourceCounterReview, AdditionCheck: reviewpost.AdditionNotFound},
		{IdentityHash: "f4", Presence: reviewpost.PresenceReported, Severity: review.RiskLevelHigh, Status: status(reviewpost.FindingStatusRebutted), Standing: standing(reviewpost.StandingDismissed), Source: reviewpost.FindingSourcePrimary},
		{IdentityHash: "f9", Presence: reviewpost.PresenceReported, Severity: review.RiskLevelLow},
		{IdentityHash: "f5", Presence: reviewpost.PresenceCarriedOver, Severity: review.RiskLevelMedium, Status: status(reviewpost.FindingStatusFixRecorded), Standing: standing(reviewpost.StandingBlocking)},
		{IdentityHash: "f6", Presence: reviewpost.PresenceCarriedOver, Severity: review.RiskLevelHigh, Status: status(reviewpost.FindingStatusOpen), Standing: standing(reviewpost.StandingCouldNotRead)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("VerdictFindings =\n%s\nwant\n%s", describeVerdictFindings(got), describeVerdictFindings(want))
	}

	if rows := reviewpost.VerdictFindings(reviewpost.BuildFindingsView(nil, nil), nil, nil, true, nil); len(rows) != 0 {
		t.Errorf("a verdict reporting nothing on a pull request with no stored finding has %d rows, want none", len(rows))
	}
}

// describeVerdictFindings renders rows for a failure message.
func describeVerdictFindings(rows []reviewpost.VerdictFinding) string {
	out := ""
	for _, r := range rows {
		status, standing := "<nil>", "<nil>"
		if r.Status != nil {
			status = string(*r.Status)
		}
		if r.Standing != nil {
			standing = string(*r.Standing)
		}
		out += "  " + r.IdentityHash + " " + string(r.Presence) + " " + string(r.Severity) + " " + status + " " + standing + " " + string(r.Source) + " " + string(r.AdditionCheck)
		if r.FirstPublication {
			out += " first"
		}
		if r.Outcome != "" {
			out += " outcome=" + string(r.Outcome)
		}
		out += "\n"
	}
	return out
}

// TestVerdictFindings_RecordsOutcomes pins where a verdict's stated outcomes
// go in its history (§22.1.2's amendment): on the row of a finding it
// reported or carried over, whatever that row's presence, and on an
// answered row, after every other, for a finding it was given and did
// neither with -- a dismissed one, an optional one -- carrying the stored
// severity, status and standing; an outcome with no stored finding behind
// it writes no row. The rows are otherwise exactly the rows the same
// verdict writes with no outcome.
func TestVerdictFindings_RecordsOutcomes(t *testing.T) {
	optional := stored("f5", reviewpost.FindingStatusOpen, review.RiskLevelLow, reviewpost.FindingSourcePrimary, "")
	optional.SeverityRubric = 2
	storedRows := []reviewpost.StoredFinding{
		stored("f1", reviewpost.FindingStatusOpen, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
		stored("f2", reviewpost.FindingStatusOpen, review.RiskLevelMedium, reviewpost.FindingSourcePrimary, ""),
		stored("f3", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
		stored("f4", reviewpost.FindingStatusFixRecorded, review.RiskLevelMedium, reviewpost.FindingSourcePrimary, ""),
		optional,
	}
	payload := []reviewpost.Finding{{IdentityHash: "f1", Severity: review.RiskLevelHigh, FilePath: "f1.go", Description: "finding f1", Source: reviewpost.FindingSourcePrimary}}
	view := reviewpost.BuildFindingsView(payload, storedRows)
	fixed := reviewpost.OutcomeFixed
	outcomes := []reviewpost.MatchedOutcome{
		{IdentityHash: "f5", Outcome: fixed},
		{IdentityHash: "f1", Outcome: fixed},
		{IdentityHash: "absent", Outcome: fixed},
		{IdentityHash: "f3", Outcome: fixed},
		{IdentityHash: "f2", Outcome: fixed},
	}
	got := reviewpost.VerdictFindings(view, storedRows, nil, false, outcomes)

	status := func(s reviewpost.FindingStatus) *reviewpost.FindingStatus { return &s }
	standing := func(s reviewpost.Standing) *reviewpost.Standing { return &s }
	want := []reviewpost.VerdictFinding{
		{IdentityHash: "f1", Presence: reviewpost.PresenceReported, Severity: review.RiskLevelHigh, Status: status(reviewpost.FindingStatusOpen), Standing: standing(reviewpost.StandingBlocking), Source: reviewpost.FindingSourcePrimary, Outcome: fixed},
		{IdentityHash: "f2", Presence: reviewpost.PresenceCarriedOver, Severity: review.RiskLevelMedium, Status: status(reviewpost.FindingStatusOpen), Standing: standing(reviewpost.StandingBlocking), Outcome: fixed},
		{IdentityHash: "f4", Presence: reviewpost.PresenceCarriedOver, Severity: review.RiskLevelMedium, Status: status(reviewpost.FindingStatusFixRecorded), Standing: standing(reviewpost.StandingBlocking)},
		{IdentityHash: "f5", Presence: reviewpost.PresenceAnswered, Severity: review.RiskLevelLow, Status: status(reviewpost.FindingStatusOpen), Standing: standing(reviewpost.StandingOptional), Outcome: fixed},
		{IdentityHash: "f3", Presence: reviewpost.PresenceAnswered, Severity: review.RiskLevelHigh, Status: status(reviewpost.FindingStatusRebutted), Standing: standing(reviewpost.StandingDismissed), Outcome: fixed},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("VerdictFindings with outcomes =\n%s\nwant\n%s", describeVerdictFindings(got), describeVerdictFindings(want))
	}

	// The same verdict with no outcome writes the same rows, less the
	// outcomes and the answered rows.
	var stripped []reviewpost.VerdictFinding
	for _, r := range got {
		if r.Presence == reviewpost.PresenceAnswered {
			continue
		}
		r.Outcome = ""
		stripped = append(stripped, r)
	}
	if without := reviewpost.VerdictFindings(view, storedRows, nil, false, nil); !reflect.DeepEqual(without, stripped) {
		t.Errorf("without outcomes =\n%s\nwant the rows with outcomes, less them\n%s", describeVerdictFindings(without), describeVerdictFindings(stripped))
	}
}
