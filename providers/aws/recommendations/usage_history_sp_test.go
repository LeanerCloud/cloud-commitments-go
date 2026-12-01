package recommendations

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// spRecs returns one Savings Plan recommendation per plan type, shaped like
// the parser output (identity fields filled in), plus the umbrella slug.
func spRecs() []common.Recommendation {
	return []common.Recommendation{
		{Service: common.ServiceSavingsPlansCompute, CommitmentType: common.CommitmentSavingsPlan, Region: "us-east-1", ResourceType: "Compute"},
		{Service: common.ServiceSavingsPlansEC2Instance, CommitmentType: common.CommitmentSavingsPlan, Region: "us-east-1", ResourceType: "EC2Instance:m5"},
		{Service: common.ServiceSavingsPlansSageMaker, CommitmentType: common.CommitmentSavingsPlan, Region: "us-east-1", ResourceType: "SageMaker"},
		{Service: common.ServiceSavingsPlansDatabase, CommitmentType: common.CommitmentSavingsPlan, Region: "us-east-1", ResourceType: "Database"},
		{Service: common.ServiceSavingsPlansAll, CommitmentType: common.CommitmentSavingsPlan, Region: "us-east-1", ResourceType: "Compute"},
	}
}

func TestAttachDailyUsageHistory_SkipsSavingsPlans(t *testing.T) {
	t.Parallel()
	mock := &mockCoverageCE{coverageOutput: buildDailyOutput()}
	client := NewClientWithAPI(mock, "us-east-1")

	recs := spRecs()
	client.AttachDailyUsageHistory(context.Background(), recs)

	assert.Zero(t, mock.coverageCalls, "Savings Plans must not trigger GetReservationCoverage")
	for i := range recs {
		assert.Nil(t, recs[i].UsageHistory, "rec[%d] %s", i, recs[i].Service)
	}
}

// Each skip condition must hold on its own: a mis-typed rec with only one of
// the two Savings Plan markers is still skipped.
func TestAttachDailyUsageHistory_SkipsSavingsPlanByEitherMarker(t *testing.T) {
	t.Parallel()
	mock := &mockCoverageCE{coverageOutput: buildDailyOutput()}
	client := NewClientWithAPI(mock, "us-east-1")

	recs := []common.Recommendation{
		{Service: common.ServiceSavingsPlansEC2Instance, Region: "us-east-1", ResourceType: "EC2Instance:m5"},
		{Service: common.ServiceEC2, CommitmentType: common.CommitmentSavingsPlan, Region: "us-east-1", ResourceType: "m5.large"},
	}
	client.AttachDailyUsageHistory(context.Background(), recs)

	assert.Zero(t, mock.coverageCalls)
}

func TestAttachDailyUsageHistory_MixedBatchOnlyReservedInstances(t *testing.T) {
	t.Parallel()
	mock := &mockCoverageCE{coverageOutput: buildDailyOutput()}
	client := NewClientWithAPI(mock, "us-east-1")

	recs := append(spRecs(), common.Recommendation{
		Service: common.ServiceEC2, CommitmentType: common.CommitmentReservedInstance, Region: "us-east-1", ResourceType: "m5.large",
	})
	client.AttachDailyUsageHistory(context.Background(), recs)

	assert.Equal(t, 1, mock.coverageCalls, "only the RI rec is queried")
	require.NotNil(t, recs[len(recs)-1].UsageHistory)
	for i := range recs[:len(recs)-1] {
		assert.Nil(t, recs[i].UsageHistory, "SP rec[%d]", i)
	}
}
