package gcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/recommender/apiv1/recommenderpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/concurrency"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/retry"
	"github.com/LeanerCloud/cloud-commitments-go/providers/gcp/internal/recskip"
)

func TestShouldIncludeService(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		params   common.RecommendationParams
		service  common.ServiceType
		expected bool
	}{
		{
			name:     "Empty params includes all services - Compute",
			params:   common.RecommendationParams{},
			service:  common.ServiceCompute,
			expected: true,
		},
		{
			name:     "Empty params includes all services - RelationalDB",
			params:   common.RecommendationParams{},
			service:  common.ServiceRelationalDB,
			expected: true,
		},
		{
			name: "Specific service matches - Compute",
			params: common.RecommendationParams{
				Service: common.ServiceCompute,
			},
			service:  common.ServiceCompute,
			expected: true,
		},
		{
			name: "Specific service does not match",
			params: common.RecommendationParams{
				Service: common.ServiceCompute,
			},
			service:  common.ServiceRelationalDB,
			expected: false,
		},
		{
			name: "RelationalDB service matches",
			params: common.RecommendationParams{
				Service: common.ServiceRelationalDB,
			},
			service:  common.ServiceRelationalDB,
			expected: true,
		},
		{
			name: "Cache service requested - Compute not included",
			params: common.RecommendationParams{
				Service: common.ServiceCache,
			},
			service:  common.ServiceCompute,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := common.ShouldIncludeService(tt.params, tt.service)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestRecommendationsClientAdapter_GetRecommendationsForService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapter := &RecommendationsClientAdapter{
		projectID: "test-project",
	}

	// Without real GCP credentials the regions call fails with an error
	// (permission or otherwise); which one depends on the environment. Assert
	// only that the call does not panic and that a nil error carries a slice.
	recs, err := adapter.GetRecommendationsForService(ctx, common.ServiceCompute)
	if err == nil {
		assert.NotNil(t, recs)
	}
}

func TestRecommendationsClientAdapter_GetAllRecommendations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	adapter := &RecommendationsClientAdapter{
		projectID: "test-project",
	}

	// Same environment-sensitivity caveat as GetRecommendationsForService.
	recs, err := adapter.GetAllRecommendations(ctx)
	if err == nil {
		assert.NotNil(t, recs)
	}
}

func TestRecommendationsClientAdapter_Fields(t *testing.T) {
	t.Parallel()
	adapter := &RecommendationsClientAdapter{
		projectID: "my-gcp-project",
	}

	assert.Equal(t, "my-gcp-project", adapter.projectID)
	assert.Nil(t, adapter.clientOpts)
}

// TestRecommendationsClientAdapter_GetRecommendations_PropagatesContextCancellation
// pins the contract that GetRecommendations propagates ctx.Err() to its caller
// after the errgroup Wait() — the parent context being canceled or its
// deadline exceeding must surface as an error rather than being swallowed by
// the per-region error-isolation goroutines (which all return nil to the
// errgroup so a single per-region failure does not cancel siblings).
//
// Without the explicit `if err := ctx.Err(); err != nil { return nil, err }`
// after the outer `g.Wait()`, callers that wrap GetRecommendations with a
// deadline could see "all regions finished cleanly" even when the deadline
// expired mid-fan-out (because every goroutine returned nil from its closure).
//
// Mirrors providers/azure/recommendations_test.go's
// TestRecommendationsClientAdapter_GetRecommendations_PropagatesContextCancellation
// and providers/aws/recommendations/client_test.go's
// TestGetAllRecommendations_PropagatesContextCancellation.
func TestRecommendationsClientAdapter_GetRecommendations_PropagatesContextCancellation(t *testing.T) {
	t.Parallel()
	adapter := &RecommendationsClientAdapter{
		projectID: "test-project",
	}

	// Cancel the context BEFORE the call so we don't depend on race-y timing
	// inside the SDK clients. getRegions itself observes the canceled ctx
	// and returns the cancellation error wrapped via fmt.Errorf("failed to
	// get regions: %w", err) — errors.Is unwraps that. (If a future refactor
	// makes getRegions skip the ctx check, the post-Wait ctx.Err() block is
	// still the safety net and the assertion still holds.)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := adapter.GetRecommendations(ctx, &common.RecommendationParams{})
	require.Error(t, err, "expected context.Canceled to propagate from GetRecommendations")
	assert.ErrorIs(t, err, context.Canceled,
		"GetRecommendations must propagate the parent ctx error")
}

// TestShouldIncludeService_Cache_Storage verifies that common.ShouldIncludeService
// matches ServiceCache and ServiceStorage like any other service. Neither is
// part of the region fan-out (issues #78 and #294); this pins the helper only.
func TestShouldIncludeService_Cache_Storage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		params   common.RecommendationParams
		service  common.ServiceType
		expected bool
	}{
		{
			name:     "all services includes Cache",
			params:   common.RecommendationParams{},
			service:  common.ServiceCache,
			expected: true,
		},
		{
			name:     "all services includes Storage",
			params:   common.RecommendationParams{},
			service:  common.ServiceStorage,
			expected: true,
		},
		{
			name:     "Cache-scoped request includes Cache",
			params:   common.RecommendationParams{Service: common.ServiceCache},
			service:  common.ServiceCache,
			expected: true,
		},
		{
			name:     "Cache-scoped request excludes Storage",
			params:   common.RecommendationParams{Service: common.ServiceCache},
			service:  common.ServiceStorage,
			expected: false,
		},
		{
			name:     "Storage-scoped request includes Storage",
			params:   common.RecommendationParams{Service: common.ServiceStorage},
			service:  common.ServiceStorage,
			expected: true,
		},
		{
			name:     "Storage-scoped request excludes Compute",
			params:   common.RecommendationParams{Service: common.ServiceStorage},
			service:  common.ServiceCompute,
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, common.ShouldIncludeService(tt.params, tt.service))
		})
	}
}

// TestGCPRegionConcurrency pins the env-knob parsing for
// CUDLY_GCP_REGION_PARALLELISM.
func TestGCPRegionConcurrency(t *testing.T) {
	t.Run("unset returns default", func(t *testing.T) {
		t.Setenv("CUDLY_GCP_REGION_PARALLELISM", "")
		assert.Equal(t, defaultGCPRegionConcurrency, gcpRegionConcurrency())
	})
	t.Run("positive integer overrides default", func(t *testing.T) {
		t.Setenv("CUDLY_GCP_REGION_PARALLELISM", "25")
		assert.Equal(t, 25, gcpRegionConcurrency())
	})
	t.Run("non-numeric falls back to default", func(t *testing.T) {
		t.Setenv("CUDLY_GCP_REGION_PARALLELISM", "many")
		assert.Equal(t, defaultGCPRegionConcurrency, gcpRegionConcurrency())
	})
	t.Run("zero falls back to default", func(t *testing.T) {
		t.Setenv("CUDLY_GCP_REGION_PARALLELISM", "0")
		assert.Equal(t, defaultGCPRegionConcurrency, gcpRegionConcurrency())
	})
	t.Run("negative falls back to default", func(t *testing.T) {
		t.Setenv("CUDLY_GCP_REGION_PARALLELISM", "-3")
		assert.Equal(t, defaultGCPRegionConcurrency, gcpRegionConcurrency())
	})
	// Sanity check: explicit unset path (Setenv only sets-then-restores; we
	// also cover a real Unsetenv to make sure the os.Getenv == "" branch is
	// exercised independently of the test framework's stash/restore).
	t.Run("explicit unset returns default", func(t *testing.T) {
		os.Unsetenv("CUDLY_GCP_REGION_PARALLELISM")
		assert.Equal(t, defaultGCPRegionConcurrency, gcpRegionConcurrency())
	})
}

// TestMergeRegionResults_AllAttemptedFailed is the COR-03 regression test:
// when EVERY attempted (region, service) call errors (the shape produced by a
// project-wide throttle or an RBAC gap that survives getRegions), the merge
// must return a non-nil error instead of (empty, nil). Pre-fix, the per-region
// errors were logged in collectRegion and dropped, so a total failure surfaced
// as an empty successful collection: the scheduler counted the account in
// SucceededAccountIDs, UpsertRecommendations evicted all previously collected
// rows for it, and last_collection_error was cleared.
func TestMergeRegionResults_AllAttemptedFailed(t *testing.T) {
	t.Parallel()
	rbacErr := errors.New("googleapi: Error 403: missing recommender.commitmentRecommendations.list")

	results := map[string]regionResult{
		"europe-west1": {attempted: 4, failed: 4, lastErr: rbacErr},
		"us-central1":  {attempted: 4, failed: 4, lastErr: rbacErr},
	}

	recs, err := mergeRegionResults([]string{"europe-west1", "us-central1"}, results)

	require.Error(t, err, "all-attempted-failed merge must fail loud, not return (empty, nil)")
	assert.ErrorIs(t, err, rbacErr, "the underlying service error must be wrapped")
	assert.Contains(t, err.Error(), "all 8 GCP recommendation service calls failed across 2 regions")
	assert.Nil(t, recs)
}

// TestMergeRegionResults_PartialFailureReturnsPartialError pins that a region
// failure next to a success returns the successful recommendations together
// with a partial error naming the failed regions, so callers do not treat the
// failed regions as collected and evict their stored rows.
func TestMergeRegionResults_PartialFailureReturnsPartialError(t *testing.T) {
	t.Parallel()
	throttleErr := errors.New("googleapi: Error 429: quota exceeded")
	computeRec := common.Recommendation{Service: common.ServiceCompute, Provider: common.ProviderGCP, Region: "us-central1"}
	regions := []string{"asia-east1", "europe-west1", "us-central1"}

	results := map[string]regionResult{
		"asia-east1":   {attempted: 1, failed: 1, lastErr: throttleErr},
		"europe-west1": {attempted: 1, failed: 1, lastErr: throttleErr},
		"us-central1":  {compute: []common.Recommendation{computeRec}, attempted: 1},
	}

	recs, err := mergeRegionResults(regions, results)

	require.Len(t, recs, 1)
	assert.Equal(t, "us-central1", recs[0].Region)
	typed, ok := AsPartialResult(err)
	require.True(t, ok)
	assert.True(t, typed.Partial())
	assert.Equal(t, []string{"asia-east1", "europe-west1"}, typed.FailedRegions())
	assert.ErrorIs(t, err, throttleErr)
	assert.Contains(t, err.Error(), "asia-east1")
	assert.NotContains(t, err.Error(), "429", "region causes stay out of the message")

	t.Run("every region cause stays reachable, independent of region order", func(t *testing.T) {
		denied := status.Error(codes.PermissionDenied, "denied")
		_, orderErr := mergeRegionResults([]string{"a", "b", "c"}, map[string]regionResult{
			"a": {attempted: 1, failed: 1, lastErr: denied},
			"b": {attempted: 1, failed: 1, lastErr: throttleErr},
			"c": {compute: []common.Recommendation{computeRec}, attempted: 1},
		})
		assert.True(t, IsPermissionError(orderErr))
		assert.ErrorIs(t, orderErr, throttleErr)
	})
	t.Run("skips merge into the same partial error", func(t *testing.T) {
		ctx, l := recskip.WithLog(context.Background())
		recskip.Record(ctx, "computeengine us-central1", errors.New("non-USD amount"))
		got, merged := withSkips(recs, err, l)
		require.Len(t, got, 1)
		var pe *recskip.PartialResultError
		require.ErrorAs(t, merged, &pe)
		assert.Equal(t, []string{"asia-east1", "europe-west1"}, pe.FailedRegions())
		assert.Equal(t, 1, pe.SkippedCount())
	})
}

// TestMergeRegionResults_NoAttemptsIsNotAFailure asserts the guard does not
// fire when nothing was attempted (zero regions, or every service filtered
// out by params): that case keeps the previous empty-success behavior.
func TestMergeRegionResults_NoAttemptsIsNotAFailure(t *testing.T) {
	t.Parallel()
	recs, err := mergeRegionResults(nil, map[string]regionResult{})

	require.NoError(t, err)
	assert.Empty(t, recs)
}

type deniedSDKCalls struct {
	httpRequests atomic.Int64
	grpcDials    atomic.Int64
	listRPCs     atomic.Int64
}

func deniedSDKAdapter(t *testing.T) (*RecommendationsClientAdapter, *deniedSDKCalls) {
	t.Helper()
	calls := &deniedSDKCalls{}
	regions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.httpRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"items":[{"name":"us-central1","status":"UP"},{"name":"europe-west1","status":"UP"}]}`)
	}))
	t.Cleanup(regions.Close)
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	recommenderpb.RegisterRecommenderServer(server, &recommendationSDKServer{
		list: func(context.Context, *recommenderpb.ListRecommendationsRequest) (*recommenderpb.ListRecommendationsResponse, error) {
			calls.listRPCs.Add(1)
			return nil, status.Error(codes.PermissionDenied, "recommendations permission denied")
		},
	})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	adapter, err := NewProviderWithProject(context.Background(), "recommendation-project",
		option.WithoutAuthentication(),
		option.WithEndpoint(regions.URL),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
		option.WithGRPCDialOption(grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			calls.grpcDials.Add(1)
			return listener.DialContext(ctx)
		})),
	).GetRecommendationsClient(context.Background())
	require.NoError(t, err)
	return adapter.(*RecommendationsClientAdapter), calls
}

func TestGetAllRecommendations_TotalFailureKeepsRealCause(t *testing.T) {
	t.Parallel()
	adapter, calls := deniedSDKAdapter(t)

	recs, err := adapter.GetAllRecommendations(context.Background())

	require.Error(t, err)
	assert.Nil(t, recs)
	assert.True(t, IsPermissionError(err), "aggregate error must keep the PermissionDenied cause: %v", err)
	assert.NotErrorIs(t, err, common.ErrCommitmentPurchaseNotSupported)
	assert.Contains(t, err.Error(), "all 2 GCP recommendation service calls failed across 2 regions")
	assert.Greater(t, calls.httpRequests.Load(), int64(0))
	assert.Greater(t, calls.grpcDials.Load(), int64(0))
	assert.Greater(t, calls.listRPCs.Load(), int64(0))
}

// The default fan-out calls only the Compute commitment recommender: Cloud
// Storage (issue #78), Cloud SQL and Memorystore (issue #294) have no
// project-scoped commitment recommender.
func TestCollectRegion_DefaultFanOutIsComputeOnly(t *testing.T) {
	t.Parallel()
	adapter, calls := deniedSDKAdapter(t)

	res := adapter.collectRegion(context.Background(), common.RecommendationParams{}, "us-central1")

	assert.Equal(t, 1, res.attempted)
	assert.Equal(t, 1, res.failed)
	assert.Equal(t, int64(1), calls.listRPCs.Load())
	assert.NotErrorIs(t, res.lastErr, common.ErrCommitmentPurchaseNotSupported)
	assert.True(t, IsPermissionError(res.lastErr))
}

func TestGetRecommendations_ExplicitCloudStorageIsNotSupported(t *testing.T) {
	t.Parallel()
	adapter, calls := deniedSDKAdapter(t)

	recs, err := adapter.GetRecommendationsForService(context.Background(), common.ServiceStorage)

	require.Error(t, err)
	assert.Nil(t, recs)
	assert.ErrorIs(t, err, common.ErrCommitmentPurchaseNotSupported)
	assert.NotContains(t, err.Error(), "GCP recommendation service calls failed")
	assert.Zero(t, calls.httpRequests.Load())
	assert.Zero(t, calls.grpcDials.Load())
	assert.Zero(t, calls.listRPCs.Load())
}

func TestGetRecommendations_ExplicitCloudStoragePreCanceled(t *testing.T) {
	t.Parallel()
	adapter, calls := deniedSDKAdapter(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	recs, err := adapter.GetRecommendationsForService(ctx, common.ServiceStorage)

	assert.Nil(t, recs)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, calls.httpRequests.Load())
	assert.Zero(t, calls.grpcDials.Load())
	assert.Zero(t, calls.listRPCs.Load())
}

func TestGetRecommendations_NilParamsBeforeCancellation(t *testing.T) {
	t.Parallel()
	adapter, calls := deniedSDKAdapter(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	recs, err := adapter.GetRecommendations(ctx, nil)

	assert.Nil(t, recs)
	require.EqualError(t, err, "params cannot be nil")
	assert.Zero(t, calls.httpRequests.Load())
	assert.Zero(t, calls.grpcDials.Load())
	assert.Zero(t, calls.listRPCs.Load())
}

func TestGetRecommendations_ExplicitCloudStorageIgnoresOccupiedSemaphore(t *testing.T) {
	t.Parallel()
	adapter, calls := deniedSDKAdapter(t)
	sem := semaphore.NewWeighted(1)
	require.NoError(t, sem.Acquire(context.Background(), 1))
	defer sem.Release(1)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	ctx = concurrency.WithSharedSemaphore(ctx, sem)

	recs, err := adapter.GetRecommendationsForService(ctx, common.ServiceStorage)

	assert.Nil(t, recs)
	assert.ErrorIs(t, err, common.ErrCommitmentPurchaseNotSupported)
	assert.Zero(t, calls.httpRequests.Load())
	assert.Zero(t, calls.grpcDials.Load())
	assert.Zero(t, calls.listRPCs.Load())
}

func TestGetRecommendations_RegionLookupErrorClassification(t *testing.T) {
	t.Parallel()
	g403 := func(reason string) error {
		return &googleapi.Error{Code: 403, Errors: []googleapi.ErrorItem{{Reason: reason}}}
	}
	tests := []struct {
		name     string
		err      error
		wantPerm bool
	}{
		{"403 forbidden is a permission error", g403("forbidden"), true},
		{"403 insufficientPermissions is a permission error", g403("insufficientPermissions"), true},
		{"grpc PermissionDenied is a permission error", status.Error(codes.PermissionDenied, "denied"), true},
		{"403 rateLimitExceeded is an ordinary error", g403("rateLimitExceeded"), false},
		{"403 quotaExceeded is an ordinary error", g403("quotaExceeded"), false},
		{"403 accessNotConfigured is an ordinary error", g403("accessNotConfigured"), false},
		{"untyped 403 permission string is an ordinary error", errors.New("403 permission denied"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			adapter := &RecommendationsClientAdapter{
				projectID: "p",
				backoff:   &retry.Config{MaxAttempts: 2, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond},
				regionsFn: func(context.Context) ([]string, error) { return nil, tt.err },
			}
			recs, err := adapter.GetAllRecommendations(context.Background())
			require.Error(t, err)
			assert.Nil(t, recs)
			assert.ErrorContains(t, err, "failed to get regions")
			var pde *PermissionDeniedError
			assert.Equal(t, tt.wantPerm, errors.As(err, &pde))
			assert.Equal(t, tt.wantPerm, IsPermissionError(err))
		})
	}
}

func TestWithSkips(t *testing.T) {
	t.Parallel()
	recs := []common.Recommendation{{Region: "us-central1"}}
	newLog := func(reasons ...string) *recskip.Log {
		ctx, l := recskip.WithLog(context.Background())
		for _, r := range reasons {
			recskip.Record(ctx, "computeengine us-central1", errors.New(r))
		}
		return l
	}
	t.Run("no skips returns a nil error", func(t *testing.T) {
		t.Parallel()
		got, err := withSkips(recs, nil, newLog())
		require.NoError(t, err)
		assert.Equal(t, recs, got)
	})
	t.Run("skips return the recs with a partial error listing every reason", func(t *testing.T) {
		t.Parallel()
		got, err := withSkips(recs, nil, newLog("non-USD amount", "malformed amount"))
		assert.Equal(t, recs, got)
		var p interface{ Partial() bool }
		require.ErrorAs(t, err, &p)
		assert.True(t, p.Partial())
		assert.Contains(t, err.Error(), "2 recommendation(s) skipped")
		assert.Contains(t, err.Error(), "non-USD amount")
		assert.Contains(t, err.Error(), "malformed amount")
	})
	t.Run("reasons are sorted regardless of recording order", func(t *testing.T) {
		t.Parallel()
		_, err := withSkips(recs, nil, newLog("zzz reason", "aaa reason"))
		var pe *recskip.PartialResultError
		require.ErrorAs(t, err, &pe)
		require.Len(t, pe.Skipped, 2)
		assert.Contains(t, pe.Skipped[0], "aaa reason")
		assert.Contains(t, pe.Skipped[1], "zzz reason")
	})
	t.Run("a hard error wins over skips", func(t *testing.T) {
		t.Parallel()
		hard := errors.New("quota exceeded")
		got, err := withSkips(recs, hard, newLog("non-USD amount"))
		assert.Nil(t, got)
		require.ErrorIs(t, err, hard)
		var p interface{ Partial() bool }
		assert.False(t, errors.As(err, &p))
	})
}

// Drives the provider end to end over the SDK harness: the EUR recommendation
// is dropped, the USD one is returned, and the skip surfaces as a partial error.
func TestGetRecommendations_ReportsSkippedRecommendationAsPartial(t *testing.T) {
	t.Parallel()
	regions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"items":[{"name":"us-central1","status":"UP"}]}`)
	}))
	t.Cleanup(regions.Close)
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	recommenderpb.RegisterRecommenderServer(server, &recommendationSDKServer{
		list: func(context.Context, *recommenderpb.ListRecommendationsRequest) (*recommenderpb.ListRecommendationsResponse, error) {
			good := sdkCostRecommendation(10, recommenderpb.RecommendationStateInfo_ACTIVE)
			good.Name = "good-rec"
			good.Content = sdkResourceAmounts([]string{"VCPU", "MEMORY"}, false, "us-central1")
			eur := sdkCostRecommendation(20, recommenderpb.RecommendationStateInfo_ACTIVE)
			eur.Name = "eur-rec"
			eur.Content = sdkResourceAmounts([]string{"VCPU", "MEMORY"}, false, "us-central1")
			eur.PrimaryImpact.GetCostProjection().Cost.CurrencyCode = "EUR"
			return &recommenderpb.ListRecommendationsResponse{Recommendations: []*recommenderpb.Recommendation{good, eur}}, nil
		},
	})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	adapter, err := NewProviderWithProject(context.Background(), "recommendation-project",
		option.WithoutAuthentication(),
		option.WithEndpoint(regions.URL),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
		option.WithGRPCDialOption(grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		})),
	).GetRecommendationsClient(context.Background())
	require.NoError(t, err)

	recs, err := adapter.GetRecommendations(context.Background(), &common.RecommendationParams{Service: common.ServiceCompute})

	require.Len(t, recs, 1)
	var p interface{ Partial() bool }
	require.ErrorAs(t, err, &p)
	assert.True(t, p.Partial())
	assert.Contains(t, err.Error(), "1 recommendation(s) skipped")
	assert.Contains(t, err.Error(), "EUR")
	assert.Contains(t, err.Error(), "eur-rec")

	var typed interface {
		Partial() bool
		SkippedCount() int
		SkipReasons() []string
	}
	require.ErrorAs(t, err, &typed)
	reasons := typed.SkipReasons()
	assert.Equal(t, 1, typed.SkippedCount())
	assert.Len(t, reasons, typed.SkippedCount())
	assert.Contains(t, reasons[0], "eur-rec")
	reasons[0] = "mutated"
	assert.Contains(t, typed.SkipReasons()[0], "eur-rec", "SkipReasons must return a copy")
}
