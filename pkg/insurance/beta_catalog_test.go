package insurance

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func boolPtr(b bool) *bool { return &b }

func TestClient_BetaCatalog_PathHeadersNoRedirectAndErrors(t *testing.T) {
	t.Parallel()
	var redirectHit atomic.Bool
	redirTarget := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirectHit.Store(true)
	}))
	t.Cleanup(redirTarget.Close)

	cRedirect := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, testKey, r.Header.Get("x-api-key"))
		assert.Empty(t, r.Header.Get("Authorization"))
		http.Redirect(w, r, redirTarget.URL, http.StatusFound)
	}))
	_, err := cRedirect.CatalogSKUs(context.Background(), CatalogSKUFilter{})
	var he *HTTPError
	require.ErrorAs(t, err, &he)
	assert.Equal(t, http.StatusFound, he.StatusCode)
	assert.False(t, redirectHit.Load(), "redirects must never be followed")

	cErr := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "999999")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"raw_secret":"must-never-echo","message":"rate limit hit with ` + testKey + ` ` + strings.Repeat("x", 300) + `"}`))
	}))
	_, err = cErr.CatalogSKUs(context.Background(), CatalogSKUFilter{})
	require.ErrorAs(t, err, &he)
	assert.Equal(t, http.StatusTooManyRequests, he.StatusCode)
	assert.Equal(t, 24*time.Hour, he.RetryAfter)
	assert.NotContains(t, he.Error(), testKey)
	assert.NotContains(t, he.Error(), "must-never-echo")
	assert.LessOrEqual(t, len(he.Message), maxErrorMessageLen+3)
}

func TestClient_CatalogSKUs_ExactQueryKeysAndDecode(t *testing.T) {
	t.Parallel()
	var gotPath string
	var gotKeys []string
	var gotFilter string
	var gotAuthHeaders []string
	var gotBodyLen int64
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBodyLen = r.ContentLength
		for k := range r.URL.Query() {
			gotKeys = append(gotKeys, k)
		}
		slices.Sort(gotKeys)
		gotFilter = r.URL.Query().Get("filter")
		for k := range r.Header {
			if strings.Contains(strings.ToLower(k), "auth") || strings.Contains(strings.ToLower(k), "key") {
				gotAuthHeaders = append(gotAuthHeaders, strings.ToLower(k))
			}
		}
		w.Header().Set("X-Pagination", `{"total":1,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
		_, _ = w.Write([]byte(readBetaFixture(t, "catalog_skus_ec2.json")))
	}))

	skus, err := c.CatalogSKUs(context.Background(), CatalogSKUFilter{
		Provider:        common.ProviderAWS,
		InstanceType:    "m5.large",
		RegionCode:      "us-east-1",
		OperatingSystem: "Linux/UNIX",
		Tenancy:         "default",
		ReservableOnly:  boolPtr(true),
		PageSize:        50,
	})
	require.NoError(t, err)
	assert.Equal(t, "/beta/v1/org/"+testOrg+"/catalog/skus", gotPath)
	assert.Equal(t, []string{"filter", "order_by", "page", "page_size", "provider"}, gotKeys)
	assert.Equal(t, []string{"x-api-key"}, gotAuthHeaders)
	assert.LessOrEqual(t, gotBodyLen, int64(0))
	var parsedFilter map[string]any
	require.NoError(t, json.Unmarshal([]byte(gotFilter), &parsedFilter))
	for _, forbidden := range []string{"account", "platform", "user", "recommendation"} {
		assert.NotContains(t, strings.ToLower(gotFilter), forbidden)
	}

	require.Len(t, skus, 1)
	assert.Equal(t, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", skus[0].ID)
	assert.Equal(t, common.ProviderAWS, skus[0].Provider)
	assert.Equal(t, "m5.large", skus[0].InstanceType)
	assert.Equal(t, "us-east-1", skus[0].RegionCode)
	assert.Equal(t, "Linux/UNIX", skus[0].OperatingSystem)
	assert.Equal(t, "default", skus[0].Tenancy)
	require.NotNil(t, skus[0].IsReservable)
	assert.True(t, *skus[0].IsReservable)
	assert.Equal(t, big.NewRat(96, 1000), skus[0].OnDemandUsagePrice)
}

func TestClient_CatalogSKUs_PaginationAndBounds(t *testing.T) {
	t.Parallel()
	const sku1 = `{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"aws","instance_type":"m5.large","region_code":"us-east-1"}`
	const sku2 = `{"id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","provider":"aws","instance_type":"m5.xlarge","region_code":"us-east-1"}`

	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("X-Pagination", `{"total":2,"total_pages":2,"page":1,"first_page":1,"last_page":2,"next_page":2}`)
			_, _ = w.Write([]byte("[" + sku1 + "]"))
		case "2":
			w.Header().Set("X-Pagination", `{"total":2,"total_pages":2,"page":2,"first_page":1,"last_page":2,"previous_page":1}`)
			_, _ = w.Write([]byte("[" + sku2 + "]"))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	skus, err := c.CatalogSKUs(context.Background(), CatalogSKUFilter{PageSize: 1})
	require.NoError(t, err)
	require.Len(t, skus, 2)
	assert.Equal(t, "m5.xlarge", skus[1].InstanceType)

	// Duplicate across pages, maxPages bound, and cross-page >8 MiB body must fail loud.
	cDup := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("X-Pagination", `{"total":2,"total_pages":2,"page":1,"first_page":1,"last_page":2}`)
		case "2":
			w.Header().Set("X-Pagination", `{"total":2,"total_pages":2,"page":2,"first_page":1,"last_page":2}`)
		}
		_, _ = w.Write([]byte("[" + sku1 + "]"))
	}))
	_, err = cDup.CatalogSKUs(context.Background(), CatalogSKUFilter{PageSize: 1})
	require.ErrorContains(t, err, "duplicate catalog SKU id across pages")

	cMaxPages := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Pagination", `{"total":3,"total_pages":3,"page":1,"first_page":1,"last_page":3}`)
		_, _ = w.Write([]byte("[" + sku1 + "]"))
	}))
	_, err = cMaxPages.CatalogSKUs(context.Background(), CatalogSKUFilter{PageSize: 1, MaxPages: 2})
	require.ErrorContains(t, err, "page bound")

	halfPlus := strings.Repeat("a", maxResponseBytes/2+1024)
	cCrossPage := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("page")
		id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		if p == "2" {
			id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		}
		w.Header().Set("X-Pagination", `{"total":2,"total_pages":2,"page":`+p+`,"first_page":1,"last_page":2}`)
		_, _ = w.Write([]byte(`[{"id":"` + id + `","provider":"aws","provider_sku_id":"` + halfPlus + `"}]`))
	}))
	_, err = cCrossPage.CatalogSKUs(context.Background(), CatalogSKUFilter{PageSize: 1})
	require.ErrorIs(t, err, errResponseTooLarge)

	cLarge := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Pagination", `{"total":1,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
		_, _ = w.Write([]byte(`[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"` + strings.Repeat("a", maxResponseBytes+1) + `"}]`))
	}))
	_, err = cLarge.CatalogSKUs(context.Background(), CatalogSKUFilter{})
	require.Error(t, err)
}

func TestClient_CatalogSKUs_RejectsBadInputsWithoutSending(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c := testClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	for _, f := range []CatalogSKUFilter{
		{Provider: "bad"},
		{PageSize: 101},
		{PageSize: -1},
		{MaxPages: -1},
		{OrderBy: "id;drop"},
		{Search: "bad\nline"},
		{InstanceType: "m5\x00large"},
	} {
		_, err := c.CatalogSKUs(context.Background(), f)
		require.Error(t, err)
	}
	assert.Zero(t, calls.Load())
}
