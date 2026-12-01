package gcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/recommender/apiv1/recommenderpb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/retry"
	"github.com/LeanerCloud/cloud-commitments-go/providers/gcp/internal/recskip"
)

var fastBackoff = retry.Config{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond}

func gerr(code int, reason string) error {
	return &googleapi.Error{Code: code, Errors: []googleapi.ErrorItem{{Reason: reason}}}
}

func TestRegionLookupRetriesOnlyRateLimits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		first     error
		wantCalls int32
		wantOK    bool
		wantPerm  bool
	}{
		{"403 rateLimitExceeded then success", gerr(403, "rateLimitExceeded"), 2, true, false},
		{"403 userRateLimitExceeded then success", gerr(403, "userRateLimitExceeded"), 2, true, false},
		{"429 then success", gerr(429, ""), 2, true, false},
		{"403 forbidden is not retried", gerr(403, "forbidden"), 1, false, true},
		{"403 quotaExceeded is not retried", gerr(403, "quotaExceeded"), 1, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			a := &RecommendationsClientAdapter{projectID: "p", backoff: &fastBackoff,
				regionsFn: func(context.Context) ([]string, error) {
					if calls.Add(1) == 1 {
						return nil, tt.first
					}
					return []string{"r1"}, nil
				}}
			regions, err := a.getRegions(context.Background())
			assert.Equal(t, tt.wantCalls, calls.Load())
			if tt.wantOK {
				require.NoError(t, err)
				assert.Equal(t, []string{"r1"}, regions)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tt.wantPerm, IsPermissionError(err))
			var ge *googleapi.Error
			assert.ErrorAs(t, err, &ge, "original error must stay unwrappable")
		})
	}
}

func TestRegionLookupRateLimitIsBoundedAndSurfaced(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	a := &RecommendationsClientAdapter{projectID: "p", backoff: &fastBackoff,
		regionsFn: func(context.Context) ([]string, error) {
			calls.Add(1)
			return nil, gerr(403, "rateLimitExceeded")
		}}
	recs, err := a.GetAllRecommendations(context.Background())
	assert.Nil(t, recs)
	require.Error(t, err)
	assert.Equal(t, int32(fastBackoff.MaxAttempts), calls.Load())
	var ge *googleapi.Error
	require.ErrorAs(t, err, &ge)
	assert.Equal(t, 403, ge.Code)
	assert.False(t, IsPermissionError(err), "a throttle must not read as a lost role")
}

func TestRegionLookupBackoffStopsOnContextCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	a := &RecommendationsClientAdapter{projectID: "p",
		backoff: &retry.Config{MaxAttempts: 5, BaseDelay: time.Hour, MaxDelay: time.Hour},
		regionsFn: func(context.Context) ([]string, error) {
			calls.Add(1)
			cancel()
			return nil, gerr(429, "")
		}}
	start := time.Now()
	_, err := a.getRegions(ctx)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), calls.Load())
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestRegionLookupRetriesRealHTTP403(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":403,"message":"Rate Limit Exceeded","errors":[{"reason":"rateLimitExceeded","message":"Rate Limit Exceeded"}]}}`)
			return
		}
		fmt.Fprint(w, `{"items":[{"name":"us-central1","status":"UP"}]}`)
	}))
	defer srv.Close()
	a := &RecommendationsClientAdapter{projectID: "p", backoff: &fastBackoff,
		clientOpts: []option.ClientOption{option.WithoutAuthentication(), option.WithEndpoint(srv.URL)}}
	regions, err := a.getRegions(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"us-central1"}, regions)
	assert.Equal(t, int32(2), calls.Load())
}

func TestRegionRecommendationsRetryResourceExhausted(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	listener := bufconn.Listen(1024 * 1024)
	defer listener.Close()
	server := grpc.NewServer()
	recommenderpb.RegisterRecommenderServer(server, &recommendationSDKServer{
		list: func(context.Context, *recommenderpb.ListRecommendationsRequest) (*recommenderpb.ListRecommendationsResponse, error) {
			if calls.Add(1) == 1 {
				return nil, status.Error(codes.ResourceExhausted, "rate limited")
			}
			return &recommenderpb.ListRecommendationsResponse{}, nil
		},
	})
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	skus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }))
	defer skus.Close()
	a := &RecommendationsClientAdapter{projectID: "p", backoff: &fastBackoff,
		clientOpts: []option.ClientOption{
			option.WithoutAuthentication(),
			option.WithEndpoint(skus.URL),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
			option.WithGRPCDialOption(grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return listener.DialContext(ctx)
			})),
		}}
	recs, err := a.collectComputeRecs(context.Background(), common.RecommendationParams{}, "us-central1")
	require.NoError(t, err)
	assert.Empty(t, recs)
	assert.Equal(t, int32(2), calls.Load())

	_, err = retryRateLimited(context.Background(), fastBackoff, "x", func(context.Context) (int, error) {
		return 0, errors.New("boom")
	})
	assert.EqualError(t, err, "boom", "non-throttle errors pass through unwrapped")
}

func TestProductionRateLimitBackoffBudget(t *testing.T) {
	t.Parallel()
	c := rateLimitBackoff
	assert.Equal(t, 4, c.MaxAttempts)
	assert.Equal(t, time.Second, c.BaseDelay)
	assert.True(t, c.Jitter)
	// Waits double from BaseDelay: 1s, 2s, 4s, each below MaxDelay.
	assert.GreaterOrEqual(t, c.MaxDelay, 4*time.Second)
	assert.LessOrEqual(t, c.MaxDelay, 8*time.Second)
	assert.Equal(t, rateLimitBackoff, (&RecommendationsClientAdapter{}).backoffConfig())
}

func TestRegionRetryDoesNotDuplicateSkips(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	listener := bufconn.Listen(1024 * 1024)
	defer listener.Close()
	server := grpc.NewServer()
	recommenderpb.RegisterRecommenderServer(server, &recommendationSDKServer{
		list: func(_ context.Context, req *recommenderpb.ListRecommendationsRequest) (*recommenderpb.ListRecommendationsResponse, error) {
			if req.GetPageToken() == "" {
				// Page 1 holds a recommendation with an unsupported shape (skipped).
				rec := sdkCostRecommendation(10, recommenderpb.RecommendationStateInfo_ACTIVE)
				rec.Content = sdkResourceAmounts([]string{"ACCELERATOR", "MEMORY"}, false, "us-central1")
				return &recommenderpb.ListRecommendationsResponse{Recommendations: []*recommenderpb.Recommendation{rec}, NextPageToken: "p2"}, nil
			}
			if calls.Add(1) == 1 {
				return nil, status.Error(codes.ResourceExhausted, "rate limited")
			}
			return &recommenderpb.ListRecommendationsResponse{}, nil
		},
	})
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	skus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }))
	defer skus.Close()
	a := &RecommendationsClientAdapter{projectID: "p", backoff: &fastBackoff,
		clientOpts: []option.ClientOption{
			option.WithoutAuthentication(),
			option.WithEndpoint(skus.URL),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
			option.WithGRPCDialOption(grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return listener.DialContext(ctx)
			})),
		}}
	ctx, skips := recskip.WithLog(context.Background())
	_, err := a.collectComputeRecs(ctx, common.RecommendationParams{}, "us-central1")
	require.NoError(t, err)
	assert.Equal(t, int32(2), calls.Load(), "page 2 was throttled once")
	assert.Len(t, skips.Entries(), 1, "the abandoned attempt's skip must not be recorded again")
}
