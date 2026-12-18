package insurance

import "github.com/LeanerCloud/cloud-commitments-go/pkg/common"

type ec2RIParams struct {
	instanceType string
	platform     string
	tenancy      string
	nativeTerm   string
	payment      PaymentOption
}

func extractEC2RIParams(rec *common.Recommendation) (ec2RIParams, bool) {
	if !isEC2RIRecommendation(rec) {
		return ec2RIParams{}, false
	}
	cd, ok := computeDetailsFrom(rec.Details)
	if !ok {
		return ec2RIParams{}, false
	}
	inst := resolvedInstanceType(rec.ResourceType, cd.InstanceType)
	nativeTerm, termOK := mapCommonTermToArchera(rec.Term)
	payment, payOK := mapCommonPaymentToArchera(rec.PaymentOption)
	if !validIdentityField(inst, true) || !validIdentityField(cd.Platform, false) || !validIdentityField(cd.Tenancy, true) || !termOK || !payOK {
		return ec2RIParams{}, false
	}
	return ec2RIParams{
		instanceType: inst, platform: cd.Platform, tenancy: cd.Tenancy,
		nativeTerm: nativeTerm, payment: payment,
	}, true
}

func validIdentityField(s string, rejectSpace bool) bool {
	if s == "" || !validFilterValue(s) {
		return false
	}
	return !rejectSpace || usableSource(s)
}

func isEC2RIRecommendation(rec *common.Recommendation) bool {
	if rec.Provider != common.ProviderAWS || rec.CommitmentType != common.CommitmentReservedInstance {
		return false
	}
	if rec.Service != common.ServiceEC2 && rec.Service != common.ServiceCompute {
		return false
	}
	return rec.Count > 0 && validIdentityField(rec.Region, true)
}

func computeDetailsFrom(details common.ServiceDetails) (common.ComputeDetails, bool) {
	switch d := details.(type) {
	case *common.ComputeDetails:
		if d == nil {
			return common.ComputeDetails{}, false
		}
		return *d, true
	case common.ComputeDetails:
		return d, true
	default:
		return common.ComputeDetails{}, false
	}
}

func resolvedInstanceType(resourceType, detailType string) string {
	if detailType == "" {
		return resourceType
	}
	if resourceType != "" && resourceType != detailType {
		return ""
	}
	return detailType
}

func mapCommonTermToArchera(t common.Term) (string, bool) {
	switch t {
	case common.Term1Year:
		return "one_year", true
	case common.Term3Year:
		return "three_year", true
	default:
		return "", false
	}
}

func mapCommonPaymentToArchera(p common.PaymentOption) (PaymentOption, bool) {
	switch p {
	case common.PaymentNoUpfront:
		return PaymentNoUpfront, true
	case common.PaymentPartialUpfront:
		return PaymentPartialUpfront, true
	case common.PaymentAllUpfront:
		return PaymentAllUpfront, true
	default:
		return "", false
	}
}
