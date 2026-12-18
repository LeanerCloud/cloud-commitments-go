package ladder

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

const maxRatLen = 64

var (
	ratIntRe     = regexp.MustCompile(`^[+-]?\d+$`)
	ratDigitsRe  = regexp.MustCompile(`^\d+$`)
	ratDecimalRe = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d{1,3})?$`)
)

// parseRat parses a decimal ("1.5", "1e3") or an integer fraction ("3/2").
// big.Rat.SetString is too lenient for money input: it reads "0x10" as 16,
// accepts "_" separators and reads the fraction "010/3" as 8/3.
func parseRat(path, s string) (*big.Rat, error) {
	invalid := func() error { return fmt.Errorf("%s: invalid rational %q", path, s) }
	if len(s) > maxRatLen {
		return nil, fmt.Errorf("%s: rational longer than %d bytes", path, maxRatLen)
	}
	if num, den, ok := strings.Cut(s, "/"); ok {
		if !ratIntRe.MatchString(num) || !ratDigitsRe.MatchString(den) {
			return nil, invalid()
		}
		n, nOK := new(big.Int).SetString(num, 10)
		d, dOK := new(big.Int).SetString(den, 10)
		if !nOK || !dOK || d.Sign() == 0 {
			return nil, invalid()
		}
		return new(big.Rat).SetFrac(n, d), nil
	}
	if !ratDecimalRe.MatchString(s) {
		return nil, invalid()
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, invalid()
	}
	return r, nil
}
