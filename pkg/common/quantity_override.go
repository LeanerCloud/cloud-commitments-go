package common //nolint:revive // pkg/common is the module's core domain package (Recommendation, ProviderType, ...), imported by name (common.X) throughout this repo and by consumer-mcp; renaming would break every consumer import

import (
	"crypto/subtle"
	"fmt"
	"strings"
)

// QuantityOverridePhrase returns the exact confirmation phrase a caller must
// supply to authorize buying more commitment units than recommended. It also
// supports recommended == 0 when there is no matching live recommendation.
func QuantityOverridePhrase(requested, recommended int) string {
	return fmt.Sprintf("buy %d instead of %d", requested, recommended)
}

// CheckQuantityOverride reports whether confirmation authorizes an
// over-recommended purchase of requested units instead of recommended units.
// Leading and trailing whitespace is trimmed via strings.TrimSpace, while
// internal whitespace and casing must match QuantityOverridePhrase exactly.
// Non-positive requested counts, negative recommended counts, and counts that
// do not exceed recommended always return false.
func CheckQuantityOverride(confirmation string, requested, recommended int) bool {
	if requested <= 0 || recommended < 0 || requested <= recommended {
		return false
	}
	trimmed := strings.TrimSpace(confirmation)
	expected := QuantityOverridePhrase(requested, recommended)
	return subtle.ConstantTimeCompare([]byte(trimmed), []byte(expected)) == 1
}
