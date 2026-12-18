package insurance

import (
	"errors"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

const (
	comparisonDTOTitle = "Archera commitment plan comparison (read-only)"
	unknownVerdict     = "unknown"
	offerNameCaveat    = "Archera's name for this offer; a plan comparison is a hypothetical rollup, not a bindable quote, and an insured target is subject to Archera underwriting allowances, not a guarantee."
	basisNote          = "Monthly figures are 730-hour monthly rates; the Archera premium is already included in commitment cost totals; upfront figures are one-time amounts and are never summed with monthly rates."
	deltaBasisNote     = "Hypothetical deltas compare against the current plan, not against on-demand."
	supportedSummary   = "supported"
)

var errComparisonMissing = errors.New("archera comparison is unavailable")

// ProductSupportDTO is the documentation-derived verdict for one offer.
// Source and Evidence appear only for a supported verdict; underwriting_allowance
// and customer_eligibility are always unknown because the Archera API exposes
// neither.
type ProductSupportDTO struct {
	Status              string `json:"status"`
	Source              string `json:"source,omitempty"`
	Evidence            string `json:"evidence,omitempty"`
	UnderwritingAllowed string `json:"underwriting_allowance"`
	CustomerEligibility string `json:"customer_eligibility"`
}

// TotalsDTO is a plan-wide rollup separating 730-hour monthly rates from the
// one-time upfront cost.
type TotalsDTO struct {
	FinancialsDTO
	UpfrontCost *string `json:"upfront_one_time_cost"`
}

// DeltaDTO is the vendor's candidate-minus-current difference.
type DeltaDTO struct {
	MonthlyNetSavings *string `json:"monthly_730h_net_savings"`
	UpfrontCost       *string `json:"upfront_one_time_cost"`
	DiscountRate      *string `json:"discount_rate"`
	BreakevenDays     *string `json:"breakeven_days"`
}

// HypotheticalDeltaDTO compares a hypothetical rollup against the current plan.
type HypotheticalDeltaDTO struct {
	MonthlyNetSavings     *string `json:"monthly_730h_net_savings"`
	MonthlyCommitmentCost *string `json:"monthly_730h_commitment_cost"`
	UpfrontCost           *string `json:"upfront_one_time_cost"`
}

// LineItemDTO is how one line item lands inside a hypothetical rollup.
type LineItemDTO struct {
	ActualTerm           *string `json:"actual_term"`
	ActualPaymentOption  *string `json:"actual_payment_option"`
	ActualCommitmentType *string `json:"actual_commitment_type"`
	LineItemID           string  `json:"line_item_id"`
	Reason               string  `json:"reason"`
}

// HypotheticalDTO is a rollup for one (term, payment option) combination.
type HypotheticalDTO struct {
	ContractTerm   *string              `json:"contract_term"`
	PaymentOption  string               `json:"payment_option"`
	Totals         TotalsDTO            `json:"totals"`
	DeltaVsCurrent HypotheticalDeltaDTO `json:"delta_vs_current"`
	LineItems      []LineItemDTO        `json:"line_items"`
}

// OfferDTO is one offer (current or candidate) for a line item.
type OfferDTO struct {
	Monthly              FinancialsDTO     `json:"monthly"`
	DeltaVsCurrent       DeltaDTO          `json:"delta_vs_current"`
	LeaseMenuItemID      *string           `json:"lease_menu_item_id"`
	ArcheraOfferName     *string           `json:"archera_offer_name,omitempty"`
	Region               *string           `json:"region"`
	ContractTerm         *string           `json:"contract_term"`
	PaymentOption        *string           `json:"payment_option"`
	UpfrontCost          *string           `json:"upfront_one_time_cost"`
	BreakevenDays        *string           `json:"breakeven_days"`
	DiscountRate         *string           `json:"discount_rate"`
	ProductSupport       ProductSupportDTO `json:"archera_product_support"`
	ArcheraOfferNameNote string            `json:"archera_offer_name_note,omitempty"`
	CommitmentType       string            `json:"commitment_type"`
	OfferID              string            `json:"offer_id"`
	Provider             string            `json:"provider"`
	LeaseAttached        bool              `json:"lease_attached"`
	IsCurrent            bool              `json:"is_current"`
}

// RowDTO is a line item's current offer plus its alternatives.
type RowDTO struct {
	LineItemID string     `json:"line_item_id"`
	Current    OfferDTO   `json:"current"`
	Candidates []OfferDTO `json:"candidates"`
}

// ComparisonDTO is the canonical Archera plan comparison DTO shared across
// consumers. No org ID is included. Money is exact decimal text or null;
// currency_note, basis_note, delta_basis_note, and fetched_at state the unit
// and freshness caveats; is_calculating is populated when Plan metadata is
// supplied.
type ComparisonDTO struct {
	Current               TotalsDTO         `json:"current"`
	Currency              *string           `json:"currency"`
	IsCalculating         *bool             `json:"is_calculating,omitempty"`
	BasisNote             string            `json:"basis_note"`
	FetchedAt             string            `json:"fetched_at"`
	CurrencyNote          string            `json:"currency_note"`
	Title                 string            `json:"title"`
	DeltaBasisNote        string            `json:"delta_basis_note"`
	PlanID                string            `json:"plan_id"`
	NonGatingDisclosure   string            `json:"non_gating_disclosure"`
	SponsorshipDisclosure string            `json:"sponsorship_disclosure"`
	Hypotheticals         []HypotheticalDTO `json:"hypotheticals"`
	Rows                  []RowDTO          `json:"rows"`
	PremiumIncluded       bool              `json:"premium_included"`
}

func (m *mapper) totals(t Totals) TotalsDTO {
	return TotalsDTO{FinancialsDTO: m.financials(t.Monthly), UpfrontCost: m.dec(t.UpfrontCost)}
}

func (m *mapper) delta(d OfferDelta) DeltaDTO {
	return DeltaDTO{
		MonthlyNetSavings: m.dec(d.MonthlyNetSavings),
		UpfrontCost:       m.dec(d.UpfrontCost),
		DiscountRate:      m.dec(d.DiscountRate),
		BreakevenDays:     m.dec(d.BreakevenDays),
	}
}

func (m *mapper) offer(e *OfferEntry) OfferDTO {
	support := AssessProductSupport(e.Provider, e.CommitmentType)
	ps := ProductSupportDTO{
		Status:              unknownVerdict,
		UnderwritingAllowed: unknownVerdict,
		CustomerEligibility: unknownVerdict,
	}
	if support.Status == ProductSupportSupported {
		ps.Status, ps.Source, ps.Evidence = supportedSummary, support.Source, support.Evidence
	}
	o := OfferDTO{
		OfferID:         CleanString(e.OfferID),
		IsCurrent:       e.IsCurrent,
		Provider:        CleanString(string(e.Provider)),
		CommitmentType:  CleanString(e.CommitmentType),
		Region:          cleanPtr(e.Region),
		ContractTerm:    cleanPtr(e.ContractTerm),
		PaymentOption:   payment(e.PaymentOption),
		LeaseAttached:   e.LeaseBacked(),
		LeaseMenuItemID: cleanPtr(e.LeaseMenuItemID),
		ProductSupport:  ps,
		DiscountRate:    m.dec(e.DiscountRate),
		BreakevenDays:   m.dec(e.BreakevenDays),
		Monthly:         m.financials(e.Monthly),
		UpfrontCost:     m.dec(e.UpfrontCost),
		DeltaVsCurrent:  m.delta(e.Delta),
	}
	if e.GuaranteedDisplayName != nil {
		o.ArcheraOfferName = cleanPtr(e.GuaranteedDisplayName)
		o.ArcheraOfferNameNote = offerNameCaveat
	}
	return o
}

func (m *mapper) hypothetical(h *Hypothetical) HypotheticalDTO {
	hd := HypotheticalDTO{
		ContractTerm:  cleanPtr(h.ContractTerm),
		PaymentOption: CleanString(string(h.PaymentOption)),
		Totals:        m.totals(h.Totals),
		LineItems:     make([]LineItemDTO, 0, len(h.LineItems)),
		DeltaVsCurrent: HypotheticalDeltaDTO{
			MonthlyNetSavings:     m.dec(h.DeltaMonthlyNetSavings),
			MonthlyCommitmentCost: m.dec(h.DeltaMonthlyCommitmentCost),
			UpfrontCost:           m.dec(h.DeltaUpfrontCost),
		},
	}
	for _, li := range h.LineItems {
		hd.LineItems = append(hd.LineItems, LineItemDTO{
			LineItemID:           CleanString(li.LineItemID),
			Reason:               CleanString(string(li.Reason)),
			ActualTerm:           cleanPtr(li.ActualTerm),
			ActualPaymentOption:  payment(li.ActualPaymentOption),
			ActualCommitmentType: cleanPtr(li.ActualCommitmentType),
		})
	}
	return hd
}

func (m *mapper) row(r *ComparisonRow) RowDTO {
	rd := RowDTO{
		LineItemID: CleanString(r.LineItemID),
		Current:    m.offer(&r.Current),
		Candidates: make([]OfferDTO, 0, len(r.Candidates)),
	}
	for j := range r.Candidates {
		rd.Candidates = append(rd.Candidates, m.offer(&r.Candidates[j]))
	}
	return rd
}

// BuildComparison maps the contract type to the canonical ComparisonDTO. Money
// is exact decimal text or null; every vendor string is cleaned and capped. It
// returns ErrUnrepresentable when any number has no exact decimal form.
func BuildComparison(c *Comparison) (*ComparisonDTO, error) {
	return BuildComparisonWithPlan(c, nil)
}

// BuildComparisonWithPlan maps c and optional plan metadata into the canonical
// ComparisonDTO. When plan is non-nil, IsCalculating records plan.IsCalculating.
func BuildComparisonWithPlan(c *Comparison, plan *Plan) (*ComparisonDTO, error) {
	if c == nil {
		return nil, errComparisonMissing
	}
	m := &mapper{}
	out := &ComparisonDTO{
		Title:                 comparisonDTOTitle,
		PlanID:                CleanString(c.PlanID),
		FetchedAt:             c.FetchedAt.UTC().Format(time.RFC3339),
		CurrencyNote:          currencyNote,
		PremiumIncluded:       true,
		BasisNote:             basisNote,
		DeltaBasisNote:        deltaBasisNote,
		Current:               m.totals(c.Current),
		Hypotheticals:         make([]HypotheticalDTO, 0, len(c.Hypotheticals)),
		Rows:                  make([]RowDTO, 0, len(c.Rows)),
		NonGatingDisclosure:   common.ArcheraNonGatingDisclosure,
		SponsorshipDisclosure: common.ArcheraSponsorshipDisclosure,
	}
	if plan != nil {
		calc := plan.IsCalculating
		out.IsCalculating = &calc
	}
	for i := range c.Hypotheticals {
		out.Hypotheticals = append(out.Hypotheticals, m.hypothetical(&c.Hypotheticals[i]))
	}
	for i := range c.Rows {
		out.Rows = append(out.Rows, m.row(&c.Rows[i]))
	}
	if m.err != nil {
		return nil, m.err
	}
	return out, nil
}
