package recommendations

import (
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer/types"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// parseSavingsPlansRecommendations converts Savings Plans recommendations.
func (c *Client) parseSavingsPlansRecommendations(
	spRec *types.SavingsPlansPurchaseRecommendation,
	params *common.RecommendationParams,
	planType types.SupportedSavingsPlansType,
	page int,
) ([]common.Recommendation, error) {
	var recommendations []common.Recommendation
	incomplete := &IncompleteRecommendationsError{}

	for i := range spRec.SavingsPlansPurchaseRecommendationDetails {
		detail := &spRec.SavingsPlansPurchaseRecommendationDetails[i]
		rec, err := c.parseSavingsPlanDetail(detail, params, planType)
		if err != nil {
			incomplete.FailedDetails++
			incomplete.Causes = append(incomplete.Causes, fmt.Errorf("service %s term %s payment %s plan %s page %d detail %d: %w",
				params.Service, params.Term, params.PaymentOption, planType, page, i, err))
			log.Printf("WARNING: skipping SP recommendation (provider=aws service=%s planType=%s): %v", params.Service, planType, err)
			continue
		}
		if rec != nil {
			recommendations = append(recommendations, *rec)
		}
	}

	if incomplete.FailedDetails > 0 {
		return recommendations, incomplete
	}
	return recommendations, nil
}

// parseOptionalFloat parses a *string pointer as float64.
//   - nil pointer (field absent from API response): returns (0, nil) — absent
//     is acceptable; callers treat 0 as "not available".
//   - non-nil pointer that fails ParseFloat (present but unparseable): returns
//     (0, error) — mirrors the RI path (parseAWSCostDetails) which errors on
//     the same class rather than silently substituting 0. Callers must propagate
//     this error and drop the recommendation so a corrupt money figure never
//     reaches the scheduler or frontend.
//   - non-nil pointer that parses to NaN or ±Inf: returns (0, error). Go's
//     strconv.ParseFloat accepts "NaN", "Inf", "+Inf", "-Inf" (and Infinity
//     variants) as valid with a nil error, so without this guard a corrupt
//     non-finite money value would flow straight through to the scheduler and
//     frontend. Reject non-finite values the same way as unparseable ones.
//   - non-nil pointer that parses to a negative value: returns (0, error). Every
//     field this parses (SP/RI cost, commitment, savings, savings %, utilization)
//     is non-negative by construction; a negative is corrupt in the same way a
//     non-finite value is. Applies the same checks as parseSPFloat.
func parseOptionalFloat(field string, s *string) (float64, error) {
	if s == nil {
		return 0, nil
	}
	val, err := strconv.ParseFloat(*s, 64)
	if err != nil {
		return 0, fmt.Errorf("failed to parse %s %q: %w", field, *s, err)
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, fmt.Errorf("%s %q is not a finite number", field, *s)
	}
	if val < 0 {
		return 0, fmt.Errorf("%s %q is negative, which is invalid for a financial metric", field, *s)
	}
	return val, nil
}

// parseOptionalFloatOrWarn parses a *string as float64 but treats present-but-
// unparseable as a non-fatal warning (logs and returns 0). Use ONLY for
// display-only fields (RI AverageUtilization) where a bad value degrades gracefully. Money fields and any value a
// sizing path reads (average instances used, SP estimated utilization) must use
// parseOptionalFloat and propagate the error: 0 means "no signal" to sizing.
func parseOptionalFloatOrWarn(field string, s *string) float64 {
	val, err := parseOptionalFloat(field, s)
	if err != nil {
		log.Printf("WARNING: %v — treating as 0", err)
		return 0
	}
	return val
}

const monthsPerYear = 12.0

// ec2SPFields holds the Cost Explorer SavingsPlansDetails fields that are
// specific to EC2Instance Savings Plans. Extracted from parseSavingsPlanDetail
// to keep that function's cyclomatic complexity under the gocyclo-10 threshold.
type ec2SPFields struct {
	instanceFamily string
	region         string
	offeringID     string
}

// extractEC2SPFields reads InstanceFamily, Region, and OfferingId from the
// CE SavingsPlansDetails nested struct for EC2Instance plan recommendations.
// Returns a zero-value struct (all empty strings) for non-EC2Instance plan
// types and when SavingsPlansDetails is nil, so callers do not need a nil guard.
// Region is normalized (see normalizeRegionName) to match the reservation
// parsers in parser_services.go, so downstream region filtering (see
// service_client.go's filterByIncludedRegions) compares against the same
// canonical region codes rather than occasionally raw CE display names.
func extractEC2SPFields(planType types.SupportedSavingsPlansType, detail *types.SavingsPlansPurchaseRecommendationDetail) ec2SPFields {
	if planType != types.SupportedSavingsPlansTypeEc2InstanceSp || detail.SavingsPlansDetails == nil {
		return ec2SPFields{}
	}
	return ec2SPFields{
		instanceFamily: aws.ToString(detail.SavingsPlansDetails.InstanceFamily),
		region:         normalizeRegionName(aws.ToString(detail.SavingsPlansDetails.Region)),
		offeringID:     aws.ToString(detail.SavingsPlansDetails.OfferingId),
	}
}

// spPlanTypeDisplayString converts a SupportedSavingsPlansType to a
// human-readable plan-type label used in SavingsPlanDetails.PlanType.
// Returns the raw SDK string for unrecognized types (forward-compat).
func spPlanTypeDisplayString(pt types.SupportedSavingsPlansType) string {
	switch pt {
	case types.SupportedSavingsPlansTypeComputeSp:
		return "Compute"
	case types.SupportedSavingsPlansTypeEc2InstanceSp:
		return "EC2Instance"
	case types.SupportedSavingsPlansTypeSagemakerSp:
		return "SageMaker"
	case types.SupportedSavingsPlansTypeDatabaseSp:
		return "Database"
	}
	return string(pt)
}

// spRecurringMonthlyCost returns the monthly recurring payment of a Savings
// Plan: (hourly x 8760 x years - upfront) / (12 x years).
func spRecurringMonthlyCost(hourly, upfront float64, term, paymentOption string) (float64, error) {
	payment, err := common.ParsePaymentOption(paymentOption)
	if err != nil {
		return 0, fmt.Errorf("savings plan recurring cost: %w", err)
	}
	if payment == common.PaymentAllUpfront {
		return 0, nil
	}
	var years float64
	switch common.Term(term) {
	case common.Term1Year, "1":
		years = 1
	case common.Term3Year, "3":
		years = 3
	default:
		return 0, fmt.Errorf("savings plan recurring cost: unsupported term %q", term)
	}
	monthly := (hourly*common.HoursPerYear*years - upfront) / (monthsPerYear * years)
	if monthly < 0 {
		return 0, fmt.Errorf("savings plan recurring cost: upfront %.2f exceeds the %.2f total commitment (hourly %.4f, term %s)", upfront, hourly*common.HoursPerYear*years, hourly, term)
	}
	return monthly, nil
}

// spNumbers holds the numeric fields of one SP recommendation detail.
type spNumbers struct {
	hourlyCommitment, monthlySavings, upfrontCost float64
	savingsPercent, recommendedUtilization        float64
	hourlyOnDemand                                float64
}

// parseSPNumbers strictly parses every numeric field of detail. A nil field is
// absent and yields 0; a present-but-invalid one (unparseable, non-finite,
// negative) fails the whole detail, as on the RI path. EstimatedAverageUtilization
// is a sizing input where 0 means "no signal", so it must not degrade silently.
func parseSPNumbers(detail *types.SavingsPlansPurchaseRecommendationDetail) (spNumbers, error) {
	var n spNumbers
	for _, f := range []struct {
		src  *string
		dst  *float64
		name string
	}{
		{src: detail.HourlyCommitmentToPurchase, dst: &n.hourlyCommitment, name: "HourlyCommitmentToPurchase"},
		{src: detail.EstimatedMonthlySavingsAmount, dst: &n.monthlySavings, name: "EstimatedMonthlySavingsAmount"},
		{src: detail.UpfrontCost, dst: &n.upfrontCost, name: "UpfrontCost"},
		{src: detail.EstimatedSavingsPercentage, dst: &n.savingsPercent, name: "EstimatedSavingsPercentage"},
		{src: detail.EstimatedAverageUtilization, dst: &n.recommendedUtilization, name: "EstimatedAverageUtilization"},
		{src: detail.CurrentAverageHourlyOnDemandSpend, dst: &n.hourlyOnDemand, name: "CurrentAverageHourlyOnDemandSpend"},
	} {
		v, err := parseOptionalFloat(f.name, f.src)
		if err != nil {
			return spNumbers{}, err
		}
		*f.dst = v
	}
	return n, nil
}

// parseSavingsPlanDetail converts a single Savings Plan recommendation detail
// into a *common.Recommendation. Returns (nil, error) when any money field
// (HourlyCommitmentToPurchase, EstimatedMonthlySavingsAmount, UpfrontCost,
// CurrentAverageHourlyOnDemandSpend), the savings percentage or the estimated
// utilization is present in the API response but cannot be parsed, mirroring
// the RI path which errors on the same class rather than substituting 0.
func (c *Client) parseSavingsPlanDetail(
	detail *types.SavingsPlansPurchaseRecommendationDetail,
	params *common.RecommendationParams,
	planType types.SupportedSavingsPlansType,
) (*common.Recommendation, error) {
	if err := requireUSD(aws.ToString(detail.CurrencyCode)); err != nil {
		return nil, fmt.Errorf("account %s: %w", aws.ToString(detail.AccountId), err)
	}
	nums, err := parseSPNumbers(detail)
	if err != nil {
		return nil, err
	}
	hourlyCommitment, monthlySavings, upfrontCost := nums.hourlyCommitment, nums.monthlySavings, nums.upfrontCost
	savingsPercent, recommendedUtilization := nums.savingsPercent, nums.recommendedUtilization
	// onDemandCost is the canonical monthly on-demand baseline for this SP
	// recommendation. AWS Cost Explorer returns the average hourly on-demand
	// spend over the lookback period in CurrentAverageHourlyOnDemandSpend;
	// multiplying by common.HoursPerMonth gives the monthly equivalent, which is the
	// denominator AWS uses internally when computing EstimatedSavingsPercentage.
	// We surface it as OnDemandCost so the frontend can use the provider-
	// supplied value directly instead of reconstructing from
	// monthly_cost + savings + amortized (which is less accurate for SP rows
	// where monthly_cost reflects only the no-upfront recurring charge, not
	// the full on-demand baseline). See #303.
	onDemandCost := nums.hourlyOnDemand * common.HoursPerMonth
	if detail.CurrentAverageHourlyOnDemandSpend == nil {
		// CurrentAverageHourlyOnDemandSpend absent from AWS CE response — onDemandCost
		// will be 0 and the scheduler's nonZeroPtr will store nil, causing the
		// frontend to fall back to the reconstruction formula. Log so operators
		// can detect when the API field is missing. See #321.
		log.Printf("WARNING: CurrentAverageHourlyOnDemandSpend is nil for SP recommendation (planType=%s, account=%s) — Effective %% will use reconstruction fallback", planType, aws.ToString(detail.AccountId))
	}

	planTypeStr := spPlanTypeDisplayString(planType)

	accountID := ""
	if detail.AccountId != nil {
		accountID = aws.ToString(detail.AccountId)
	}

	// Extract EC2Instance-specific routing data from CE's SavingsPlansDetails.
	// See extractEC2SPFields for the extraction logic and field semantics.
	ec2Fields := extractEC2SPFields(planType, detail)

	// RecurringMonthlyCost is the part of the commitment billed monthly, i.e.
	// the total commitment (HourlyCommitmentToPurchase x hours in the term)
	// minus the upfront payment CE quotes, spread over the term's months.
	// CE exposes no recurring-only field. all-upfront is an explicit 0 and
	// no-upfront reduces to hourly x 730. nil means CE sent no hourly commitment.
	var recurringMonthlyCost *float64
	if detail.HourlyCommitmentToPurchase != nil {
		monthly, err := spRecurringMonthlyCost(hourlyCommitment, upfrontCost, params.Term, params.PaymentOption)
		if err != nil {
			return nil, err
		}
		recurringMonthlyCost = &monthly
	}
	currency := aws.ToString(detail.CurrencyCode)
	if strings.TrimSpace(currency) == "" {
		currency = ""
	}

	return &common.Recommendation{
		Provider:       common.ProviderAWS,
		Service:        serviceSlugForPlanType(planType),
		PaymentOption:  common.PaymentOption(params.PaymentOption),
		Term:           common.Term(params.Term),
		CommitmentType: common.CommitmentSavingsPlan,
		Count:          1,
		// ResourceType and Region are the duplicate-check identity; they must match
		// what savingsplans.Client.toCommitment stamps on a held plan.
		ResourceType:           spResourceType(planTypeStr, ec2Fields.instanceFamily),
		Region:                 ec2Fields.region,
		EstimatedSavings:       monthlySavings,
		SavingsPercentage:      savingsPercent,
		CommitmentCost:         upfrontCost,
		CommitmentCurrency:     commitmentCurrency(currency, params.PaymentOption, detail.UpfrontCost != nil, upfrontCost, recurringMonthlyCost),
		OnDemandCost:           onDemandCost,
		Priced:                 detail.CurrentAverageHourlyOnDemandSpend != nil && detail.EstimatedMonthlySavingsAmount != nil,
		RecurringMonthlyCost:   recurringMonthlyCost,
		CoveredOnDemandCost:    spCoveredOnDemandCost(detail, hourlyCommitment, monthlySavings),
		RecommendedUtilization: recommendedUtilization,
		Timestamp:              time.Now(),
		Account:                accountID,
		Details: &common.SavingsPlanDetails{
			PlanType:         planTypeStr,
			HourlyCommitment: hourlyCommitment,
			InstanceFamily:   ec2Fields.instanceFamily,
			Region:           ec2Fields.region,
			OfferingID:       ec2Fields.offeringID,
		},
	}, nil
}

// spResourceType is the plan type, with the instance family appended for EC2
// Instance plans: a plan for one family does not cover another, and the duplicate
// check is a count budget per key. Mirrors savingsplans.Client.toCommitment.
func spResourceType(planType, instanceFamily string) string {
	if instanceFamily == "" {
		return planType
	}
	return planType + ":" + instanceFamily
}

// planTypesForParams resolves which AWS Cost Explorer plan types to query
// for a given RecommendationParams. When params.Service is one of the four
// per-plan-type slugs the result is a single-element slice for that type;
// otherwise it falls back to the legacy IncludeSPTypes/ExcludeSPTypes filter.
// See the getSavingsPlansRecommendations docstring for the full resolution
// order.
func planTypesForParams(params *common.RecommendationParams) []types.SupportedSavingsPlansType {
	if pt, ok := planTypeForServiceSlug(params.Service); ok {
		return []types.SupportedSavingsPlansType{pt}
	}
	return getFilteredPlanTypes(params.IncludeSPTypes, params.ExcludeSPTypes)
}

// planTypeForServiceSlug maps a per-plan-type SP service slug to its
// Cost Explorer plan-type enum. Returns false for non-SP slugs and for the
// umbrella sentinel ServiceSavingsPlansAll (which still triggers the iterate-all
// fallback inside planTypesForParams).
func planTypeForServiceSlug(s common.ServiceType) (types.SupportedSavingsPlansType, bool) {
	switch s {
	case common.ServiceSavingsPlansCompute:
		return types.SupportedSavingsPlansTypeComputeSp, true
	case common.ServiceSavingsPlansEC2Instance:
		return types.SupportedSavingsPlansTypeEc2InstanceSp, true
	case common.ServiceSavingsPlansSageMaker:
		return types.SupportedSavingsPlansTypeSagemakerSp, true
	case common.ServiceSavingsPlansDatabase:
		return types.SupportedSavingsPlansTypeDatabaseSp, true
	}
	return "", false
}

// serviceSlugForPlanType is the inverse of planTypeForServiceSlug. Used by
// parseSavingsPlanDetail to tag each Recommendation with the per-plan-type
// slug rather than the umbrella sentinel, so downstream stats/filters can
// distinguish Compute SP from SageMaker SP recommendations.
func serviceSlugForPlanType(pt types.SupportedSavingsPlansType) common.ServiceType {
	switch pt {
	case types.SupportedSavingsPlansTypeComputeSp:
		return common.ServiceSavingsPlansCompute
	case types.SupportedSavingsPlansTypeEc2InstanceSp:
		return common.ServiceSavingsPlansEC2Instance
	case types.SupportedSavingsPlansTypeSagemakerSp:
		return common.ServiceSavingsPlansSageMaker
	case types.SupportedSavingsPlansTypeDatabaseSp:
		return common.ServiceSavingsPlansDatabase
	}
	return common.ServiceSavingsPlansAll
}

// normalizeFilterSet lowercases each entry in filters and returns them as a
// set (map[string]bool). Extracted from getFilteredPlanTypes so the function
// literal does not capture outer variables (gocritic unlambda).
func normalizeFilterSet(filters []string) map[string]bool {
	result := make(map[string]bool, len(filters))
	for _, f := range filters {
		result[strings.ToLower(f)] = true
	}
	return result
}

// getFilteredPlanTypes returns the list of Savings Plan types to query based
// on include/exclude filters. Iterates a fixed-order slice rather than a map
// so the returned order is deterministic — downstream "first plan type wins"
// behavior and test assertions can rely on it.
func getFilteredPlanTypes(includeSPTypes, excludeSPTypes []string) []types.SupportedSavingsPlansType {
	allPlanTypes := []struct {
		name string
		typ  types.SupportedSavingsPlansType
	}{
		{"compute", types.SupportedSavingsPlansTypeComputeSp},
		{"ec2instance", types.SupportedSavingsPlansTypeEc2InstanceSp},
		{"sagemaker", types.SupportedSavingsPlansTypeSagemakerSp},
		{"database", types.SupportedSavingsPlansTypeDatabaseSp},
	}

	includeMap := normalizeFilterSet(includeSPTypes)
	excludeMap := normalizeFilterSet(excludeSPTypes)

	var result []types.SupportedSavingsPlansType

	// If include list is specified, only include those types.
	if len(includeMap) > 0 {
		for _, item := range allPlanTypes {
			if includeMap[item.name] && !excludeMap[item.name] {
				result = append(result, item.typ)
			}
		}
	} else {
		// Include all types except those in the exclude list.
		for _, item := range allPlanTypes {
			if !excludeMap[item.name] {
				result = append(result, item.typ)
			}
		}
	}

	return result
}
