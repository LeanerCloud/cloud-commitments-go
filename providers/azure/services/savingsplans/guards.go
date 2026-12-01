package savingsplans

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

const (
	minHourlyCommitment = 0.001
	maxHourlyCommitment = 1000000.0
	maxCommitmentPlaces = 5
)

// FloorHourlyCommitment range-checks an hourly commitment, then truncates it to
// the 5 decimals Azure accepts. It truncates the decimal text, not a scaled
// float that could cross a boundary.
func FloorHourlyCommitment(amount float64) (float64, error) {
	if !(amount >= minHourlyCommitment && amount <= maxHourlyCommitment) { // also refuses NaN
		return 0, fmt.Errorf("SavingsPlanDetails.HourlyCommitment must be between %g and %g, got %g", minHourlyCommitment, maxHourlyCommitment, amount)
	}
	whole, fraction, _ := strings.Cut(strconv.FormatFloat(amount, 'f', -1, 64), ".")
	if len(fraction) > maxCommitmentPlaces {
		fraction = fraction[:maxCommitmentPlaces]
	}
	floored, err := strconv.ParseFloat(whole+"."+fraction+"0", 64)
	if err != nil {
		return 0, fmt.Errorf("parse floored commitment: %w", err)
	}
	return floored, nil
}

// checkPurchase refuses, before any Azure call, a purchase that lacks a source
// or an idempotency token (without a token the alias name is a timestamp, so a
// retry after a failed poll would buy a second plan) or whose commitment is not
// a finite, bounded amount. It returns a copy of the details with the amount
// floored, leaving the caller's authorization data untouched.
func checkPurchase(rec common.Recommendation, opts common.PurchaseOptions) (*common.SavingsPlanDetails, error) {
	if opts.Source == "" {
		return nil, fmt.Errorf("purchase source is required for Azure savings plan purchases: %w", common.ErrRefusedBeforePurchase)
	}
	if opts.IdempotencyToken == "" {
		return nil, fmt.Errorf("idempotency token is required for Azure savings plan purchases: %w", common.ErrRefusedBeforePurchase)
	}
	details, ok := rec.Details.(*common.SavingsPlanDetails)
	if !ok || details == nil {
		return nil, fmt.Errorf("invalid service details for Azure Savings Plans: %w", common.ErrRefusedBeforePurchase)
	}
	floored, err := FloorHourlyCommitment(details.HourlyCommitment)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", err, common.ErrRefusedBeforePurchase)
	}
	flooredDetails := *details
	flooredDetails.HourlyCommitment = floored
	return &flooredDetails, nil
}
