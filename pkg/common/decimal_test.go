package common

import (
	"math/big"
	"testing"
)

func TestDecimalString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   *big.Rat
		want string
	}{
		{nil, ""}, {new(big.Rat), "0"}, {big.NewRat(60, 1), "60"}, {big.NewRat(5, 2), "2.5"},
		{big.NewRat(1, 100), "0.01"}, {big.NewRat(-10, 1), "-10"}, {big.NewRat(1, 3), "0.333333"},
		{big.NewRat(2, 3), "0.666667"}, {new(big.Rat).SetFloat64(0.7), "0.7"},
		{big.NewRat(1, 10000000), "0.0000001"}, {big.NewRat(-1, 10000000000000), "0"},
	} {
		if got := DecimalString(tc.in); got != tc.want {
			t.Errorf("DecimalString(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if DecimalStringPtr(nil) != nil || *DecimalStringPtr(big.NewRat(0, 1)) != "0" {
		t.Error("DecimalStringPtr nil/zero mismatch")
	}
}
