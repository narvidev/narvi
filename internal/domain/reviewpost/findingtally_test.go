package reviewpost_test

import (
	"reflect"
	"testing"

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
// additions are counted apart within the total; a rebutted finding is in
// no count and listed apart, by identity, as dismissed; Known is always
// true.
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
		{reviewpost.FindingStatusFixed, false},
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
				got := reviewpost.TallyOpenFindings([]reviewpost.StoredFinding{stored("a", st.status, sv.severity, so.source, so.check)})
				want := reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true}}
				if st.counts {
					want.Open = sv.want
					if so.unverified {
						want.UnverifiedAdditions = 1
					}
				}
				if st.status == reviewpost.FindingStatusRebutted {
					want.Dismissed = []string{"a"}
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: TallyOpenFindings() = %+v, want %+v", name, got, want)
				}
				if wantBlocking := map[bool]int{true: 1, false: 0}[st.counts]; got.Blocking() != wantBlocking {
					t.Errorf("%s: Blocking() = %d, want %d", name, got.Blocking(), wantBlocking)
				}
			}
		}
	}

	t.Run("no rows is a count of nothing, still read", func(t *testing.T) {
		got := reviewpost.TallyOpenFindings(nil)
		if want := (reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true}}); !reflect.DeepEqual(got, want) {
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
		})
		want := reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, High: 1, Medium: 1, Low: 2}, UnverifiedAdditions: 1, Dismissed: []string{"c"}}
		if !reflect.DeepEqual(got, want) || got.Blocking() != 4 {
			t.Errorf("TallyOpenFindings() = %+v (blocking %d), want %+v (blocking 4)", got, got.Blocking(), want)
		}
	})
}

// TestTallyOpenFindings_ByStanding pins the tally's split by standing (§26.1):
// a suggestion (a coverage finding rated low) and an optional finding
// count nowhere, a coverage finding rated anything else counts like any
// other, a finding
// resting on what the reviewer could not read counts apart by its
// severity, and the unverified additions are counted among the author's
// blocking count only, so the inbox's displayed count never goes negative.
func TestTallyOpenFindings_ByStanding(t *testing.T) {
	t.Parallel()

	coverage := reviewpost.SentinelKindCoverage
	notRead := &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadExternalService, Reference: "https://billing.example.com"}
	with := func(f reviewpost.StoredFinding, edit func(*reviewpost.StoredFinding)) reviewpost.StoredFinding {
		edit(&f)
		return f
	}
	tests := []struct {
		name string
		rows []reviewpost.StoredFinding
		want reviewpost.OpenFindingTally
	}{
		{
			name: "low coverage findings, rubric or not, count nowhere",
			rows: []reviewpost.StoredFinding{
				with(stored("a", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
				with(stored("b", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage; f.SeverityRubric = 1 }),
				with(stored("c", reviewpost.FindingStatusFixRecorded, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true}},
		},
		{
			name: "coverage findings rated above low, or unrecognized, count like any other",
			rows: []reviewpost.StoredFinding{
				with(stored("a", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", ""), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage; f.SeverityRubric = 1 }),
				with(stored("b", reviewpost.FindingStatusFixRecorded, review.RiskLevelHigh, "", ""), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
				with(stored("c", reviewpost.FindingStatusOpen, "critical", "", ""), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, High: 2, Medium: 1}},
		},
		{
			name: "an unverified low coverage addition is not an unverified addition of the count; a high one is",
			rows: []reviewpost.StoredFinding{
				with(stored("a", reviewpost.FindingStatusOpen, review.RiskLevelLow, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
				with(stored("b", reviewpost.FindingStatusOpen, review.RiskLevelHigh, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, High: 1}, UnverifiedAdditions: 1},
		},
		{
			name: "could-not-read findings count apart, by severity, an unverified one not among the additions",
			rows: []reviewpost.StoredFinding{
				with(stored("a", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", ""), func(f *reviewpost.StoredFinding) { f.CouldNotRead = notRead }),
				with(stored("b", reviewpost.FindingStatusFixRecorded, review.RiskLevelLow, reviewpost.FindingSourceCounterReview, reviewpost.AdditionUnconfirmed), func(f *reviewpost.StoredFinding) { f.CouldNotRead = notRead }),
				with(stored("c", reviewpost.FindingStatusOpen, "critical", "", ""), func(f *reviewpost.StoredFinding) { f.CouldNotRead = notRead }),
				with(stored("d", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, "", ""), func(f *reviewpost.StoredFinding) { f.CouldNotRead = notRead }),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, CouldNotRead: review.SeverityCounts{High: 2, Low: 1}}, Dismissed: []string{"d"}},
		},
		{
			name: "a rubric-rated low is optional; one rated before, or once rated higher, blocks",
			rows: []reviewpost.StoredFinding{
				with(stored("a", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SeverityRubric = 1 }),
				stored("b", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""),
				with(stored("c", reviewpost.FindingStatusOpen, review.RiskLevelLow, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound), func(f *reviewpost.StoredFinding) { f.SeverityRubric = 1; f.RubricBlocking = true }),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, Low: 2}, UnverifiedAdditions: 1},
		},
		{
			name: "every standing at once",
			rows: []reviewpost.StoredFinding{
				stored("blocking", reviewpost.FindingStatusOpen, review.RiskLevelMedium, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound),
				with(stored("suggestion", reviewpost.FindingStatusOpen, review.RiskLevelLow, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
				with(stored("could-not-read", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", ""), func(f *reviewpost.StoredFinding) { f.CouldNotRead = notRead }),
				with(stored("optional", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SeverityRubric = 1 }),
				stored("resolved", reviewpost.FindingStatusFixApplied, review.RiskLevelHigh, "", ""),
				stored("dismissed", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, "", ""),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, Medium: 1, CouldNotRead: review.SeverityCounts{Medium: 1}}, UnverifiedAdditions: 1, Dismissed: []string{"dismissed"}},
		},
		{
			name: "dismissed findings are listed in the store's order, whatever their severity, kind or source",
			rows: []reviewpost.StoredFinding{
				with(stored("d2", reviewpost.FindingStatusRebutted, review.RiskLevelMedium, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
				stored("open", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", ""),
				stored("d1", reviewpost.FindingStatusRebutted, "critical", "", ""),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, High: 1}, Dismissed: []string{"d2", "d1"}},
		},
		{
			name: "a rebutted finding that held nothing open is not dismissed: an optional finding, a suggestion",
			rows: []reviewpost.StoredFinding{
				with(stored("optional", reviewpost.FindingStatusRebutted, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SeverityRubric = 2 }),
				with(stored("suggestion", reviewpost.FindingStatusRebutted, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SentinelKind = &coverage }),
				with(stored("sticky", reviewpost.FindingStatusRebutted, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SeverityRubric = 2; f.RubricBlocking = true }),
			},
			want: reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true}, Dismissed: []string{"sticky"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := reviewpost.TallyOpenFindings(tc.rows)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("TallyOpenFindings() = %+v, want %+v", got, tc.want)
			}
			if got.UnverifiedAdditions > got.Blocking() {
				t.Errorf("UnverifiedAdditions %d > Blocking %d: the displayed count would go negative", got.UnverifiedAdditions, got.Blocking())
			}
		})
	}
}

// TestBuildFindingsView pins what the comment and the class read about the
// findings (§26.1): the tally over every stored row; a reported
// finding outside the author's blocking count marked with its standing;
// every stored finding that still holds the pull request (blocking, or
// resting on what the reviewer could not read) the verdict did not report
// carried over, in store order; and a reported finding with no stored row
// counted as open, by its own kind.
func TestBuildFindingsView(t *testing.T) {
	t.Parallel()

	reportedOpen := reviewpost.Finding{IdentityHash: "r1", Severity: review.RiskLevelLow, FilePath: "a.go", Description: "reported, open"}
	reportedRebutted := reviewpost.Finding{IdentityHash: "r2", Severity: review.RiskLevelHigh, FilePath: "b.go", Description: "reported, rebutted earlier"}
	reportedFixOpen := reviewpost.Finding{IdentityHash: "r3", Severity: review.RiskLevelMedium, FilePath: "c.go", Description: "reported, fix open"}
	coverage := reviewpost.SentinelKindCoverage
	reportedCoverage := reviewpost.Finding{IdentityHash: "r4", SentinelKind: &coverage, Severity: review.RiskLevelLow, FilePath: "d_test.go", Description: "a test that may help"}
	notRead := &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadDependencySource, Reference: "example.com/lib@v1.2.0"}
	reportedNotRead := reviewpost.Finding{IdentityHash: "r5", Severity: review.RiskLevelHigh, FilePath: "e.go", Description: "rests on a dependency", CouldNotRead: notRead}
	reportedOptional := reviewpost.Finding{IdentityHash: "r6", Severity: review.RiskLevelLow, FilePath: "f.go", Description: "an optional nit"}
	carriedNotRead := stored("c4", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", "")
	carriedNotRead.CouldNotRead = notRead
	carriedCoverage := stored("c5", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", "")
	carriedCoverage.SentinelKind = &coverage
	mixed := []reviewpost.StoredFinding{
		{Finding: reportedCoverage, Status: reviewpost.FindingStatusOpen},
		{Finding: reportedNotRead, Status: reviewpost.FindingStatusOpen},
		{Finding: reportedOptional, Status: reviewpost.FindingStatusOpen, SeverityRubric: 1},
		carriedNotRead,
		carriedCoverage,
		stored("c6", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", ""),
	}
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
		wantNotCounted  map[string]reviewpost.Standing
		wantCarriedOver []string
		wantOpen        review.OpenFindings
		wantDismissed   []string
	}{
		{
			name:     "nothing reported, nothing stored",
			wantOpen: review.OpenFindings{Known: true},
		},
		{
			name:            "a re-review that reported some, with others still open from before",
			reported:        []reviewpost.Finding{reportedOpen, reportedRebutted, reportedFixOpen},
			stored:          rows,
			wantNotCounted:  map[string]reviewpost.Standing{"r2": reviewpost.StandingDismissed, "r3": reviewpost.StandingResolved},
			wantCarriedOver: []string{"c1", "c3"},
			wantOpen:        review.OpenFindings{Known: true, High: 1, Medium: 1, Low: 1},
			wantDismissed:   []string{"c2", "r2"},
		},
		{
			name:            "a re-review that reported nothing still counts what is open",
			stored:          rows,
			wantCarriedOver: []string{"c1", "r1", "c3"},
			wantOpen:        review.OpenFindings{Known: true, High: 1, Medium: 1, Low: 1},
			wantDismissed:   []string{"c2", "r2"},
		},
		{
			name:     "a reported finding with no stored row counts as open",
			reported: []reviewpost.Finding{reportedRebutted},
			wantOpen: review.OpenFindings{Known: true, High: 1},
		},
		{
			name:           "a reported coverage finding with no stored row is a suggestion, by its kind",
			reported:       []reviewpost.Finding{reportedCoverage},
			wantNotCounted: map[string]reviewpost.Standing{"r4": reviewpost.StandingSuggestion},
			wantOpen:       review.OpenFindings{Known: true},
		},
		{
			name:     "suggestions, optional and could-not-read findings leave the author's count; could-not-read ones are carried over",
			reported: []reviewpost.Finding{reportedCoverage, reportedNotRead, reportedOptional},
			stored:   mixed,
			wantNotCounted: map[string]reviewpost.Standing{
				"r4": reviewpost.StandingSuggestion,
				"r5": reviewpost.StandingCouldNotRead,
				"r6": reviewpost.StandingOptional,
			},
			wantCarriedOver: []string{"c4", "c6"},
			wantOpen:        review.OpenFindings{Known: true, Medium: 1, CouldNotRead: review.SeverityCounts{High: 1, Medium: 1}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := reviewpost.BuildFindingsView(tc.reported, tc.stored)
			if !reflect.DeepEqual(view.Reported, tc.reported) {
				t.Errorf("Reported = %+v, want %+v", view.Reported, tc.reported)
			}
			if len(view.NotCounted) != 0 || len(tc.wantNotCounted) != 0 {
				got := make(map[string]reviewpost.Standing, len(view.NotCounted))
				for hash, row := range view.NotCounted {
					if row.IdentityHash != hash {
						t.Errorf("NotCounted[%s] holds the row of %s", hash, row.IdentityHash)
					}
					got[hash] = row.Standing()
				}
				if !reflect.DeepEqual(got, tc.wantNotCounted) {
					t.Errorf("NotCounted standings = %v, want %v", got, tc.wantNotCounted)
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
			if !reflect.DeepEqual(view.Tally.Dismissed, tc.wantDismissed) {
				t.Errorf("Tally.Dismissed = %v, want %v", view.Tally.Dismissed, tc.wantDismissed)
			}
		})
	}
}

// TestFindingsView_ForLiveDelivery pins the display rule (§30.8): for a
// live delivery, a carried-over finding no live verdict has reported leaves
// the quoted list and is counted by severity instead (an unrecognized one as
// high); one a live verdict reported stays quoted; the tally -- the class,
// its blocker count, the label -- is unchanged, and nothing is withheld from
// a shadow delivery.
func TestFindingsView_ForLiveDelivery(t *testing.T) {
	t.Parallel()

	quoted := stored("quoted", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", "")
	quoted.LiveReported = true
	rows := []reviewpost.StoredFinding{
		stored("shadow-high", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", ""),
		quoted,
		stored("shadow-low", reviewpost.FindingStatusFixRecorded, review.RiskLevelLow, "", ""),
		stored("shadow-unknown", reviewpost.FindingStatusOpen, "", "", ""),
	}
	view := reviewpost.BuildFindingsView(nil, rows)
	if len(view.CarriedOver) != 4 || view.Withheld.High+view.Withheld.Medium+view.Withheld.Low != 0 {
		t.Fatalf("shadow view = carried %d, withheld %+v; want all four quoted, nothing withheld", len(view.CarriedOver), view.Withheld)
	}
	live := view.ForLiveDelivery()
	if len(live.CarriedOver) != 1 || live.CarriedOver[0].IdentityHash != "quoted" {
		t.Errorf("live view quotes %+v, want only the finding a live verdict reported", live.CarriedOver)
	}
	if want := (review.OpenFindings{Known: true, High: 2, Low: 1}); live.Withheld != want {
		t.Errorf("live view withholds %+v, want %+v", live.Withheld, want)
	}
	if !reflect.DeepEqual(live.Tally, view.Tally) || live.Tally.Blocking() != 4 {
		t.Errorf("live view tally = %+v, want the shadow view's, every open finding counted", live.Tally)
	}
}
