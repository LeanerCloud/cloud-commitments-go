package insurance

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

type wireOfferCandidate struct {
	Offer *struct {
		Provider              *string `json:"provider"`
		Region                *string `json:"region"`
		GuaranteedDisplayName *string `json:"guaranteed_display_name"`
	} `json:"offer"`
	LeaseMenuItemID *string         `json:"lease_menu_item_id"`
	ContractTerm    *string         `json:"contract_term"`
	PaymentOption   *string         `json:"payment_option"`
	Monthly         *wireFinancials `json:"commitment_financials_monthly_rate"`
	OfferID         string          `json:"offer_id"`
	CommitmentType  string          `json:"commitment_type"`
	SelectedAmount  wireNum         `json:"selected_amount"`
	DiscountRate    wireNum         `json:"discount_rate"`
	BreakevenDays   wireNum         `json:"breakeven_days"`
	UpfrontCost     wireNum         `json:"commitment_upfront_cost"`
}

func (w *wireOfferCandidate) toCandidate() (OfferCandidate, error) {
	var c OfferCandidate
	if err := w.validateBasic(); err != nil {
		return c, err
	}
	c.OfferID, c.CommitmentType, c.LeaseMenuItemID = w.OfferID, w.CommitmentType, w.LeaseMenuItemID
	if err := w.decodeOfferMeta(&c); err != nil {
		return c, err
	}
	var err error
	if c.ContractTerm, err = nullableTerm(w.ContractTerm); err != nil {
		return c, fmt.Errorf("contract_term: %w", err)
	}
	if c.PaymentOption, err = nullableFlexiblePayment(w.PaymentOption); err != nil {
		return c, fmt.Errorf("payment_option: %w", err)
	}
	if w.Monthly != nil {
		if c.Monthly, err = w.Monthly.toFinancials(); err != nil {
			return c, err
		}
	}
	if c.SelectedAmount, err = nonnegRatOrNil(w.SelectedAmount); err != nil {
		return c, fmt.Errorf("selected_amount: %w", err)
	}
	err = fillRats(
		numField{out: &c.DiscountRate, name: "discount_rate", in: w.DiscountRate},
		numField{out: &c.BreakevenDays, name: "breakeven_days", in: w.BreakevenDays},
		numField{out: &c.UpfrontCost, name: "commitment_upfront_cost", in: w.UpfrontCost},
	)
	return c, err
}

func (w *wireOfferCandidate) validateBasic() error {
	if !isUUID(w.OfferID) {
		return fmt.Errorf("offer_id: %w", errMissing)
	}
	if w.CommitmentType == "" {
		return fmt.Errorf("commitment_type: %w", errMissing)
	}
	if w.LeaseMenuItemID != nil && CleanString(*w.LeaseMenuItemID) == "" {
		return errors.New("lease_menu_item_id: must not be empty when non-null")
	}
	return nil
}

func (w *wireOfferCandidate) decodeOfferMeta(c *OfferCandidate) error {
	if w.Offer == nil {
		return nil
	}
	var err error
	if c.Provider, err = parseProvider(w.Offer.Provider); err != nil {
		return fmt.Errorf("offer.provider: %w", err)
	}
	c.Region = w.Offer.Region
	c.GuaranteedDisplayName = w.Offer.GuaranteedDisplayName
	return nil
}

type wireCatalogTarget struct {
	RequestedTerm           *string           `json:"requested_term"`
	RequestedPaymentOption  *string           `json:"requested_payment_option"`
	RequestedCommitmentType *string           `json:"requested_commitment_type"`
	ActualTerm              *string           `json:"actual_term"`
	ActualPaymentOption     *string           `json:"actual_payment_option"`
	ActualCommitmentType    *string           `json:"actual_commitment_type"`
	DeltaVsOnDemand         *wireCatalogDelta `json:"delta_vs_ondemand"`
	OfferID                 *string           `json:"offer_id"`
	LeaseMenuItemID         *string           `json:"lease_menu_item_id"`
	ActualTermReason        string            `json:"actual_term_reason"`
}

func (w *wireCatalogTarget) toTarget() (CatalogOfferTarget, error) {
	t := CatalogOfferTarget{
		RequestedCommitmentType: w.RequestedCommitmentType,
		ActualCommitmentType:    w.ActualCommitmentType,
		OfferID:                 w.OfferID,
		LeaseMenuItemID:         w.LeaseMenuItemID,
	}
	if err := requireNonEmptyIfSet(w.OfferID, "offer_id"); err != nil {
		return t, err
	}
	if err := requireNonEmptyIfSet(w.LeaseMenuItemID, "lease_menu_item_id"); err != nil {
		return t, err
	}
	var err error
	if t.RequestedTerm, err = nullableTerm(w.RequestedTerm); err != nil {
		return t, fmt.Errorf("requested_term: %w", err)
	}
	if t.RequestedPaymentOption, err = nullableFlexiblePayment(w.RequestedPaymentOption); err != nil {
		return t, fmt.Errorf("requested_payment_option: %w", err)
	}
	if t.ActualTerm, err = nullableTerm(w.ActualTerm); err != nil {
		return t, fmt.Errorf("actual_term: %w", err)
	}
	if t.ActualPaymentOption, err = nullableFlexiblePayment(w.ActualPaymentOption); err != nil {
		return t, fmt.Errorf("actual_payment_option: %w", err)
	}
	if t.ActualTermReason, err = parseTermReason(w.ActualTermReason); err != nil {
		return t, fmt.Errorf("actual_term_reason: %w", err)
	}
	if t.DeltaVsOnDemand, err = w.DeltaVsOnDemand.toDelta(); err != nil {
		return t, fmt.Errorf("delta_vs_ondemand: %w", err)
	}
	return t, nil
}

type wireCatalogHypothetical struct {
	ContractTerm    *string           `json:"contract_term"`
	PaymentOption   *string           `json:"payment_option"`
	Monthly         *wireFinancials   `json:"commitment_financials_monthly_rate"`
	DeltaVsOnDemand *wireCatalogDelta `json:"delta_vs_ondemand"`
	UpfrontCost     wireNum           `json:"commitment_upfront_cost"`
}

func (w *wireCatalogHypothetical) toCatalogHypothetical() (CatalogHypotheticalTotal, error) {
	var h CatalogHypotheticalTotal
	var err error
	if h.ContractTerm, err = nullableTerm(w.ContractTerm); err != nil {
		return h, fmt.Errorf("contract_term: %w", err)
	}
	if h.PaymentOption, err = nullableFlexiblePayment(w.PaymentOption); err != nil {
		return h, fmt.Errorf("payment_option: %w", err)
	}
	if w.Monthly != nil {
		if h.Totals.Monthly, err = w.Monthly.toFinancials(); err != nil {
			return h, err
		}
	}
	if h.Totals.UpfrontCost, err = ratOrNil(w.UpfrontCost); err != nil {
		return h, fmt.Errorf("commitment_upfront_cost: %w", err)
	}
	if h.DeltaVsOnDemand, err = w.DeltaVsOnDemand.toDelta(); err != nil {
		return h, fmt.Errorf("delta_vs_ondemand: %w", err)
	}
	return h, nil
}

type wireCatalogSKURow struct {
	SKUID         string               `json:"sku_id"`
	PricingStatus *string              `json:"pricing_status"`
	Quantity      *int64               `json:"quantity"`
	Candidates    []wireOfferCandidate `json:"candidates"`
	Targets       []wireCatalogTarget  `json:"targets"`
}

func (w *wireCatalogSKURow) toSKURow() (CatalogOfferComparisonSKU, error) {
	var row CatalogOfferComparisonSKU
	if !isUUID(w.SKUID) {
		return row, fmt.Errorf("sku_id: %w", errMissing)
	}
	if w.Quantity == nil || *w.Quantity <= 0 {
		return row, errors.New("quantity: must be positive")
	}
	status, err := parseCatalogPricingStatus(w.PricingStatus)
	if err != nil {
		return row, fmt.Errorf("pricing_status: %w", err)
	}
	row = CatalogOfferComparisonSKU{
		SKUID: w.SKUID, PricingStatus: status, Quantity: *w.Quantity,
		Candidates: make([]OfferCandidate, 0, len(w.Candidates)),
		Targets:    make([]CatalogOfferTarget, 0, len(w.Targets)),
	}
	for i := range w.Candidates {
		c, err := w.Candidates[i].toCandidate()
		if err != nil {
			return row, fmt.Errorf("candidates[%d]: %w", i, err)
		}
		row.Candidates = append(row.Candidates, c)
	}
	for i := range w.Targets {
		t, err := w.Targets[i].toTarget()
		if err != nil {
			return row, fmt.Errorf("targets[%d]: %w", i, err)
		}
		row.Targets = append(row.Targets, t)
	}
	return row, nil
}

type wireCatalogComparisonResponse struct {
	OnDemandBaseline wireNum                   `json:"ondemand_baseline_monthly_cost"`
	Data             *[]wireCatalogSKURow      `json:"data"`
	Hypotheticals    []wireCatalogHypothetical `json:"hypothetical_totals"`
	SkippedSKUs      []json.RawMessage         `json:"skipped_skus"`
}

// DecodeCatalogOfferComparison parses one Beta catalog/skus/offer-comparison response.
// Spec-derived; requires #798 live verification.
func DecodeCatalogOfferComparison(r io.Reader, orgID string, fetchedAt time.Time) (*CatalogOfferComparisonResponse, error) {
	var wire wireCatalogComparisonResponse
	if err := decodeOne(r, &wire); err != nil {
		return nil, fmt.Errorf("decoding catalog offer comparison: %w", err)
	}
	if wire.Data == nil {
		return nil, fmt.Errorf("data: %w", errMissing)
	}
	baseline, err := ratOrNil(wire.OnDemandBaseline)
	if err != nil {
		return nil, fmt.Errorf("ondemand_baseline_monthly_cost: %w", err)
	}
	out := &CatalogOfferComparisonResponse{
		FetchedAt: fetchedAt, OrgID: orgID, OnDemandBaselineMonthlyCost: baseline,
		Data:               make([]CatalogOfferComparisonSKU, 0, len(*wire.Data)),
		HypotheticalTotals: make([]CatalogHypotheticalTotal, 0, len(wire.Hypotheticals)),
		SkippedSKUs:        make([]SkippedSKU, 0, len(wire.SkippedSKUs)),
	}
	if err := decodeCatalogComparisonSlices(&wire, out); err != nil {
		return nil, err
	}
	return out, nil
}

func requireNonEmptyIfSet(s *string, field string) error {
	if s != nil && CleanString(*s) == "" {
		return fmt.Errorf("%s: must not be empty when non-null", field)
	}
	return nil
}

func decodeCatalogComparisonSlices(wire *wireCatalogComparisonResponse, out *CatalogOfferComparisonResponse) error {
	seen := make(map[string]bool, len(*wire.Data))
	for i := range *wire.Data {
		row, err := (*wire.Data)[i].toSKURow()
		if err != nil {
			return fmt.Errorf("data[%d]: %w", i, err)
		}
		id := strings.ToLower(row.SKUID)
		if seen[id] {
			return errors.New("duplicate catalog SKU id in data")
		}
		seen[id] = true
		out.Data = append(out.Data, row)
	}
	for i := range wire.Hypotheticals {
		h, err := wire.Hypotheticals[i].toCatalogHypothetical()
		if err != nil {
			return fmt.Errorf("hypothetical_totals[%d]: %w", i, err)
		}
		out.HypotheticalTotals = append(out.HypotheticalTotals, h)
	}
	for i, raw := range wire.SkippedSKUs {
		s, err := decodeSkippedSKU(raw)
		if err != nil {
			return fmt.Errorf("skipped_skus[%d]: %w", i, err)
		}
		out.SkippedSKUs = append(out.SkippedSKUs, s)
	}
	return nil
}

func decodeSkippedSKU(raw json.RawMessage) (SkippedSKU, error) {
	var id string
	if err := json.Unmarshal(raw, &id); err == nil {
		if !isUUID(id) {
			return SkippedSKU{}, errors.New("must be a UUID")
		}
		return SkippedSKU{SKUID: id}, nil
	}
	var obj struct {
		SKUID  string `json:"sku_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return SkippedSKU{}, errors.New("expected UUID string or object")
	}
	if !isUUID(obj.SKUID) {
		return SkippedSKU{}, fmt.Errorf("sku_id: %w", errMissing)
	}
	return SkippedSKU{SKUID: obj.SKUID, Reason: obj.Reason}, nil
}
