package insurance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Spec-derived fixtures in testdata/; requires #798 live verification.
// Schemas are derived from public docs (docs.archera.ai/api-reference/beta-api/catalog-beta
// and cost-estimates-beta) summarized in archera-mcp-research.md; no live Archera
// endpoint was called to capture them.

func readBetaFixture(t *testing.T, name string) string {
	t.Helper()
	// #nosec G304 -- test helper reads fixed fixture filenames from testdata/.
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(b)
}

func TestBetaFixturesAreValidJSON(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"catalog_skus_ec2.json",
		"catalog_offer_comparison_ec2.json",
		"catalog_offer_comparison_fallback.json",
		"catalog_offer_comparison_errors.json",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw := readBetaFixture(t, name)
			require.Contains(t, raw, "spec-derived; requires #798 live verification")
			var v any
			require.NoError(t, json.Unmarshal([]byte(raw), &v))
		})
	}
}
