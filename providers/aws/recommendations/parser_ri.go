package recommendations

import (
	"context"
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

// parseRecommendations converts AWS recommendations to common.Recommendation format.
func (c *Client) parseRecommendations(ctx context.Context, awsRecs []types.ReservationPurchaseRecommendation, params common.RecommendationParams) ([]common.Recommendation, error) {
	var recommendations []common.Recommendation
	incomplete := &IncompleteRecommendationsError{}

	for r := range awsRecs {
		awsRec := &awsRecs[r]
		for i := range awsRec.RecommendationDetails {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			details := &awsRec.RecommendationDetails[i]
			rec, err := c.parseRecommendationDetail(ctx, details, params)
			if err != nil {
				if canceled := collectionCancellation(err); canceled != nil {
					return nil, canceled
				}
				incomplete.FailedDetails++
				incomplete.Causes = append(incomplete.Causes, fmt.Errorf("service %s term %s payment %s block %d detail %d: %w",
					params.Service, params.Term, params.PaymentOption, r, i, err))
				log.Printf("WARNING: Failed to parse recommendation detail %d, skipping (provider=aws service=%s): %v", i, params.Service, err)
				continue
			}

			if rec != nil {
				recommendations = append(recommendations, *rec)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if incomplete.FailedDetails > 0 {
		return recommendations, incomplete
	}
	return recommendations, nil
}

// parseRecommendationDetail converts a single AWS recommendation detail.
func (c *Client) parseRecommendationDetail(ctx context.Context, details *types.ReservationPurchaseRecommendationDetail, params common.RecommendationParams) (*common.Recommendation, error) {
	rec := &common.Recommendation{
		Provider:       common.ProviderAWS,
		Service:        params.Service,
		PaymentOption:  common.PaymentOption(params.PaymentOption),
		Term:           common.Term(params.Term),
		CommitmentType: common.CommitmentReservedInstance,
		Timestamp:      time.Now(),
	}

	if err := requireUSD(aws.ToString(details.CurrencyCode)); err != nil {
		return nil, fmt.Errorf("account %s: %w", aws.ToString(details.AccountId), err)
	}

	// Parse recommended quantity. RecommendedCount preserves AWS's pre-sizing
	// count so the CSV can show what AWS proposed alongside what --coverage /
	// --target-coverage chose; Count is the working value the sizing step
	// mutates.
	count, qty, roundedFromFraction, err := c.parseRecommendedQuantity(details)
	if err != nil {
		return nil, fmt.Errorf("failed to parse recommended quantity: %w", err)
	}
	rec.Count = count
	rec.RecommendedCount = count

	// Parse cost information
	rec.EstimatedSavings, rec.SavingsPercentage, err = c.parseCostInformation(details)
	if err != nil {
		return nil, fmt.Errorf("failed to parse cost information: %w", err)
	}

	// Extract account ID if available
	if details.AccountId != nil {
		rec.Account = aws.ToString(details.AccountId)
	}

	// Parse AWS-provided cost details
	if err := c.parseAWSCostDetails(rec, details); err != nil {
		return nil, fmt.Errorf("failed to parse AWS cost details: %w", err)
	}

	rec.CoveredOnDemandCost = riCoveredOnDemandCost(details, params)

	// Parse AWS's own break-even estimate so common.BreakEven prefers it over
	// the upfront/savings derivation
	if err := parseBreakEvenMonths(rec, details); err != nil {
		return nil, fmt.Errorf("failed to parse break-even: %w", err)
	}

	// Parse RI utilization signals used by --target-coverage sizing
	if err := c.parseRIUtilizationSignals(rec, details); err != nil {
		return nil, fmt.Errorf("failed to parse RI utilization signals: %w", err)
	}

	scaleToRoundedCount(rec, count, qty)

	// Parse service-specific details
	if err := c.parseServiceSpecificDetails(ctx, rec, details, params.Service); err != nil {
		return nil, err
	}

	if roundedFromFraction {
		log.Printf("WARNING: fractional recommended quantity %q rounds to 0 instances (service=%s account=%s region=%s instance_type=%s)",
			aws.ToString(details.RecommendedNumberOfInstancesToPurchase), rec.Service, rec.Account, rec.Region, rec.ResourceType)
	}

	return rec, nil
}

// parseRIUtilizationSignals populates AverageInstancesUsedPerHour and
// RecommendedUtilization from the CE response.
//
// AverageNumberOfInstancesUsedPerHour is a sizing input: --target-coverage
// treats zero as "no signal" and passes the rec through at AWS's full count
// (and --min-pool-size keeps avg<=0 recs), so a present-but-invalid value
// (unparsable, non-finite, negative, empty) must fail the detail instead of
// degrading to 0. A nil field is genuinely absent and stays 0. AverageUtilization
// is display-only here and degrades to 0 with a warning.
func (c *Client) parseRIUtilizationSignals(rec *common.Recommendation, details *types.ReservationPurchaseRecommendationDetail) error {
	// The field label carries service/account context so an error still
	// identifies which row was corrupt.
	ctx := fmt.Sprintf("service=%s account=%s", rec.Service, rec.Account)
	avg, err := parseOptionalFloat("AverageNumberOfInstancesUsedPerHour ("+ctx+")", details.AverageNumberOfInstancesUsedPerHour)
	if err != nil {
		return err
	}
	rec.AverageInstancesUsedPerHour = avg
	rec.RecommendedUtilization = parseOptionalFloatOrWarn(
		"AverageUtilization ("+ctx+")", details.AverageUtilization)
	return nil
}

// scaleToRoundedCount makes the figures CE reports for its (fractional)
// quantity agree with the rounded-down count that is actually bought (go#635
// option C). Money fields scale by count/qty through ScaleRecommendationCosts,
// the same row-extensive convention every sizing path uses (go#687); the
// savings percentage and break-even are ratios and stay as CE reported them.
// A quantity that rounds to 0 scales every money field to 0, and the percentage
// is zeroed too so the row cannot pass the savings gate for instances it does
// not buy; the caller warns.
func scaleToRoundedCount(rec *common.Recommendation, count int, qty float64) {
	if float64(count) == qty {
		return
	}
	*rec = common.ScaleRecommendationCosts(*rec, float64(count)/qty)
	if count == 0 {
		rec.SavingsPercentage = 0
	}
}

// parseRecommendedQuantity extracts the recommended quantity from details,
// rounded down so a purchase never exceeds CE's quantity (go#635 option C),
// and also returns the parsed quantity for scaling. The bool reports that a
// positive fractional quantity rounded down to 0; the caller warns once the
// recommendation's identity is known.
func (c *Client) parseRecommendedQuantity(details *types.ReservationPurchaseRecommendationDetail) (rounded int, qty float64, fractionRoundedToZero bool, err error) {
	if details.RecommendedNumberOfInstancesToPurchase == nil {
		return 0, 0, false, fmt.Errorf("recommended quantity not found")
	}

	raw := *details.RecommendedNumberOfInstancesToPurchase

	var count float64
	if _, scanErr := fmt.Sscanf(raw, "%f", &count); scanErr != nil {
		intCount, atoiErr := strconv.Atoi(raw)
		if atoiErr != nil {
			return 0, 0, false, fmt.Errorf("failed to parse quantity '%s' as float or int", raw)
		}
		count = float64(intCount)
	}
	if err := checkQuantityRange(raw, count); err != nil {
		return 0, 0, false, err
	}

	rounded = int(math.Floor(count))
	return rounded, count, rounded == 0 && count > 0, nil
}

// checkQuantityRange refuses a quantity that cannot be a purchase count.
// Sscanf %f accepts "NaN"/"Inf" (int(math.Floor(NaN)) is undefined), negatives
// are meaningless, and purchase APIs take an int32 count, so a larger value
// would saturate or truncate.
func checkQuantityRange(raw string, count float64) error {
	if math.IsNaN(count) || math.IsInf(count, 0) || count < 0 {
		return fmt.Errorf("recommended quantity %q is not a finite non-negative number", raw)
	}
	if count > math.MaxInt32 {
		return fmt.Errorf("recommended quantity %q exceeds %d", raw, math.MaxInt32)
	}
	return nil
}

// parseCostInformation extracts cost and savings information.
//
// EstimatedMonthlySavingsAmount represents the savings from buying the full
// recommended quantity, which AWS CE sizes for ~100% coverage of the account's
// historical on-demand demand. This is the 100%-coverage baseline the dashboard
// scaling in summarizeRecommendationsWithCoverage depends on (issue #215 audit).
func (c *Client) parseCostInformation(details *types.ReservationPurchaseRecommendationDetail) (estimatedSavings, savingsPercent float64, err error) {
	// Route through parseOptionalFloat so a present-but-non-finite CE money value
	// (NaN/Inf parse to a nil error under strconv.ParseFloat) is rejected the same
	// way as on the SP path, keeping this parser and the SP parser at genuine
	// parity. A nil pointer yields (0, nil).
	estimatedSavings, err = parseOptionalFloat("EstimatedMonthlySavingsAmount", details.EstimatedMonthlySavingsAmount)
	if err != nil {
		return 0, 0, err
	}
	savingsPercent, err = parseOptionalFloat("EstimatedMonthlySavingsPercentage", details.EstimatedMonthlySavingsPercentage)
	if err != nil {
		return 0, 0, err
	}

	return estimatedSavings, savingsPercent, nil
}

// parseAWSCostDetails extracts upfront, on-demand, and recurring monthly cost from AWS details.
//
// A present-but-unparseable cost string is a hard error, consistent with
// parseCostInformation: silently leaving the field at zero would surface a
// wrong money figure (e.g. a $0 upfront on an all-upfront RI) into the
// effective-savings math and purchase decisions with no signal.
func (c *Client) parseAWSCostDetails(rec *common.Recommendation, details *types.ReservationPurchaseRecommendationDetail) error {
	// All money fields route through parseOptionalFloat for the non-finite guard.
	rec.Priced = details.EstimatedMonthlyOnDemandCost != nil && details.EstimatedMonthlySavingsAmount != nil
	if details.UpfrontCost != nil {
		upfront, err := parseOptionalFloat("UpfrontCost", details.UpfrontCost)
		if err != nil {
			return err
		}
		rec.CommitmentCost = upfront
	}
	if details.EstimatedMonthlyOnDemandCost != nil {
		onDemand, err := parseOptionalFloat("EstimatedMonthlyOnDemandCost", details.EstimatedMonthlyOnDemandCost)
		if err != nil {
			return err
		}
		rec.OnDemandCost = onDemand
	} else {
		// EstimatedMonthlyOnDemandCost absent from AWS CE response — OnDemandCost
		// will be 0 and the scheduler's nonZeroPtr will store nil, causing the
		// frontend to fall back to the reconstruction formula. Log so operators
		// can detect when the API field is missing. See #321.
		log.Printf("WARNING: EstimatedMonthlyOnDemandCost is nil for RI recommendation (service=%s, account=%s) — Effective %% will use reconstruction fallback", rec.Service, rec.Account)
	}
	// RecurringStandardMonthlyCost is the recurring charge per month for this RI.
	// It is distinct from CommitmentCost (upfront) and EstimatedMonthlySavingsAmount.
	if details.RecurringStandardMonthlyCost != nil {
		monthly, err := parseOptionalFloat("RecurringStandardMonthlyCost", details.RecurringStandardMonthlyCost)
		if err != nil {
			return err
		}
		rec.RecurringMonthlyCost = &monthly
	}
	currency := aws.ToString(details.CurrencyCode)
	if strings.TrimSpace(currency) == "" {
		currency = ""
	}
	rec.CommitmentCurrency = commitmentCurrency(currency, string(rec.PaymentOption), details.UpfrontCost != nil, rec.CommitmentCost, rec.RecurringMonthlyCost)
	return nil
}

// riCoveredOnDemandCost is the monthly on-demand cost of the usage the detail's
// full CE quantity covers, from the formula GetRICommitmentRate uses. It is 0
// (unknown, never fabricated) when the term, payment option or a required field
// is unusable. It must be set before scaleToRoundedCount so it scales with the
// other money fields.
func riCoveredOnDemandCost(details *types.ReservationPurchaseRecommendationDetail, params common.RecommendationParams) float64 {
	payment, err := convertPaymentOptionE(params.PaymentOption)
	if err != nil {
		return 0
	}
	_, months, err := riRequestTerm(params.Term)
	if err != nil {
		return 0
	}
	_, covered, err := riEffectiveAndCoveredCost(details, payment, months)
	if err != nil {
		return 0
	}
	return covered
}

// parseBreakEvenMonths copies Cost Explorer's EstimatedBreakEvenInMonths into
// rec.BreakEvenMonths. common.BreakEven uses a positive provider value as is
// and only derives one from upfront and savings when it is unset, so AWS's
// own figure wins over the derivation, whose net-of-amortized-upfront reading
// of EstimatedMonthlySavingsAmount the AWS docs never state.
//
// An absent field leaves BreakEvenMonths at 0 ("unknown", derivation
// fallback). "0" is stored as 0 too, which BreakEven reads the same way, so a
// zero never short-circuits the derivation for an RI that does have an
// upfront. A present value that is unparsable, empty, non-finite or negative
// fails the detail like the other CE numeric fields: it is never replaced by
// a fabricated figure.
func parseBreakEvenMonths(rec *common.Recommendation, details *types.ReservationPurchaseRecommendationDetail) error {
	months, err := parseOptionalFloat("EstimatedBreakEvenInMonths", details.EstimatedBreakEvenInMonths)
	if err != nil {
		return err
	}
	rec.BreakEvenMonths = months
	return nil
}

func commitmentCurrency(currency, payment string, hasUpfront bool, upfront float64, monthly *float64) string {
	monthlyKnown := monthly != nil && math.Abs(*monthly) <= math.MaxFloat64
	var complete bool
	switch common.PaymentOption(payment) {
	case common.PaymentAllUpfront:
		complete = hasUpfront && (monthly == nil || *monthly == 0)
	case common.PaymentPartialUpfront:
		complete = hasUpfront && monthlyKnown
	case common.PaymentNoUpfront:
		complete = upfront == 0 && monthlyKnown
	}
	if complete {
		return currency
	}
	return ""
}

// serviceParserFunc defines the signature for service-specific parsers.
type serviceParserFunc func(context.Context, *common.Recommendation, *types.ReservationPurchaseRecommendationDetail) error

// parseServiceSpecificDetails routes to the appropriate service parser.
func (c *Client) parseServiceSpecificDetails(ctx context.Context, rec *common.Recommendation, details *types.ReservationPurchaseRecommendationDetail, service common.ServiceType) error {
	// Map of service types to their parser functions
	serviceParsers := map[common.ServiceType]serviceParserFunc{
		common.ServiceRDS:           c.parseRDSDetails,
		common.ServiceRelationalDB:  c.parseRDSDetails,
		common.ServiceElastiCache:   c.parseElastiCacheDetails,
		common.ServiceCache:         c.parseElastiCacheDetails,
		common.ServiceEC2:           c.parseEC2Details,
		common.ServiceCompute:       c.parseEC2Details,
		common.ServiceOpenSearch:    c.parseOpenSearchDetails,
		common.ServiceSearch:        c.parseOpenSearchDetails,
		common.ServiceRedshift:      c.parseRedshiftDetails,
		common.ServiceDataWarehouse: c.parseRedshiftDetails,
		common.ServiceMemoryDB:      c.parseMemoryDBDetails,
	}

	parser, ok := serviceParsers[service]
	if !ok {
		return fmt.Errorf("unsupported service: %s", service)
	}

	return parser(ctx, rec, details)
}
