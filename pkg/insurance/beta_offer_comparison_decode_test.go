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

func TestDecodeCatalogOfferComparison_GoldenAndFallback(t *testing.T) {
	t.Parallel()
	fetched := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	got, err := DecodeCatalogOfferComparison(strings.NewReader(readBetaFixture(t, "catalog_offer_comparison_ec2.json")), testOrg, fetched)
	require.NoError(t, err)
	assert.Nil(t, got.Currency)
	assert.Equal(t, testOrg, got.OrgID)
	assert.Equal(t, fetched, got.FetchedAt)
	assert.Equal(t, rat(t, "140.16"), got.OnDemandBaselineMonthlyCost)
	require.Len(t, got.Data, 1)

	row := got.Data[0]
	assert.Equal(t, int64(2), row.Quantity)
	assert.Equal(t, CatalogPricingOK, row.PricingStatus)
	require.Len(t, row.Candidates, 2)

	guar := row.Candidates[0]
	assert.True(t, guar.LeaseBacked())
	assert.Equal(t, common.ProviderAWS, guar.Provider)
	assert.Equal(t, "one_year_gris", *guar.ContractTerm)
	assert.Equal(t, PaymentNoUpfront, *guar.PaymentOption)
	// archera_premium (6.104) is already inside commitment_cost.total (91.104); never added again.
	assert.Equal(t, rat(t, "91.104"), guar.Monthly.CommitmentCostTotal)
	assert.Equal(t, rat(t, "85"), guar.Monthly.CloudProviderCost)
	assert.Equal(t, rat(t, "6.104"), guar.Monthly.Premium)
	assert.Equal(t, rat(t, "49.056"), guar.Monthly.NetSavings)
	assert.Equal(t, rat(t, "55.16"), guar.Monthly.GrossSavings)
	assert.Equal(t, rat(t, "14"), guar.BreakevenDays)

	nat := row.Candidates[1]
	assert.False(t, nat.LeaseBacked())
	assert.Nil(t, nat.LeaseMenuItemID)
	assert.Equal(t, PaymentNoUpfront, *nat.PaymentOption)
	assert.Nil(t, nat.BreakevenDays)

	require.Len(t, row.Targets, 1)
	assert.Equal(t, TermReasonExactMatch, row.Targets[0].ActualTermReason)
	require.Len(t, got.HypotheticalTotals, 1)
	assert.Equal(t, rat(t, "91.104"), got.HypotheticalTotals[0].Totals.Monthly.CommitmentCostTotal)

	fb, err := DecodeCatalogOfferComparison(strings.NewReader(readBetaFixture(t, "catalog_offer_comparison_fallback.json")), testOrg, fetched)
	require.NoError(t, err)
	assert.Equal(t, TermReasonFallbackShorter, fb.Data[0].Targets[0].ActualTermReason)
	assert.Equal(t, "thirty_day_gris", *fb.Data[0].Targets[0].ActualTerm)
}

func TestDecodeCatalogOfferComparison_ErrorsSkippedAndContractBreaks(t *testing.T) {
	t.Parallel()
	got, err := DecodeCatalogOfferComparison(strings.NewReader(readBetaFixture(t, "catalog_offer_comparison_errors.json")), testOrg, time.Unix(0, 0))
	require.NoError(t, err)
	assert.Nil(t, got.OnDemandBaselineMonthlyCost)
	require.Len(t, got.Data, 3)
	assert.Equal(t, CatalogPricingNotPriceable, got.Data[0].PricingStatus)
	assert.Equal(t, CatalogPricingError, got.Data[1].PricingStatus)
	assert.Equal(t, CatalogPricingSelectedOptionUnavailable, got.Data[2].PricingStatus)
	require.Len(t, got.SkippedSKUs, 1)
	assert.Equal(t, "44444444-4444-4444-8444-444444444444", got.SkippedSKUs[0].SKUID)

	// Both payment spellings and all ContractTerms accepted; unknown terms/payments fail loud.
	for _, p := range []string{"no_upfront", "No Upfront", "partial_upfront", "Partial Upfront", "all_upfront", "All Upfront"} {
		parsed, pErr := parseFlexiblePayment(p)
		require.NoError(t, pErr, p)
		assert.NotEmpty(t, parsed)
	}
	for _, term := range ContractTerms() {
		body := `{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","contract_term":"` + term + `","payment_option":"Partial Upfront"}]}]}`
		_, tErr := DecodeCatalogOfferComparison(strings.NewReader(body), testOrg, time.Unix(0, 0))
		require.NoError(t, tErr, term)
	}

	// Null money fields stay nil, never zero; unknown/hostile inputs fail loud.
	nullBody := `{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","commitment_financials_monthly_rate":{}}]}]}`
	resNull, err := DecodeCatalogOfferComparison(strings.NewReader(nullBody), testOrg, time.Unix(0, 0))
	require.NoError(t, err)
	assert.Nil(t, resNull.Data[0].Candidates[0].Monthly.CommitmentCostTotal)
	assert.Equal(t, (*big.Rat)(nil), resNull.Data[0].Candidates[0].UpfrontCost)

	for _, bad := range []string{
		`{}`,
		`{"data":[{"sku_id":"bad","quantity":1,"candidates":[]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":0,"candidates":[]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"pricing_status":"mystery","candidates":[]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","contract_term":"one_decade"}]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","payment_option":"monthly"}]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","lease_menu_item_id":""}]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","lease_menu_item_id":"\n\u202e"}]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"targets":[{"actual_term_reason":"exact_match","offer_id":""}]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"targets":[{"actual_term_reason":"exact_match","lease_menu_item_id":"\x00"}]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[]},{"sku_id":"AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA","quantity":1,"candidates":[]}]}`,
		`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","discount_rate":"0.35"}]}]}`,
	} {
		_, err := DecodeCatalogOfferComparison(strings.NewReader(bad), testOrg, time.Unix(0, 0))
		require.Error(t, err, bad)
	}
}
