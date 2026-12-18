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
	rows []sqlcgen.ReviewFinding
	err  error
	got  []any
}

func (f *fakeFindingsReader) ListAllForPR(_ context.Context, repoFullName string, prNumber int32) ([]sqlcgen.ReviewFinding, error) {
	f.got = append(f.got, repoFullName, prNumber)
	return f.rows, f.err
}

// TestStoredFindingsFromRows pins the row conversion the shared tally reads
// through: every column it needs carried over, NULLs read as zero values.
func TestStoredFindingsFromRows(t *testing.T) {
	str := func(s string) *string { return &s }
	line := int32(7)
	rows := []sqlcgen.ReviewFinding{
		{IdentityHash: "h1", SentinelKind: str("coverage"), Severity: "medium", FilePath: "a.go", Line: &line, Description: "d1", SuggestedFix: str("fix"), Status: "fix_recorded", ReportedSource: str("counter_review"), AdditionCheck: str("not_found")},
		{IdentityHash: "h2", Severity: "high", FilePath: "b.go", Description: "d2", Status: "open"},
	}
	got := StoredFindingsFromRows(rows)
	kind := reviewpost.SentinelKindCoverage
	wantLine := 7
	fix := "fix"
	want := []reviewpost.StoredFinding{
		{Finding: reviewpost.Finding{IdentityHash: "h1", SentinelKind: &kind, Severity: review.RiskLevelMedium, FilePath: "a.go", Line: &wantLine, Description: "d1", SuggestedFix: &fix, Source: reviewpost.FindingSourceCounterReview, AdditionCheck: reviewpost.AdditionNotFound}, Status: reviewpost.FindingStatusFixRecorded},
		{Finding: reviewpost.Finding{IdentityHash: "h2", Severity: review.RiskLevelHigh, FilePath: "b.go", Description: "d2"}, Status: reviewpost.FindingStatusOpen},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("StoredFindingsFromRows() = %+v, want %+v", got, want)
	}
}

// TestCountOpenFindings proves the live count is the shared tally over
// every row of the pull request it was asked for, and that a failed read
// is returned, never a count of zero.
func TestCountOpenFindings(t *testing.T) {
	reader := &fakeFindingsReader{rows: []sqlcgen.ReviewFinding{
		{IdentityHash: "a", Severity: "high", Status: "open"},
		{IdentityHash: "b", Severity: "low", Status: "rebutted"},
		{IdentityHash: "c", Severity: "medium", Status: "fix_recorded"},
	}}
	got, err := CountOpenFindings(context.Background(), reader, "o/r", 9)
	if err != nil {
		t.Fatalf("CountOpenFindings() error = %v", err)
	}
	if want := (reviewpost.OpenFindingTally{Open: review.OpenFindings{Known: true, High: 1, Medium: 1}, Dismissed: []string{"b"}}); !reflect.DeepEqual(got, want) {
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

// TestStoredFindingsFromRows_SeverityRubric pins the two columns the
// standing reads for a low finding (§26.1): the rubric version and the
// sticky flag are carried as stored, and a row at their defaults (written
// before migrations/000204, or by a binary that never named them) reads as
// rated before the rubric, so its low severity keeps blocking.
func TestStoredFindingsFromRows_SeverityRubric(t *testing.T) {
	got := StoredFindingsFromRows([]sqlcgen.ReviewFinding{
		{IdentityHash: "rated", Severity: "low", Status: "open", SeverityRubric: 1},
		{IdentityHash: "sticky", Severity: "low", Status: "open", SeverityRubric: 1, RubricBlocking: true},
		{IdentityHash: "before", Severity: "low", Status: "open"},
	})
	if len(got) != 3 {
		t.Fatalf("got %d rows, want 3", len(got))
	}
	for i, want := range []struct {
		rubric   int
		blocking bool
		standing reviewpost.Standing
	}{
		{1, false, reviewpost.StandingOptional},
		{1, true, reviewpost.StandingBlocking},
		{0, false, reviewpost.StandingBlocking},
	} {
		if got[i].SeverityRubric != want.rubric || got[i].RubricBlocking != want.blocking || got[i].Standing() != want.standing {
			t.Errorf("%s: rubric %d, blocking %v, standing %q; want %d, %v, %q", got[i].IdentityHash, got[i].SeverityRubric, got[i].RubricBlocking, got[i].Standing(), want.rubric, want.blocking, want.standing)
		}
	}
}

// TestStoredFindingsFromRows_LiveReported pins the display flag: a row a
// live verdict reported (live_seen_at set) reads LiveReported, a NULL does
// not.
func TestStoredFindingsFromRows_LiveReported(t *testing.T) {
	got := StoredFindingsFromRows([]sqlcgen.ReviewFinding{
		{IdentityHash: "live", Status: "open", LiveSeenAt: pgtype.Timestamptz{Time: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Valid: true}},
		{IdentityHash: "shadow", Status: "open"},
	})
	if len(got) != 2 || !got[0].LiveReported || got[1].LiveReported {
		t.Errorf("LiveReported = %v, %v; want true, false", got[0].LiveReported, got[1].LiveReported)
	}
}
