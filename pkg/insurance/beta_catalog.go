package insurance

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// BetaCatalogClient is the read-only vendor surface for Archera's Beta v1
// catalog endpoints. Client implements it.
// Contract basis: spec-derived from docs.archera.ai/api-reference/beta-api/catalog-beta;
// requires #798 live verification.
type BetaCatalogClient interface {
	CatalogSKUs(ctx context.Context, filter CatalogSKUFilter) ([]CatalogSKU, error)
	OfferComparison(ctx context.Context, req CatalogOfferComparisonRequest) (*CatalogOfferComparisonResponse, error)
}

var _ BetaCatalogClient = (*Client)(nil)

const maxCatalogComparisonSKUs = 100

// CatalogOfferComparisonRequest selects 1-100 catalog SKUs and optional
// quantity/term/payment filters for hypothetical comparison.
type CatalogOfferComparisonRequest struct {
	OnlyMostFlexibleCommitmentType *bool
	SKUIDs                         []string
	ContractTerms                  []string
	PaymentOptions                 []PaymentOption
	Quantity                       int64
}

func (c *Client) betaCatalogPath(suffix string) string {
	return "/beta/v1/org/" + c.orgID + "/catalog" + suffix
}

// CatalogSKUs searches GET /beta/v1/org/{org}/catalog/skus with X-Pagination
// pagination (max 100/page, bounded pages and 8 MiB total body).
func (c *Client) CatalogSKUs(ctx context.Context, filter CatalogSKUFilter) ([]CatalogSKU, error) {
	spec, err := buildCatalogSKUQuery(filter)
	if err != nil {
		return nil, err
	}
	rows := make([]CatalogSKU, 0)
	seen := make(map[string]bool)
	remaining := int64(maxResponseBytes)
	var first lineItemsPagination
	for page := int64(1); ; page++ {
		if page > int64(spec.maxPages) {
			return nil, fmt.Errorf("catalog SKUs exceed page bound (%d)", spec.maxPages)
		}
		items, meta, err := c.catalogSKUsPage(ctx, spec.values, page, spec.pageSize, &remaining)
		if err != nil {
			return nil, err
		}
		if err := trackCatalogPage(page, spec.maxPages, &first, meta); err != nil {
			return nil, err
		}
		if err := appendUniqueSKUs(&rows, seen, items); err != nil {
			return nil, err
		}
		if page >= first.TotalPages {
			return rows, nil
		}
	}
}

func trackCatalogPage(page int64, maxPages int, first *lineItemsPagination, meta lineItemsPagination) error {
	if page == 1 {
		*first = meta
		if first.TotalPages > int64(maxPages) {
			return fmt.Errorf("catalog SKUs exceed page bound (%d)", maxPages)
		}
	}
	if first.Total != meta.Total || first.TotalPages != meta.TotalPages {
		return errors.New("X-Pagination: totals changed between pages")
	}
	return nil
}

func appendUniqueSKUs(rows *[]CatalogSKU, seen map[string]bool, items []CatalogSKU) error {
	for i := range items {
		id := strings.ToLower(items[i].ID)
		if seen[id] {
			return errors.New("duplicate catalog SKU id across pages")
		}
		seen[id] = true
		*rows = append(*rows, items[i])
	}
	return nil
}

func (c *Client) catalogSKUsPage(ctx context.Context, base url.Values, page, pageSize int64, remaining *int64) ([]CatalogSKU, lineItemsPagination, error) {
	q := make(url.Values, len(base)+2)
	for k, v := range base {
		q[k] = v
	}
	q.Set("page", strconv.FormatInt(page, 10))
	q.Set("page_size", strconv.FormatInt(pageSize, 10))
	body, headers, _, err := c.getWithHeaders(ctx, c.betaCatalogPath("/skus"), q)
	if err != nil {
		return nil, lineItemsPagination{}, err
	}
	defer func() { _ = body.Close() }()
	meta, err := decodePaginationWithSize(headers.Get("X-Pagination"), page, pageSize)
	if err != nil {
		return nil, meta, err
	}
	r := &boundedReader{r: body, n: *remaining}
	items, err := DecodeCatalogSKUs(r)
	*remaining = r.n
	if err != nil {
		return nil, meta, sanitizeDecodeError(err, c.redact)
	}
	if int64(len(items)) != meta.rowCount(pageSize) {
		return nil, meta, errors.New("X-Pagination: catalog SKU count disagrees with metadata")
	}
	return items, meta, nil
}

// OfferComparison reads GET /beta/v1/org/{org}/catalog/skus/offer-comparison
// for 1-100 hypothetical SKUs, preserving the 8 MiB response cap and error redaction.
func (c *Client) OfferComparison(ctx context.Context, req CatalogOfferComparisonRequest) (*CatalogOfferComparisonResponse, error) {
	q, err := buildOfferComparisonQuery(req)
	if err != nil {
		return nil, err
	}
	body, fetchedAt, err := c.get(ctx, c.betaCatalogPath("/skus/offer-comparison"), q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	resp, err := DecodeCatalogOfferComparison(&boundedReader{r: body, n: maxResponseBytes}, c.orgID, fetchedAt)
	if err != nil {
		return nil, sanitizeDecodeError(err, c.redact)
	}
	return resp, nil
}

func buildOfferComparisonQuery(req CatalogOfferComparisonRequest) (url.Values, error) {
	if len(req.SKUIDs) == 0 || len(req.SKUIDs) > maxCatalogComparisonSKUs {
		return nil, fmt.Errorf("sku_ids must contain 1 to %d entries", maxCatalogComparisonSKUs)
	}
	if req.Quantity < 0 {
		return nil, errors.New("quantity must be nonnegative")
	}
	q := url.Values{}
	for _, id := range req.SKUIDs {
		if !isUUID(id) {
			return nil, fmt.Errorf("catalog SKU ID %q must be a UUID", id)
		}
		q.Add("sku_ids", id)
	}
	if err := addOfferComparisonOptions(q, req); err != nil {
		return nil, err
	}
	return q, nil
}

func addOfferComparisonOptions(q url.Values, req CatalogOfferComparisonRequest) error {
	if req.Quantity > 0 {
		q.Set("quantity", strconv.FormatInt(req.Quantity, 10))
	}
	if req.OnlyMostFlexibleCommitmentType != nil {
		q.Set("only_most_flexible_commitment_type", strconv.FormatBool(*req.OnlyMostFlexibleCommitmentType))
	}
	for _, t := range req.ContractTerms {
		if _, ok := contractTerms[t]; !ok {
			return fmt.Errorf("unsupported contract term %q", t)
		}
		q.Add("contract_terms", t)
	}
	for _, p := range req.PaymentOptions {
		if _, err := parsePayment(string(p)); err != nil {
			return fmt.Errorf("payment option: %w", err)
		}
		q.Add("payment_options", string(p))
	}
	return nil
}
