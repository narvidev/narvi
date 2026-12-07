package reviewpost_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// stored builds one stored finding for the tally's tables.
func stored(hash string, status reviewpost.FindingStatus, severity review.RiskLevel, source reviewpost.FindingSource, check reviewpost.AdditionCheck) reviewpost.StoredFinding {
	return reviewpost.StoredFinding{
		Finding: reviewpost.Finding{IdentityHash: hash, Severity: severity, FilePath: hash + ".go", Description: "finding " + hash, Source: source, AdditionCheck: check},
		Status:  status,
	}
}

// TestTallyOpenFindings is the one table for "a pull request's open
// findings" (§26.1), shared by the verdict's class and by eligibility:
// every status crossed with every severity, and the sources that make an
// unverified addition. Only open and fix_recorded count; each counts at
// its severity, an unrecognized severity as high; the unverified
// additions are counted apart within the total; Known is always true.
func TestTallyOpenFindings(t *testing.T) {
	t.Parallel()

	statuses := []struct {
		status reviewpost.FindingStatus
		counts bool
	}{
		{reviewpost.FindingStatusOpen, true},
		{reviewpost.FindingStatusFixRecorded, true},
		{reviewpost.FindingStatusRebutted, false},
		{reviewpost.FindingStatusFixPending, false},
		{reviewpost.FindingStatusFixOpen, false},
		{reviewpost.FindingStatusFixMerged, false},
		{reviewpost.FindingStatusFixApplied, false},
	}
	severities := []struct {
		severity review.RiskLevel
		want     review.OpenFindings
	}{
		{review.RiskLevelLow, review.OpenFindings{Known: true, Low: 1}},
		{review.RiskLevelMedium, review.OpenFindings{Known: true, Medium: 1}},
		{review.RiskLevelHigh, review.OpenFindings{Known: true, High: 1}},
		{"", review.OpenFindings{Known: true, High: 1}},
		{"critical", review.OpenFindings{Known: true, High: 1}},
	}
	sources := []struct {
		name       string
		source     reviewpost.FindingSource
		check      reviewpost.AdditionCheck
		unverified bool
	}{
		{"no source recorded", "", "", false},
		{"primary", reviewpost.FindingSourcePrimary, "", false},
		{"checked addition", reviewpost.FindingSourceCounterReview, reviewpost.AdditionChecked, false},
		{"addition not found", reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound, true},
		{"addition unconfirmed", reviewpost.FindingSourceCounterReview, reviewpost.AdditionUnconfirmed, true},
		{"addition with no check", reviewpost.FindingSourceCounterReview, "", true},
	}
	for _, st := range statuses {
		for _, sv := range severities {
			for _, so := range sources {
				name := string(st.status) + "/" + string(sv.severity) + "/" + so.name
				got := reviewpost.TallyOpenFindings([]reviewpost.StoredFinding{stored("a", st.status, sv.severity, so.source, so.check)}, reviewpost.LiveEra{})
				want := reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true}}
				if st.counts {
					want.Open = sv.want
					if so.unverified {
						want.UnverifiedAdditions = 1
					}
				}
				if got != want {
					t.Errorf("%s: TallyOpenFindings() = %+v, want %+v", name, got, want)
				}
				if wantBlocking := map[bool]int{true: 1, false: 0}[st.counts]; got.Blocking() != wantBlocking {
					t.Errorf("%s: Blocking() = %d, want %d", name, got.Blocking(), wantBlocking)
				}
			}
		}
	}

	t.Run("no rows is a count of nothing, still read", func(t *testing.T) {
		got := reviewpost.TallyOpenFindings(nil, reviewpost.LiveEra{})
		if want := (reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true}}); got != want {
			t.Errorf("TallyOpenFindings(nil) = %+v, want %+v", got, want)
		}
	})
	t.Run("rows add up by tier", func(t *testing.T) {
		got := reviewpost.TallyOpenFindings([]reviewpost.StoredFinding{
			stored("a", reviewpost.FindingStatusOpen, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, ""),
			stored("b", reviewpost.FindingStatusFixRecorded, review.RiskLevelLow, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotRun),
			stored("c", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, "", ""),
			stored("d", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""),
			stored("e", reviewpost.FindingStatusOpen, review.RiskLevelMedium, reviewpost.FindingSourceCounterReview, reviewpost.AdditionChecked),
		}, reviewpost.LiveEra{})

		want := reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, High: 1, Medium: 1, Low: 2}, UnverifiedAdditions: 1}
		if got != want || got.Blocking() != 4 {
			t.Errorf("TallyOpenFindings() = %+v (blocking %d), want %+v (blocking 4)", got, got.Blocking(), want)
		}
	})
}

// TestBuildFindingsView pins what the comment and the class read about the
// findings (§26.1): the tally over every stored row; a reported finding
// the tally does not count marked with its status; every counted stored
// finding the verdict did not report carried over, in store order; and a
// reported finding with no stored row counted as open.
func TestBuildFindingsView(t *testing.T) {
	t.Parallel()

	reportedOpen := reviewpost.Finding{IdentityHash: "r1", Severity: review.RiskLevelLow, FilePath: "a.go", Description: "reported, open"}
	reportedRebutted := reviewpost.Finding{IdentityHash: "r2", Severity: review.RiskLevelHigh, FilePath: "b.go", Description: "reported, rebutted earlier"}
	reportedFixOpen := reviewpost.Finding{IdentityHash: "r3", Severity: review.RiskLevelMedium, FilePath: "c.go", Description: "reported, fix open"}
	rows := []reviewpost.StoredFinding{
		stored("c1", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", ""),
		{Finding: reportedOpen, Status: reviewpost.FindingStatusOpen},
		stored("c2", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, "", ""),
		{Finding: reportedRebutted, Status: reviewpost.FindingStatusRebutted},
		stored("c3", reviewpost.FindingStatusFixRecorded, review.RiskLevelMedium, "", ""),
		{Finding: reportedFixOpen, Status: reviewpost.FindingStatusFixOpen},
	}

	tests := []struct {
		name            string
		reported        []reviewpost.Finding
		stored          []reviewpost.StoredFinding
		wantNotCounted  map[string]reviewpost.FindingStatus
		wantCarriedOver []string
		wantOpen        review.OpenFindings
	}{
		{
			name:     "nothing reported, nothing stored",
			wantOpen: review.OpenFindings{Known: true},
		},
		{
			name:            "a re-review that reported some, with others still open from before",
			reported:        []reviewpost.Finding{reportedOpen, reportedRebutted, reportedFixOpen},
			stored:          rows,
			wantNotCounted:  map[string]reviewpost.FindingStatus{"r2": reviewpost.FindingStatusRebutted, "r3": reviewpost.FindingStatusFixOpen},
			wantCarriedOver: []string{"c1", "c3"},
			wantOpen:        review.OpenFindings{Known: true, High: 1, Medium: 1, Low: 1},
		},
		{
			name:            "a re-review that reported nothing still counts what is open",
			stored:          rows,
			wantCarriedOver: []string{"c1", "r1", "c3"},
			wantOpen:        review.OpenFindings{Known: true, High: 1, Medium: 1, Low: 1},
		},
		{
			name:     "a reported finding with no stored row counts as open",
			reported: []reviewpost.Finding{reportedRebutted},
			wantOpen: review.OpenFindings{Known: true, High: 1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := reviewpost.BuildFindingsView(tc.reported, tc.stored, reviewpost.LiveEra{})
			if !reflect.DeepEqual(view.Reported, tc.reported) {
				t.Errorf("Reported = %+v, want %+v", view.Reported, tc.reported)
			}
			if len(view.NotCounted) != 0 || len(tc.wantNotCounted) != 0 {
				if !reflect.DeepEqual(view.NotCounted, tc.wantNotCounted) {
					t.Errorf("NotCounted = %v, want %v", view.NotCounted, tc.wantNotCounted)
				}
			}
			var carried []string
			for _, f := range view.CarriedOver {
				carried = append(carried, f.IdentityHash)
			}
			if !reflect.DeepEqual(carried, tc.wantCarriedOver) {
				t.Errorf("CarriedOver = %v, want %v", carried, tc.wantCarriedOver)
			}
			if view.Tally.Open != tc.wantOpen {
				t.Errorf("Tally.Open = %+v, want %+v", view.Tally.Open, tc.wantOpen)
			}
		})
	}
}

// TestInLiveEra pins the live era's one function (§30.8, §26.1): after a
// promotion, only a finding a live verdict published at or after it
// (LiveSeenAt) is kept -- a finding only shadow (or only suppressed
// verdicts) saw, or last sighted live before the promotion, is dropped --
// and nothing is rewritten: a stored rebuttal stands as stored, the store
// having cleared any from before the era when a live sighting brought its
// finding in. With no fence every row is kept as stored.
func TestInLiveEra(t *testing.T) {
	t.Parallel()

	promoted := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	before, after := promoted.Add(-time.Minute), promoted.Add(time.Minute)
	text := "Handled elsewhere."
	row := func(hash string, status reviewpost.FindingStatus, liveSeen time.Time) reviewpost.StoredFinding {
		r := stored(hash, status, review.RiskLevelHigh, "", "")
		r.LiveSeenAt = liveSeen
		if status == reviewpost.FindingStatusRebutted {
			r.RebuttalText = &text
		}
		return r
	}
	rows := []reviewpost.StoredFinding{
		row("never-sighted-live", reviewpost.FindingStatusOpen, time.Time{}),
		row("sighted-before-promotion", reviewpost.FindingStatusOpen, before),
		row("at-promotion", reviewpost.FindingStatusOpen, promoted),
		row("live-open", reviewpost.FindingStatusOpen, after),
		row("live-rebuttal", reviewpost.FindingStatusRebutted, after),
	}

	got := reviewpost.InLiveEra(rows, reviewpost.LiveEra{Since: promoted})
	if want := []reviewpost.StoredFinding{rows[2], rows[3], rows[4]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("InLiveEra() = %+v, want the three rows a live verdict sighted at or after the promotion, as stored", got)
	}
	if all := reviewpost.InLiveEra(rows, reviewpost.LiveEra{}); !reflect.DeepEqual(all, rows) {
		t.Errorf("InLiveEra() with no fence = %+v, want every row as stored", all)
	}
}

// TestTallyAndView_LiveEra proves the tally and the findings view read
// through the era: after a promotion, an open finding no live verdict has
// published is neither counted nor carried over, while one a live verdict
// published again counts; and with no fence -- a shadow verdict, or a
// repository in shadow -- every open finding counts.
func TestTallyAndView_LiveEra(t *testing.T) {
	t.Parallel()

	promoted := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	era := reviewpost.LiveEra{Since: promoted}
	shadowOnly := stored("shadow-only", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", "")
	if got := reviewpost.TallyOpenFindings([]reviewpost.StoredFinding{shadowOnly}, era); got.Blocking() != 0 {
		t.Errorf("tally of a finding no live verdict published = %+v, want nothing", got)
	}
	if view := reviewpost.BuildFindingsView(nil, []reviewpost.StoredFinding{shadowOnly}, era); len(view.CarriedOver) != 0 || view.Tally.Blocking() != 0 {
		t.Errorf("view of a finding no live verdict published = carried %d, tally %+v; want neither", len(view.CarriedOver), view.Tally)
	}
	if got := reviewpost.TallyOpenFindings([]reviewpost.StoredFinding{shadowOnly}, reviewpost.LiveEra{}); got.Blocking() != 1 {
		t.Errorf("tally of the same finding with no fence = %+v, want it counted", got)
	}

	sightedLive := shadowOnly
	sightedLive.LiveSeenAt = promoted.Add(time.Minute)
	if view := reviewpost.BuildFindingsView([]reviewpost.Finding{sightedLive.Finding}, []reviewpost.StoredFinding{sightedLive}, era); view.Tally.Open.High != 1 {
		t.Errorf("a finding a live verdict published: tally %+v, want it counted", view.Tally)
	}
	carried := shadowOnly
	carried.IdentityHash = "carried"
	carried.LiveSeenAt = promoted.Add(time.Second)
	if view := reviewpost.BuildFindingsView(nil, []reviewpost.StoredFinding{shadowOnly, carried}, era); len(view.CarriedOver) != 1 || view.CarriedOver[0].IdentityHash != "carried" {
		t.Errorf("carried over = %+v, want only the finding sighted live", view.CarriedOver)
	}
}
