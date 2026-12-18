package insurance

import (
	"fmt"
	"math/big"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// CatalogPricingStatus mirrors the Beta pricing status values per SKU row.
// Spec-derived; requires #798 live verification.
type CatalogPricingStatus string

const (
	CatalogPricingOK                        CatalogPricingStatus = "ok"
	CatalogPricingNotPriceable              CatalogPricingStatus = "not_priceable"
	CatalogPricingError                     CatalogPricingStatus = "pricing_error"
	CatalogPricingSelectedOptionUnavailable CatalogPricingStatus = "selected_option_unavailable"
)

// CatalogOfferComparisonResponse mirrors the Beta catalog/skus/offer-comparison
// response. Currency is always nil (unknown). archera_premium is already inside
// commitment_cost.total and is never added again.
type CatalogOfferComparisonResponse struct {
	FetchedAt                   time.Time
	OnDemandBaselineMonthlyCost *big.Rat
	Currency                    *string
	OrgID                       string
	Data                        []CatalogOfferComparisonSKU
	HypotheticalTotals          []CatalogHypotheticalTotal
	SkippedSKUs                 []SkippedSKU
}

// CatalogOfferComparisonSKU holds candidates and target resolutions for one SKU.
type CatalogOfferComparisonSKU struct {
	SKUID         string
	PricingStatus CatalogPricingStatus
	Candidates    []OfferCandidate
	Targets       []CatalogOfferTarget
	Quantity      int64
}

// OfferCandidate mirrors one candidate offer for a catalog SKU.
type OfferCandidate struct {
	Monthly               Financials
	SelectedAmount        *big.Rat
	DiscountRate          *big.Rat
	BreakevenDays         *big.Rat
	UpfrontCost           *big.Rat
	ContractTerm          *string
	PaymentOption         *PaymentOption
	LeaseMenuItemID       *string
	GuaranteedDisplayName *string
	Region                *string
	OfferID               string
	CommitmentType        string
	Provider              common.ProviderType
}

// LeaseBacked reports whether an Archera lease is attached to this candidate.
func (c OfferCandidate) LeaseBacked() bool {
	return c.LeaseMenuItemID != nil && CleanString(*c.LeaseMenuItemID) != ""
}

// CatalogOnDemandDelta holds candidate-or-target deltas against on-demand.
type CatalogOnDemandDelta struct {
	MonthlyNetSavings     *big.Rat
	MonthlyCommitmentCost *big.Rat
	UpfrontCost           *big.Rat
	DiscountRate          *big.Rat
	BreakevenDays         *big.Rat
}

// CatalogOfferTarget maps requested vs actual term/payment/commitment_type.
type CatalogOfferTarget struct {
	RequestedTerm           *string
	RequestedPaymentOption  *PaymentOption
	RequestedCommitmentType *string
	ActualTerm              *string
	ActualPaymentOption     *PaymentOption
	ActualCommitmentType    *string
	DeltaVsOnDemand         *CatalogOnDemandDelta
	OfferID                 *string
	LeaseMenuItemID         *string
	ActualTermReason        TermReason
}

// CatalogHypotheticalTotal mirrors one hypothetical_totals entry in Beta catalog comparison.
type CatalogHypotheticalTotal struct {
	ContractTerm    *string
	PaymentOption   *PaymentOption
	DeltaVsOnDemand *CatalogOnDemandDelta
	Totals          Totals
}

// SkippedSKU identifies a SKU omitted from comparison results.
type SkippedSKU struct {
	SKUID  string
	Reason string
}

func parseFlexiblePayment(s string) (PaymentOption, error) {
	switch s {
	case string(PaymentNoUpfront), "No Upfront":
		return PaymentNoUpfront, nil
	case string(PaymentPartialUpfront), "Partial Upfront":
		return PaymentPartialUpfront, nil
	case string(PaymentAllUpfront), "All Upfront":
		return PaymentAllUpfront, nil
	case "":
		return "", errMissing
	default:
		return "", fmt.Errorf("unsupported value %s", describeVendorValue(s))
	}
}

func nullableFlexiblePayment(s *string) (*PaymentOption, error) {
	if s == nil {
		return nil, nil
	}
	p, err := parseFlexiblePayment(*s)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func parseCatalogPricingStatus(s *string) (CatalogPricingStatus, error) {
	if s == nil {
		return "", nil
	}
	switch st := CatalogPricingStatus(*s); st {
	case CatalogPricingOK, CatalogPricingNotPriceable, CatalogPricingError, CatalogPricingSelectedOptionUnavailable:
		return st, nil
	default:
		return "", fmt.Errorf("unsupported value %s", describeVendorValue(*s))
	}
}

type wireCatalogDelta struct {
	MonthlyNetSavings     wireNum `json:"monthly_net_savings"`
	MonthlyCommitmentCost wireNum `json:"monthly_commitment_cost"`
	UpfrontCost           wireNum `json:"upfront_cost"`
	DiscountRate          wireNum `json:"discount_rate"`
	BreakevenDays         wireNum `json:"breakeven_days"`
}

func (w *wireCatalogDelta) toDelta() (*CatalogOnDemandDelta, error) {
	if w == nil {
		return nil, nil
	}
	var d CatalogOnDemandDelta
	if err := fillRats(
		numField{out: &d.MonthlyNetSavings, name: "monthly_net_savings", in: w.MonthlyNetSavings},
		numField{out: &d.MonthlyCommitmentCost, name: "monthly_commitment_cost", in: w.MonthlyCommitmentCost},
		numField{out: &d.UpfrontCost, name: "upfront_cost", in: w.UpfrontCost},
		numField{out: &d.DiscountRate, name: "discount_rate", in: w.DiscountRate},
		numField{out: &d.BreakevenDays, name: "breakeven_days", in: w.BreakevenDays},
	); err != nil {
		return nil, err
	}
	return &d, nil
}
