package reviewverdict

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// fakeFindingsReader serves fixed rows, or an error, for one pull request.
type fakeFindingsReader struct {
	rows []sqlcgen.ListReviewFindingsForPRWithLiveEraRow
	err  error
	got  []any
}

func (f *fakeFindingsReader) ListWithLiveEra(_ context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ListReviewFindingsForPRWithLiveEraRow, error) {
	f.got = append(f.got, repoFullName, prNumber)
	return f.rows, f.err
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// TestStoredFindingsFromRows pins the row conversion the shared tally reads
// through: every column it needs carried over, NULLs read as zero values,
// and the rows' live era -- none for a repository in shadow now.
func TestStoredFindingsFromRows(t *testing.T) {
	str := func(s string) *string { return &s }
	line := int32(7)
	seen := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	promoted := seen.Add(time.Hour)
	rows := []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
		{IdentityHash: "h1", SentinelKind: str("coverage"), Severity: "medium", FilePath: "a.go", Line: &line, Description: "d1", SuggestedFix: str("fix"), Status: "fix_recorded", ReportedSource: str("counter_review"), AdditionCheck: str("not_found"), LastSeenAt: ts(seen), LiveSeenAt: ts(seen), LiveEraSince: ts(promoted)},
		{IdentityHash: "h2", Severity: "high", FilePath: "b.go", Description: "d2", Status: "rebutted", RebuttalText: str("no"), LastSeenAt: ts(seen), LiveEraSince: ts(promoted)},
	}
	got, era := StoredFindingsFromRows(rows)
	kind := reviewpost.SentinelKindCoverage
	wantLine := 7
	fix := "fix"
	want := []reviewpost.StoredFinding{
		{Finding: reviewpost.Finding{IdentityHash: "h1", SentinelKind: &kind, Severity: review.RiskLevelMedium, FilePath: "a.go", Line: &wantLine, Description: "d1", SuggestedFix: &fix, Source: reviewpost.FindingSourceCounterReview, AdditionCheck: reviewpost.AdditionNotFound}, Status: reviewpost.FindingStatusFixRecorded, LiveSeenAt: seen},
		{Finding: reviewpost.Finding{IdentityHash: "h2", Severity: review.RiskLevelHigh, FilePath: "b.go", Description: "d2"}, Status: reviewpost.FindingStatusRebutted, RebuttalText: str("no")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("StoredFindingsFromRows() = %+v, want %+v", got, want)
	}
	if !era.Since.Equal(promoted) {
		t.Errorf("era = %v, want %v", era.Since, promoted)
	}
	if _, era := StoredFindingsFromRows([]sqlcgen.ListReviewFindingsForPRWithLiveEraRow{{IdentityHash: "h3", Status: "open"}}); !era.Since.IsZero() {
		t.Errorf("era for a repository in shadow = %v, want none", era.Since)
	}
}

// TestCountOpenFindings proves the live count is the shared tally over
// every row of the pull request it was asked for, in the repository's live
// era, and that a failed read is returned, never a count of zero.
func TestCountOpenFindings(t *testing.T) {
	promoted := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	before, after := promoted.Add(-time.Hour), promoted.Add(time.Hour)
	reader := &fakeFindingsReader{rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
		{IdentityHash: "a", Severity: "high", Status: "open", LiveSeenAt: ts(after), LiveEraSince: ts(promoted)},
		{IdentityHash: "b", Severity: "low", Status: "rebutted", LiveSeenAt: ts(after), LiveEraSince: ts(promoted)},
		{IdentityHash: "c", Severity: "medium", Status: "fix_recorded", LiveSeenAt: ts(after), LiveEraSince: ts(promoted)},
		{IdentityHash: "d", Severity: "high", Status: "open", LiveSeenAt: ts(before), LastSeenAt: ts(after), LiveEraSince: ts(promoted)},
		{IdentityHash: "e", Severity: "low", Status: "open", LastSeenAt: ts(after), LiveEraSince: ts(promoted)},
	}}
	got, err := CountOpenFindings(context.Background(), reader, "o/r", 9)
	if err != nil {
		t.Fatalf("CountOpenFindings() error = %v", err)
	}
	// a and c count; b was rebutted; d was last sighted live before the
	// era, e only by a suppressed verdict (its last_seen_at moved, its
	// live_seen_at never set).
	if want := (reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, High: 1, Medium: 1}}); got != want {
		t.Errorf("CountOpenFindings() = %+v, want %+v", got, want)
	}
	if want := []any{"o/r", int32(9)}; !reflect.DeepEqual(reader.got, want) {
		t.Errorf("read %v, want %v", reader.got, want)
	}

	failing := &fakeFindingsReader{err: errors.New("boom")}
	if got, err := CountOpenFindings(context.Background(), failing, "o/r", 9); err == nil || got.Open.Known {
		t.Errorf("CountOpenFindings() on a failed read = %+v, %v; want an error and no count", got, err)
	}
}

// TestPreparedEraOf pins the stamp a review turn records for its
// already-answered block (§30.8): the block's era, a shadow stamp when the
// repository was in shadow, and none when the block read no row.
func TestPreparedEraOf(t *testing.T) {
	promoted := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if got := PreparedEraOf(false, reviewpost.LiveEra{Since: promoted}); got != nil {
		t.Errorf("no row read: stamp %+v, want none", got)
	}
	if got := PreparedEraOf(true, reviewpost.LiveEra{}); got == nil || got.LiveSince != nil {
		t.Errorf("rows read in shadow: stamp %+v, want a shadow stamp", got)
	}
	if got := PreparedEraOf(true, reviewpost.LiveEra{Since: promoted}); got == nil || got.LiveSince == nil || !got.LiveSince.Equal(promoted) {
		t.Errorf("rows read live: stamp %+v, want the promotion", got)
	}
}
