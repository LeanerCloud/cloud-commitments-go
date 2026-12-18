package ladder

import (
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// splitRats zeroes every *big.Rat in in and returns them as RatStrings, so the
// rest of the PlanInput can be compared with reflect.DeepEqual.
func splitRats(in *PlanInput) []string {
	var out []string
	add := func(pp **big.Rat) {
		if *pp == nil {
			out = append(out, "<nil>")
			return
		}
		out = append(out, (*pp).RatString())
		*pp = nil
	}
	add(&in.Target)
	add(&in.Result.NetExistingUSDPerHour)
	for i := range in.Result.Allocations {
		add(&in.Result.Allocations[i].GapUSDPerHour)
		add(&in.Result.Allocations[i].OnDemandEquivalentUSDPerHour)
		add(&in.Result.Allocations[i].Rate)
	}
	for _, acts := range [][]PlannedAction{in.Result.Reshapes, in.Result.Holds, in.Tranches.Holds} {
		for i := range acts {
			add(&acts[i].AmountUSDPerHour)
		}
	}
	return out
}

// utcTimes rewrites every time to UTC: time.Parse returns time.Local for an
// offset that matches the machine, which reflect.DeepEqual would reject.
func utcTimes(in *PlanInput) {
	in.Now = in.Now.UTC()
	for i := range in.Tranches.Tranches {
		tr := &in.Tranches.Tranches[i]
		tr.FireAfter = tr.FireAfter.UTC()
		if tr.FiredAt != nil {
			f := tr.FiredAt.UTC()
			tr.FiredAt = &f
		}
	}
}

func assertPlanInputEqual(t *testing.T, got, want *PlanInput) {
	t.Helper()
	utcTimes(got)
	utcTimes(want)
	gotRats, wantRats := splitRats(got), splitRats(want)
	if !reflect.DeepEqual(gotRats, wantRats) {
		t.Errorf("rationals = %v, want %v", gotRats, wantRats)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PlanInput mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestToPlanInput_MatchesDomainFixture(t *testing.T) {
	t.Parallel()
	want := planFixture(t, halfRamp(), planNow)
	want.Baseline.LowWaterUSDPerHour = ptr(100.0)
	want.Result.Reshapes = []PlannedAction{{Action: ActionReshape, Layer: LayerConvertibleRI, Rationale: "buffer utilization below threshold", DataSources: []string{"cloudwatch"}}}
	want.Result.Holds = []PlannedAction{{Action: ActionHold, Layer: LayerEC2InstanceSP, Family: "m5", Rationale: "no rate", DataSources: []string{"pricing"}}}
	if len(want.Tranches.Holds) == 0 {
		want.Tranches.Holds = nil
	}
	got, err := decodePlanInputFile(t, "testdata/plan_input.json").ToPlanInput()
	if err != nil {
		t.Fatalf("ToPlanInput: %v", err)
	}
	assertPlanInputEqual(t, got, want)
}

func TestToPlanInput_FullyPopulated(t *testing.T) {
	t.Parallel()
	got, err := decodePlanInputFile(t, "testdata/plan_input_full.json").ToPlanInput()
	if err != nil {
		t.Fatalf("ToPlanInput: %v", err)
	}
	fireAfter := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	firedAt := time.Date(2026, 11, 12, 10, 5, 0, 0, time.UTC)
	want := &PlanInput{
		Target: big.NewRat(501, 2),
		Result: &AllocateResult{
			NetExistingUSDPerHour: big.NewRat(12, 5),
			Allocations: []Allocation{{
				Layer: LayerEC2InstanceSP, Family: "m5", GapUSDPerHour: big.NewRat(5, 2),
				OnDemandEquivalentUSDPerHour: new(big.Rat), Rate: big.NewRat(1, 1), Rationale: "r1", DataSources: []string{"ce", "cw"},
			}},
			Reshapes: []PlannedAction{{Action: ActionReshape, Layer: LayerConvertibleRI, AmountUSDPerHour: big.NewRat(3, 2), Rationale: "r2"}},
		},
		Tranches: &TrancheResult{
			Tranches: []Tranche{
				{ID: "t1", RunID: "run", StepIndex: 2, Status: TrancheStatusFired, FireAfter: fireAfter, FiredAt: &firedAt, AmountUSDPerHour: "10/3", Layer: LayerEC2InstanceSP, Family: "m5", Term: Term3Year, PaymentOption: PaymentAllUpfront, CommitmentRate: "7/10"},
				{ID: "t2", RunID: "run", StepIndex: 3, Status: TrancheStatusCanceled, FireAfter: planNow.AddDate(0, 1, 0), AmountUSDPerHour: "1/2", Layer: LayerComputeSP, Term: Term1Year, PaymentOption: PaymentNoUpfront},
			},
			Holds: []PlannedAction{{Action: ActionHold, Layer: LayerComputeSP, Rationale: "r3"}},
		},
		Scope: Scope{Provider: common.ProviderAzure, AccountID: "sub-1"},
		Now:   planNow,
		Baseline: UsageBaseline{
			LowWaterUSDPerHour: ptr(100.0), StableUSDPerHour: ptr(80.25), StableUSDPerHourByFamily: map[string]float64{"m5": 50.25, "c5": 30},
			Basis: BaselineBasisResidual, LookbackDays: 45, Percentile: 7.5,
		},
	}
	assertPlanInputEqual(t, got, want)
}
