package reviewverdict

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// TestInsert_RefusesBeforeTouchingTheStore pins the refusals Insert makes
// before it reads a setting or writes a row, which is why nil stores are
// enough here: a verdict with no head sha, the server-only
// review.CounterReviewUncorroborated offered as the reviewer's own
// counter_review (§26.1), and a header (§26.1 item 1) that would store a
// why-line with no assessment, or blockers whose assessment computed a
// class other than the one stored. That the refusals name those cases
// alone is pinned where Insert really writes: every integration test that
// posts a done or skipped verdict, or a header from the assessment that
// computed its class (insert_integration_test.go, httpapi's reviewverdict
// tests), would fail if it refused any other.
func TestInsert_RefusesBeforeTouchingTheStore(t *testing.T) {
	needsHuman := review.ComputeShippable(review.RiskLevelLow, review.TestsCoverageStateInsufficient, review.PremiseStateOK, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone)
	tests := []struct {
		name          string
		headSHA       string
		counterReview review.CounterReviewStatus
		shippable     review.Shippable
		header        Header
		wantRefusal   string
	}{
		{"no head sha", "", review.CounterReviewDone, "", Header{}, "no known head sha"},
		{"the server-only uncorroborated state as the reviewer's report", "abc123", review.CounterReviewUncorroborated, "", Header{}, "server-only counter-review state"},
		{"a why-line with no assessment", "abc123", review.CounterReviewDone, review.ShippableAuto, Header{WhyLine: "Looks fine."}, "why-line without the assessment"},
		{"blockers of an assessment that computed another class", "abc123", review.CounterReviewDone, review.ShippableAuto, Header{WhyLine: "Coverage is thin.", Assessment: needsHuman}, "different class"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Insert(context.Background(), nil, nil, false, "acme/widgets", 7, tc.headSHA, pgtype.UUID{},
				review.Verdict{Shippable: tc.shippable}, reviewpost.Digest{}, reviewtriage.DepthDeep, tc.counterReview, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{},
				nil, nil, "", false, reviewverdict.Context{}, pgtype.UUID{}, reviewverdict.CounterReviewRecord{}, tc.header)
			if err == nil || !strings.Contains(err.Error(), tc.wantRefusal) {
				t.Fatalf("Insert() error = %v, want a refusal mentioning %q", err, tc.wantRefusal)
			}
		})
	}
}

// TestHeaderColumns pins what Insert stores for a header (§26.1 item 1):
// two NULLs for the zero Header, "not recorded"; and for an assessed one,
// the why-line as reviewpost.SanitizeWhyLine gives it beside the blockers
// of that same assessment -- an empty JSON array, never null, for an auto
// verdict, so it reads back as recorded with nothing above auto.
func TestHeaderColumns(t *testing.T) {
	assess := func(risk review.RiskLevel, coverage review.TestsCoverageState) review.ShippableAssessment {
		return review.ComputeShippable(risk, coverage, review.PremiseStateOK, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone)
	}
	tests := []struct {
		name         string
		header       Header
		class        review.Shippable
		wantWhyLine  *string
		wantBlockers string
	}{
		{"zero header: not recorded", Header{}, review.ShippableNeedsHuman, nil, ""},
		{"auto: the why-line and an empty list", Header{WhyLine: "  Bumps a patch version.\n", Assessment: assess(review.RiskLevelLow, review.TestsCoverageStateAdequate)}, review.ShippableAuto, ptr("Bumps a patch version."), `[]`},
		{"held by a coverage gap: that blocker", Header{WhyLine: "Coverage is thin <here>.", Assessment: assess(review.RiskLevelLow, review.TestsCoverageStateInsufficient)}, review.ShippableNeedsHuman, ptr("Coverage is thin &lt;here&gt;."), `[{"input":"tests_coverage","value":"insufficient","level":"needs_human"}]`},
		{"two inputs at one level: both, in order", Header{WhyLine: "Risky.", Assessment: assess(review.RiskLevelMedium, review.TestsCoverageStateInsufficient)}, review.ShippableNeedsHuman, ptr("Risky."), `[{"input":"risk_level","value":"medium","level":"needs_human"},{"input":"tests_coverage","value":"insufficient","level":"needs_human"}]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			whyLine, blockers, err := tc.header.columns(tc.class)
			if err != nil {
				t.Fatalf("columns() error = %v", err)
			}
			if (whyLine == nil) != (tc.wantWhyLine == nil) || (whyLine != nil && *whyLine != *tc.wantWhyLine) {
				t.Errorf("why_line = %v, want %v", deref(whyLine), deref(tc.wantWhyLine))
			}
			if string(blockers) != tc.wantBlockers {
				t.Errorf("shippable_blockers = %q, want %q", blockers, tc.wantBlockers)
			}
			if tc.wantBlockers == "" && blockers != nil {
				t.Errorf("shippable_blockers = %q, want NULL", blockers)
			}
		})
	}
}

// TestReadoutHeaderFromRow pins how a stored header reads back (§26.1 item
// 1): NULL columns as not recorded, never as an empty why-line or an empty
// blocker list; an empty array as recorded with no blocker; and a list that
// does not decode as a JSON array as not recorded, never as empty.
func TestReadoutHeaderFromRow(t *testing.T) {
	tests := []struct {
		name             string
		whyLine          *string
		blockers         []byte
		wantWhyRecorded  bool
		wantBlkRecorded  bool
		wantBlockerCount int
	}{
		{"both NULL: a verdict stored before the columns", nil, nil, false, false, 0},
		{"auto: recorded, no blocker", ptr("Fine."), []byte(`[]`), true, true, 0},
		{"one blocker", ptr("Thin."), []byte(`[{"input":"tests_coverage","value":"insufficient","level":"needs_human"}]`), true, true, 1},
		{"a JSON null reads as not recorded", ptr("Thin."), []byte(`null`), true, false, 0},
		{"an undecodable list reads as not recorded", ptr("Thin."), []byte(`{"input":"x"}`), true, false, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := recordFromRow(sqlcgen.ReviewVerdict{WhyLine: tc.whyLine, ShippableBlockers: tc.blockers}).Header
			if h.WhyLineRecorded != tc.wantWhyRecorded || (tc.whyLine != nil && h.WhyLine != *tc.whyLine) {
				t.Errorf("why-line = (%q, recorded %v), want (%v, recorded %v)", h.WhyLine, h.WhyLineRecorded, deref(tc.whyLine), tc.wantWhyRecorded)
			}
			if h.BlockersRecorded != tc.wantBlkRecorded || len(h.Blockers) != tc.wantBlockerCount {
				t.Errorf("blockers = (%v, recorded %v), want %d, recorded %v", h.Blockers, h.BlockersRecorded, tc.wantBlockerCount, tc.wantBlkRecorded)
			}
		})
	}
}

func ptr(s string) *string { return &s }

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// TestReportedRiskLevelFromRow pins how a stored verdict's reported risk
// reads back (§26.2 as amended): the column when it is set, and risk_level for a
// NULL -- a row written before 000187, when the two were the same value --
// never the empty RiskLevel.
func TestReportedRiskLevelFromRow(t *testing.T) {
	str := func(s string) *string { return &s }
	tests := []struct {
		name     string
		risk     string
		reported *string
		want     review.RiskLevel
	}{
		{"raised: the column holds the reviewer's own", "high", str("low"), review.RiskLevelLow},
		{"unraised: both equal", "medium", str("medium"), review.RiskLevelMedium},
		{"NULL reads as risk_level", "medium", nil, review.RiskLevelMedium},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordFromRow(sqlcgen.ReviewVerdict{RiskLevel: tc.risk, ReportedRiskLevel: tc.reported})
			if rec.Verdict.ReportedRiskLevel != tc.want {
				t.Errorf("ReportedRiskLevel = %q, want %q", rec.Verdict.ReportedRiskLevel, tc.want)
			}
			if rec.Verdict.RiskLevel != review.RiskLevel(tc.risk) {
				t.Errorf("RiskLevel = %q, want %q", rec.Verdict.RiskLevel, tc.risk)
			}
		})
	}
}
