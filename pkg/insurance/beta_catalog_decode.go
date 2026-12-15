package insurance

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"strings"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

const (
	defaultCatalogPageSize = 100
	maxCatalogPages        = 20
)

// CatalogSKUFilter selects catalog SKUs without exposing account, platform or
// user identifiers. Filter predicates are serialized through a typed JSON tree.
type CatalogSKUFilter struct {
	ReservableOnly  *bool
	MultiAZ         *bool
	Provider        common.ProviderType
	InstanceType    string
	RegionCode      string
	OperatingSystem string
	Tenancy         string
	Search          string
	OrderBy         string
	PageSize        int
	MaxPages        int
}

// CatalogSKU mirrors the documented Beta CatalogSKU schema. Absent or null
// numeric fields stay nil (unknown, never zero).
// Spec-derived; requires #798 live verification.
type CatalogSKU struct {
	OnDemandUsagePrice *big.Rat
	Memory             *big.Rat
	VCPU               *int64
	IsMultiAZ          *bool
	IsReservable       *bool
	ID                 string
	Provider           common.ProviderType
	ProviderSKUID      string
	InstanceType       string
	InstanceTypeFamily string
	RegionCode         string
	OperatingSystem    string
	Tenancy            string
	OnDemandUsageUnit  string
}

type catalogFilterNode struct {
	Value any    `json:"value"`
	Field string `json:"field"`
	Op    string `json:"op"`
}

type catalogFilterGroup struct {
	Op      string              `json:"op"`
	Filters []catalogFilterNode `json:"filters"`
}

type catalogSKUQuery struct {
	values   url.Values
	pageSize int64
	maxPages int
}

func buildCatalogSKUQuery(f CatalogSKUFilter) (catalogSKUQuery, error) {
	out, err := validateCatalogBounds(f)
	if err != nil {
		return catalogSKUQuery{}, err
	}
	q := url.Values{}
	if filterErr := addCatalogFilterStrings(q, f); filterErr != nil {
		return catalogSKUQuery{}, filterErr
	}
	filterJSON, err := encodeCatalogFilterTree(f)
	if err != nil {
		return catalogSKUQuery{}, err
	}
	if filterJSON != "" {
		q.Set("filter", filterJSON)
	}
	out.values = q
	return out, nil
}

func validateCatalogBounds(f CatalogSKUFilter) (catalogSKUQuery, error) {
	if f.PageSize < 0 || f.PageSize > defaultCatalogPageSize {
		return catalogSKUQuery{}, fmt.Errorf("catalog page_size must be between 1 and %d", defaultCatalogPageSize)
	}
	pageSize := int64(f.PageSize)
	if pageSize == 0 {
		pageSize = defaultCatalogPageSize
	}
	if f.MaxPages < 0 || f.MaxPages > maxCatalogPages {
		return catalogSKUQuery{}, fmt.Errorf("catalog max_pages must be between 1 and %d", maxCatalogPages)
	}
	maxPages := f.MaxPages
	if maxPages == 0 {
		maxPages = maxCatalogPages
	}
	return catalogSKUQuery{pageSize: pageSize, maxPages: maxPages}, nil
}

func addCatalogFilterStrings(q url.Values, f CatalogSKUFilter) error {
	if f.Provider != "" {
		if _, err := parseProvider((*string)(&f.Provider)); err != nil {
			return fmt.Errorf("provider: %w", err)
		}
		q.Set("provider", string(f.Provider))
	}
	if f.Search != "" {
		if !validFilterValue(f.Search) {
			return errors.New("search contains invalid control characters")
		}
		q.Set("search", f.Search)
	}
	orderBy := f.OrderBy
	if orderBy == "" {
		orderBy = "id"
	}
	if !vendorEnumRE.MatchString(orderBy) {
		return errors.New("order_by must be a simple identifier")
	}
	q.Set("order_by", orderBy)
	return nil
}

func encodeCatalogFilterTree(f CatalogSKUFilter) (string, error) {
	var nodes []catalogFilterNode
	for _, pair := range []struct {
		field, val string
	}{
		{"instance_type", f.InstanceType},
		{"region_code", f.RegionCode},
		{"operating_system", f.OperatingSystem},
		{"tenancy", f.Tenancy},
	} {
		if pair.val == "" {
			continue
		}
		if !validFilterValue(pair.val) {
			return "", fmt.Errorf("%s contains invalid control characters", pair.field)
		}
		nodes = append(nodes, catalogFilterNode{Field: pair.field, Op: "=", Value: pair.val})
	}
	if f.ReservableOnly != nil {
		nodes = append(nodes, catalogFilterNode{Field: "is_reservable", Op: "=", Value: *f.ReservableOnly})
	}
	if f.MultiAZ != nil {
		nodes = append(nodes, catalogFilterNode{Field: "is_multi_az", Op: "=", Value: *f.MultiAZ})
	}
	if len(nodes) == 0 {
		return "", nil
	}
	var payload any = catalogFilterGroup{Op: "and", Filters: nodes}
	if len(nodes) == 1 {
		payload = nodes[0]
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshaling catalog filter: %w", err)
	}
	return string(b), nil
}

func validFilterValue(s string) bool {
	return len(s) <= maxVendorStrLen && cleanMessage(s) == s
}

type wireCatalogSKU struct {
	OnDemandUsagePrice wireNum `json:"ondemand_usage_price"`
	Memory             wireNum `json:"memory"`
	VCPU               *int64  `json:"vcpu"`
	IsMultiAZ          *bool   `json:"is_multi_az"`
	IsReservable       *bool   `json:"is_reservable"`
	ID                 string  `json:"id"`
	Provider           *string `json:"provider"`
	ProviderSKUID      string  `json:"provider_sku_id"`
	InstanceType       string  `json:"instance_type"`
	InstanceTypeFamily string  `json:"instance_type_family"`
	RegionCode         string  `json:"region_code"`
	OperatingSystem    string  `json:"operating_system"`
	Tenancy            string  `json:"tenancy"`
	OnDemandUsageUnit  string  `json:"ondemand_usage_unit"`
}

// DecodeCatalogSKUs parses one JSON array of Beta CatalogSKU objects.
// Spec-derived; requires #798 live verification.
func DecodeCatalogSKUs(r io.Reader) ([]CatalogSKU, error) {
	var raw *[]wireCatalogSKU
	if err := decodeOne(r, &raw); err != nil {
		return nil, fmt.Errorf("decoding catalog SKUs: %w", err)
	}
	if raw == nil {
		return nil, errMissing
	}
	out := make([]CatalogSKU, 0, len(*raw))
	seen := make(map[string]bool, len(*raw))
	for i := range *raw {
		sku, err := (*raw)[i].toCatalogSKU()
		if err != nil {
			return nil, fmt.Errorf("catalog_skus[%d]: %w", i, err)
		}
		id := strings.ToLower(sku.ID)
		if seen[id] {
			return nil, errors.New("duplicate catalog SKU id")
		}
		seen[id] = true
		out = append(out, sku)
	}
	return out, nil
}

func (w *wireCatalogSKU) toCatalogSKU() (CatalogSKU, error) {
	if !isUUID(w.ID) {
		return CatalogSKU{}, fmt.Errorf("id: %w", errMissing)
	}
	provider, err := parseProvider(w.Provider)
	if err != nil {
		return CatalogSKU{}, fmt.Errorf("provider: %w", err)
	}
	price, err := nonnegRatOrNil(w.OnDemandUsagePrice)
	if err != nil {
		return CatalogSKU{}, fmt.Errorf("ondemand_usage_price: %w", err)
	}
	mem, err := nonnegRatOrNil(w.Memory)
	if err != nil {
		return CatalogSKU{}, fmt.Errorf("memory: %w", err)
	}
	return CatalogSKU{
		ID: w.ID, Provider: provider, ProviderSKUID: w.ProviderSKUID,
		InstanceType: w.InstanceType, InstanceTypeFamily: w.InstanceTypeFamily,
		RegionCode: w.RegionCode, OperatingSystem: w.OperatingSystem, Tenancy: w.Tenancy,
		IsMultiAZ: w.IsMultiAZ, IsReservable: w.IsReservable, VCPU: w.VCPU,
		OnDemandUsagePrice: price, OnDemandUsageUnit: w.OnDemandUsageUnit, Memory: mem,
	}, nil
}

func nonnegRatOrNil(n wireNum) (*big.Rat, error) {
	r, err := ratOrNil(n)
	if err != nil || r == nil {
		return r, err
	}
	if r.Sign() < 0 {
		return nil, errors.New("must be nonnegative")
	}
	return r, nil
}
