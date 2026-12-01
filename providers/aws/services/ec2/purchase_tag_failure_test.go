package ec2

import (
	"context"
	"errors"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// A failed dedupe-tag write leaves the RI bought but unfindable by a re-drive,
// so the result must say so; a caller cannot tell from Success alone.
func TestClient_PurchaseCommitment_FlagsFailedIdempotencyTagWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		token      string
		tagErr     error
		wantMarked bool
	}{
		{"tag write fails with token", "tok-1", errors.New("throttled"), true},
		{"tag write succeeds with token", "tok-1", nil, false},
		{"tag write fails without token", "", errors.New("throttled"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &MockEC2Client{}
			client := &Client{client: m, region: "us-east-1"}
			rec := common.Recommendation{ResourceType: "t3.micro", Count: 1, PaymentOption: "partial-upfront", Term: "3yr",
				Details: &common.ComputeDetails{Platform: "Linux/UNIX", Tenancy: "default", Scope: "Region"}}
			if tc.token != "" {
				m.On("DescribeReservedInstances", mock.Anything, mock.Anything).
					Return(&ec2.DescribeReservedInstancesOutput{}, nil).Once()
			}
			m.On("DescribeReservedInstancesOfferings", mock.Anything, mock.Anything).Return(&ec2.DescribeReservedInstancesOfferingsOutput{
				ReservedInstancesOfferings: []types.ReservedInstancesOffering{{ReservedInstancesOfferingId: aws.String("offer"),
					InstanceType: types.InstanceTypeT3Micro, Duration: aws.Int64(94608000), OfferingType: types.OfferingTypeValuesPartialUpfront,
					ProductDescription: types.RIProductDescriptionLinuxUnix, InstanceTenancy: types.TenancyDefault, OfferingClass: types.OfferingClassTypeConvertible}},
			}, nil).Once()
			m.On("PurchaseReservedInstancesOffering", mock.Anything, mock.Anything).
				Return(&ec2.PurchaseReservedInstancesOfferingOutput{ReservedInstancesId: aws.String("ri-a")}, nil).Once()
			m.On("CreateTags", mock.Anything, mock.Anything).Return(&ec2.CreateTagsOutput{}, tc.tagErr).Once()

			result, err := client.PurchaseCommitment(context.Background(), rec, common.PurchaseOptions{IdempotencyToken: tc.token})
			require.NoError(t, err)
			assert.True(t, result.Success)
			assert.Equal(t, "ri-a", result.CommitmentID)
			assert.Equal(t, tc.wantMarked, result.IdempotencyTagMissing)
		})
	}
}
