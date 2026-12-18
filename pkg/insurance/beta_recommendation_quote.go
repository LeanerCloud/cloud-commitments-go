package insurance

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// ReasonAmbiguousCatalogSKUs reports that more than one catalog SKU matched
// the recommendation attributes, so no quote is returned.
const ReasonAmbiguousCatalogSKUs Reason = "ambiguous_catalog_skus"

const (
	stageCatalogSKUs     = "catalog_skus"
	stageOfferComparison = "offer_comparison"
)

// CatalogRecommendationQuote is the typed result of QuoteCatalogRecommendation.
// Quote is populated only when Status is QuoteStatusQuote.
type CatalogRecommendationQuote struct {
	Quote         *CatalogRecommendationDTO
	Status        RecommendationQuoteStatus
	Reason        Reason
	PricingStatus CatalogPricingStatus
}

// QuoteCatalogRecommendation resolves an AWS EC2 Reserved Instance
// recommendation to an exact single Archera catalog SKU and fetches hypothetical
// guaranteed vs native candidate offers for rec.Count without transmitting
// cloud account, platform or user identifiers.
func QuoteCatalogRecommendation(ctx context.Context, client BetaCatalogClient, rec *common.Recommendation) (*CatalogRecommendationQuote, error) {
	if isNilBetaClient(client) || rec == nil {
		return nil, &QuoteError{Kind: QuoteErrInvalidRequest, Stage: stageRequest}
	}
	params, ok := extractEC2RIParams(rec)
	if !ok {
		return &CatalogRecommendationQuote{Status: QuoteStatusIneligible, Reason: ReasonIdentityUnproven}, nil
	}
	sku, early, err := resolveSingleCatalogSKU(ctx, client, rec.Region, params)
	if err != nil || early != nil {
		return early, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, quoteFailure(ctx, ctxErr, stageOfferComparison)
	}
	onlyFlexible := false
	req := CatalogOfferComparisonRequest{
		SKUIDs:                         []string{sku.ID},
		Quantity:                       int64(rec.Count),
		ContractTerms:                  []string{"thirty_day_gris", "one_year_gris", params.nativeTerm},
		PaymentOptions:                 []PaymentOption{params.payment},
		OnlyMostFlexibleCommitmentType: &onlyFlexible,
	}
	resp, err := client.OfferComparison(ctx, req)
	if err != nil {
		return nil, quoteFailure(ctx, err, stageOfferComparison)
	}
	return buildCatalogQuoteFromComparison(sku, int64(rec.Count), resp)
}

func resolveSingleCatalogSKU(ctx context.Context, client BetaCatalogClient, region string, p ec2RIParams) (CatalogSKU, *CatalogRecommendationQuote, error) {
	if err := ctx.Err(); err != nil {
		return CatalogSKU{}, nil, quoteFailure(ctx, err, stageCatalogSKUs)
	}
	reservable := true
	skus, err := client.CatalogSKUs(ctx, CatalogSKUFilter{
		Provider:        common.ProviderAWS,
		InstanceType:    p.instanceType,
		RegionCode:      region,
		OperatingSystem: p.platform,
		Tenancy:         p.tenancy,
		ReservableOnly:  &reservable,
		PageSize:        defaultCatalogPageSize,
	})
	if err != nil {
		return CatalogSKU{}, nil, quoteFailure(ctx, err, stageCatalogSKUs)
	}
	matched := make([]CatalogSKU, 0, len(skus))
	for i := range skus {
		if skuMatchesEC2RI(&skus[i], region, p) {
			matched = append(matched, skus[i])
		}
	}
	switch len(matched) {
	case 0:
		return CatalogSKU{}, &CatalogRecommendationQuote{Status: QuoteStatusUnavailable, Reason: ReasonIdentityUnproven}, nil
	case 1:
		return matched[0], nil, nil
	default:
		return CatalogSKU{}, &CatalogRecommendationQuote{Status: QuoteStatusAmbiguous, Reason: ReasonAmbiguousCatalogSKUs}, nil
	}
}

func skuMatchesEC2RI(sku *CatalogSKU, region string, p ec2RIParams) bool {
	return sku.Provider == common.ProviderAWS &&
		sku.InstanceType == p.instanceType &&
		sku.RegionCode == region &&
		sku.OperatingSystem == p.platform &&
		sku.Tenancy == p.tenancy &&
		sku.IsReservable != nil && *sku.IsReservable
}

func buildCatalogQuoteFromComparison(sku CatalogSKU, wantQuantity int64, resp *CatalogOfferComparisonResponse) (*CatalogRecommendationQuote, error) {
	if resp == nil {
		return nil, &QuoteError{Kind: QuoteErrInvalidResponse, Stage: stageOfferComparison}
	}
	if isSkippedCatalogSKU(resp.SkippedSKUs, sku.ID) {
		return &CatalogRecommendationQuote{Status: QuoteStatusUnavailable, Reason: ReasonIdentityUnproven}, nil
	}
	row := findCatalogSKURow(resp.Data, sku.ID)
	if row == nil {
		return &CatalogRecommendationQuote{Status: QuoteStatusUnavailable, Reason: ReasonIdentityUnproven}, nil
	}
	if row.Quantity != wantQuantity {
		return nil, &QuoteError{Kind: QuoteErrInvalidResponse, Stage: stageOfferComparison}
	}
	if row.PricingStatus != "" && row.PricingStatus != CatalogPricingOK {
		return &CatalogRecommendationQuote{
			Status:        QuoteStatusUnavailable,
			Reason:        Reason(row.PricingStatus),
			PricingStatus: row.PricingStatus,
		}, nil
	}
	if len(row.Candidates) == 0 {
		return &CatalogRecommendationQuote{Status: QuoteStatusUnavailable, Reason: ReasonIdentityUnproven}, nil
	}
	dto, err := BuildCatalogRecommendationDTO(sku, row, resp)
	if errors.Is(err, ErrUnrepresentable) {
		return nil, &QuoteError{Kind: QuoteErrUnrepresentable, Stage: stageBuild}
	}
	if err != nil {
		return nil, &QuoteError{Kind: QuoteErrInvalidResponse, Stage: stageBuild}
	}
	return &CatalogRecommendationQuote{Status: QuoteStatusQuote, Quote: dto, PricingStatus: row.PricingStatus}, nil
}

func isSkippedCatalogSKU(skipped []SkippedSKU, skuID string) bool {
	for _, s := range skipped {
		if strings.EqualFold(s.SKUID, skuID) {
			return true
		}
	}
	return false
}

func findCatalogSKURow(rows []CatalogOfferComparisonSKU, skuID string) *CatalogOfferComparisonSKU {
	for i := range rows {
		if strings.EqualFold(rows[i].SKUID, skuID) {
			return &rows[i]
		}
	}
	return nil
}

func isNilBetaClient(c BetaCatalogClient) bool {
	if c == nil {
		return true
	}
	v := reflect.ValueOf(c)
	return v.Kind() == reflect.Pointer && v.IsNil()
}
