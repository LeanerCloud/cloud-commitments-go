package reservations

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// purchaseOutcomeClient answers calculatePrice and the order list normally and
// makes the purchase POST return resp or fail with transportErr.
type purchaseOutcomeClient struct {
	status       int
	body         string
	transportErr error
	purchases    int
}

func (c *purchaseOutcomeClient) Do(req *http.Request) (*http.Response, error) {
	switch req.URL.String() {
	case ReservationOrdersListURL():
		return fakeResp(http.StatusOK, emptyOrdersList), nil
	case calcURL:
		return fakeResp(http.StatusOK, `{"properties":{"billingCurrencyTotal":{"currencyCode":"USD"},"reservationOrderId":"order-1"}}`), nil
	}
	c.purchases++
	if c.transportErr != nil {
		return nil, c.transportErr
	}
	return fakeResp(c.status, c.body), nil
}

// TestPurchaseFirstAttempt_OutcomeWithoutToken pins which first-attempt
// failures of the purchase POST may have committed: a transport error (the
// request was sent, the answer is lost) and a 5xx. A 4xx is a definite refusal.
func TestPurchaseFirstAttempt_OutcomeWithoutToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		client  *purchaseOutcomeClient
		unknown bool
	}{
		{"deadline after send", &purchaseOutcomeClient{transportErr: context.DeadlineExceeded}, true},
		{"canceled after send", &purchaseOutcomeClient{transportErr: context.Canceled}, true},
		{"504", &purchaseOutcomeClient{status: http.StatusGatewayTimeout, body: `{"error":"timeout"}`}, true},
		{"500", &purchaseOutcomeClient{status: http.StatusInternalServerError, body: `{"error":"boom"}`}, true},
		{"429", &purchaseOutcomeClient{status: http.StatusTooManyRequests, body: `{"error":"slow down"}`}, false},
		{"403 quota", &purchaseOutcomeClient{status: http.StatusForbidden, body: `{"error":"quota"}`}, false},
		{"409", &purchaseOutcomeClient{status: http.StatusConflict, body: `{"error":"conflict"}`}, false},
		{"400 validation", &purchaseOutcomeClient{status: http.StatusBadRequest, body: `{"error":"bad sku"}`}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := DoIdempotentPurchaseTwoStep(context.Background(), tc.client, calcURL, []byte(testBody), "tok", "", "", nil)
			require.Error(t, err)
			assert.Equal(t, tc.unknown, errorsIsUnknown(err))
			assert.Equal(t, 1, tc.client.purchases)
		})
	}
}

// TestPurchaseFirstAttempt_TokenKeepsDesignedBehaviour: with a token a re-drive
// is protected by the order lookup, so the first attempt's error is unchanged.
func TestPurchaseFirstAttempt_TokenKeepsDesignedBehaviour(t *testing.T) {
	t.Parallel()
	c := &purchaseOutcomeClient{status: http.StatusGatewayTimeout, body: `{"error":"timeout"}`}
	_, _, err := DoIdempotentPurchaseTwoStep(context.Background(), c, calcURL, []byte(testBody), "tok", "tok-ambiguous-first", "", nil)
	require.Error(t, err)
	assert.False(t, errorsIsUnknown(err))
}

func TestPurchaseFirstAttempt_SuccessIsNotUnknown(t *testing.T) {
	t.Parallel()
	c := &purchaseOutcomeClient{status: http.StatusOK, body: `{}`}
	id, _, err := DoIdempotentPurchaseTwoStep(context.Background(), c, calcURL, []byte(testBody), "tok", "", "", nil)
	require.NoError(t, err)
	assert.Equal(t, "order-1", id)
}

func errorsIsUnknown(err error) bool { return errors.Is(err, common.ErrOutcomeUnknown) }
