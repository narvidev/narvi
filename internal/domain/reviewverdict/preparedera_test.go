package reviewverdict_test

import (
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// TestPreparedInEra pins §30.8's epoch rule for a review attempt: live only
// when the repository is live now and the attempt was prepared in that
// very live era -- by its stamp when it has one (a shadow stamp, or one
// from before a demotion and the re-promotion since, is not), by its
// turn's creation time when it has none.
func TestPreparedInEra(t *testing.T) {
	t.Parallel()

	promoted := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	earlier := promoted.Add(-24 * time.Hour)
	at := func(t time.Time) *time.Time { return &t }
	stamp := func(since *time.Time) reviewverdict.Context {
		return reviewverdict.Context{PreparedEra: &reviewverdict.PreparedEra{LiveSince: since}}
	}
	tests := []struct {
		name      string
		context   reviewverdict.Context
		createdAt time.Time
		liveSince time.Time
		want      bool
	}{
		{"repository not live now", stamp(at(promoted)), promoted.Add(time.Hour), time.Time{}, false},
		{"stamped in this live era", stamp(at(promoted)), promoted.Add(-time.Hour), promoted, true},
		{"stamped in shadow, created after the promotion", stamp(nil), promoted.Add(time.Hour), promoted, false},
		{"stamped in an earlier live era (demoted and re-promoted since)", stamp(at(earlier)), promoted.Add(time.Hour), promoted, false},
		{"no stamp, created after the promotion", reviewverdict.Context{}, promoted.Add(time.Second), promoted, true},
		{"no stamp, created at the promotion", reviewverdict.Context{}, promoted, promoted, true},
		{"no stamp, created before the promotion", reviewverdict.Context{}, promoted.Add(-time.Second), promoted, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := reviewverdict.PreparedInEra(tc.context, tc.createdAt, tc.liveSince); got != tc.want {
				t.Errorf("PreparedInEra() = %v, want %v", got, tc.want)
			}
		})
	}
}
