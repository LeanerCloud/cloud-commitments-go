package ladder

import (
	"math/big"
	"strings"
	"testing"
)

func TestParseRat(t *testing.T) {
	t.Parallel()
	digits64 := strings.Repeat("1", 64)
	accepted := []struct {
		in   string
		want *big.Rat
	}{
		{"5/4", big.NewRat(5, 4)},
		{"-1/2", big.NewRat(-1, 2)},
		{"010/3", big.NewRat(10, 3)}, // base 0 would read this as 8/3
		{".5", big.NewRat(1, 2)},
		{"2.", big.NewRat(2, 1)},
		{"010", big.NewRat(10, 1)},
		{"+1.5", big.NewRat(3, 2)},
		{"1e3", big.NewRat(1000, 1)},
		{digits64, new(big.Rat).SetInt(mustBigInt(t, digits64))},
	}
	for _, tc := range accepted {
		got, err := parseRat("p", tc.in)
		if err != nil || got.Cmp(tc.want) != 0 {
			t.Errorf("parseRat(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	rejected := []string{
		"0x10", "0b1", "0o7", "1_000", " 5", "5 ", "", "1/0", "1/2/3", "1.5/2", "1/-2", "1/+2", "1/ 2", "/2", "2/",
		"1e1000", "1e", "e5", ".", "-", "NaN", "Inf", "1,5", strings.Repeat("1", 65),
	}
	for _, in := range rejected {
		if r, err := parseRat("p", in); err == nil || !strings.HasPrefix(err.Error(), "p: ") {
			t.Errorf("parseRat(%q) = %v, %v; want error prefixed with the path", in, r, err)
		}
	}
}

func mustBigInt(t *testing.T, s string) *big.Int {
	t.Helper()
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		t.Fatalf("bad int %q", s)
	}
	return n
}
