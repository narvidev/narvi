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
// enough here: a verdict with no head sha, and the server-only
// review.CounterReviewUncorroborated offered as the reviewer's own
// counter_review (§26.1). That the refusal names that value alone is
// pinned where Insert really writes: every integration test that posts a
// done or skipped verdict (insert_integration_test.go, httpapi's
// reviewverdict tests) would fail if it refused any other.
func TestInsert_RefusesBeforeTouchingTheStore(t *testing.T) {
	tests := []struct {
		name          string
		headSHA       string
		counterReview review.CounterReviewStatus
		wantRefusal   string
	}{
		{"no head sha", "", review.CounterReviewDone, "no known head sha"},
		{"the server-only uncorroborated state as the reviewer's report", "abc123", review.CounterReviewUncorroborated, "server-only counter-review state"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Insert(context.Background(), nil, nil, false, "acme/widgets", 7, tc.headSHA, pgtype.UUID{},
				review.Verdict{}, reviewpost.Digest{}, reviewtriage.DepthDeep, tc.counterReview, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{},
				nil, nil, "", false, reviewverdict.Context{}, pgtype.UUID{}, reviewverdict.CounterReviewRecord{})
			if err == nil || !strings.Contains(err.Error(), tc.wantRefusal) {
				t.Fatalf("Insert() error = %v, want a refusal mentioning %q", err, tc.wantRefusal)
			}
		})
	}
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
