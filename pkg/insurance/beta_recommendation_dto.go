package insurance

import (
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// CatalogRecommendationDTO holds the vendor-linked catalog quote for one
// recommendation without leaking cloud account, platform or user identifiers.
// Spec-derived; requires #798 live verification.
type CatalogRecommendationDTO struct {
	Currency              *string                      `json:"currency"`
	OnDemandBaselineCost  *string                      `json:"ondemand_baseline_monthly_cost"`
	SKUID                 string                       `json:"sku_id"`
	ProviderSKUID         string                       `json:"provider_sku_id"`
	FetchedAt             string                       `json:"fetched_at"`
	CurrencyNote          string                       `json:"currency_note"`
	NonGatingDisclosure   string                       `json:"non_gating_disclosure"`
	SponsorshipDisclosure string                       `json:"sponsorship_disclosure"`
	Guaranteed            []CatalogCandidateDTO        `json:"guaranteed_candidates"`
	Native                []CatalogCandidateDTO        `json:"native_candidates"`
	Targets               []CatalogTargetResolutionDTO `json:"targets"`
	Quantity              int64                        `json:"quantity"`
	PremiumIncluded       bool                         `json:"premium_included"`
	HasGuaranteed         bool                         `json:"has_guaranteed"`
}

// CatalogCandidateDTO renders one guaranteed or native candidate from Beta offer-comparison.
type CatalogCandidateDTO struct {
	Monthly               FinancialsDTO `json:"monthly"`
	SelectedAmount        *string       `json:"selected_amount"`
	DiscountRate          *string       `json:"discount_rate"`
	BreakevenDays         *string       `json:"breakeven_days"`
	UpfrontCost           *string       `json:"upfront_one_time_cost"`
	ContractTerm          *string       `json:"contract_term"`
	PaymentOption         *string       `json:"payment_option"`
	LeaseMenuItemID       *string       `json:"lease_menu_item_id"`
	GuaranteedDisplayName *string       `json:"guaranteed_display_name"`
	Region                *string       `json:"region"`
	OfferID               string        `json:"offer_id"`
	Provider              string        `json:"provider"`
	CommitmentType        string        `json:"commitment_type"`
	LeaseAttached         bool          `json:"lease_attached"`
}

// CatalogTargetResolutionDTO renders requested vs actual term resolution.
type CatalogTargetResolutionDTO struct {
	RequestedTerm           *string                  `json:"requested_term"`
	RequestedPaymentOption  *string                  `json:"requested_payment_option"`
	RequestedCommitmentType *string                  `json:"requested_commitment_type"`
	ActualTerm              *string                  `json:"actual_term"`
	ActualPaymentOption     *string                  `json:"actual_payment_option"`
	ActualCommitmentType    *string                  `json:"actual_commitment_type"`
	OfferID                 *string                  `json:"offer_id"`
	LeaseMenuItemID         *string                  `json:"lease_menu_item_id"`
	DeltaVsOnDemand         *CatalogOnDemandDeltaDTO `json:"delta_vs_ondemand"`
	ActualTermReason        TermReason               `json:"actual_term_reason"`
}

// CatalogOnDemandDeltaDTO renders exact decimal deltas against on-demand.
type CatalogOnDemandDeltaDTO struct {
	MonthlyNetSavings     *string `json:"monthly_net_savings"`
	MonthlyCommitmentCost *string `json:"monthly_commitment_cost"`
	UpfrontCost           *string `json:"upfront_cost"`
	DiscountRate          *string `json:"discount_rate"`
	BreakevenDays         *string `json:"breakeven_days"`
}

// BuildCatalogRecommendationDTO classifies candidates into guaranteed (lease attached)
// vs native, renders decimal strings verbatim without adding premium again, and
// sanitizes every vendor string. Returns ErrUnrepresentable on non-finite decimals.
func BuildCatalogRecommendationDTO(sku CatalogSKU, row *CatalogOfferComparisonSKU, resp *CatalogOfferComparisonResponse) (*CatalogRecommendationDTO, error) {
	if row == nil || resp == nil {
		return nil, errMissing
	}
	m := &mapper{}
	dto := &CatalogRecommendationDTO{
		SKUID:                 CleanString(sku.ID),
		ProviderSKUID:         CleanString(sku.ProviderSKUID),
		Quantity:              row.Quantity,
		OnDemandBaselineCost:  m.dec(resp.OnDemandBaselineMonthlyCost),
		FetchedAt:             resp.FetchedAt.UTC().Format(time.RFC3339),
		CurrencyNote:          currencyNote,
		PremiumIncluded:       true,
		NonGatingDisclosure:   common.ArcheraNonGatingDisclosure,
		SponsorshipDisclosure: common.ArcheraSponsorshipDisclosure,
		Guaranteed:            []CatalogCandidateDTO{},
		Native:                []CatalogCandidateDTO{},
		Targets:               make([]CatalogTargetResolutionDTO, 0, len(row.Targets)),
	}
	for i := range row.Candidates {
		c := &row.Candidates[i]
		rendered := m.catalogCandidate(c)
		if c.LeaseBacked() {
			dto.Guaranteed = append(dto.Guaranteed, rendered)
		} else {
			dto.Native = append(dto.Native, rendered)
		}
	}
	dto.HasGuaranteed = len(dto.Guaranteed) > 0
	for i := range row.Targets {
		dto.Targets = append(dto.Targets, m.catalogTarget(&row.Targets[i]))
	}
	if m.err != nil {
		return nil, m.err
	}
	return dto, nil
}

func (m *mapper) catalogCandidate(c *OfferCandidate) CatalogCandidateDTO {
	return CatalogCandidateDTO{
		OfferID:               CleanString(c.OfferID),
		Provider:              CleanString(string(c.Provider)),
		CommitmentType:        CleanString(c.CommitmentType),
		SelectedAmount:        m.dec(c.SelectedAmount),
		DiscountRate:          m.dec(c.DiscountRate),
		BreakevenDays:         m.dec(c.BreakevenDays),
		UpfrontCost:           m.dec(c.UpfrontCost),
		ContractTerm:          cleanPtr(c.ContractTerm),
		PaymentOption:         payment(c.PaymentOption),
		LeaseMenuItemID:       cleanPtr(c.LeaseMenuItemID),
		GuaranteedDisplayName: cleanPtr(c.GuaranteedDisplayName),
		Region:                cleanPtr(c.Region),
		LeaseAttached:         c.LeaseBacked(),
		Monthly:               m.financials(c.Monthly),
	}
}

func (m *mapper) catalogTarget(t *CatalogOfferTarget) CatalogTargetResolutionDTO {
	out := CatalogTargetResolutionDTO{
		RequestedTerm:           cleanPtr(t.RequestedTerm),
		RequestedPaymentOption:  payment(t.RequestedPaymentOption),
		RequestedCommitmentType: cleanPtr(t.RequestedCommitmentType),
		ActualTerm:              cleanPtr(t.ActualTerm),
		ActualPaymentOption:     payment(t.ActualPaymentOption),
		ActualCommitmentType:    cleanPtr(t.ActualCommitmentType),
		ActualTermReason:        t.ActualTermReason,
		OfferID:                 cleanPtr(t.OfferID),
		LeaseMenuItemID:         cleanPtr(t.LeaseMenuItemID),
	}
	if t.DeltaVsOnDemand != nil {
		out.DeltaVsOnDemand = &CatalogOnDemandDeltaDTO{
			MonthlyNetSavings:     m.dec(t.DeltaVsOnDemand.MonthlyNetSavings),
			MonthlyCommitmentCost: m.dec(t.DeltaVsOnDemand.MonthlyCommitmentCost),
			UpfrontCost:           m.dec(t.DeltaVsOnDemand.UpfrontCost),
			DiscountRate:          m.dec(t.DeltaVsOnDemand.DiscountRate),
			BreakevenDays:         m.dec(t.DeltaVsOnDemand.BreakevenDays),
		}
	}
	return out
}
