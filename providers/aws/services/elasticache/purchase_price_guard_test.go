package elasticache

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func priceOffering(offeringType string, fixed *float64) types.ReservedCacheNodesOffering {
	return types.ReservedCacheNodesOffering{
		ReservedCacheNodesOfferingId: aws.String("offering-1"),
		CacheNodeType:                aws.String("cache.m6g.large"),
		ProductDescription:           aws.String("redis"),
		OfferingType:                 aws.String(offeringType),
		Duration:                     aws.Int32(31536000),
		FixedPrice:                   fixed,
	}
}

// priceMock serves the page lookup (an offering with no price), then answers
// the by-ID price read with the given offerings or error, and accepts the
// purchase.
func priceMock(byID []types.ReservedCacheNodesOffering, byIDErr error) *MockElastiCacheClient {
	m := &MockElastiCacheClient{}
	isByID := func(in *elasticache.DescribeReservedCacheNodesOfferingsInput) bool {
		return aws.ToString(in.ReservedCacheNodesOfferingId) == "offering-1"
	}
	m.On("DescribeReservedCacheNodesOfferings", mock.Anything, mock.MatchedBy(isByID)).
		Return(&elasticache.DescribeReservedCacheNodesOfferingsOutput{ReservedCacheNodesOfferings: byID}, byIDErr)
	m.On("DescribeReservedCacheNodesOfferings", mock.Anything, mock.MatchedBy(func(in *elasticache.DescribeReservedCacheNodesOfferingsInput) bool { return !isByID(in) })).
		Return(&elasticache.DescribeReservedCacheNodesOfferingsOutput{ReservedCacheNodesOfferings: []types.ReservedCacheNodesOffering{priceOffering("All Upfront", nil)}}, nil)
	m.On("PurchaseReservedCacheNodesOffering", mock.Anything, mock.Anything).
		Return(&elasticache.PurchaseReservedCacheNodesOfferingOutput{ReservedCacheNode: &types.ReservedCacheNode{ReservedCacheNodeId: aws.String("rn-1")}}, nil)
	return m
}

func priceMockAt(fixed float64) *MockElastiCacheClient {
	return priceMock([]types.ReservedCacheNodesOffering{priceOffering("All Upfront", aws.Float64(fixed))}, nil)
}

// priceRec is a 2-node all-upfront rec approved at a $1000 total upfront.
func priceRec() common.Recommendation {
	r := idemRec()
	r.Count = 2
	r.CommitmentCost = 1000
	return r
}

func buyIn(region string, m *MockElastiCacheClient, rec common.Recommendation) (common.PurchaseResult, error) {
	return (&Client{client: m, region: region}).PurchaseCommitment(context.Background(), rec, common.PurchaseOptions{})
}

func buy(m *MockElastiCacheClient, rec common.Recommendation) (common.PurchaseResult, error) {
	return buyIn("us-east-1", m, rec)
}

func assertNotPurchased(t *testing.T, m *MockElastiCacheClient) {
	t.Helper()
	m.AssertNotCalled(t, "PurchaseReservedCacheNodesOffering", mock.Anything, mock.Anything)
}

func TestPurchaseCommitment_RefusesOfferingAboveApprovedUpfront(t *testing.T) {
	t.Parallel()
	m := priceMockAt(525.01) // 2 x 525.01 = 1050.02 > ceiling 1050.00
	res, err := buy(m, priceRec())
	require.ErrorContains(t, err, "exceeds the approved upfront")
	assert.ErrorIs(t, err, common.ErrRefusedBeforePurchase)
	assert.ErrorIs(t, res.Error, common.ErrRefusedBeforePurchase)
	assert.ErrorContains(t, err, "1050.02")
	assert.ErrorContains(t, err, "1000.00")
	assert.False(t, res.Success)
	assertNotPurchased(t, m)
}

func TestPurchaseCommitment_BuysAtExactlyTolerance(t *testing.T) {
	t.Parallel()
	m := priceMockAt(525) // 2 x 525 = 1050 == ceiling
	res, err := buy(m, priceRec())
	require.NoError(t, err)
	assert.True(t, res.Success)
	m.AssertCalled(t, "PurchaseReservedCacheNodesOffering", mock.Anything, mock.Anything)
}

// Without a figure there is nothing to compare, so the price is never read
// back; the other RI services behave the same and the callers gate the figure.
func TestPurchaseCommitment_ZeroApprovedUpfrontIsNotChecked(t *testing.T) {
	t.Parallel()
	m := priceMockAt(9000)
	rec := priceRec()
	rec.CommitmentCost = 0
	_, err := buy(m, rec)
	require.NoError(t, err)
	m.AssertNumberOfCalls(t, "DescribeReservedCacheNodesOfferings", 1)
}

func TestPurchaseCommitment_NoUpfrontWithoutFigureUnaffected(t *testing.T) {
	t.Parallel()
	m := &MockElastiCacheClient{}
	m.On("DescribeReservedCacheNodesOfferings", mock.Anything, mock.Anything).
		Return(&elasticache.DescribeReservedCacheNodesOfferingsOutput{ReservedCacheNodesOfferings: []types.ReservedCacheNodesOffering{priceOffering("No Upfront", nil)}}, nil)
	m.On("PurchaseReservedCacheNodesOffering", mock.Anything, mock.Anything).
		Return(&elasticache.PurchaseReservedCacheNodesOfferingOutput{ReservedCacheNode: &types.ReservedCacheNode{ReservedCacheNodeId: aws.String("rn-1")}}, nil)
	rec := idemRec()
	rec.PaymentOption = "no-upfront"
	_, err := buy(m, rec)
	require.NoError(t, err)
	m.AssertNumberOfCalls(t, "DescribeReservedCacheNodesOfferings", 1)
}

func TestPurchaseCommitment_RefusesUpfrontOfferingWithNoFixedPrice(t *testing.T) {
	t.Parallel()
	m := priceMock([]types.ReservedCacheNodesOffering{priceOffering("All Upfront", nil)}, nil)
	res, err := buy(m, priceRec())
	require.ErrorContains(t, err, "offering-1")
	assert.ErrorContains(t, err, "no FixedPrice")
	assert.False(t, res.Success)
	assertNotPurchased(t, m)
}

func TestPurchaseCommitment_RefusesNonUSDRec(t *testing.T) {
	t.Parallel()
	m := priceMockAt(400)
	rec := priceRec()
	rec.CommitmentCurrency = "eur"
	_, err := buy(m, rec)
	require.ErrorContains(t, err, "eur")
	assertNotPurchased(t, m)
}

func TestPurchaseCommitment_EmptyAndLowercaseUSDBuy(t *testing.T) {
	t.Parallel()
	for _, cur := range []string{"", "usd"} {
		rec := priceRec()
		rec.CommitmentCurrency = cur
		_, err := buy(priceMockAt(500), rec)
		require.NoError(t, err, cur)
	}
}

func TestPurchaseCommitment_RefusesWhenPriceReadFails(t *testing.T) {
	t.Parallel()
	m := priceMock(nil, errors.New("throttled"))
	res, err := buy(m, priceRec())
	require.ErrorContains(t, err, "approved upfront check")
	assert.ErrorContains(t, err, "throttled")
	assert.False(t, res.Success)
	assertNotPurchased(t, m)
}

func TestPurchaseCommitment_RefusesWhenPriceReadIsNotOneOffering(t *testing.T) {
	t.Parallel()
	one := priceOffering("All Upfront", aws.Float64(400))
	for _, n := range [][]types.ReservedCacheNodesOffering{{one, one}, nil} {
		m := priceMock(n, nil)
		_, err := buy(m, priceRec())
		require.ErrorContains(t, err, "expected 1 offering")
		assertNotPurchased(t, m)
	}
}

func TestPurchaseCommitment_RefusesNonFiniteApprovedUpfront(t *testing.T) {
	t.Parallel()
	for _, approved := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		m := priceMockAt(400)
		rec := priceRec()
		rec.CommitmentCost = approved
		res, err := buy(m, rec)
		require.ErrorContains(t, err, "not a finite amount", "%v", approved)
		assert.False(t, res.Success)
		assertNotPurchased(t, m)
	}
}

func TestPurchaseCommitment_ChinaRegionRefusesApprovedUpfront(t *testing.T) {
	t.Parallel()
	for _, region := range []string{"cn-north-1", "cn-northwest-1"} {
		m := priceMockAt(400)
		res, err := buyIn(region, m, priceRec())
		require.ErrorContains(t, err, "not billed in USD", region)
		assert.False(t, res.Success)
		assertNotPurchased(t, m)
	}
}

// A No Upfront offering has no price to compare, so neither the missing
// FixedPrice nor the China-region refusal applies even with an approved figure.
func TestPurchaseCommitment_NoUpfrontOfferingWithApprovedUpfrontBuys(t *testing.T) {
	t.Parallel()
	for _, region := range []string{"us-east-1", "cn-north-1"} {
		m := priceMock([]types.ReservedCacheNodesOffering{priceOffering("No Upfront", nil)}, nil)
		res, err := buyIn(region, m, priceRec())
		require.NoError(t, err, region)
		assert.True(t, res.Success)
		m.AssertCalled(t, "PurchaseReservedCacheNodesOffering", mock.Anything, mock.Anything)
	}
}

// A re-drive whose node already exists must return it even after the offering
// was repriced above the approved upfront: nothing is bought, so no refusal.
func TestPurchaseCommitment_ExistingNodeWinsOverRepricedOffering(t *testing.T) {
	t.Parallel()
	m := priceMockAt(600) // 2 x 600 = 1200 against an approved 1000
	token := common.DeriveIdempotencyToken("exec-53", 0)
	derivedID := common.IdempotentReservationID("elasticache-id-", token)
	m.On("DescribeReservedCacheNodes", mock.Anything, mock.Anything).
		Return(&elasticache.DescribeReservedCacheNodesOutput{ReservedCacheNodes: []types.ReservedCacheNode{
			{ReservedCacheNodeId: aws.String(derivedID), State: aws.String("active")},
		}}, nil)
	res, err := (&Client{client: m, region: "us-east-1"}).PurchaseCommitment(context.Background(), priceRec(), common.PurchaseOptions{IdempotencyToken: token})
	require.NoError(t, err)
	assert.True(t, res.Success)
	assert.True(t, res.ExistingCommitment)
	assert.Equal(t, derivedID, res.CommitmentID)
	assertNotPurchased(t, m)
}

func TestPurchaseCommitment_NoUpfrontOfferingStillRefusesNonFiniteApproved(t *testing.T) {
	t.Parallel()
	m := priceMock([]types.ReservedCacheNodesOffering{priceOffering("No Upfront", nil)}, nil)
	rec := priceRec()
	rec.CommitmentCost = math.NaN()
	_, err := buy(m, rec)
	require.ErrorContains(t, err, "not a finite amount")
	assertNotPurchased(t, m)
}
