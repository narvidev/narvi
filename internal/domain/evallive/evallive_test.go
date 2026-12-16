package evallive_test

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/narvidev/narvi/internal/domain/evallive"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// TestParseCeiling: a live run refuses a missing, zero or over-maximum
// ceiling, and anything but digits with at most six decimals.
func TestParseCeiling(t *testing.T) {
	for _, tc := range []struct {
		text    string
		want    sessionguard.MicroUSD
		wantErr error
	}{
		{text: "", wantErr: evallive.ErrCeilingMissing},
		{text: "0", wantErr: evallive.ErrCeilingZero},
		{text: "0.0", wantErr: evallive.ErrCeilingZero},
		{text: "0.000000", wantErr: evallive.ErrCeilingZero},
		{text: "-1", wantErr: evallive.ErrCeilingMalformed},
		{text: "+1", wantErr: evallive.ErrCeilingMalformed},
		{text: "1e1", wantErr: evallive.ErrCeilingMalformed},
		{text: "NaN", wantErr: evallive.ErrCeilingMalformed},
		{text: "Inf", wantErr: evallive.ErrCeilingMalformed},
		{text: "abc", wantErr: evallive.ErrCeilingMalformed},
		{text: " 10", wantErr: evallive.ErrCeilingMalformed},
		{text: "10.", wantErr: evallive.ErrCeilingMalformed},
		{text: ".5", wantErr: evallive.ErrCeilingMalformed},
		{text: "1.0000001", wantErr: evallive.ErrCeilingMalformed},
		{text: "25.000001", wantErr: evallive.ErrCeilingAboveMax},
		{text: "26", wantErr: evallive.ErrCeilingAboveMax},
		{text: "99999999999999999999", wantErr: evallive.ErrCeilingAboveMax},
		{text: "0.000001", want: 1},
		{text: "10", want: 10_000_000},
		{text: "010.5", want: 10_500_000},
		{text: "24.999999", want: 24_999_999},
		{text: "25", want: 25_000_000},
		{text: "25.000000", want: 25_000_000},
	} {
		t.Run(strconv.Quote(tc.text), func(t *testing.T) {
			c, err := evallive.ParseCeiling(tc.text)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseCeiling(%q) = %v, %v; want %v", tc.text, c, err, tc.wantErr)
				}
				return
			}
			if err != nil || c.Amount() != tc.want {
				t.Fatalf("ParseCeiling(%q) = %d, %v; want %d", tc.text, c.Amount(), err, tc.want)
			}
		})
	}
}

func usd(v float64) *float64 { return &v }

func ceiling(t *testing.T, text string) evallive.Ceiling {
	t.Helper()
	c, err := evallive.ParseCeiling(text)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type charge struct {
	input, output int
	usd           *float64
}

// TestMeter: the run stops at the first step that brings its spend to
// the ceiling or above, and at once on an unpriced step; a priced step is
// rounded up to the micro-dollar; after the stop every charge adds to the
// after-stop sum and returns the same stop.
func TestMeter(t *testing.T) {
	for _, tc := range []struct {
		name           string
		ceiling        string
		charges        []charge
		wantDecisions  []evallive.Decision
		wantSpent      sessionguard.MicroUSD
		wantAfterStop  sessionguard.MicroUSD
		wantFinalState evallive.Decision
	}{
		{
			name: "below the ceiling", ceiling: "1",
			charges:       []charge{{10, 10, usd(0.4)}, {10, 10, usd(0.4)}},
			wantDecisions: []evallive.Decision{evallive.Continue, evallive.Continue},
			wantSpent:     800_000,
		},
		{
			name: "exactly at the ceiling stops", ceiling: "1",
			charges:        []charge{{10, 10, usd(0.5)}, {10, 10, usd(0.5)}},
			wantDecisions:  []evallive.Decision{evallive.Continue, evallive.StopCeiling},
			wantSpent:      1_000_000,
			wantFinalState: evallive.StopCeiling,
		},
		{
			name: "one micro-dollar below the ceiling goes on", ceiling: "1",
			charges:       []charge{{10, 10, usd(0.5)}, {10, 10, usd(0.499999)}},
			wantDecisions: []evallive.Decision{evallive.Continue, evallive.Continue},
			wantSpent:     999_999,
		},
		{
			name: "the step that crosses counts in spent; the steps after it apart", ceiling: "1",
			charges:        []charge{{10, 10, usd(0.4)}, {10, 10, usd(0.4)}, {10, 10, usd(0.4)}, {10, 10, usd(0.4)}, {5, 5, usd(0.25)}},
			wantDecisions:  []evallive.Decision{evallive.Continue, evallive.Continue, evallive.StopCeiling, evallive.StopCeiling, evallive.StopCeiling},
			wantSpent:      1_200_000,
			wantAfterStop:  650_000,
			wantFinalState: evallive.StopCeiling,
		},
		{
			name: "a cost below a micro-dollar rounds up", ceiling: "1",
			charges:       []charge{{1, 1, usd(0.0000001)}, {1, 1, usd(0.0000019)}},
			wantDecisions: []evallive.Decision{evallive.Continue, evallive.Continue},
			wantSpent:     3,
		},
		{
			name: "a cost of exactly six decimals is not rounded", ceiling: "1",
			charges:       []charge{{1, 1, usd(0.123456)}, {1, 1, usd(0.1)}},
			wantDecisions: []evallive.Decision{evallive.Continue, evallive.Continue},
			wantSpent:     223_456,
		},
		{
			name: "rounding up reaches the ceiling", ceiling: "0.000002",
			charges:        []charge{{1, 1, usd(0.0000011)}},
			wantDecisions:  []evallive.Decision{evallive.StopCeiling},
			wantSpent:      2,
			wantFinalState: evallive.StopCeiling,
		},
		{
			name: "tokens with no cost are unpriced", ceiling: "1",
			charges:        []charge{{10, 0, nil}},
			wantDecisions:  []evallive.Decision{evallive.StopUnpriced},
			wantFinalState: evallive.StopUnpriced,
		},
		{
			name: "tokens with a cost of zero are unpriced", ceiling: "1",
			charges:        []charge{{0, 10, usd(0)}},
			wantDecisions:  []evallive.Decision{evallive.StopUnpriced},
			wantFinalState: evallive.StopUnpriced,
		},
		{
			name: "tokens with a negative cost are unpriced", ceiling: "1",
			charges:        []charge{{10, 10, usd(-0.5)}},
			wantDecisions:  []evallive.Decision{evallive.StopUnpriced},
			wantFinalState: evallive.StopUnpriced,
		},
		{
			name: "no tokens and no cost record nothing", ceiling: "1",
			charges:       []charge{{0, 0, nil}, {0, 0, usd(-1)}, {0, 0, usd(0)}},
			wantDecisions: []evallive.Decision{evallive.Continue, evallive.Continue, evallive.Continue},
		},
		{
			name: "an unpriced step after a priced one keeps what was spent", ceiling: "1",
			charges:        []charge{{1, 1, usd(0.3)}, {1, 1, nil}, {1, 1, usd(0.2)}, {1, 1, nil}},
			wantDecisions:  []evallive.Decision{evallive.Continue, evallive.StopUnpriced, evallive.StopUnpriced, evallive.StopUnpriced},
			wantSpent:      300_000,
			wantAfterStop:  200_000,
			wantFinalState: evallive.StopUnpriced,
		},
		{
			name: "an unpriced step after a stop at the ceiling keeps the ceiling", ceiling: "1",
			charges:        []charge{{1, 1, usd(1)}, {1, 1, nil}, {1, 1, usd(0.1)}},
			wantDecisions:  []evallive.Decision{evallive.StopCeiling, evallive.StopCeiling, evallive.StopCeiling},
			wantSpent:      1_000_000,
			wantAfterStop:  100_000,
			wantFinalState: evallive.StopCeiling,
		},
		{
			name: "a huge cost saturates", ceiling: "25",
			charges:        []charge{{1, 1, usd(1e300)}, {1, 1, usd(math.Inf(1))}},
			wantDecisions:  []evallive.Decision{evallive.StopCeiling, evallive.StopCeiling},
			wantSpent:      math.MaxInt64,
			wantAfterStop:  math.MaxInt64,
			wantFinalState: evallive.StopCeiling,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := evallive.NewMeter(ceiling(t, tc.ceiling))
			for i, c := range tc.charges {
				if got := m.Charge(c.input, c.output, c.usd); got != tc.wantDecisions[i] {
					t.Fatalf("charge %d = %v, want %v", i, got, tc.wantDecisions[i])
				}
			}
			if m.Spent() != tc.wantSpent || m.SpentAfterStop() != tc.wantAfterStop || m.Stop() != tc.wantFinalState {
				t.Fatalf("spent %d, after stop %d, stop %v; want %d, %d, %v", m.Spent(), m.SpentAfterStop(), m.Stop(), tc.wantSpent, tc.wantAfterStop, tc.wantFinalState)
			}
		})
	}
}

func TestDecisionReason(t *testing.T) {
	for d, want := range map[evallive.Decision]evallive.Reason{
		evallive.Continue: "", evallive.StopCeiling: evallive.ReasonCeiling, evallive.StopUnpriced: evallive.ReasonUnpriced,
	} {
		if got := d.Reason(); got != want {
			t.Errorf("%v.Reason() = %q, want %q", d, got, want)
		}
	}
}

// TestReasons: the published vocabulary, each known, and which of them
// end a run.
func TestReasons(t *testing.T) {
	want := []string{"ceiling", "unpriced", "not_reached", "not_selected", "run_deadline", "executor_failed", "runtime_config", "credential"}
	got := evallive.Reasons()
	if len(got) != len(want) {
		t.Fatalf("Reasons() = %v, want %v", got, want)
	}
	for i, r := range got {
		if string(r) != want[i] || !r.Known() {
			t.Errorf("Reasons()[%d] = %q (known %v), want %q", i, r, r.Known(), want[i])
		}
		stops := r == evallive.ReasonCeiling || r == evallive.ReasonUnpriced || r == evallive.ReasonRunDeadline
		if r.Stops() != stops {
			t.Errorf("%q.Stops() = %v", r, r.Stops())
		}
	}
	if evallive.Reason("").Known() || evallive.Reason("guess").Known() {
		t.Error("an unknown reason reads as known")
	}
}

func TestFormatAndParseUSD(t *testing.T) {
	for _, tc := range []struct {
		m    sessionguard.MicroUSD
		text string
	}{
		{0, "0.000000"}, {1, "0.000001"}, {1_200_000, "1.200000"}, {25_000_000, "25.000000"}, {-500_000, "-0.500000"},
	} {
		if got := evallive.FormatUSD(tc.m); got != tc.text {
			t.Errorf("FormatUSD(%d) = %q, want %q", tc.m, got, tc.text)
		}
		if tc.m < 0 {
			continue
		}
		if got, err := evallive.ParseUSD(tc.text); err != nil || got != tc.m {
			t.Errorf("ParseUSD(%q) = %d, %v; want %d", tc.text, got, err, tc.m)
		}
	}
	for _, bad := range []string{"", "1", "1.2", "1.2000000", "-1.000000", "+1.000000", "1e1"} {
		if _, err := evallive.ParseUSD(bad); err == nil {
			t.Errorf("ParseUSD(%q) accepted it", bad)
		}
	}
	if got := evallive.FormatUSD(math.MinInt64); got != "-9223372036854.775808" {
		t.Errorf("FormatUSD(MinInt64) = %q", got)
	}
}

// TestCeilingConstants pins the default and the maximum to the owner's
// decision, docs/DECISIONS.md's row for the live run's spend ceiling, so
// neither moves without the row.
func TestCeilingConstants(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "DECISIONS.md"))
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?m)^\| [^|\n]*live-run spend ceiling \| \*\*([0-9]+) USD by default, ([0-9]+) USD at most\*\*`).FindSubmatch(raw)
	if row == nil {
		t.Fatal("docs/DECISIONS.md holds no row for the bench's live-run spend ceiling in the form this test reads")
	}
	if string(row[1]) != strconv.Itoa(evallive.DefaultCeilingUSD) || string(row[2]) != strconv.Itoa(evallive.MaxCeilingUSD) {
		t.Fatalf("DefaultCeilingUSD %d and MaxCeilingUSD %d; docs/DECISIONS.md says %s and %s", evallive.DefaultCeilingUSD, evallive.MaxCeilingUSD, row[1], row[2])
	}
	if evallive.DefaultCeilingUSD != 10 || evallive.MaxCeilingUSD != 25 {
		t.Fatalf("DefaultCeilingUSD %d, MaxCeilingUSD %d; want 10 and 25", evallive.DefaultCeilingUSD, evallive.MaxCeilingUSD)
	}
	if _, err := evallive.ParseCeiling(strconv.Itoa(evallive.DefaultCeilingUSD)); err != nil {
		t.Errorf("the default ceiling is refused: %v", err)
	}
}
