package insurance

import (
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func TestBuildCatalogRecommendationDTO_ClassificationFallbackAndSanitization(t *testing.T) {
	t.Parallel()
	fetched := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	sku := CatalogSKU{
		ID:            "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Provider:      common.ProviderAWS,
		ProviderSKUID: "ec2:us-east-1:m5.large\n\x00" + strings.Repeat("z", 300),
		InstanceType:  "m5.large",
		RegionCode:    "us-east-1",
	}
	resp, err := DecodeCatalogOfferComparison(strings.NewReader(readBetaFixture(t, "catalog_offer_comparison_ec2.json")), testOrg, fetched)
	require.NoError(t, err)
	resp.Data[0].Candidates[0].GuaranteedDisplayName = strPtr("Guar\x1b[31m\u202e" + strings.Repeat("x", 300))

	dto, err := BuildCatalogRecommendationDTO(sku, &resp.Data[0], resp)
	require.NoError(t, err)
	assert.Nil(t, dto.Currency)
	assert.True(t, dto.PremiumIncluded)
	assert.True(t, dto.HasGuaranteed)
	assert.Equal(t, currencyNote, dto.CurrencyNote)
	assert.Equal(t, common.ArcheraNonGatingDisclosure, dto.NonGatingDisclosure)
	assert.Equal(t, common.ArcheraSponsorshipDisclosure, dto.SponsorshipDisclosure)
	require.Len(t, dto.Guaranteed, 1)
	require.Len(t, dto.Native, 1)
	assert.Equal(t, "91.104", *dto.Guaranteed[0].Monthly.CommitmentCostTotal)
	assert.Equal(t, "6.104", *dto.Guaranteed[0].Monthly.Premium)
	assert.Equal(t, "49.056", *dto.Guaranteed[0].Monthly.NetSavings)
	assert.LessOrEqual(t, len(*dto.Guaranteed[0].GuaranteedDisplayName), maxVendorStrLen)
	assert.NotContains(t, *dto.Guaranteed[0].GuaranteedDisplayName, "\x1b")
	assert.NotContains(t, *dto.Guaranteed[0].GuaranteedDisplayName, "\u202e")
	assert.LessOrEqual(t, len(dto.ProviderSKUID), maxVendorStrLen)
	assert.NotContains(t, dto.ProviderSKUID, "\n")

	// Unrepresentable rational fails loud with ErrUnrepresentable.
	resp.Data[0].Candidates[0].Monthly.NetSavings = big.NewRat(1, 3)
	_, err = BuildCatalogRecommendationDTO(sku, &resp.Data[0], resp)
	require.ErrorIs(t, err, ErrUnrepresentable)

	// Nil guards fail closed without panicking; control-only lease ID is never LeaseBacked.
	_, err = BuildCatalogRecommendationDTO(sku, nil, resp)
	require.ErrorIs(t, err, errMissing)
	_, err = BuildCatalogRecommendationDTO(sku, &resp.Data[0], nil)
	require.ErrorIs(t, err, errMissing)
	assert.False(t, OfferCandidate{LeaseMenuItemID: strPtr("\n\x00")}.LeaseBacked())
}

func strPtr(s string) *string { return &s }
