package insurance

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func TestExtractEC2RIParams(t *testing.T) {
	t.Parallel()
	// Value ComputeDetails and ServiceCompute are accepted.
	rec := testEC2RIRecommendation()
	rec.Service = common.ServiceCompute
	rec.Term = common.Term3Year
	rec.PaymentOption = common.PaymentAllUpfront
	rec.Details = common.ComputeDetails{InstanceType: "m5.large", Platform: "Linux/UNIX", Tenancy: "default"}
	p, ok := extractEC2RIParams(rec)
	assert.True(t, ok)
	assert.Equal(t, "three_year", p.nativeTerm)
	assert.Equal(t, PaymentAllUpfront, p.payment)

	// Non-ComputeDetails, mismatched instance type, bad count or wrong commitment fail closed.
	for _, mut := range []func(*common.Recommendation){
		func(r *common.Recommendation) { r.Details = &common.DatabaseDetails{Engine: "mysql"} },
		func(r *common.Recommendation) { r.ResourceType = "c5.large" },
		func(r *common.Recommendation) { r.Count = 0 },
		func(r *common.Recommendation) { r.CommitmentType = common.CommitmentSavingsPlan },
		func(r *common.Recommendation) { r.Region = "us-east-1\n" },
	} {
		bad := testEC2RIRecommendation()
		mut(bad)
		_, valid := extractEC2RIParams(bad)
		assert.False(t, valid)
	}
}
