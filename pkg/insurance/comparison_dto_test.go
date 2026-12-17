package insurance

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/pkg/insurance/insurancetest"
)

func goldenComparisonFixture(t *testing.T) *Comparison {
	t.Helper()
	fin := func(b int) Financials {
		return Financials{
			CommitmentCostTotal: rat(t, fmt.Sprint(b+1)), CloudProviderCost: rat(t, fmt.Sprint(b+2)),
			Premium: rat(t, fmt.Sprint(b+3)), GrossSavings: rat(t, fmt.Sprint(b+4)),
			NetSavings: rat(t, fmt.Sprint(b+5)), CoveredOnDemandCost: rat(t, fmt.Sprint(b+6)),
		}
	}
	pay := func(p PaymentOption) *PaymentOption { return &p }
	mkOffer := func(b int, id string, current bool, provider common.ProviderType, typ, region, term string, p PaymentOption) OfferEntry {
		return OfferEntry{
			OfferID: id, IsCurrent: current, Provider: provider, CommitmentType: typ,
			Region: ptr(region), ContractTerm: ptr(term), PaymentOption: pay(p),
			DiscountRate: rat(t, fmt.Sprintf("0.%d", b+8)), BreakevenDays: rat(t, fmt.Sprint(b+9)),
			Monthly: fin(b), UpfrontCost: rat(t, fmt.Sprint(b+7)),
			Delta: OfferDelta{
				MonthlyNetSavings: rat(t, fmt.Sprint(b+11)), UpfrontCost: rat(t, fmt.Sprint(b+12)),
				DiscountRate: rat(t, fmt.Sprintf("0.%d", b+13)), BreakevenDays: rat(t, fmt.Sprint(b+14)),
			},
		}
	}
	cur := mkOffer(300, "offer-cur", true, common.ProviderAWS, "aws/AmazonEC2", "us-east-1", "term-cur", PaymentNoUpfront)
	cur.LeaseMenuItemID, cur.GuaranteedDisplayName = ptr("lease-cur"), ptr("name-cur")
	cand := mkOffer(400, "offer-cand", false, common.ProviderGCP, "gcp/other", "eu-west-1", "term-cand", PaymentAllUpfront)
	return &Comparison{
		OrgID: "org-must-not-appear", PlanID: "plan-g",
		Current: Totals{Monthly: fin(100), UpfrontCost: rat(t, "107")},
		Hypotheticals: []Hypothetical{{
			ContractTerm: ptr("term-h"), PaymentOption: PaymentPartialUpfront,
			Totals:                     Totals{Monthly: fin(200), UpfrontCost: rat(t, "207")},
			DeltaMonthlyNetSavings:     rat(t, "211"),
			DeltaMonthlyCommitmentCost: rat(t, "212"),
			DeltaUpfrontCost:           rat(t, "213"),
			LineItems: []HypotheticalLineItem{{
				LineItemID: "li-h", Reason: TermReasonExactMatch, ActualTerm: ptr("at-h"),
				ActualPaymentOption: pay(PaymentAllUpfront), ActualCommitmentType: ptr("act-type-h"),
			}},
		}},
		Rows:      []ComparisonRow{{LineItemID: "row-1", Current: cur, Candidates: []OfferEntry{cand}}},
		FetchedAt: time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC),
	}
}

func sampleComparison(t *testing.T) *Comparison {
	t.Helper()
	mkOffer := func(provider common.ProviderType, typ string) OfferEntry {
		return OfferEntry{
			OfferID: "o\u200b1", CommitmentType: typ, Provider: provider, IsCurrent: true,
			GuaranteedDisplayName: ptr("Guaranteed\x00 EC2"), LeaseMenuItemID: ptr("lease\x00-1"),
			DiscountRate: rat(t, "0.3"),
			Monthly:      Financials{CommitmentCostTotal: rat(t, "110"), Premium: rat(t, "10")},
			UpfrontCost:  rat(t, "1200"),
		}
	}
	return &Comparison{
		OrgID: "ORG-SECRETISH-ID", PlanID: "plan-1",
		Current: Totals{Monthly: Financials{CommitmentCostTotal: rat(t, "110")}, UpfrontCost: rat(t, "1200")},
		Hypotheticals: []Hypothetical{{
			PaymentOption: PaymentNoUpfront, DeltaMonthlyNetSavings: rat(t, "7.25"),
			LineItems: []HypotheticalLineItem{{LineItemID: "li-1", Reason: TermReasonNoAlternative}},
		}},
		Rows:      []ComparisonRow{{LineItemID: "li-1", Current: mkOffer(common.ProviderAWS, "aws/AmazonEC2"), Candidates: []OfferEntry{mkOffer(common.ProviderGCP, "gcp/other")}}},
		FetchedAt: time.Date(2026, 10, 9, 12, 0, 0, 0, time.FixedZone("x", 3600)),
	}
}

func TestBuildComparison_GoldenJSON(t *testing.T) {
	dto, err := BuildComparison(goldenComparisonFixture(t))
	require.NoError(t, err)
	got, err := json.MarshalIndent(dto, "", "  ")
	require.NoError(t, err)
	if os.Getenv("ARCHERA_WRITE_GOLDEN") != "" {
		require.NoError(t, os.WriteFile("insurancetest/testdata/comparison.golden.json", append(got, '\n'), 0o600))
		return
	}
	assert.JSONEq(t, string(insurancetest.ComparisonGolden), string(got))
}

func TestBuildComparison_NotesNameNoCurrency(t *testing.T) {
	dto, err := BuildComparison(goldenComparisonFixture(t))
	require.NoError(t, err)
	notes := []string{dto.Title, dto.CurrencyNote, dto.BasisNote, dto.DeltaBasisNote,
		dto.NonGatingDisclosure, dto.SponsorshipDisclosure, dto.Rows[0].Current.ArcheraOfferNameNote}
	for _, n := range notes {
		require.NotEmpty(t, n)
		for _, banned := range []string{"dollar", "USD", "$"} {
			assert.NotContains(t, strings.ToLower(n), strings.ToLower(banned), n)
		}
	}
}

func TestBuildComparison_ShapeNilUnknownAndEmptyArrays(t *testing.T) {
	dto, err := BuildComparison(sampleComparison(t))
	require.NoError(t, err)
	out := string(mustMarshal(t, dto))

	assert.NotContains(t, out, "ORG-SECRETISH-ID")
	assert.Equal(t, "2026-10-09T11:00:00Z", dto.FetchedAt)
	assert.True(t, dto.PremiumIncluded)
	assert.Nil(t, dto.Currency)
	assert.Nil(t, dto.IsCalculating)
	assert.NotContains(t, out, "is_calculating")
	assert.Contains(t, out, `"currency":null`)
	assert.Equal(t, currencyNote, dto.CurrencyNote)
	assert.Contains(t, out, `"monthly_730h_gross_savings":null`)
	assert.Contains(t, out, `"monthly_730h_net_savings":null`)
	assert.Contains(t, out, `"breakeven_days":null`)
	assert.Contains(t, out, `"contract_term":null`)
	assert.Equal(t, common.ArcheraNonGatingDisclosure, dto.NonGatingDisclosure)
	assert.Equal(t, common.ArcheraSponsorshipDisclosure, dto.SponsorshipDisclosure)

	cur := dto.Rows[0].Current
	assert.Equal(t, "supported", cur.ProductSupport.Status)
	assert.NotEmpty(t, cur.ProductSupport.Source)
	assert.NotEmpty(t, cur.ProductSupport.Evidence)
	assert.Equal(t, "unknown", cur.ProductSupport.UnderwritingAllowed)
	assert.Equal(t, "unknown", cur.ProductSupport.CustomerEligibility)
	assert.True(t, cur.LeaseAttached)
	assert.Equal(t, "o1", cur.OfferID)
	require.NotNil(t, cur.ArcheraOfferName)
	assert.Equal(t, "Guaranteed EC2", *cur.ArcheraOfferName)
	assert.Contains(t, cur.ArcheraOfferNameNote, "not a guarantee")

	cand := dto.Rows[0].Candidates[0]
	assert.Equal(t, "unknown", cand.ProductSupport.Status)
	assert.Empty(t, cand.ProductSupport.Source)
	assert.Empty(t, cand.ProductSupport.Evidence)

	emptyDTO, err := BuildComparison(&Comparison{PlanID: "p-empty", FetchedAt: time.Unix(0, 0).UTC()})
	require.NoError(t, err)
	emptyOut := string(mustMarshal(t, emptyDTO))
	assert.Contains(t, emptyOut, `"hypotheticals":[]`)
	assert.Contains(t, emptyOut, `"rows":[]`)
}

func TestBuildComparison_NegativeNetAndUpfrontSeparation(t *testing.T) {
	c := sampleComparison(t)
	c.Current.Monthly.NetSavings = rat(t, "-5.5")
	c.Current.UpfrontCost = rat(t, "1200")
	c.Current.Monthly.CommitmentCostTotal = rat(t, "110")
	c.Hypotheticals[0].DeltaMonthlyNetSavings = rat(t, "-2.25")
	c.Hypotheticals[0].DeltaMonthlyCommitmentCost = rat(t, "10.5")
	c.Hypotheticals[0].DeltaUpfrontCost = rat(t, "500")
	c.Rows[0].Current.Monthly.NetSavings = rat(t, "-1.75")
	c.Rows[0].Current.Delta.MonthlyNetSavings = rat(t, "-0.5")
	c.Rows[0].Current.Delta.UpfrontCost = rat(t, "0")

	dto, err := BuildComparison(c)
	require.NoError(t, err)
	assert.Equal(t, "-5.5", *dto.Current.NetSavings)
	assert.Equal(t, "110", *dto.Current.CommitmentCostTotal)
	assert.Equal(t, "1200", *dto.Current.UpfrontCost)
	assert.Equal(t, "-2.25", *dto.Hypotheticals[0].DeltaVsCurrent.MonthlyNetSavings)
	assert.Equal(t, "10.5", *dto.Hypotheticals[0].DeltaVsCurrent.MonthlyCommitmentCost)
	assert.Equal(t, "500", *dto.Hypotheticals[0].DeltaVsCurrent.UpfrontCost)
	assert.Equal(t, "-1.75", *dto.Rows[0].Current.Monthly.NetSavings)
	assert.Equal(t, "-0.5", *dto.Rows[0].Current.DeltaVsCurrent.MonthlyNetSavings)
	assert.Equal(t, "0", *dto.Rows[0].Current.DeltaVsCurrent.UpfrontCost)
}

func TestBuildComparisonWithPlan_IsCalculating(t *testing.T) {
	c := sampleComparison(t)
	plan := &Plan{ID: "plan-1", Status: PlanStatusInProgress, IsCalculating: true}
	dto, err := BuildComparisonWithPlan(c, plan)
	require.NoError(t, err)
	require.NotNil(t, dto.IsCalculating)
	assert.True(t, *dto.IsCalculating)
	assert.Contains(t, string(mustMarshal(t, dto)), `"is_calculating":true`)

	plan.IsCalculating = false
	assert.True(t, *dto.IsCalculating, "mutating plan after build must not change DTO")

	dtoDone, err := BuildComparisonWithPlan(c, plan)
	require.NoError(t, err)
	require.NotNil(t, dtoDone.IsCalculating)
	assert.False(t, *dtoDone.IsCalculating)
	assert.Contains(t, string(mustMarshal(t, dtoDone)), `"is_calculating":false`)
}

func TestBuildComparison_NoOfferNameWhenNilAndNilComparisonFails(t *testing.T) {
	c := sampleComparison(t)
	c.Rows[0].Current.GuaranteedDisplayName = nil
	c.Rows[0].Current.LeaseMenuItemID = nil
	dto, err := BuildComparison(c)
	require.NoError(t, err)
	raw := string(mustMarshal(t, dto.Rows[0].Current))
	assert.NotContains(t, raw, "archera_offer_name")
	assert.False(t, dto.Rows[0].Current.LeaseAttached)

	nilDTO, err := BuildComparison(nil)
	require.ErrorIs(t, err, errComparisonMissing)
	assert.Nil(t, nilDTO)
}

func TestBuildComparison_UnrepresentableMoneyFailsLoud(t *testing.T) {
	cases := map[string]func(*Comparison){
		"current_upfront": func(c *Comparison) { c.Current.UpfrontCost = rat(t, "1/3") },
		"hyp_delta":       func(c *Comparison) { c.Hypotheticals[0].DeltaUpfrontCost = rat(t, "1/3") },
		"row_current":     func(c *Comparison) { c.Rows[0].Current.Monthly.Premium = rat(t, "1/3") },
		"row_candidate":   func(c *Comparison) { c.Rows[0].Candidates[0].DiscountRate = rat(t, "1/3") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := sampleComparison(t)
			mutate(c)
			dto, err := BuildComparison(c)
			assert.ErrorIs(t, err, ErrUnrepresentable)
			assert.Nil(t, dto)
		})
	}
}

func TestBuildComparison_ExactBeyondFloat64AndStringCaps(t *testing.T) {
	c := sampleComparison(t)
	c.Current.UpfrontCost = rat(t, "12345678901234567890.123456789")
	long := strings.Repeat("x", 400)
	c.PlanID = "plan\u200b-\x00" + long
	e := &c.Rows[0].Current
	e.OfferID, e.CommitmentType, e.GuaranteedDisplayName, e.Region, e.LeaseMenuItemID = long, long, &long, &long, &long
	c.Rows[0].LineItemID = long
	c.Hypotheticals[0].LineItems[0].LineItemID = long
	c.Hypotheticals[0].LineItems[0].ActualCommitmentType = &long

	dto, err := BuildComparison(c)
	require.NoError(t, err)
	assert.Equal(t, "12345678901234567890.123456789", *dto.Current.UpfrontCost)
	assert.True(t, strings.HasPrefix(dto.PlanID, "plan-x"))
	assert.Len(t, dto.PlanID, maxVendorStrLen)

	cur := dto.Rows[0].Current
	for name, v := range map[string]string{
		"offer": cur.OfferID, "type": cur.CommitmentType, "name": *cur.ArcheraOfferName, "region": *cur.Region,
		"lease": *cur.LeaseMenuItemID, "row": dto.Rows[0].LineItemID,
		"li": dto.Hypotheticals[0].LineItems[0].LineItemID, "actual": *dto.Hypotheticals[0].LineItems[0].ActualCommitmentType,
	} {
		assert.LessOrEqual(t, len(v), maxVendorStrLen, name)
	}
}
