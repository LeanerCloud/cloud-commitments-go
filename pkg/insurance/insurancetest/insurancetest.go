// Package insurancetest embeds the insurance package's golden and fixture
// files so consumer modules can read them without filesystem paths. It must
// not import the insurance package.
package insurancetest

import _ "embed"

var (
	//go:embed testdata/comparison.golden.json
	ComparisonGolden []byte
	//go:embed testdata/catalog_skus_ec2.json
	CatalogSKUsEC2 []byte
	//go:embed testdata/catalog_offer_comparison_ec2.json
	CatalogOfferComparisonEC2 []byte
	//go:embed testdata/catalog_offer_comparison_fallback.json
	CatalogOfferComparisonFallback []byte
	//go:embed testdata/catalog_offer_comparison_errors.json
	CatalogOfferComparisonErrors []byte
	//go:embed testdata/comparison_wire.json
	ComparisonWire []byte
	//go:embed testdata/line_items_wire.json
	LineItemsWire []byte
	//go:embed testdata/recommendation_quote.golden.json
	RecommendationQuoteGolden []byte
	//go:embed testdata/catalog_quote.golden.json
	CatalogQuoteGolden []byte
	//go:embed testdata/plan_wire.json
	PlanWire []byte
	//go:embed testdata/comparison_with_plan.golden.json
	ComparisonWithPlanGolden []byte
)
