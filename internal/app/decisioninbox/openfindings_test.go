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
	finding := func(status string, source, check *string) sqlcgen.ReviewFinding {
		return sqlcgen.ReviewFinding{Status: status, Severity: "low", ReportedSource: source, AdditionCheck: check}
	}
	tests := []struct {
		name           string
		rows           []sqlcgen.ReviewFinding
		wantBlocking   int
		wantUnverified int
		wantDisplayed  int
		wantCNR        int
	}{
		{
			name: "findings resting on what the reviewer could not read are counted apart, never in the author's count",
			rows: []sqlcgen.ReviewFinding{
				{Status: "open", Severity: "high", CouldNotReadKind: str("dependency_source"), CouldNotReadReference: str("example.com/lib@v1")},
				{Status: "open", Severity: "low", CouldNotReadKind: str("runtime_setting"), CouldNotReadReference: str("LIMIT"), ReportedSource: str("counter_review"), AdditionCheck: str("not_found")},
				{Status: "rebutted", Severity: "high", CouldNotReadKind: str("external_service"), CouldNotReadReference: str("https://x.example.com")},
				finding("open", str("primary"), nil),
			},
			wantBlocking: 1, wantUnverified: 0, wantDisplayed: 1, wantCNR: 2,
		},
		{"no findings", nil, 0, 0, 0, 0},
		{
			name: "primary, no source recorded and a checked addition are plain findings",
			rows: []sqlcgen.ReviewFinding{
				finding("open", str("primary"), nil),
				finding("open", nil, nil),
				finding("open", str("counter_review"), str("checked")),
			},
			wantBlocking: 3, wantUnverified: 0, wantDisplayed: 3,
		},
		{
			name: "unverified additions block merge but are counted apart",
			rows: []sqlcgen.ReviewFinding{
				finding("open", str("primary"), nil),
				finding("open", str("counter_review"), str("not_found")),
				finding("fix_recorded", str("counter_review"), str("unconfirmed")),
				finding("open", str("counter_review"), nil),
			},
			wantBlocking: 4, wantUnverified: 3, wantDisplayed: 1,
		},
		{
			name: "only unverified additions: nothing shown as a finding, still blocking",
			rows: []sqlcgen.ReviewFinding{
				finding("open", str("counter_review"), str("not_run")),
			},
			wantBlocking: 1, wantUnverified: 1, wantDisplayed: 0,
		},
		{
			name: "low coverage findings count nowhere, an unverified one included, so nothing is shown below zero",
			rows: []sqlcgen.ReviewFinding{
				{Status: "open", Severity: "low", SentinelKind: str("coverage")},
				{Status: "open", Severity: "low", SentinelKind: str("coverage"), ReportedSource: str("counter_review"), AdditionCheck: str("not_found")},
				finding("open", str("primary"), nil),
			},
			wantBlocking: 1, wantUnverified: 0, wantDisplayed: 1,
		},
		{
			name: "a coverage finding rated above low counts like any other, an unverified one apart",
			rows: []sqlcgen.ReviewFinding{
				{Status: "open", Severity: "high", SentinelKind: str("coverage")},
				{Status: "open", Severity: "medium", SentinelKind: str("coverage"), ReportedSource: str("counter_review"), AdditionCheck: str("not_found")},
			},
			wantBlocking: 2, wantUnverified: 1, wantDisplayed: 1,
		},
		{
			name: "a resolved finding counts nowhere, an unverified addition included",
			rows: []sqlcgen.ReviewFinding{
				finding("rebutted", str("counter_review"), str("not_found")),
				finding("rebutted", str("primary"), nil),
			},
			wantBlocking: 0, wantUnverified: 0, wantDisplayed: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := openFindingCountsFrom(reviewpost.TallyOpenFindings(appreviewverdict.StoredFindingsFromRows(tt.rows)))
			if got.Blocking != tt.wantBlocking || got.UnverifiedAdditions != tt.wantUnverified || got.Displayed() != tt.wantDisplayed || got.CouldNotRead != tt.wantCNR {
				t.Errorf("open finding counts = blocking %d, unverified %d, displayed %d, could not read %d; want %d, %d, %d, %d",
					got.Blocking, got.UnverifiedAdditions, got.Displayed(), got.CouldNotRead, tt.wantBlocking, tt.wantUnverified, tt.wantDisplayed, tt.wantCNR)
			}
		})
	}
}

// TestOpenFindingCounts_EverySeverityBlocks proves the inbox's merge gate
// counts an open finding of every severity, an unrecognized one included,
// when it was rated before the severity rubric -- as every row the store
// holds is until the rubric version is recorded: severity decides the
// class's risk label, never whether such a finding blocks (§26.1,
// docs/DECISIONS.md).
func TestOpenFindingCounts_EverySeverityBlocks(t *testing.T) {
	for _, severity := range []string{"low", "medium", "high", "", "critical"} {
		rows := []sqlcgen.ReviewFinding{{Status: "open", Severity: severity}, {Status: "fix_recorded", Severity: severity}}
		if got := openFindingCountsFrom(reviewpost.TallyOpenFindings(appreviewverdict.StoredFindingsFromRows(rows))); got.Blocking != 2 {
			t.Errorf("severity %q: Blocking = %d, want 2", severity, got.Blocking)
		}
	}
}
