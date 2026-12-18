package insurance

import (
	"math/big"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func TestDecodeCatalogSKUs_FixtureAndContractBreaks(t *testing.T) {
	t.Parallel()
	skus, err := DecodeCatalogSKUs(strings.NewReader(readBetaFixture(t, "catalog_skus_ec2.json")))
	require.NoError(t, err)
	require.Len(t, skus, 1)
	assert.Equal(t, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", skus[0].ID)
	assert.Equal(t, common.ProviderAWS, skus[0].Provider)
	assert.Equal(t, "m5.large", skus[0].InstanceType)
	assert.Equal(t, "us-east-1", skus[0].RegionCode)
	assert.Equal(t, big.NewRat(96, 1000), skus[0].OnDemandUsagePrice)
	assert.Equal(t, big.NewRat(8, 1), skus[0].Memory)

	// Null numeric fields stay nil (unknown, never zero).
	skusNull, err := DecodeCatalogSKUs(strings.NewReader(`[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","ondemand_usage_price":null,"memory":null}]`))
	require.NoError(t, err)
	assert.Nil(t, skusNull[0].OnDemandUsagePrice)
	assert.Nil(t, skusNull[0].Memory)

	for _, bad := range []string{
		`null`,
		`[{}]`,
		`[{"id":"not-a-uuid"}]`,
		`[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"bad"}]`,
		`[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","ondemand_usage_price":-0.1}]`,
		`[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","ondemand_usage_price":"0.1"}]`,
		`[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}]`,
	} {
		_, err := DecodeCatalogSKUs(strings.NewReader(bad))
		require.Error(t, err, bad)
	}
}
