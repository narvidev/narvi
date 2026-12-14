package reviewverdict

import (
	"testing"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// TestCounterReviewRecordForGen: the sandbox's record counts only for the
// gen it names; any other gen, or none, reads as not recorded.
func TestCounterReviewRecordForGen(t *testing.T) {
	gen := func(g int32) *int32 { return &g }
	text := func(s string) *string { return &s }
	tests := []struct {
		name    string
		sandbox sqlcgen.Sandbox
		gen     int32
		want    reviewverdict.CounterReviewRecord
	}{
		{name: "own gen, opposed", sandbox: sqlcgen.Sandbox{CounterReviewPin: text("opposed"), CounterReviewerModel: text("openai/gpt-5.6-fast"), CounterReviewPinGen: gen(3)}, gen: 3,
			want: reviewverdict.CounterReviewRecord{Pin: review.CounterReviewPinOpposed, Model: "openai/gpt-5.6-fast"}},
		{name: "own gen, same family", sandbox: sqlcgen.Sandbox{CounterReviewPin: text("same_family"), CounterReviewPinGen: gen(3)}, gen: 3,
			want: reviewverdict.CounterReviewRecord{Pin: review.CounterReviewPinSameFamily}},
		{name: "own gen, nothing to oppose", sandbox: sqlcgen.Sandbox{CounterReviewPinGen: gen(3)}, gen: 3},
		{name: "an earlier gen's record", sandbox: sqlcgen.Sandbox{CounterReviewPin: text("same_family"), CounterReviewPinGen: gen(2)}, gen: 3},
		{name: "a later gen's record", sandbox: sqlcgen.Sandbox{CounterReviewPin: text("opposed"), CounterReviewerModel: text("openai/gpt-5.6-fast"), CounterReviewPinGen: gen(4)}, gen: 3},
		{name: "no record", sandbox: sqlcgen.Sandbox{CounterReviewPin: text("same_family")}, gen: 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CounterReviewRecordForGen(tc.sandbox, tc.gen); got != tc.want {
				t.Fatalf("CounterReviewRecordForGen = %+v, want %+v", got, tc.want)
			}
		})
	}
}
