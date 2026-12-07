package reviewcontext_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
)

// fakeFindingsFetcher is a test-only reviewcontext.FindingsFetcher -- no
// real Postgres connection, mirroring fakeFalsePositiveFetcher's own
// established local-fake precedent in this same test package.
type fakeFindingsFetcher struct {
	rows    []sqlcgen.ListReviewFindingsForPRWithLiveEraRow
	listErr error
}

func (f *fakeFindingsFetcher) ListWithLiveEra(_ context.Context, _ string, _ int32) ([]sqlcgen.ListReviewFindingsForPRWithLiveEraRow, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.rows, nil
}

func TestFetchAlreadyAnswered_NilFetcher_ReturnsEmpty(t *testing.T) {
	t.Parallel()

	got, _ := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), nil, "acme/widgets", 7, []string{"a.go"}, false)
	if got != "" {
		t.Errorf("FetchAlreadyAnswered() = %q, want empty for a nil fetcher", got)
	}
}

func TestFetchAlreadyAnswered_FetchErrorDegradesToEmpty(t *testing.T) {
	t.Parallel()

	fetcher := &fakeFindingsFetcher{listErr: errors.New("db exploded")}
	got, _ := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), fetcher, "acme/widgets", 7, []string{"a.go"}, false)
	if got != "" {
		t.Errorf("FetchAlreadyAnswered() = %q, want empty on a fetch error", got)
	}
}

// TestFetchAlreadyAnswered_ThreadsChangedPathsIntoRetirement is this
// Step's own §22.1.2 refinement: FetchAlreadyAnswered forwards its
// changedPaths parameter, unmodified, through to reviewpost.
// RenderAlreadyAnsweredFacts, so a finding whose file has left the
// current diff renders RETIRED end-to-end from a Postgres row through
// this function's own output -- not just at reviewpost's own unit-test
// layer.
func TestFetchAlreadyAnswered_ThreadsChangedPathsIntoRetirement(t *testing.T) {
	t.Parallel()

	fetcher := &fakeFindingsFetcher{
		rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
			{IdentityHash: "abc123", FilePath: "internal/stale.go", Description: "Old finding on a file that left the diff.", Status: "open"},
			{IdentityHash: "def456", FilePath: "internal/live.go", Description: "Finding on a file still in the diff.", Status: "open"},
		},
	}

	got, _ := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), fetcher, "acme/widgets", 7, []string{"internal/live.go"}, false)

	if !strings.Contains(got, "internal/stale.go") || !strings.Contains(got, "internal/live.go") {
		t.Fatalf("FetchAlreadyAnswered() dropped a finding instead of noting retirement; got:\n%s", got)
	}

	var staleLine, liveLine string
	for _, line := range strings.Split(got, "\n") {
		switch {
		case strings.Contains(line, "internal/stale.go"):
			staleLine = line
		case strings.Contains(line, "internal/live.go"):
			liveLine = line
		}
	}
	if staleLine == "" || liveLine == "" {
		t.Fatalf("FetchAlreadyAnswered() could not locate both findings' own lines; got:\n%s", got)
	}
	if !strings.Contains(staleLine, "RETIRED:") {
		t.Errorf("FetchAlreadyAnswered() did not mark the out-of-diff finding RETIRED; line:\n%s", staleLine)
	}
	if strings.Contains(liveLine, "RETIRED:") {
		t.Errorf("FetchAlreadyAnswered() wrongly marked the still-in-diff finding RETIRED; line:\n%s", liveLine)
	}
}

// TestFetchAlreadyAnswered_NilChangedPathsNeverRetires is the fail-safe
// direction (mirrors reviewpost.RenderAlreadyAnsweredFacts' own identical
// unit test): a caller with no reliable diff data (a nil/never-populated
// changedPaths, e.g. a failed upstream diff fetch) must never cause every
// carried finding to read as retired.
func TestFetchAlreadyAnswered_NilChangedPathsNeverRetires(t *testing.T) {
	t.Parallel()

	fetcher := &fakeFindingsFetcher{
		rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
			{IdentityHash: "abc123", FilePath: "internal/whatever.go", Description: "Some finding.", Status: "open"},
		},
	}

	got, _ := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), fetcher, "acme/widgets", 7, nil, false)
	if strings.Contains(got, "RETIRED:") {
		t.Errorf("FetchAlreadyAnswered() = %q, want no RETIRED marker when changedPaths is nil (no reliable diff data)", got)
	}
}

// TestFetchAlreadyAnswered_DiffTruncatedNeverRetires is D1's own SAFE-
// direction test end-to-end (adversarial review of PR #182, BLOCKING):
// even when changedPaths is a non-nil, non-empty list (the truncated
// diff's own genuine byte PREFIX), a caller that also reports
// diffTruncated=true must never let a finding whose file simply sorted
// past the fetch's own size cut render RETIRED -- forwarded, unmodified,
// through to reviewpost.RenderAlreadyAnsweredFacts.
func TestFetchAlreadyAnswered_DiffTruncatedNeverRetires(t *testing.T) {
	t.Parallel()

	fetcher := &fakeFindingsFetcher{
		rows: []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
			{IdentityHash: "abc123", FilePath: "internal/auth/token.go", Description: "Live finding on a file past the truncation cut.", Status: "open"},
		},
	}

	// changedPaths reflects only the truncated diff's own captured
	// prefix -- internal/auth/token.go is genuinely still changed, it
	// simply never made it into this partial list.
	got, _ := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), fetcher, "acme/widgets", 7, []string{"vendor/aaa_padding_asset.bin"}, true)
	if strings.Contains(got, "RETIRED:") {
		t.Errorf("FetchAlreadyAnswered() = %q, want no RETIRED marker when diffTruncated is true", got)
	}
	if !strings.Contains(got, "internal/auth/token.go") {
		t.Errorf("FetchAlreadyAnswered() dropped the finding entirely instead of noting retirement was withheld: %q", got)
	}
}

// TestFetchAlreadyAnswered_LiveEraFencesTheBlock proves the block reads the
// rows through the live era (§30.8), like the open-findings count, and
// returns the era it read for the turn to stamp: after a promotion, a
// finding no live verdict has published (only shadow saw it) is left out,
// so a turn prepared live is never told not to re-report it, and the stamp
// is that promotion; a remediated finding stays out as before. In shadow
// every open or rebutted row is listed and the stamp says shadow; with no
// row, there is no stamp.
func TestFetchAlreadyAnswered_LiveEraFencesTheBlock(t *testing.T) {
	t.Parallel()

	promoted := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ts := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	after := ts(promoted.Add(time.Hour))
	text := "Rebutted live."
	rows := func(era pgtype.Timestamptz) []sqlcgen.ListReviewFindingsForPRWithLiveEraRow {
		return []sqlcgen.ListReviewFindingsForPRWithLiveEraRow{
			{IdentityHash: "aaa111", FilePath: "a.go", Description: "Only shadow saw this.", Status: "open", LiveEraSince: era},
			{IdentityHash: "bbb222", FilePath: "b.go", Description: "Rebutted after a live sighting.", Status: "rebutted", RebuttalText: &text, LiveSeenAt: after, LiveEraSince: era},
			{IdentityHash: "ccc333", FilePath: "c.go", Description: "Reported live.", Status: "open", LiveSeenAt: after, LiveEraSince: era},
			{IdentityHash: "ddd444", FilePath: "d.go", Description: "Fixed by a merged automatic fix.", Status: "fix_merged", LiveSeenAt: after, LiveEraSince: era},
		}
	}

	got, stamp := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), &fakeFindingsFetcher{rows: rows(ts(promoted))}, "acme/widgets", 7, nil, false)
	if strings.Contains(got, "Only shadow saw this.") || strings.Contains(got, "Fixed by a merged") {
		t.Errorf("the live block carries a finding only shadow saw, or a remediated one:\n%s", got)
	}
	if !strings.Contains(got, "b.go: Rebutted after a live sighting. (status: rebutted") || !strings.Contains(got, "c.go: Reported live. (status: open") {
		t.Errorf("the live block is missing the live era's findings:\n%s", got)
	}
	if stamp == nil || stamp.LiveSince == nil || !stamp.LiveSince.Equal(promoted) {
		t.Errorf("stamp for a block read live = %+v, want the promotion", stamp)
	}

	inShadow, shadowStamp := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), &fakeFindingsFetcher{rows: rows(pgtype.Timestamptz{})}, "acme/widgets", 7, nil, false)
	if !strings.Contains(inShadow, "Only shadow saw this.") {
		t.Errorf("in shadow the block lists every open or rebutted row:\n%s", inShadow)
	}
	if shadowStamp == nil || shadowStamp.LiveSince != nil {
		t.Errorf("stamp for a block read in shadow = %+v, want a shadow stamp", shadowStamp)
	}

	if _, none := reviewcontext.FetchAlreadyAnswered(context.Background(), discardLogger(), &fakeFindingsFetcher{}, "acme/widgets", 7, nil, false); none != nil {
		t.Errorf("stamp for a block that read no row = %+v, want none", none)
	}
}
