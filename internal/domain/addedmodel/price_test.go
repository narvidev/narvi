package addedmodel_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

func TestParseUSD(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want addedmodel.Micros
		err  error
	}{
		{in: "3", want: 3_000_000},
		{in: "2.5", want: 2_500_000},
		{in: "0.1", want: 100_000},
		{in: "0.000001", want: 1},
		{in: "1e-6", want: 1},
		{in: "1.5E2", want: 150_000_000},
		{in: "0", want: 0},
		{in: "-0", want: 0},
		{in: "-2.5", want: -2_500_000},
		{in: "999999.999999", want: addedmodel.MaxPrice},
		{in: "2.500000000", want: 2_500_000},
		{in: "0.0000001", err: addedmodel.ErrPriceTooPrecise},
		{in: "1e-7", err: addedmodel.ErrPriceTooPrecise},
		{in: "1000000", err: addedmodel.ErrPriceOutOfBounds},
		{in: "1e30", err: addedmodel.ErrPriceOutOfBounds},
		{in: "1e31", err: addedmodel.ErrPriceOutOfBounds},
		{in: "1e-100000000", err: addedmodel.ErrPriceTooPrecise},
		{in: "1e100000000", err: addedmodel.ErrPriceOutOfBounds},
		{in: strings.Repeat("1", 65), err: addedmodel.ErrPriceNotANumber},
		{in: "", err: addedmodel.ErrPriceNotANumber},
		{in: "abc", err: addedmodel.ErrPriceNotANumber},
		{in: "1.2.3", err: addedmodel.ErrPriceNotANumber},
		{in: "0x10", err: addedmodel.ErrPriceNotANumber},
		{in: "1e", err: addedmodel.ErrPriceNotANumber},
	} {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()
			got, err := addedmodel.ParseUSD(tc.in)
			if tc.err != nil {
				if !errors.Is(err, tc.err) {
					t.Fatalf("ParseUSD(%q) = (%d, %v), want %v", tc.in, got, err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ParseUSD(%q) = (%d, %v), want %d", tc.in, got, err, tc.want)
			}
		})
	}
}

func TestMicrosString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   addedmodel.Micros
		want string
	}{
		{2_500_000, "2.5"},
		{15_000_000, "15"},
		{1, "0.000001"},
		{0, "0"},
		{-2_500_000, "-2.5"},
		{addedmodel.MaxPrice, "999999.999999"},
	} {
		if got := tc.in.String(); got != tc.want {
			t.Errorf("Micros(%d).String() = %q, want %q", tc.in, got, tc.want)
		}
	}
}
