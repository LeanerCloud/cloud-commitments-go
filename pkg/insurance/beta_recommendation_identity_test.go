package insurance

import (
	"strings"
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
	rec.Details = common.ComputeDetails{InstanceType: "m5.large", Platform: "Red Hat Enterprise Linux", Tenancy: "default"}
	p, ok := extractEC2RIParams(rec)
	assert.True(t, ok)
	assert.Equal(t, "three_year", p.nativeTerm)
	assert.Equal(t, PaymentAllUpfront, p.payment)

	// Missing/nil Details, missing Platform/Tenancy, invalid runes/lengths, or wrong commitment fail closed.
	for _, mut := range []func(*common.Recommendation){
		func(r *common.Recommendation) { r.Details = nil },
		func(r *common.Recommendation) { r.Details = (*common.ComputeDetails)(nil) },
		func(r *common.Recommendation) { r.Details = &common.DatabaseDetails{Engine: "mysql"} },
		func(r *common.Recommendation) {
			r.Details = &common.ComputeDetails{InstanceType: "m5.large", Tenancy: "default"}
		},
		func(r *common.Recommendation) {
			r.Details = &common.ComputeDetails{InstanceType: "m5.large", Platform: "Linux/UNIX"}
		},
		func(r *common.Recommendation) { r.Details.(*common.ComputeDetails).Platform = "Linux\u2028" },
		func(r *common.Recommendation) {
			r.Details.(*common.ComputeDetails).Platform = strings.Repeat("a", maxVendorStrLen+1)
		},
		func(r *common.Recommendation) { r.Details.(*common.ComputeDetails).Tenancy = "default\x00" },
		func(r *common.Recommendation) { r.ResourceType = "c5.large" },
		func(r *common.Recommendation) { r.Count = 0 },
		func(r *common.Recommendation) { r.CommitmentType = common.CommitmentSavingsPlan },
		func(r *common.Recommendation) { r.Region = "us-east-1\n" },
		func(r *common.Recommendation) { r.Region = strings.Repeat("r", maxVendorStrLen+1) },
	} {
		bad := testEC2RIRecommendation()
		mut(bad)
		_, valid := extractEC2RIParams(bad)
		assert.False(t, valid)
	}
}
