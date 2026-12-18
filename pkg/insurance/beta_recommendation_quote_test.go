package insurance

import (
	"context"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

type recordedBetaReq struct {
	method string
	path   string
	query  string
	body   string
}

type betaQuoteServer struct {
	mu       sync.Mutex
	reqs     []recordedBetaReq
	skusBody string
	cmpBody  string
	failOn   string
	status   int
	hang     bool
}

func (s *betaQuoteServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.reqs = append(s.reqs, recordedBetaReq{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: string(b)})
	s.mu.Unlock()
	if s.hang {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		return
	}
	if s.failOn != "" && strings.HasSuffix(r.URL.Path, s.failOn) {
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(`{"message":"VENDOR-SECRET ` + testKey + `"}`))
		return
	}
	if strings.HasSuffix(r.URL.Path, "/catalog/skus") {
		w.Header().Set("X-Pagination", `{"total":1,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
		_, _ = w.Write([]byte(s.skusBody))
		return
	}
	_, _ = w.Write([]byte(s.cmpBody))
}

func newBetaQuoteServer(t *testing.T, skusBody, cmpBody string) (*betaQuoteServer, *Client) {
	t.Helper()
	s := &betaQuoteServer{skusBody: skusBody, cmpBody: cmpBody}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c, err := newClient(srv.URL, Config{APIKey: NewSecret(testKey), OrgID: testOrg}, srv.Client())
	require.NoError(t, err)
	return s, c
}

func testEC2RIRecommendation() *common.Recommendation {
	return &common.Recommendation{
		Provider:             common.ProviderAWS,
		Account:              "opaque-cloud-account",
		AccountName:          "prod-account-secret",
		SourceRecommendation: "plat-rec-uuid-secret",
		Service:              common.ServiceEC2,
		Region:               "us-east-1",
		ResourceType:         "m5.large",
		CommitmentType:       common.CommitmentReservedInstance,
		Term:                 common.Term1Year,
		PaymentOption:        common.PaymentNoUpfront,
		Count:                2,
		Details:              &common.ComputeDetails{InstanceType: "m5.large", Platform: "Linux/UNIX", Tenancy: "default", Scope: "Region"},
	}
}

func TestQuoteCatalogRecommendation_SuccessAndZeroIDsLeaked(t *testing.T) {
	t.Parallel()
	s, c := newBetaQuoteServer(t, readBetaFixture(t, "catalog_skus_ec2.json"), readBetaFixture(t, "catalog_offer_comparison_ec2.json"))
	rec := testEC2RIRecommendation()

	got, err := QuoteCatalogRecommendation(context.Background(), c, rec)
	require.NoError(t, err)
	require.Equal(t, QuoteStatusQuote, got.Status)
	require.NotNil(t, got.Quote)
	assert.True(t, got.Quote.HasGuaranteed)
	assert.Equal(t, int64(2), got.Quote.Quantity)
	require.Len(t, got.Quote.Guaranteed, 1)
	require.Len(t, got.Quote.Native, 1)

	require.Len(t, s.reqs, 2)
	for _, r := range s.reqs {
		assert.Equal(t, http.MethodGet, r.method)
		assert.Empty(t, r.body)
		for _, secret := range []string{rec.Account, rec.AccountName, rec.SourceRecommendation, "account_id", "platform_id", "user_id"} {
			assert.NotContains(t, r.path+"?"+r.query, secret)
		}
	}
	assert.Contains(t, s.reqs[1].query, "quantity=2")
	assert.Contains(t, s.reqs[1].query, "only_most_flexible_commitment_type=false")
}

func TestQuoteCatalogRecommendation_Scenarios(t *testing.T) {
	t.Parallel()
	skuJSON := readBetaFixture(t, "catalog_skus_ec2.json")

	t.Run("0 SKUs -> unavailable with no comparison call", func(t *testing.T) {
		t.Parallel()
		s, c := newBetaQuoteServer(t, `[]`, "")
		// Server helper sets total:1; override via custom handler for 0 total.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			s.reqs = append(s.reqs, recordedBetaReq{path: r.URL.Path})
			s.mu.Unlock()
			w.Header().Set("X-Pagination", `{"total":0,"total_pages":0,"page":1,"first_page":1,"last_page":0}`)
			_, _ = w.Write([]byte(`[]`))
		}))
		t.Cleanup(srv.Close)
		c0, err := newClient(srv.URL, Config{APIKey: NewSecret(testKey), OrgID: testOrg}, srv.Client())
		require.NoError(t, err)
		got, err := QuoteCatalogRecommendation(context.Background(), c0, testEC2RIRecommendation())
		require.NoError(t, err)
		assert.Equal(t, QuoteStatusUnavailable, got.Status)
		assert.Nil(t, got.Quote)
		assert.Len(t, s.reqs, 1)
		_ = c
	})

	t.Run(">1 SKUs -> ambiguous with no comparison call", func(t *testing.T) {
		t.Parallel()
		two := strings.TrimSuffix(skuJSON, "]\n") + `,{"id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","provider":"aws","instance_type":"m5.large","region_code":"us-east-1","operating_system":"Linux/UNIX","tenancy":"default","is_reservable":true}]`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/catalog/skus") {
				w.Header().Set("X-Pagination", `{"total":2,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
				_, _ = w.Write([]byte(two))
				return
			}
			t.Fatal("offer-comparison must not be called on ambiguous SKUs")
		}))
		t.Cleanup(srv.Close)
		c, err := newClient(srv.URL, Config{APIKey: NewSecret(testKey), OrgID: testOrg}, srv.Client())
		require.NoError(t, err)
		got, err := QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
		require.NoError(t, err)
		assert.Equal(t, QuoteStatusAmbiguous, got.Status)
		assert.Equal(t, ReasonAmbiguousCatalogSKUs, got.Reason)
	})

	for name, skuOverride := range map[string]string{
		"mismatched provider":   `[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"azure","instance_type":"m5.large","region_code":"us-east-1","operating_system":"Linux/UNIX","tenancy":"default","is_reservable":true}]`,
		"mismatched os":         `[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"aws","instance_type":"m5.large","region_code":"us-east-1","operating_system":"Windows","tenancy":"default","is_reservable":true}]`,
		"mismatched tenancy":    `[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"aws","instance_type":"m5.large","region_code":"us-east-1","operating_system":"Linux/UNIX","tenancy":"dedicated","is_reservable":true}]`,
		"is_reservable false":   `[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"aws","instance_type":"m5.large","region_code":"us-east-1","operating_system":"Linux/UNIX","tenancy":"default","is_reservable":false}]`,
		"is_reservable missing": `[{"id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","provider":"aws","instance_type":"m5.large","region_code":"us-east-1","operating_system":"Linux/UNIX","tenancy":"default"}]`,
	} {
		t.Run("SKU attribute mismatch "+name+" -> unavailable", func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/catalog/skus") {
					w.Header().Set("X-Pagination", `{"total":1,"total_pages":1,"page":1,"first_page":1,"last_page":1}`)
					_, _ = w.Write([]byte(skuOverride))
					return
				}
				t.Fatal("offer-comparison must not be called when SKU attributes fail verification")
			}))
			t.Cleanup(srv.Close)
			c, err := newClient(srv.URL, Config{APIKey: NewSecret(testKey), OrgID: testOrg}, srv.Client())
			require.NoError(t, err)
			got, err := QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
			require.NoError(t, err)
			assert.Equal(t, QuoteStatusUnavailable, got.Status)
			assert.Nil(t, got.Quote)
		})
	}

	t.Run("no guaranteed candidate classifies native only", func(t *testing.T) {
		t.Parallel()
		cmp := `{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":2,"candidates":[{"offer_id":"dddddddd-dddd-4ddd-8ddd-dddddddddddd","lease_menu_item_id":null,"commitment_type":"aws/AmazonEC2","contract_term":"one_year","payment_option":"no_upfront","commitment_financials_monthly_rate":{"commitment_cost":{"total":85.5}}}]}]}`
		_, c := newBetaQuoteServer(t, skuJSON, cmp)
		got, err := QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
		require.NoError(t, err)
		assert.Equal(t, QuoteStatusQuote, got.Status)
		assert.False(t, got.Quote.HasGuaranteed)
		assert.Empty(t, got.Quote.Guaranteed)
		assert.Len(t, got.Quote.Native, 1)
	})

	t.Run("fallback shorter term preserved", func(t *testing.T) {
		t.Parallel()
		_, c := newBetaQuoteServer(t, skuJSON, readBetaFixture(t, "catalog_offer_comparison_fallback.json"))
		rec := testEC2RIRecommendation()
		rec.Term = common.Term3Year
		rec.Count = 1
		got, err := QuoteCatalogRecommendation(context.Background(), c, rec)
		require.NoError(t, err)
		require.Equal(t, QuoteStatusQuote, got.Status)
		require.Len(t, got.Quote.Targets, 1)
		assert.Equal(t, TermReasonFallbackShorter, got.Quote.Targets[0].ActualTermReason)
		assert.Equal(t, "three_year", *got.Quote.Targets[0].RequestedTerm)
		assert.Equal(t, "thirty_day_gris", *got.Quote.Targets[0].ActualTerm)
	})

	for _, status := range []CatalogPricingStatus{
		CatalogPricingNotPriceable,
		CatalogPricingError,
		CatalogPricingSelectedOptionUnavailable,
	} {
		t.Run("pricing status "+string(status)+" maps to unavailable without $0", func(t *testing.T) {
			t.Parallel()
			cmp := `{"data":[{"sku_id":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","quantity":2,"pricing_status":"` + string(status) + `","candidates":[]}]}`
			_, c := newBetaQuoteServer(t, skuJSON, cmp)
			got, err := QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
			require.NoError(t, err)
			assert.Equal(t, QuoteStatusUnavailable, got.Status)
			assert.Equal(t, status, got.PricingStatus)
			assert.Nil(t, got.Quote)
		})
	}
	t.Run("skipped_skus -> unavailable", func(t *testing.T) {
		t.Parallel()
		cmp := `{"data":[],"skipped_skus":["aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"]}`
		_, c := newBetaQuoteServer(t, skuJSON, cmp)
		got, err := QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
		require.NoError(t, err)
		assert.Equal(t, QuoteStatusUnavailable, got.Status)
		assert.Nil(t, got.Quote)
	})

	t.Run("mismatched row quantity -> QuoteErrInvalidResponse", func(t *testing.T) {
		t.Parallel()
		cmp := strings.Replace(readBetaFixture(t, "catalog_offer_comparison_ec2.json"), `"quantity": 2`, `"quantity": 1`, 1)
		_, c := newBetaQuoteServer(t, skuJSON, cmp)
		_, err := QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
		requireQuoteError(t, err, QuoteErrInvalidResponse, stageOfferComparison)
	})

	t.Run("unrepresentable decimal -> QuoteErrUnrepresentable", func(t *testing.T) {
		t.Parallel()
		res := true
		stub := &stubBetaClient{
			skus: []CatalogSKU{{
				ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Provider: common.ProviderAWS,
				InstanceType: "m5.large", RegionCode: "us-east-1", OperatingSystem: "Linux/UNIX",
				Tenancy: "default", IsReservable: &res,
			}},
			cmp: &CatalogOfferComparisonResponse{
				FetchedAt: time.Now().UTC(),
				Data: []CatalogOfferComparisonSKU{{
					SKUID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Quantity: 2,
					Candidates: []OfferCandidate{{
						OfferID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", CommitmentType: "aws/AmazonEC2",
						DiscountRate: big.NewRat(1, 3),
					}},
				}},
			},
		}
		_, err := QuoteCatalogRecommendation(context.Background(), stub, testEC2RIRecommendation())
		requireQuoteError(t, err, QuoteErrUnrepresentable, stageBuild)
	})
}

type stubBetaClient struct {
	skus []CatalogSKU
	cmp  *CatalogOfferComparisonResponse
}

func (s *stubBetaClient) CatalogSKUs(context.Context, CatalogSKUFilter) ([]CatalogSKU, error) {
	return s.skus, nil
}

func (s *stubBetaClient) OfferComparison(context.Context, CatalogOfferComparisonRequest) (*CatalogOfferComparisonResponse, error) {
	return s.cmp, nil
}

func TestQuoteCatalogRecommendation_IneligibleErrorsAndCancellation(t *testing.T) {
	t.Parallel()
	s, c := newBetaQuoteServer(t, readBetaFixture(t, "catalog_skus_ec2.json"), readBetaFixture(t, "catalog_offer_comparison_ec2.json"))

	var typedNil *Client
	_, err := QuoteCatalogRecommendation(context.Background(), typedNil, testEC2RIRecommendation())
	requireQuoteError(t, err, QuoteErrInvalidRequest, stageRequest)
	_, err = QuoteCatalogRecommendation(context.Background(), c, nil)
	requireQuoteError(t, err, QuoteErrInvalidRequest, stageRequest)

	for name, mut := range map[string]func(*common.Recommendation){
		"wrong provider":   func(r *common.Recommendation) { r.Provider = common.ProviderGCP },
		"nil details":      func(r *common.Recommendation) { r.Details = nil },
		"empty platform":   func(r *common.Recommendation) { r.Details.(*common.ComputeDetails).Platform = "" },
		"control platform": func(r *common.Recommendation) { r.Details.(*common.ComputeDetails).Platform = "Linux\n" },
	} {
		inelig := testEC2RIRecommendation()
		mut(inelig)
		got, inErr := QuoteCatalogRecommendation(context.Background(), c, inelig)
		require.NoError(t, inErr, name)
		assert.Equal(t, QuoteStatusIneligible, got.Status, name)
	}
	assert.Empty(t, s.reqs)

	s.failOn, s.status = "/offer-comparison", http.StatusBadRequest
	_, err = QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
	qe := requireQuoteError(t, err, QuoteErrRejected, stageOfferComparison)
	assert.Equal(t, http.StatusBadRequest, qe.Status)
	assert.NotContains(t, qe.Error(), "VENDOR-SECRET")
	assert.NotContains(t, qe.Error(), testKey)

	s.failOn, s.status = "/offer-comparison", http.StatusBadGateway
	_, err = QuoteCatalogRecommendation(context.Background(), c, testEC2RIRecommendation())
	requireQuoteError(t, err, QuoteErrVendorUnavailable, stageOfferComparison)

	s.failOn, s.hang = "", true
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = QuoteCatalogRecommendation(ctxCancel, c, testEC2RIRecommendation())
	requireQuoteError(t, err, QuoteErrCanceled, stageCatalogSKUs)
	assert.ErrorIs(t, err, context.Canceled)

	ctxTimeout, cancelTimeout := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelTimeout()
	_, err = QuoteCatalogRecommendation(ctxTimeout, c, testEC2RIRecommendation())
	requireQuoteError(t, err, QuoteErrTimeout, stageCatalogSKUs)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}
