package common //nolint:revive // Same domain package as the production Recommendation type.

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScaleRecommendationCostsScalesCoveredOnDemandCost(t *testing.T) {
	t.Parallel()
	got := ScaleRecommendationCosts(Recommendation{CoveredOnDemandCost: 250}, 0.8)
	assert.InDelta(t, 200, got.CoveredOnDemandCost, 1e-9)

	zero := ScaleRecommendationCosts(Recommendation{}, 0.8)
	assert.Zero(t, zero.CoveredOnDemandCost, "an unknown figure stays unknown")

	gone := ScaleRecommendationCosts(Recommendation{CoveredOnDemandCost: 250}, 0)
	assert.Zero(t, gone.CoveredOnDemandCost)
}

func TestCoveredOnDemandCostJSON(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(Recommendation{})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "covered_on_demand_cost")

	b, err = json.Marshal(Recommendation{CoveredOnDemandCost: 125.5})
	require.NoError(t, err)
	assert.Contains(t, string(b), `"covered_on_demand_cost":125.5`)
}
