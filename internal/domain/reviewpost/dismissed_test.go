package reviewpost_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// decidedAnswers is everything a stored set of findings decides through
// the domain: the tally's counts (the verdict's class and, live, the
// inbox, the Merge click and the auto-merge worker read them), the
// findings the comment carries over and withholds, the reported findings
// it marks as not counted, and the verdict's class, risk, label and
// blockers.
type decidedAnswers struct {
	Open                review.OpenFindings
	UnverifiedAdditions int
	Blocking            int
	CarriedOver         []string
	LiveCarriedOver     []string
	LiveWithheld        review.OpenFindings
	NotCounted          []string
	Shippable           review.Shippable
	RiskLevel           review.RiskLevel
	ReportedRiskLevel   review.RiskLevel
	Label               string
	Blockers            []review.Blocker
}

// decide computes decidedAnswers for a verdict built from in over stored,
// the way the verdict endpoint does (renderBuilt's order).
func decide(in reviewpost.VerdictInput, stored []reviewpost.StoredFinding) (decidedAnswers, []string) {
	view := reviewpost.BuildFindingsView(reviewpost.BuildFindings(in), stored)
	in.OpenFindings = view.Tally.Open
	verdict, assessment := reviewpost.BuildVerdict(in)
	live := view.ForLiveDelivery()
	hashes := func(rows []reviewpost.StoredFinding) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.IdentityHash)
		}
		return out
	}
	var notCounted []string
	for hash := range view.NotCounted {
		notCounted = append(notCounted, hash)
	}
	slices.Sort(notCounted)
	tally := reviewpost.TallyOpenFindings(stored)
	return decidedAnswers{
		Open:                tally.Open,
		UnverifiedAdditions: tally.UnverifiedAdditions,
		Blocking:            tally.Blocking(),
		CarriedOver:         hashes(view.CarriedOver),
		LiveCarriedOver:     hashes(live.CarriedOver),
		LiveWithheld:        live.Withheld,
		NotCounted:          notCounted,
		Shippable:           verdict.Shippable,
		RiskLevel:           verdict.RiskLevel,
		ReportedRiskLevel:   verdict.ReportedRiskLevel,
		Label:               reviewpost.RiskLabel(verdict.RiskLevel),
		Blockers:            assessment.Blockers(),
	}, view.Tally.Dismissed
}

// TestDismissedFindingDecidesAsAResolvedOne proves the dismissed standing
// changes no decision (§26.1): before it, a rebutted finding stood
// resolved, as a finding whose suggested fix was applied still does. For
// each pull request below, the same stored findings with every rebutted
// one in that resolved status instead give the same tally, the same
// carried-over and withheld findings, the same not-counted marks and the
// same verdict class, risk, label and blockers. Only the dismissed list
// tells them apart.
func TestDismissedFindingDecidesAsAResolvedOne(t *testing.T) {
	t.Parallel()

	coverage := reviewpost.SentinelKindCoverage
	notRead := &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadExternalService, Reference: "https://billing.example.com"}
	with := func(f reviewpost.StoredFinding, edit func(*reviewpost.StoredFinding)) reviewpost.StoredFinding {
		edit(&f)
		return f
	}
	reportedHigh := reviewpost.FindingInput{Severity: review.RiskLevelHigh, FilePath: "internal/auth/token.go", Description: "Logs the refresh token.", Source: reviewpost.FindingSourcePrimary}
	restated := reviewpost.BuildFindings(reviewpost.VerdictInput{Findings: []reviewpost.FindingInput{reportedHigh}})[0]

	tests := []struct {
		name     string
		reported []reviewpost.FindingInput
		stored   []reviewpost.StoredFinding
	}{
		{
			name:   "a rebutted high finding, not restated",
			stored: []reviewpost.StoredFinding{stored("high", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, reviewpost.FindingSourcePrimary, "")},
		},
		{
			name:     "a rebutted high finding the verdict restates",
			reported: []reviewpost.FindingInput{reportedHigh},
			stored:   []reviewpost.StoredFinding{{Finding: restated, Status: reviewpost.FindingStatusRebutted, LiveReported: true}},
		},
		{
			name: "a rebutted finding resting on what the reviewer could not read, beside an open one",
			stored: []reviewpost.StoredFinding{
				with(stored("not-read", reviewpost.FindingStatusRebutted, review.RiskLevelHigh, "", ""), func(f *reviewpost.StoredFinding) { f.CouldNotRead = notRead }),
				stored("open", reviewpost.FindingStatusOpen, review.RiskLevelMedium, "", ""),
			},
		},
		{
			name: "a rebutted unverified addition and a rebutted sticky coverage finding, shadow only",
			stored: []reviewpost.StoredFinding{
				stored("addition", reviewpost.FindingStatusRebutted, review.RiskLevelMedium, reviewpost.FindingSourceCounterReview, reviewpost.AdditionNotFound),
				with(stored("coverage", reviewpost.FindingStatusRebutted, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) {
					f.SentinelKind = &coverage
					f.SeverityRubric = 2
					f.RubricBlocking = true
				}),
			},
		},
		{
			name:     "every standing at once, two rebutted",
			reported: []reviewpost.FindingInput{reportedHigh},
			stored: []reviewpost.StoredFinding{
				{Finding: restated, Status: reviewpost.FindingStatusRebutted},
				stored("blocking", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""),
				with(stored("could-not-read", reviewpost.FindingStatusOpen, review.RiskLevelHigh, "", ""), func(f *reviewpost.StoredFinding) { f.CouldNotRead = notRead }),
				with(stored("optional", reviewpost.FindingStatusOpen, review.RiskLevelLow, "", ""), func(f *reviewpost.StoredFinding) { f.SeverityRubric = 2 }),
				stored("recorded", reviewpost.FindingStatusFixRecorded, review.RiskLevelMedium, "", ""),
				stored("rebutted", reviewpost.FindingStatusRebutted, "critical", "", ""),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := validInput()
			in.Findings = tc.reported
			asResolved := make([]reviewpost.StoredFinding, len(tc.stored))
			for i, s := range tc.stored {
				if s.Status == reviewpost.FindingStatusRebutted {
					s.Status = reviewpost.FindingStatusFixApplied
				}
				asResolved[i] = s
			}

			got, dismissed := decide(in, tc.stored)
			want, resolvedDismissed := decide(in, asResolved)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("with the rebutted findings dismissed:\n%+v\nwith them resolved:\n%+v", got, want)
			}
			if len(dismissed) == 0 || len(resolvedDismissed) != 0 {
				t.Errorf("dismissed lists %v and %v; want the rebutted findings, then none", dismissed, resolvedDismissed)
			}
		})
	}
}
