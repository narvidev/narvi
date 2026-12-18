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
	got := reviewpost.VerdictFindings(view, storedRows, map[string]bool{"f1": true})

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

	if rows := reviewpost.VerdictFindings(reviewpost.BuildFindingsView(nil, nil), nil, nil); len(rows) != 0 {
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
		out += "\n"
	}
	return out
}
