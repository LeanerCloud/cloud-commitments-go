package common

import (
	"math/big"
	"strings"
)

// DecimalString formats r as a plain decimal string (never a fraction like
// "5/2"). Terminating decimals up to 12 places are exact; repeating or
// higher-precision rationals round to 6 places with trailing zeros trimmed.
func DecimalString(r *big.Rat) string {
	if r == nil {
		return ""
	}
	if r.Sign() == 0 {
		return "0"
	}
	if places, exact := exactDecimalPlaces(r.Denom(), 12); exact {
		return r.FloatString(places)
	}
	if s := strings.TrimRight(strings.TrimRight(r.FloatString(6), "0"), "."); s != "-0" {
		return s
	}
	return "0"
}

// DecimalStringPtr formats r with DecimalString, preserving nil as nil.
func DecimalStringPtr(r *big.Rat) *string {
	if r == nil {
		return nil
	}
	s := DecimalString(r)
	return &s
}

func exactDecimalPlaces(denom *big.Int, maxPlaces int) (int, bool) {
	d, counts := new(big.Int).Set(denom), [2]int{}
	for idx, prime := range []int64{2, 5} {
		p, rem := big.NewInt(prime), new(big.Int)
		for q, r := new(big.Int).QuoRem(d, p, rem); r.Sign() == 0; q, r = new(big.Int).QuoRem(d, p, rem) {
			d.Set(q)
			counts[idx]++
		}
	}
	places := max(counts[0], counts[1])
	return places, d.Cmp(big.NewInt(1)) == 0 && places <= maxPlaces
}
