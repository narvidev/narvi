package addedmodel

import (
	"errors"
	"math/big"
	"strconv"
	"strings"
)

// The refusals of ParseUSD.
var (
	ErrPriceNotANumber  = errors.New("must be a number")
	ErrPriceTooPrecise  = errors.New("must have at most six decimals")
	ErrPriceOutOfBounds = errors.New("must be at most 999999.999999")
)

// ParseUSD's bounds on a literal, checked before any arithmetic.
const (
	maxPriceLiteralChars = 64
	maxPriceExponent     = 30
)

// ParseUSD reads s, a JSON number of US dollars per million tokens, as an
// exact count of micro-dollars: no float ever holds it, so a price is
// stored and compared to its band as typed. It refuses a literal that is
// not a decimal number, one with more than six decimals, and one whose
// magnitude exceeds MaxPrice. The literal's length and exponent are
// bounded before any arithmetic, so no input makes it compute a large
// power of ten.
func ParseUSD(s string) (Micros, error) {
	if s == "" || len(s) > maxPriceLiteralChars {
		return 0, ErrPriceNotANumber
	}
	mantissa, exp := s, 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil {
			return 0, ErrPriceNotANumber
		}
		if e < -maxPriceExponent {
			return 0, ErrPriceTooPrecise
		}
		if e > maxPriceExponent {
			return 0, ErrPriceOutOfBounds
		}
		mantissa, exp = s[:i], e
	}
	negative := strings.HasPrefix(mantissa, "-")
	mantissa = strings.TrimPrefix(mantissa, "-")
	whole, frac, _ := strings.Cut(mantissa, ".")
	digits := whole + frac
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, ErrPriceNotANumber
	}
	v, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return 0, ErrPriceNotANumber
	}
	// s is digits × 10^(exp − len(frac)) dollars, so digits × 10^shift
	// micro-dollars.
	shift := 6 + exp - len(frac)
	ten := big.NewInt(10)
	if shift >= 0 {
		v.Mul(v, new(big.Int).Exp(ten, big.NewInt(int64(shift)), nil))
	} else {
		var rem big.Int
		v.QuoRem(v, new(big.Int).Exp(ten, big.NewInt(int64(-shift)), nil), &rem)
		if rem.Sign() != 0 {
			return 0, ErrPriceTooPrecise
		}
	}
	if !v.IsInt64() || v.Int64() > int64(MaxPrice) {
		return 0, ErrPriceOutOfBounds
	}
	if negative {
		return Micros(-v.Int64()), nil
	}
	return Micros(v.Int64()), nil
}

// String is m in US dollars per million tokens, exactly, with no trailing
// zero: "2.5", "0.000001", "15".
func (m Micros) String() string {
	sign := ""
	v := int64(m)
	if v < 0 {
		sign, v = "-", -v
	}
	whole, frac := v/1_000_000, v%1_000_000
	if frac == 0 {
		return sign + strconv.FormatInt(whole, 10)
	}
	f := strings.TrimRight(strconv.FormatInt(1_000_000+frac, 10)[1:], "0")
	return sign + strconv.FormatInt(whole, 10) + "." + f
}
