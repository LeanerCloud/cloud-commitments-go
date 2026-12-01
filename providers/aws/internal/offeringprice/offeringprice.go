// Package offeringprice turns the price fields of an AWS reserved-capacity
// offering into the figures common.OfferingDetails reports. All amounts are
// per ONE reservation in the offering's currency; callers multiply by the
// purchase count.
package offeringprice

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/purchasecfg"
)

const hourlyFrequency = "Hourly"

// ErrPurchaseCountOutOfRange marks a purchase count PurchaseCount refused.
var ErrPurchaseCountOutOfRange = errors.New("purchase count out of range")

// PurchaseCount returns n as the int32 the AWS purchase inputs take. It refuses
// a count outside [1, math.MaxInt32] instead of letting int32(n) wrap into a
// wrong, possibly positive, quantity. Call it before any AWS call.
func PurchaseCount(n int) (int32, error) {
	if n < 1 || n > math.MaxInt32 {
		return 0, fmt.Errorf("%w: purchase count %d is out of valid range [1, %d]", ErrPurchaseCountOutOfRange, n, math.MaxInt32)
	}
	return int32(n), nil
}

// RequireClientRegion refuses a recommendation for another region than the
// client's: lookup and purchase run in the client's region, so a mismatch would
// buy there instead. An empty recRegion means "the client's region" and passes.
// The error wraps common.ErrRefusedBeforePurchase. Call it before any AWS call.
func RequireClientRegion(recRegion, clientRegion string) error {
	if recRegion == "" || recRegion == clientRegion {
		return nil
	}
	return fmt.Errorf("%w: recommendation region %q differs from the client region %q", common.ErrRefusedBeforePurchase, recRegion, clientRegion)
}

// Charge is one recurring charge of an offering.
type Charge struct {
	Frequency string
	Amount    float64
}

// Input is the price data of one offering.
type Input struct {
	// Service names the AWS service in error messages and term parsing.
	Service string

	// Term is the requested term (rec.Term); it must match the offering.
	Term common.Term

	Charges []Charge

	// FixedPrice is the upfront price per reservation.
	FixedPrice float64

	// UsagePrice is the legacy per-hour price per reservation. It is used
	// only when the recurring charges sum to zero.
	UsagePrice float64

	// DurationSeconds is the offering's own duration; 0 means missing.
	DurationSeconds int64
}

// Pricing is the priced offering, per one reservation.
type Pricing struct {
	// Upfront is the one-time price.
	Upfront float64
	// Hourly is the recurring price per hour.
	Hourly float64
	// Total is Upfront + Hourly * term hours, in the offering's currency.
	Total float64
	// EffectiveHourly is Total / term hours.
	EffectiveHourly float64
}

// Price computes the pricing of an offering. It fails on a missing or
// mismatched duration, a negative or non-finite amount, a recurring charge
// that is not hourly, and an offering with both a nonzero recurring charge
// and a nonzero UsagePrice (ambiguous, so not guessed).
func Price(in Input) (Pricing, error) {
	if in.DurationSeconds <= 0 {
		return Pricing{}, fmt.Errorf("%s offering has no duration; cannot price it", in.Service)
	}
	want, err := purchasecfg.DurationSeconds(in.Term, in.Service)
	if err != nil {
		return Pricing{}, err
	}
	if want != in.DurationSeconds {
		return Pricing{}, fmt.Errorf("%s offering duration %ds does not match requested term %q (%ds)", in.Service, in.DurationSeconds, in.Term, want)
	}
	if amountErr := checkAmount("FixedPrice", in.FixedPrice); amountErr != nil {
		return Pricing{}, amountErr
	}
	hourly, err := hourlyRate(in)
	if err != nil {
		return Pricing{}, err
	}
	hours := float64(in.DurationSeconds) / 3600
	total := in.FixedPrice + hourly*hours
	return Pricing{Upfront: in.FixedPrice, Hourly: hourly, Total: total, EffectiveHourly: total / hours}, nil
}

func hourlyRate(in Input) (float64, error) {
	if err := checkAmount("UsagePrice", in.UsagePrice); err != nil {
		return 0, err
	}
	var sum float64
	for _, c := range in.Charges {
		if c.Frequency != hourlyFrequency {
			return 0, fmt.Errorf("%s offering has a %q recurring charge; only %q is supported", in.Service, c.Frequency, hourlyFrequency)
		}
		if err := checkAmount("RecurringChargeAmount", c.Amount); err != nil {
			return 0, err
		}
		sum += c.Amount
	}
	switch {
	case sum != 0 && in.UsagePrice != 0:
		return 0, fmt.Errorf("%s offering has both a recurring charge (%g) and a UsagePrice (%g); refusing to guess", in.Service, sum, in.UsagePrice)
	case sum != 0:
		return sum, nil
	default:
		return in.UsagePrice, nil
	}
}

func checkAmount(field string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return fmt.Errorf("invalid %s %v", field, v)
	}
	return nil
}

// Currency returns the currency AWS reported, and fails when it is empty
// because a price without a currency cannot be compared to a USD ceiling.
func Currency(service, code string) (string, error) {
	if code == "" {
		return "", fmt.Errorf("%s offering reports no currency code", service)
	}
	return code, nil
}

// IsChinaRegion reports whether region is in the aws-cn partition
// (cn-north-1, cn-northwest-1), which bills in CNY.
func IsChinaRegion(region string) bool {
	return strings.HasPrefix(region, "cn-")
}

// AssumedUSD is for offering types whose SDK struct has no currency field
// (ElastiCache, MemoryDB). Commercial and GovCloud AWS bill those in USD; the
// China partitions do not, so they fail instead of being labeled USD.
func AssumedUSD(service, region string) (string, error) {
	if IsChinaRegion(region) {
		return "", fmt.Errorf("%s offerings carry no currency code and region %q is not billed in USD", service, region)
	}
	return "USD", nil
}

// UpfrontTolerance is the fraction by which a resolved offering's upfront may
// exceed the approved recommendation's upfront before a purchase is refused.
// It absorbs Cost Explorer rounding; anything beyond it means the offering was
// repriced or a differently-priced variant matched, so the approval no longer
// covers it.
const UpfrontTolerance = 0.05

// UpfrontCeiling is the most a purchase may charge upfront for an approved
// upfront amount.
func UpfrontCeiling(approved float64) float64 {
	return approved * (1 + UpfrontTolerance)
}

// NoUpfrontApproved reports whether approved gives no ceiling to check: zero
// or negative means a no-upfront option or a missing figure. NaN and +-Inf are
// not "no figure" (a corrupt one), so they return false and CheckUpfront
// refuses them.
func NoUpfrontApproved(approved float64) bool {
	return approved <= 0 && !math.IsInf(approved, -1)
}

// CheckUpfront fails when offeredTotal exceeds UpfrontCeiling(approved), both
// compared in whole cents, and when approved is NaN or infinite (every
// comparison against those is false, so they would pass). Callers skip the
// call when NoUpfrontApproved(approved).
func CheckUpfront(service string, offeredTotal, approved float64) error {
	if math.IsNaN(approved) || math.IsInf(approved, 0) {
		return fmt.Errorf("%s approved upfront %v is not a finite amount; refusing to purchase", service, approved)
	}
	if math.Round(offeredTotal*100) > math.Round(UpfrontCeiling(approved)*100) {
		return fmt.Errorf("%s offering upfront %.2f exceeds the approved upfront %.2f by more than %.0f%%; refusing to purchase (re-approve at the current price)",
			service, offeredTotal, approved, UpfrontTolerance*100)
	}
	return nil
}
