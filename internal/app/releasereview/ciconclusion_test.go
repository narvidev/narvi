package releasereview

import (
	"testing"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/review"
)

// TestToDomainCIConclusion_PendingIsUnknown pins the release path's
// converter: pending, which only an open pull request's head carries,
// never passes through to the manifest, whose persisted value and wire
// enum have no pending; it reads as unknown, like any value the release
// path does not know.
func TestToDomainCIConclusion_PendingIsUnknown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   ports.CIConclusion
		want review.CIConclusion
	}{
		{ports.CIConclusionSuccess, review.CIConclusionSuccess},
		{ports.CIConclusionFailure, review.CIConclusionFailure},
		{ports.CIConclusionUnknown, review.CIConclusionUnknown},
		{ports.CIConclusionPending, review.CIConclusionUnknown},
		{"", review.CIConclusionUnknown},
		{"a value this build does not know", review.CIConclusionUnknown},
	}
	for _, tc := range tests {
		if got := toDomainCIConclusion(tc.in); got != tc.want {
			t.Errorf("toDomainCIConclusion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
