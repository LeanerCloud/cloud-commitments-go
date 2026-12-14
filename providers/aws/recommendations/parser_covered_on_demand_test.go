package recommendations

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// riCoveredFixture builds a Cost Explorer RI detail from the SDK type with the
// fields the covered on-demand formula reads. A nil argument leaves the field
// absent. The figures are constructed, not recorded from a live response.
func riCoveredFixture(qty string, upfront, recurring, savings, util *string) *types.ReservationPurchaseRecommendationDetail {
	return &types.ReservationPurchaseRecommendationDetail{
		RecommendedNumberOfInstancesToPurchase: aws.String(qty),
		UpfrontCost:                            upfront,
		RecurringStandardMonthlyCost:           recurring,
		EstimatedMonthlySavingsAmount:          savings,
		EstimatedMonthlyOnDemandCost:           aws.String("999"),
		AverageUtilization:                     util,
		CurrencyCode:                           aws.String("USD"),
		InstanceDetails: &types.InstanceDetails{EC2InstanceDetails: &types.EC2InstanceDetails{
			InstanceType: aws.String("m5.large"), Platform: aws.String("Linux/UNIX"),
			Region: aws.String("us-east-1"), Tenancy: aws.String("shared"),
		}},
	}
}

func TestParseRecommendationDetail_CoveredOnDemandCost(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payment string
		term    string
		detail  *types.ReservationPurchaseRecommendationDetail
		want    float64
	}{
		// eff = 50 + 1200/12 = 150; covered = 150 + 100.
		{"partial upfront 1yr", "partial-upfront", "1yr",
			riCoveredFixture("4", aws.String("1200"), aws.String("50"), aws.String("100"), nil), 250},
		// 60% utilization does not change the covered figure: eff = 30 + 600/12 = 80; covered = 80 + 45.
		{"60 percent utilization", "partial-upfront", "1yr",
			riCoveredFixture("4", aws.String("600"), aws.String("30"), aws.String("45"), aws.String("60")), 125},
		// all upfront, recurring absent: eff = 3600/36 = 100; covered = 100 + 40.
		{"all upfront 3yr", "all-upfront", "3yr",
			riCoveredFixture("4", aws.String("3600"), nil, aws.String("40"), nil), 140},
		// no upfront, upfront absent: eff = 200; covered = 200 + 80.
		{"no upfront 1yr", "no-upfront", "1yr",
			riCoveredFixture("4", nil, aws.String("200"), aws.String("80"), nil), 280},
		// CE quantity 2.5 buys 2: 250 * 2/2.5.
		{"rounded count scales", "partial-upfront", "1yr",
			riCoveredFixture("2.5", aws.String("1200"), aws.String("50"), aws.String("100"), nil), 200},
		{"fraction rounding to zero instances", "partial-upfront", "1yr",
			riCoveredFixture("0.5", aws.String("1200"), aws.String("50"), aws.String("100"), nil), 0},
		{"savings absent stays unknown", "partial-upfront", "1yr",
			riCoveredFixture("4", aws.String("1200"), aws.String("50"), nil, nil), 0},
		{"recurring absent on partial upfront stays unknown", "partial-upfront", "1yr",
			riCoveredFixture("4", aws.String("1200"), nil, aws.String("100"), nil), 0},
		{"zero figures", "no-upfront", "1yr",
			riCoveredFixture("4", aws.String("0"), aws.String("0"), aws.String("0"), nil), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := common.RecommendationParams{Service: common.ServiceEC2, PaymentOption: tc.payment, Term: tc.term, LookbackPeriod: "7d"}
			rec, err := (&Client{}).parseRecommendationDetail(context.Background(), tc.detail, params)
			require.NoError(t, err)
			require.NotNil(t, rec)
			assert.InDelta(t, tc.want, rec.CoveredOnDemandCost, 1e-9)
		})
	}
}

func TestParseRecommendationDetail_CoveredOnDemandCostGarbage(t *testing.T) {
	t.Parallel()
	params := common.RecommendationParams{Service: common.ServiceEC2, PaymentOption: "partial-upfront", Term: "1yr", LookbackPeriod: "7d"}

	// A garbage money string fails the whole detail; no figure is fabricated.
	rec, err := (&Client{}).parseRecommendationDetail(context.Background(),
		riCoveredFixture("4", aws.String("1200"), aws.String("n/a"), aws.String("100"), nil), params)
	require.Error(t, err)
	assert.Nil(t, rec)

	// The helper itself yields zero for unusable inputs, and for an unusable term.
	bad := riCoveredFixture("4", aws.String("1200"), aws.String("n/a"), aws.String("100"), nil)
	assert.Zero(t, riCoveredOnDemandCost(bad, params))
	good := riCoveredFixture("4", aws.String("1200"), aws.String("50"), aws.String("100"), nil)
	assert.InDelta(t, 250, riCoveredOnDemandCost(good, params), 1e-9)
	params.Term = "5yr"
	assert.Zero(t, riCoveredOnDemandCost(good, params))
}

func TestParseSavingsPlanDetail_CoveredOnDemandCost(t *testing.T) {
	t.Parallel()
	sp := func(hourly, savings, upfront, util *string) *types.SavingsPlansPurchaseRecommendationDetail {
		return &types.SavingsPlansPurchaseRecommendationDetail{
			HourlyCommitmentToPurchase:        hourly,
			EstimatedMonthlySavingsAmount:     savings,
			UpfrontCost:                       upfront,
			EstimatedAverageUtilization:       util,
			CurrentAverageHourlyOnDemandSpend: aws.String("9"),
			CurrencyCode:                      aws.String("USD"),
		}
	}
	for _, tc := range []struct {
		name    string
		payment string
		detail  *types.SavingsPlansPurchaseRecommendationDetail
		want    float64
	}{
		// 2.5 * 730 + 300.
		{"no upfront", "no-upfront", sp(aws.String("2.5"), aws.String("300"), aws.String("0"), aws.String("98")), 2125},
		// 1.2 * 730 + 150; the upfront does not change the commitment's monthly cost.
		{"all upfront 1yr", "all-upfront", sp(aws.String("1.2"), aws.String("150"), aws.String("10512"), aws.String("80")), 1026},
		{"hourly absent stays unknown", "no-upfront", sp(nil, aws.String("300"), aws.String("0"), nil), 0},
		{"savings absent stays unknown", "no-upfront", sp(aws.String("2.5"), nil, aws.String("0"), nil), 0},
		{"zero figures", "no-upfront", sp(aws.String("0"), aws.String("0"), aws.String("0"), nil), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := common.RecommendationParams{PaymentOption: tc.payment, Term: "1yr", LookbackPeriod: "7d"}
			rec, err := (&Client{}).parseSavingsPlanDetail(tc.detail, &params, types.SupportedSavingsPlansTypeComputeSp)
			require.NoError(t, err)
			require.NotNil(t, rec)
			assert.InDelta(t, tc.want, rec.CoveredOnDemandCost, 1e-9)
		})
	}

	params := common.RecommendationParams{PaymentOption: "no-upfront", Term: "1yr", LookbackPeriod: "7d"}
	rec, err := (&Client{}).parseSavingsPlanDetail(sp(aws.String("x"), aws.String("300"), aws.String("0"), nil), &params, types.SupportedSavingsPlansTypeComputeSp)
	require.Error(t, err)
	assert.Nil(t, rec)
}

// TestRIRateTermsErrorPrecedence pins the field order of riRateTerms: a garbage
// AverageUtilization is a plain error even when the recurring cost is absent,
// because ErrNoRICommitmentRate is soft-skipped by callers.
func TestRIRateTermsErrorPrecedence(t *testing.T) {
	t.Parallel()
	d := riCoveredFixture("4", aws.String("1200"), nil, aws.String("100"), aws.String("garbage"))
	_, _, err := riRateTerms(d, types.PaymentOptionPartialUpfront, 12)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNoRICommitmentRate)
	assert.Contains(t, err.Error(), "AverageUtilization")

	d.AverageUtilization = aws.String("60")
	_, _, err = riRateTerms(d, types.PaymentOptionPartialUpfront, 12)
	assert.ErrorIs(t, err, ErrNoRICommitmentRate)
}
