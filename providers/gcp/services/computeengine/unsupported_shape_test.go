package computeengine

import (
	"context"
	"strings"
	"testing"

	"cloud.google.com/go/recommender/apiv1/recommenderpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/providers/gcp/internal/recskip"
)

// supportedRecommendation is an ACTIVE VCPU+MEMORY recommendation with a
// machine type, the shape this client can buy.
func supportedRecommendation(name, vcpu, memory string) *recommenderpb.Recommendation {
	return badAmountRecommendation(name, vcpu, memory)
}

func memoryOnlyRecommendation(name string) *recommenderpb.Recommendation {
	rec := supportedRecommendation(name, "4", "6144")
	ops := rec.Content.OperationGroups[0].Operations
	rec.Content.OperationGroups[0].Operations = ops[1:]
	return rec
}

func noMachineTypeRecommendation(name string) *recommenderpb.Recommendation {
	rec := supportedRecommendation(name, "4", "6144")
	ops := rec.Content.OperationGroups[0].Operations
	rec.Content.OperationGroups[0].Operations = ops[:2]
	return rec
}

func rootRecommendation(name, commitmentType string, resourceTypes ...string) *recommenderpb.Recommendation {
	rec := supportedRecommendation(name, "4", "6144")
	resources := make([]*structpb.Value, 0, len(resourceTypes))
	for _, kind := range resourceTypes {
		resources = append(resources, structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{
			"type": structpb.NewStringValue(kind), "amount": structpb.NewStringValue("4"),
		}}))
	}
	root := &structpb.Struct{Fields: map[string]*structpb.Value{
		"type":      structpb.NewStringValue(commitmentType),
		"resources": structpb.NewListValue(&structpb.ListValue{Values: resources}),
	}}
	rec.Content.OperationGroups[0].Operations = []*recommenderpb.Operation{{
		Action:       "add",
		ResourceType: "compute.googleapis.com/Commitment",
		Path:         "/",
		PathValue:    &recommenderpb.Operation_Value{Value: structpb.NewStructValue(root)},
	}}
	return rec
}

func machineRecommendation(name, machineType string) *recommenderpb.Recommendation {
	rec := supportedRecommendation(name, "4", "6144")
	ops := rec.Content.OperationGroups[0].Operations
	ops[len(ops)-1].Resource = "projects/test/zones/us-central1-a/machineTypes/" + machineType
	return rec
}

func collect(t *testing.T, recs ...*recommenderpb.Recommendation) ([]common.Recommendation, []string, error) {
	t.Helper()
	client, err := NewClient("test-project", "us-central1")
	require.NoError(t, err)
	client.SetBillingService(&MockBillingService{err: assert.AnError})
	client.SetRecommenderClient(&MockRecommenderClient{iterator: &MockRecommenderIterator{recommendations: recs}})
	ctx, skips := recskip.WithLog(context.Background())
	got, err := client.GetRecommendations(ctx, &common.RecommendationParams{})
	return got, skips.Entries(), err
}

func TestGetRecommendations_UnsupportedShapesAreSkippedNotRegionFailures(t *testing.T) {
	t.Parallel()
	shapes := map[string]*recommenderpb.Recommendation{
		"memory only":                 memoryOnlyRecommendation("projects/123456/mem-only"),
		"no derivable machine type":   noMachineTypeRecommendation("projects/123456/no-type"),
		"accelerator optimized root":  rootRecommendation("projects/123456/accel", "ACCELERATOR_OPTIMIZED", "VCPU", "MEMORY"),
		"local ssd root resource":     rootRecommendation("projects/123456/ssd", "GENERAL_PURPOSE_N2", "VCPU", "LOCAL_SSD"),
		"unknown machine family":      machineRecommendation("projects/123456/z9", "z9-standard-4"),
		"accelerator machine family":  machineRecommendation("projects/123456/a2", "a2-highgpu-1g"),
		"root without memory":         rootRecommendation("projects/123456/vcpu-root", "GENERAL_PURPOSE_N2", "VCPU"),
		"vcpu memory and local ssd":   rootRecommendation("projects/123456/ssd-full", "GENERAL_PURPOSE_N2", "VCPU", "MEMORY", "LOCAL_SSD"),
		"vcpu memory and accelerator": rootRecommendation("projects/123456/accel-full", "GENERAL_PURPOSE_N2", "VCPU", "MEMORY", "ACCELERATOR"),
	}
	for name, bad := range shapes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recs, entries, err := collect(t,
				supportedRecommendation("good-before", "4", "6144"),
				bad,
				supportedRecommendation("good-after", "8", "12288"),
			)
			require.NoError(t, err)
			require.Len(t, recs, 2)
			assert.Equal(t, []int{4, 8}, []int{recs[0].Count, recs[1].Count})
			assert.Equal(t, []string{"computeengine us-central1: unsupported recommendation shape"}, entries)
			assert.NotContains(t, strings.Join(entries, ""), "123456")
		})
	}
}

func TestGetRecommendations_AllUnsupportedIsEmptyResultWithSkips(t *testing.T) {
	t.Parallel()
	recs, entries, err := collect(t, memoryOnlyRecommendation("a"), noMachineTypeRecommendation("b"))
	require.NoError(t, err)
	assert.Empty(t, recs)
	assert.Len(t, entries, 2)
}

func TestGetRecommendations_SupportedShapeUnchanged(t *testing.T) {
	t.Parallel()
	recs, entries, err := collect(t, supportedRecommendation("ok", "4", "6144"))
	require.NoError(t, err)
	require.Len(t, recs, 1)
	assert.Empty(t, entries)
	assert.Equal(t, "n1-standard-4", recs[0].ResourceType)
	assert.Equal(t, 4, recs[0].Count)
	memMB, err := memoryMBFromDetails(recs[0])
	require.NoError(t, err)
	assert.Equal(t, int64(6144), memMB)
}

func TestGetRecommendations_CorruptRootPayloadsStillFailTheRegion(t *testing.T) {
	t.Parallel()
	cases := map[string]*recommenderpb.Recommendation{
		"unknown resource type":    rootRecommendation("a", "GENERAL_PURPOSE_N2", "VCPU", "MEMORY", "BOGUS"),
		"empty resource type":      rootRecommendation("a", "GENERAL_PURPOSE_N2", "VCPU", "MEMORY", ""),
		"unknown commitment type":  rootRecommendation("a", "FOO_BAR", "VCPU", "MEMORY"),
		"empty commitment type":    rootRecommendation("a", "", "VCPU", "MEMORY"),
		"unspecified commitment":   rootRecommendation("a", "TYPE_UNSPECIFIED", "VCPU", "MEMORY"),
		"duplicate then LOCAL_SSD": rootRecommendation("a", "GENERAL_PURPOSE_N2", "VCPU", "VCPU", "MEMORY", "LOCAL_SSD"),
		"LOCAL_SSD then duplicate": rootRecommendation("a", "GENERAL_PURPOSE_N2", "LOCAL_SSD", "VCPU", "VCPU", "MEMORY"),
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recs, entries, err := collect(t, supportedRecommendation("good", "4", "6144"), bad)
			require.Error(t, err)
			assert.Nil(t, recs)
			assert.Empty(t, entries)
		})
	}
	t.Run("non-string resource type", func(t *testing.T) {
		t.Parallel()
		bad := rootRecommendation("a", "GENERAL_PURPOSE_N2", "VCPU", "MEMORY")
		list := bad.Content.OperationGroups[0].Operations[0].GetValue().GetStructValue().Fields["resources"].GetListValue()
		list.Values[0].GetStructValue().Fields["type"] = structpb.NewNumberValue(1)
		_, _, err := collect(t, bad)
		require.Error(t, err)
	})
}
