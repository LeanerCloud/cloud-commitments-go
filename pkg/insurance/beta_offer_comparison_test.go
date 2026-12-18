package insurance

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClient_OfferComparison_RequestAndGolden(t *testing.T) {
	t.Parallel()
	var gotPath string
	var gotQuery url.Values
	var gotKeys []string
	var gotKey string
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		gotKey = r.Header.Get("x-api-key")
		for k := range gotQuery {
			gotKeys = append(gotKeys, k)
		}
		slices.Sort(gotKeys)
		_, _ = w.Write([]byte(readBetaFixture(t, "catalog_offer_comparison_ec2.json")))
	}))

	got, err := c.OfferComparison(context.Background(), CatalogOfferComparisonRequest{
		SKUIDs:                         []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},
		Quantity:                       2,
		ContractTerms:                  []string{"thirty_day_gris", "one_year_gris", "one_year"},
		PaymentOptions:                 []PaymentOption{PaymentNoUpfront},
		OnlyMostFlexibleCommitmentType: boolPtr(false),
	})
	require.NoError(t, err)
	assert.Equal(t, "/beta/v1/org/"+testOrg+"/catalog/skus/offer-comparison", gotPath)
	assert.Equal(t, testKey, gotKey)
	assert.Equal(t, []string{"contract_terms", "only_most_flexible_commitment_type", "payment_options", "quantity", "sku_ids"}, gotKeys)
	assert.Equal(t, []string{"2"}, gotQuery["quantity"])
	assert.Equal(t, []string{"false"}, gotQuery["only_most_flexible_commitment_type"])
	assert.Equal(t, []string{"thirty_day_gris", "one_year_gris", "one_year"}, gotQuery["contract_terms"])
	assert.Equal(t, []string{"no_upfront"}, gotQuery["payment_options"])
	assert.WithinDuration(t, time.Now().UTC(), got.FetchedAt, time.Minute)
	assert.Nil(t, got.Currency)
	require.Len(t, got.Data, 1)
	assert.True(t, got.Data[0].Candidates[0].LeaseBacked())
	assert.Equal(t, rat(t, "91.104"), got.Data[0].Candidates[0].Monthly.CommitmentCostTotal)
}

func TestClient_OfferComparison_RejectsBadInputsWithoutSending(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c := testClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))

	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	}
	for _, req := range []CatalogOfferComparisonRequest{
		{},
		{SKUIDs: tooMany},
		{SKUIDs: []string{"../bad"}},
		{SKUIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Quantity: -1},
		{SKUIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, ContractTerms: []string{"unknown_term"}},
		{SKUIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, PaymentOptions: []PaymentOption{"monthly"}},
	} {
		_, err := c.OfferComparison(context.Background(), req)
		require.Error(t, err)
	}
	assert.Zero(t, calls.Load())
}

func TestClient_OfferComparison_BoundedBodyAndRedactedErrors(t *testing.T) {
	t.Parallel()
	cLarge := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[],"pad":"` + strings.Repeat("a", maxResponseBytes+1) + `"}`))
	}))
	_, err := cLarge.OfferComparison(context.Background(), CatalogOfferComparisonRequest{
		SKUIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},
	})
	require.Error(t, err)

	cDecodeErr := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":1,"candidates":[{"offer_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","commitment_type":"aws/AmazonEC2","contract_term":"bad_` + testKey + `"}]}]}`))
	}))
	_, err = cDecodeErr.OfferComparison(context.Background(), CatalogOfferComparisonRequest{
		SKUIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testKey)
}
