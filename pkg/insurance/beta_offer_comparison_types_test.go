package insurance

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOfferCandidate_LeaseBackedAndEnums(t *testing.T) {
	t.Parallel()
	lease := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	empty := ""
	assert.False(t, OfferCandidate{}.LeaseBacked())
	assert.False(t, OfferCandidate{LeaseMenuItemID: &empty}.LeaseBacked())
	assert.True(t, OfferCandidate{LeaseMenuItemID: &lease}.LeaseBacked())

	for _, in := range []string{"no_upfront", "No Upfront", "partial_upfront", "Partial Upfront", "all_upfront", "All Upfront"} {
		_, err := parseFlexiblePayment(in)
		require.NoError(t, err, in)
	}
	_, err := parseFlexiblePayment("monthly")
	require.Error(t, err)
	_, err = parseCatalogPricingStatus(nil)
	require.NoError(t, err)
}
