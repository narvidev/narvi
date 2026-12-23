package modelrelay

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/domain/modelrelay"
)

// TestRoom: a run takes its part of a replica's room at most, all the runs
// together the whole of it, and what is given back can be taken again.
func TestRoom(t *testing.T) {
	t.Parallel()

	of := func(attempt byte, issuance int32) run {
		return run{pgtype.UUID{Bytes: [16]byte{attempt}, Valid: true}, issuance}
	}
	const most = 2 * MaxBodyBytes // the longest body, while it is admitted
	type taking struct {
		by    run
		bytes int64
		want  string
	}
	fill := func(by run, calls int, bytes int64) []taking {
		var out []taking
		for range calls {
			out = append(out, taking{by, bytes, ""})
		}
		return out
	}
	const denied, full = "denied", "full"
	for name, takings := range map[string][]taking{
		"a run's calls":               append(fill(of(1, 1), 8, 1), taking{of(1, 1), 0, denied}, taking{of(2, 1), 1, ""}),
		"a run's bytes":               append(fill(of(1, 1), 1, most), taking{of(1, 1), 1, denied}, taking{of(2, 1), most, ""}),
		"the replica's calls":         append(append(fill(of(1, 1), 8, 1), fill(of(2, 1), 8, 1)...), taking{of(3, 1), 0, full}),
		"the replica's bytes":         append(append(fill(of(1, 1), 1, most), fill(of(2, 1), 1, most)...), taking{of(3, 1), 1, full}, taking{of(3, 1), 0, ""}),
		"a run and the one before it": append(fill(of(1, 1), 8, 1), taking{of(1, 2), 1, ""}),
	} {
		t.Run(name, func(t *testing.T) {
			var r room
			var taken []taking
			for i, tk := range takings {
				err := r.take(tk.by, tk.bytes)
				var denial *Denial
				got := ""
				switch {
				case errors.As(err, &denial) && denial.Reason == modelrelay.ReasonCallsInFlight:
					got = denied
				case errors.Is(err, errNoRoom):
					got = full
				case err != nil:
					got = err.Error()
				default:
					taken = append(taken, tk)
				}
				if got != tk.want {
					t.Errorf("taking %d = %q, want %q", i, got, tk.want)
				}
			}
			for _, tk := range taken {
				r.give(tk.by, share{bytes: tk.bytes})
				r.give(tk.by, share{calls: 1})
			}
			if r.taken != (share{}) || len(r.runs) != 0 {
				t.Errorf("all given back, %+v and %d runs are left", r.taken, len(r.runs))
			}
		})
	}
}
