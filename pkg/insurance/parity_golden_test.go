package insurance

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance/insurancetest"
)

const (
	parityPlanID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	// parityOrgID is the org the wire fixtures are decoded under; it appears in no golden.
	parityOrgID = testOrg
)

var parityFetchedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// assertParityGolden compares got with the embedded golden; ARCHERA_WRITE_GOLDEN=1 rewrites the file.
func assertParityGolden(t *testing.T, name string, want []byte, got any) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	require.NoError(t, err)
	if os.Getenv("ARCHERA_WRITE_GOLDEN") != "" {
		require.NoError(t, os.WriteFile(filepath.Join("insurancetest", "testdata", name), append(raw, '\n'), 0o600))
	}
	assert.JSONEq(t, string(want), string(raw))
}

func TestBuildComparisonWithPlan_WireGolden(t *testing.T) {
	cmp, err := DecodeComparison(bytes.NewReader(insurancetest.ComparisonWire), parityOrgID, parityPlanID, parityFetchedAt)
	require.NoError(t, err)
	plan, err := DecodePlan(bytes.NewReader(insurancetest.PlanWire))
	require.NoError(t, err)
	dto, err := BuildComparisonWithPlan(cmp, plan)
	require.NoError(t, err)
	require.NotNil(t, dto.IsCalculating)
	assertParityGolden(t, "comparison_with_plan.golden.json", insurancetest.ComparisonWithPlanGolden, dto)
}

// wireQuoteClient serves the canonical wire fixtures through the real decoders.
type wireQuoteClient struct{ t *testing.T }

func (c wireQuoteClient) Comparison(context.Context, ComparisonRequest) (*Comparison, error) {
	return DecodeComparison(bytes.NewReader(insurancetest.ComparisonWire), parityOrgID, parityPlanID, parityFetchedAt)
}

func (c wireQuoteClient) Plan(context.Context, string) (*Plan, error) {
	return DecodePlan(bytes.NewReader(insurancetest.PlanWire))
}

func (c wireQuoteClient) LineItems(context.Context, string) ([]LineItem, error) {
	return DecodeLineItems(bytes.NewReader(insurancetest.LineItemsWire), parityPlanID)
}

func TestQuoteRecommendation_WireGolden(t *testing.T) {
	rec := &RecommendationIdentity{Provider: "aws", Service: "savings-plans-ec2instance", PlanType: "EC2Instance",
		SourceAccountID: "Source-account-a", OfferingID: "offering-a", Region: "us-east-1", InstanceFamily: "m5",
		Payment: "no_upfront", NativeDurationSeconds: 31536000, HourlyCommitment: big.NewRat(5, 4)}
	got, err := QuoteRecommendation(context.Background(), wireQuoteClient{t}, parityPlanID, "9aadf00d-ffff-4aba-8ada-abcdefabcdef", rec)
	require.NoError(t, err)
	require.Equal(t, QuoteStatusQuote, got.Status)
	assertParityGolden(t, "recommendation_quote.golden.json", insurancetest.RecommendationQuoteGolden, got.Comparison)
}

// wireCatalogClient serves the canonical catalog fixtures through the real decoders.
type wireCatalogClient struct{}

func (wireCatalogClient) CatalogSKUs(context.Context, CatalogSKUFilter) ([]CatalogSKU, error) {
	return DecodeCatalogSKUs(bytes.NewReader(insurancetest.CatalogSKUsEC2))
}

func (wireCatalogClient) OfferComparison(context.Context, CatalogOfferComparisonRequest) (*CatalogOfferComparisonResponse, error) {
	return DecodeCatalogOfferComparison(bytes.NewReader(insurancetest.CatalogOfferComparisonEC2), parityOrgID, parityFetchedAt)
}

func TestQuoteCatalogRecommendation_WireGolden(t *testing.T) {
	got, err := QuoteCatalogRecommendation(context.Background(), wireCatalogClient{}, testEC2RIRecommendation())
	require.NoError(t, err)
	require.Equal(t, QuoteStatusQuote, got.Status)
	assertParityGolden(t, "catalog_quote.golden.json", insurancetest.CatalogQuoteGolden, got.Quote)
}
