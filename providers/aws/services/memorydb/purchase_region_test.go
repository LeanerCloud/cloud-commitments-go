package memorydb

import (
	"context"
	"errors"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/aws/aws-sdk-go-v2/service/memorydb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestPurchaseCommitment_RegionMismatch(t *testing.T) {
	t.Parallel()
	rec := mdbIdemRec()

	t.Run("a recommendation for another region is refused before any API call", func(t *testing.T) {
		t.Parallel()
		m := &MockMemoryDBClient{}
		m.Test(t)
		r := rec
		r.Region = "eu-west-1"
		opts := common.PurchaseOptions{IdempotencyToken: common.DeriveIdempotencyToken("exec-region", 0)}

		result, err := (&Client{client: m, region: "us-east-1"}).PurchaseCommitment(context.Background(), r, opts)
		require.ErrorIs(t, err, common.ErrRefusedBeforePurchase)
		assert.False(t, result.Success)
		assert.Empty(t, m.Calls, "a region mismatch must make no AWS call")
	})

	for _, region := range []string{"us-east-1", ""} {
		t.Run("region "+region+" is not refused and reaches AWS", func(t *testing.T) {
			t.Parallel()
			m := &MockMemoryDBClient{}
			m.Test(t)
			m.On("DescribeReservedNodesOfferings", mock.Anything, mock.Anything).Return((*memorydb.DescribeReservedNodesOfferingsOutput)(nil), errors.New("lookup failed")).Once()
			r := rec
			r.Region = region

			_, err := (&Client{client: m, region: "us-east-1"}).PurchaseCommitment(context.Background(), r, common.PurchaseOptions{})
			require.Error(t, err)
			assert.NotErrorIs(t, err, common.ErrRefusedBeforePurchase)
			m.AssertNumberOfCalls(t, "DescribeReservedNodesOfferings", 1)
		})
	}
}
