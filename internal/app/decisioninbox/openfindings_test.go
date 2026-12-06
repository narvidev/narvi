package decisioninbox

import (
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestOpenFindingCounts pins the inbox's open-findings split (§26.6's
// amendment) over the shared tally (reviewpost.TallyOpenFindings, whose own
// table is TestTallyOpenFindings in internal/domain/reviewpost, §26.1):
// the merge gate's count (Blocking) takes every finding whose status still
// blocks merge, whatever its severity, unverified additions included, and
// the count the inbox shows leaves those additions out, counting them
// apart -- the same rule as the posted comment, the readout and the Code
// review view.
func TestOpenFindingCounts(t *testing.T) {
	str := func(s string) *string { return &s }
	finding := func(status string, source, check *string) sqlcgen.ListReviewFindingsForPRWithLiveEraRow {
		return sqlcgen.ListReviewFindingsForPRWithLiveEraRow{Status: status, Severity: "low", ReportedSource: source, AdditionCheck: check}
	}
	tests := []struct {
		name           string
		rows           []sqlcgen.ListReviewFindingsForPRWithLiveEraRow
		wantBlocking   int
		wantUnverified int
		wantDisplayed  int
	}{
		{"no findings", nil, 0, 0, 0},
		{
			name: "primary, no source recorded and a checked addition are plain findings",
			rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
				finding("open", str("primary"), nil),
				finding("open", nil, nil),
				finding("open", str("counter_review"), str("checked")),
			},
			wantBlocking: 3, wantUnverified: 0, wantDisplayed: 3,
		},
		{
			name: "unverified additions block merge but are counted apart",
			rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
				finding("open", str("primary"), nil),
				finding("open", str("counter_review"), str("not_found")),
				finding("fix_recorded", str("counter_review"), str("unconfirmed")),
				finding("open", str("counter_review"), nil),
			},
			wantBlocking: 4, wantUnverified: 3, wantDisplayed: 1,
		},
		{
			name: "only unverified additions: nothing shown as a finding, still blocking",
			rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
				finding("open", str("counter_review"), str("not_run")),
			},
			wantBlocking: 1, wantUnverified: 1, wantDisplayed: 0,
		},
		{
			name: "a resolved finding counts nowhere, an unverified addition included",
			rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
				finding("rebutted", str("counter_review"), str("not_found")),
				finding("rebutted", str("primary"), nil),
			},
			wantBlocking: 0, wantUnverified: 0, wantDisplayed: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := openFindingCountsFrom(tallyRows(tt.rows))
			if got.Blocking != tt.wantBlocking || got.UnverifiedAdditions != tt.wantUnverified || got.Displayed() != tt.wantDisplayed {
				t.Errorf("open finding counts = blocking %d, unverified %d, displayed %d; want %d, %d, %d",
					got.Blocking, got.UnverifiedAdditions, got.Displayed(), tt.wantBlocking, tt.wantUnverified, tt.wantDisplayed)
			}
		})
	}
}

// TestOpenFindingCounts_EverySeverityBlocks proves the inbox's merge gate
// counts an open finding of every severity, an unrecognized one included:
// severity decides the class's risk label, never whether a finding blocks
// (§26.1, docs/DECISIONS.md).
func TestOpenFindingCounts_EverySeverityBlocks(t *testing.T) {
	for _, severity := range []string{"low", "medium", "high", "", "critical"} {
		rows := []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{{Status: "open", Severity: severity}, {Status: "fix_recorded", Severity: severity}}
		if got := openFindingCountsFrom(tallyRows(rows)); got.Blocking != 2 {
			t.Errorf("severity %q: Blocking = %d, want 2", severity, got.Blocking)
		}
	}
}

// tallyRows is the inbox's count over rows: the shared conversion, then the
// shared tally in the rows' live era.
func tallyRows(rows []sqlcgen.ListReviewFindingsForPRWithLiveEraRow) reviewpost.OpenFindingTally {
	stored, era := appreviewverdict.StoredFindingsFromRows(rows)
	return reviewpost.TallyOpenFindings(stored, era)
}
