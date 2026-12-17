package insurance

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance/insurancetest"
)

const (
	parityPlanID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	// parityOrgID is the org the wire fixtures are decoded under; it appears in no golden.
	parityOrgID = testOrg
)

var parityFetchedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// assertParityGolden compares got with the embedded golden; ARCHERA_WRITE_GOLDEN=1 rewrites the file.
func assertParityGolden(t *testing.T, name string, want []byte, got any) {
	t.Helper()
	raw, err := json.MarshalIndent(got, "", "  ")
	require.NoError(t, err)
	if os.Getenv("ARCHERA_WRITE_GOLDEN") != "" {
		require.NoError(t, os.WriteFile(filepath.Join("insurancetest", "testdata", name), append(raw, '\n'), 0o600))
	}
	assert.JSONEq(t, string(want), string(raw))
}

func TestBuildComparisonWithPlan_WireGolden(t *testing.T) {
	cmp, err := DecodeComparison(bytes.NewReader(insurancetest.ComparisonWire), parityOrgID, parityPlanID, parityFetchedAt)
	require.NoError(t, err)
	plan, err := DecodePlan(bytes.NewReader(insurancetest.PlanWire))
	require.NoError(t, err)
	dto, err := BuildComparisonWithPlan(cmp, plan)
	require.NoError(t, err)
	require.NotNil(t, dto.IsCalculating)
	assertParityGolden(t, "comparison_with_plan.golden.json", insurancetest.ComparisonWithPlanGolden, dto)
}
