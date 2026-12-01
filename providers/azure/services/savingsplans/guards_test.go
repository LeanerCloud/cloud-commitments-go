package savingsplans

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func TestPurchaseCommitment_RefusesBeforeAnyAzureCall(t *testing.T) {
	t.Parallel()
	withAmount := func(a float64) func(*common.Recommendation) {
		return func(r *common.Recommendation) { r.Details.(*common.SavingsPlanDetails).HourlyCommitment = a }
	}
	cases := []struct {
		name string
		rec  func(*common.Recommendation)
		opts func(*common.PurchaseOptions)
	}{
		{"no source", nil, func(o *common.PurchaseOptions) { o.Source = "" }},
		{"no token", nil, func(o *common.PurchaseOptions) { o.IdempotencyToken = "" }},
		{"NaN amount", withAmount(math.NaN()), nil},
		{"wrong details", func(r *common.Recommendation) { r.Details = nil }, nil},
		{"Inf amount", withAmount(math.Inf(1)), nil},
		{"zero amount", withAmount(0), nil},
		{"negative amount", withAmount(-1), nil},
		{"below minimum", withAmount(0.0001), nil},
		{"above maximum", withAmount(1000000.5), nil},
		{"empty term", func(r *common.Recommendation) { r.Term = "" }, nil},
		{"5yr term", func(r *common.Recommendation) { r.Term = "5yr" }, nil},
		{"unknown term", func(r *common.Recommendation) { r.Term = "99yr" }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec, opts := makeRec("1yr"), okOpts()
			if tc.rec != nil {
				tc.rec(&rec)
			}
			if tc.opts != nil {
				tc.opts(&opts)
			}
			m := &mockOrderAliasClient{}
			c := NewClient(nil, "sub", "eastus")
			c.SetOrderAliasClient(m)
			_, err := c.PurchaseCommitment(context.Background(), rec, opts)
			require.Error(t, err)
			assert.ErrorIs(t, err, common.ErrRefusedBeforePurchase)
			if tc.name == "NaN amount" {
				assert.Contains(t, err.Error(), "must be between")
			}
			assert.Zero(t, m.calls, "no create call")
			assert.Zero(t, m.getCalls, "no alias lookup")
		})
	}
}

func TestPurchaseCommitment_SendsFlooredAmount(t *testing.T) {
	t.Parallel()
	rec := makeRec("1yr")
	rec.Details.(*common.SavingsPlanDetails).HourlyCommitment = 1.239999999
	m := &mockOrderAliasClient{createErr: context.DeadlineExceeded}
	c := NewClient(nil, "sub", "eastus")
	c.SetOrderAliasClient(m)
	res, _ := c.PurchaseCommitment(context.Background(), rec, okOpts())
	require.NotNil(t, m.capturedBody.Properties)
	assert.Equal(t, 1.23999, *m.capturedBody.Properties.Commitment.Amount)
	assert.Equal(t, 1.23999, res.Recommendation.Details.(*common.SavingsPlanDetails).HourlyCommitment, "result reports the floored amount")
	assert.Equal(t, 1.239999999, rec.Details.(*common.SavingsPlanDetails).HourlyCommitment, "caller's details untouched")
}
