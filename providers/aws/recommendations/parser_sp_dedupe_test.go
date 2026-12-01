package recommendations

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/aws/aws-sdk-go-v2/service/savingsplans"
	sptypes "github.com/aws/aws-sdk-go-v2/service/savingsplans/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/recfilter"
	spclient "github.com/LeanerCloud/cloud-commitments-go/providers/aws/services/savingsplans"
)

// heldPlansAPI serves a fixed DescribeSavingsPlans answer; the other calls are unused.
type heldPlansAPI struct {
	spclient.API
	plans []sptypes.SavingsPlan
}

func (h heldPlansAPI) DescribeSavingsPlans(context.Context, *savingsplans.DescribeSavingsPlansInput, ...func(*savingsplans.Options)) (*savingsplans.DescribeSavingsPlansOutput, error) {
	return &savingsplans.DescribeSavingsPlansOutput{SavingsPlans: h.plans}, nil
}

func heldPlan(planType sptypes.SavingsPlanType, family string, region *string) sptypes.SavingsPlan {
	plan := sptypes.SavingsPlan{
		SavingsPlanId: aws.String("sp-1"), SavingsPlanType: planType, State: sptypes.SavingsPlanStateActive,
		Region: region,
		Start:  aws.String(time.Now().Add(-10 * time.Minute).Format(time.RFC3339)),
		End:    aws.String(time.Now().AddDate(1, 0, 0).Format(time.RFC3339)),
	}
	if family != "" {
		plan.Ec2InstanceFamily = aws.String(family)
	}
	return plan
}

// parsedRec runs the real parser on a Cost Explorer detail.
func parsedRec(t *testing.T, planType types.SupportedSavingsPlansType, family, region, term, payment string) common.Recommendation {
	t.Helper()
	detail := &types.SavingsPlansPurchaseRecommendationDetail{
		HourlyCommitmentToPurchase:    aws.String("0.50"),
		EstimatedMonthlySavingsAmount: aws.String("30.00"),
		EstimatedSavingsPercentage:    aws.String("20.0"),
		UpfrontCost:                   aws.String("0"),
	}
	if planType == types.SupportedSavingsPlansTypeEc2InstanceSp {
		detail.SavingsPlansDetails = &types.SavingsPlansDetails{InstanceFamily: aws.String(family), Region: aws.String(region)}
	}
	rec, err := (&Client{}).parseSavingsPlanDetail(detail, &common.RecommendationParams{Term: term, PaymentOption: payment}, planType)
	require.NoError(t, err)
	return *rec
}

func passedAgainst(t *testing.T, held sptypes.SavingsPlan, planType sptypes.SavingsPlanType, recs ...common.Recommendation) []common.Recommendation {
	t.Helper()
	client := spclient.NewClient(aws.Config{}, planType)
	client.SetSavingsPlansAPI(heldPlansAPI{plans: []sptypes.SavingsPlan{held}})
	passed, _, err := recfilter.NewDuplicateChecker(0).AdjustRecommendationsForExisting(context.Background(), recs, client)
	require.NoError(t, err)
	return passed
}

func TestSavingsPlanRecentPlanIsFilteredForEveryTypeTermAndPayment(t *testing.T) {
	t.Parallel()
	kinds := []struct {
		ce   types.SupportedSavingsPlansType
		held sptypes.SavingsPlanType
	}{
		{types.SupportedSavingsPlansTypeComputeSp, sptypes.SavingsPlanTypeCompute},
		{types.SupportedSavingsPlansTypeEc2InstanceSp, sptypes.SavingsPlanTypeEc2Instance},
		{types.SupportedSavingsPlansTypeSagemakerSp, sptypes.SavingsPlanTypeSagemaker},
		{types.SupportedSavingsPlansTypeDatabaseSp, sptypes.SavingsPlanTypeDatabase},
	}
	for _, k := range kinds {
		for _, term := range []string{"1yr", "3yr"} {
			for _, payment := range []string{"no-upfront", "partial-upfront", "all-upfront"} {
				for _, region := range []*string{nil, aws.String(""), aws.String("us-east-1")} {
					family := ""
					if k.held == sptypes.SavingsPlanTypeEc2Instance {
						family = "m5"
						if region == nil || *region == "" {
							continue // EC2 Instance plans always carry a region
						}
					}
					rec := parsedRec(t, k.ce, family, "us-east-1", term, payment)
					assert.Empty(t, passedAgainst(t, heldPlan(k.held, family, region), k.held, rec),
						"%s %s %s region=%v", k.held, term, payment, region)
				}
			}
		}
	}
}

func TestSavingsPlanEC2InstanceDedupeMatchesFamilyAndRegion(t *testing.T) {
	t.Parallel()
	held := heldPlan(sptypes.SavingsPlanTypeEc2Instance, "m5", aws.String("us-east-1"))
	c5 := parsedRec(t, types.SupportedSavingsPlansTypeEc2InstanceSp, "c5", "us-east-1", "1yr", "no-upfront")
	m5 := parsedRec(t, types.SupportedSavingsPlansTypeEc2InstanceSp, "m5", "us-east-1", "1yr", "no-upfront")
	m5West := parsedRec(t, types.SupportedSavingsPlansTypeEc2InstanceSp, "m5", "eu-west-1", "1yr", "no-upfront")

	// A retry after a partial failure: the bought m5 is filtered, the unbought c5 passes.
	passed := passedAgainst(t, held, sptypes.SavingsPlanTypeEc2Instance, c5, m5, m5West)
	require.Len(t, passed, 2)
	assert.Equal(t, "EC2Instance:c5", passed[0].ResourceType)
	assert.Equal(t, "eu-west-1", passed[1].Region)
}

func TestSavingsPlanOtherPlanTypePasses(t *testing.T) {
	t.Parallel()
	held := heldPlan(sptypes.SavingsPlanTypeCompute, "", nil)
	rec := parsedRec(t, types.SupportedSavingsPlansTypeDatabaseSp, "", "", "1yr", "no-upfront")
	assert.Len(t, passedAgainst(t, held, sptypes.SavingsPlanTypeCompute, rec), 1)
}
