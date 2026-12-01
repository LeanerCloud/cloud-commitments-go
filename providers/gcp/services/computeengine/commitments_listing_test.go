package computeengine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	compute "cloud.google.com/go/compute/apiv1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/option"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

type fakeCommitment struct {
	Name           string         `json:"name"`
	Type           string         `json:"type"`
	Category       string         `json:"category,omitempty"`
	Status         string         `json:"status"`
	StartTimestamp string         `json:"startTimestamp"`
	Resources      []fakeResource `json:"resources,omitempty"`
}

type fakeResource struct {
	Type   string `json:"type"`
	Amount string `json:"amount"`
}

func fakeCUD(name, kind string, resources ...fakeResource) fakeCommitment {
	return fakeCommitment{
		Name: name, Type: kind, Status: "ACTIVE", Resources: resources,
		StartTimestamp: time.Now().Add(-time.Hour).Format(time.RFC3339),
	}
}

// commitmentsServer serves items in pages of pageSize, like the regional
// commitments list endpoint; with endless set it never stops paging.
func commitmentsServer(t *testing.T, items []fakeCommitment, pageSize int, endless bool, requests *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > maxCommitmentsPages+1 {
			t.Errorf("served more than %d pages: the page cap is missing", maxCommitmentsPages)
			http.Error(w, "page cap missing", http.StatusInternalServerError)
			return
		}
		start := 0
		if token := r.URL.Query().Get("pageToken"); token != "" {
			start, _ = strconv.Atoi(token)
		}
		start = min(start, len(items))
		end := min(start+pageSize, len(items))
		body := map[string]any{"items": items[start:end]}
		if endless {
			body["nextPageToken"] = strconv.Itoa(end + 1)
		} else if end < len(items) {
			body["nextPageToken"] = strconv.Itoa(end)
		}
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(body))
	}))
}

func listAgainst(t *testing.T, srv *httptest.Server) ([]common.Commitment, error) {
	t.Helper()
	rc, err := compute.NewRegionCommitmentsRESTClient(context.Background(), option.WithEndpoint(srv.URL), option.WithoutAuthentication())
	require.NoError(t, err)
	t.Cleanup(func() { _ = rc.Close() })
	client, err := NewClient("test-project", "us-central1")
	require.NoError(t, err)
	client.SetCommitmentsService(&realCommitmentsService{client: rc})
	return client.GetExistingCommitments(context.Background())
}

var (
	vcpu16 = fakeResource{"VCPU", "16"}
	mem64  = fakeResource{"MEMORY", "65536"}
)

func TestGetExistingCommitments_MemoryOnlyAndGPUCommitmentsAreListed(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	srv := commitmentsServer(t, []fakeCommitment{
		fakeCUD("mem-only", "GENERAL_PURPOSE_N2", mem64),
		fakeCUD("gpu", "ACCELERATOR_OPTIMIZED", fakeResource{"ACCELERATOR", "4"}),
		fakeCUD("ssd", "GENERAL_PURPOSE_N2", fakeResource{"LOCAL_SSD", "375"}),
		fakeCUD("full", "GENERAL_PURPOSE_N2", vcpu16, mem64),
	}, 500, false, &requests)
	defer srv.Close()

	got, err := listAgainst(t, srv)
	require.NoError(t, err)
	require.Len(t, got, 4)
	counts := map[string]int{}
	for _, c := range got {
		counts[c.CommitmentID] = c.Count
	}
	assert.Equal(t, map[string]int{"mem-only": 0, "gpu": 0, "ssd": 0, "full": 16}, counts)
	assert.Equal(t, "GENERAL_PURPOSE_N2", got[0].ResourceType)
}

func TestGetExistingCommitments_SkipsLicenseAndKeepsUnknownType(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	license := fakeCUD("license", "GENERAL_PURPOSE")
	license.Category = "LICENSE"
	srv := commitmentsServer(t, []fakeCommitment{
		license,
		fakeCUD("future", "NEW_FAMILY_X1", vcpu16, mem64),
	}, 500, false, &requests)
	defer srv.Close()

	got, err := listAgainst(t, srv)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "future", got[0].CommitmentID)
	assert.Equal(t, "NEW_FAMILY_X1", got[0].ResourceType)
}

// 120 live commitments in one region is more than the old 50-item cap and spans
// several server pages; none may be dropped.
func TestGetExistingCommitments_FollowsEveryPage(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	items := make([]fakeCommitment, 120)
	for i := range items {
		items[i] = fakeCUD(fmt.Sprintf("cud-%03d", i), "GENERAL_PURPOSE_N2", vcpu16, mem64)
	}
	srv := commitmentsServer(t, items, 25, false, &requests)
	defer srv.Close()

	got, err := listAgainst(t, srv)
	require.NoError(t, err)
	require.Len(t, got, 120)
	assert.Equal(t, "cud-000", got[0].CommitmentID)
	assert.Equal(t, "cud-119", got[119].CommitmentID)
	assert.EqualValues(t, 5, requests.Load())
}

// Past the page cap the listing must fail loudly: a truncated list would hide a
// held commitment from the duplicate check.
func TestGetExistingCommitments_PageCapErrorsWithoutPartialResult(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	srv := commitmentsServer(t, []fakeCommitment{fakeCUD("a", "GENERAL_PURPOSE_N2", vcpu16)}, 1, true, &requests)
	defer srv.Close()

	got, err := listAgainst(t, srv)
	require.Error(t, err)
	assert.Nil(t, got)
	assert.Contains(t, err.Error(), "page cap")
	assert.EqualValues(t, maxCommitmentsPages, requests.Load())
}

// Exactly maxCommitmentsPages pages is a complete listing, not a cap hit.
func TestGetExistingCommitments_ExactlyCapPagesSucceeds(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	items := make([]fakeCommitment, maxCommitmentsPages)
	for i := range items {
		items[i] = fakeCUD(fmt.Sprintf("cud-%03d", i), "GENERAL_PURPOSE_N2", vcpu16)
	}
	srv := commitmentsServer(t, items, 1, false, &requests)
	defer srv.Close()

	got, err := listAgainst(t, srv)
	require.NoError(t, err)
	assert.Len(t, got, maxCommitmentsPages)
}
