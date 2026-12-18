package ladder

import (
	"math"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }

func TestToPlanInput_Validation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*PlanInputDTO)
		want   string
	}{
		{"bad now", func(d *PlanInputDTO) { d.Now = "yesterday" }, "now must be RFC3339"},
		{"empty now", func(d *PlanInputDTO) { d.Now = "" }, "now is required"},
		{"negative target", func(d *PlanInputDTO) { d.TargetUSDPerHour = sp("-1") }, "target_usd_per_hour must be >= 0"},
		{"empty target", func(d *PlanInputDTO) { d.TargetUSDPerHour = sp("") }, `target_usd_per_hour: invalid rational ""`},
		{"negative low water", func(d *PlanInputDTO) { d.Baseline.LowWaterUSDPerHour = sp("-1") }, "baseline.low_water_usd_per_hour must be a finite number >= 0"},
		{"inf low water", func(d *PlanInputDTO) { d.Baseline.LowWaterUSDPerHour = sp("1e500") }, "baseline.low_water_usd_per_hour must be a finite number"},
		{"negative stable", func(d *PlanInputDTO) { d.Baseline.StableUSDPerHour = sp("-0.5") }, "baseline.stable_usd_per_hour must be a finite number >= 0"},
		{"inf stable", func(d *PlanInputDTO) { d.Baseline.StableUSDPerHour = sp("1e500") }, "baseline.stable_usd_per_hour must be a finite number"},
		{"negative family", func(d *PlanInputDTO) { d.Baseline.StableUSDPerHourByFamily = map[string]string{"m5": "-1"} }, "baseline.stable_usd_per_hour_by_family[m5] must be a finite number >= 0"},
		{"empty family key", func(d *PlanInputDTO) { d.Baseline.StableUSDPerHourByFamily = map[string]string{"": "1"} }, "baseline.stable_usd_per_hour_by_family contains empty family key"},
		{"blank family key", func(d *PlanInputDTO) { d.Baseline.StableUSDPerHourByFamily = map[string]string{"  ": "1"} }, "baseline.stable_usd_per_hour_by_family contains empty family key"},
		{"sorted-first family error", func(d *PlanInputDTO) {
			d.Baseline.StableUSDPerHourByFamily = map[string]string{"m5": "-1", "c5": "-1", "a1": "-1", "z9": "-1"}
		}, "stable_usd_per_hour_by_family[a1]"},
		{"percentile low", func(d *PlanInputDTO) { d.Baseline.Percentile = -0.1 }, "baseline.percentile -0.1 must be finite and in [0, 100]"},
		{"percentile high", func(d *PlanInputDTO) { d.Baseline.Percentile = 100.1 }, "baseline.percentile 100.1 must be finite"},
		{"percentile NaN", func(d *PlanInputDTO) { d.Baseline.Percentile = math.NaN() }, "baseline.percentile NaN must be finite"},
		{"negative lookback", func(d *PlanInputDTO) { d.Baseline.LookbackDays = -1 }, "baseline.lookback_days -1 must be >= 0"},
		{"nil result", func(d *PlanInputDTO) { d.Result = nil }, "result is required"},
		{"empty net existing", func(d *PlanInputDTO) { d.Result.NetExistingUSDPerHour = "" }, "result.net_existing_usd_per_hour is required"},
		{"negative net existing", func(d *PlanInputDTO) { d.Result.NetExistingUSDPerHour = "-1" }, "result.net_existing_usd_per_hour must be >= 0"},
		{"garbage net existing", func(d *PlanInputDTO) { d.Result.NetExistingUSDPerHour = "abc" }, `result.net_existing_usd_per_hour: invalid rational "abc"`},
		{"nil tranches", func(d *PlanInputDTO) { d.Tranches = nil }, "tranches is required"},
		{"bad fire_after", func(d *PlanInputDTO) { d.Tranches.Tranches[1].FireAfter = "soon" }, "tranches.tranches[1].fire_after must be RFC3339"},
		{"missing fire_after", func(d *PlanInputDTO) { d.Tranches.Tranches[0].FireAfter = "" }, "tranches.tranches[0].fire_after is required"},
		{"bad fired_at", func(d *PlanInputDTO) { d.Tranches.Tranches[0].FiredAt = sp("x") }, "tranches.tranches[0].fired_at must be RFC3339"},
		{"bad status", func(d *PlanInputDTO) { d.Tranches.Tranches[0].Status = "nope" }, "tranches.tranches[0].status"},
		{"missing tranche amount", func(d *PlanInputDTO) { d.Tranches.Tranches[0].AmountUSDPerHour = "" }, "tranches.tranches[0].amount_usd_per_hour is required"},
		{"hex tranche amount", func(d *PlanInputDTO) { d.Tranches.Tranches[0].AmountUSDPerHour = "0x10" }, "tranches.tranches[0].amount_usd_per_hour: invalid rational"},
		{"empty commitment_rate", func(d *PlanInputDTO) { d.Tranches.Tranches[0].CommitmentRate = sp("") }, `tranches.tranches[0].commitment_rate: invalid rational ""`},
		{"bad reshape amount", func(d *PlanInputDTO) { d.Result.Reshapes[0].AmountUSDPerHour = sp("1/0") }, "result.reshapes[0].amount_usd_per_hour: invalid rational"},
		{"bad tranche hold amount", func(d *PlanInputDTO) {
			d.Tranches.Holds = []PlannedActionDTO{{AmountUSDPerHour: sp("x")}}
		}, "tranches.holds[0].amount_usd_per_hour: invalid rational"},
		{"target checked before baseline", func(d *PlanInputDTO) {
			d.TargetUSDPerHour, d.Baseline.LookbackDays = sp("-1"), -1
		}, "target_usd_per_hour must be >= 0"},
		{"gap negative", func(d *PlanInputDTO) { d.Result.Allocations[0].GapUSDPerHour = "-1" }, "result.allocations[0].gap_usd_per_hour must be > 0"},
		{"gap zero", func(d *PlanInputDTO) { d.Result.Allocations[0].GapUSDPerHour = "0" }, "result.allocations[0].gap_usd_per_hour must be > 0"},
		{"gap missing", func(d *PlanInputDTO) { d.Result.Allocations[0].GapUSDPerHour = "" }, "result.allocations[0].gap_usd_per_hour is required"},
		{"od negative", func(d *PlanInputDTO) { d.Result.Allocations[0].OnDemandEquivalentUSDPerHour = sp("-1") }, "result.allocations[0].on_demand_equivalent_usd_per_hour must be >= 0"},
		{"rate zero", func(d *PlanInputDTO) { d.Result.Allocations[0].Rate = sp("0") }, "result.allocations[0].rate must be in (0, 1]"},
		{"rate above one", func(d *PlanInputDTO) { d.Result.Allocations[0].Rate = sp("1.01") }, "result.allocations[0].rate must be in (0, 1]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dto := decodePlanInputFile(t, "testdata/plan_input.json")
			tc.mutate(dto)
			in, err := dto.ToPlanInput()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ToPlanInput = %v, %v; want error containing %q", in, err, tc.want)
			}
		})
	}
}

func TestToPlanInput_AllocationBoundsAccepted(t *testing.T) {
	t.Parallel()
	dto := decodePlanInputFile(t, "testdata/plan_input.json")
	dto.Result.Allocations[0].OnDemandEquivalentUSDPerHour, dto.Result.Allocations[0].Rate = sp("0"), sp("1")
	if _, err := dto.ToPlanInput(); err != nil {
		t.Fatalf("OD 0 and rate 1 must be accepted: %v", err)
	}
}

func TestToPlanInput_TrancheStatusAndFiredAt(t *testing.T) {
	t.Parallel()
	dto := decodePlanInputFile(t, "testdata/plan_input.json")
	dto.Tranches.Tranches[0].Status = "cancel" + "led" // legacy spelling
	dto.Tranches.Tranches[0].FiredAt = sp("2026-11-12T10:01:00Z")
	in, err := dto.ToPlanInput()
	if err != nil {
		t.Fatalf("ToPlanInput: %v", err)
	}
	tr := in.Tranches.Tranches[0]
	if tr.Status != TrancheStatusCanceled {
		t.Errorf("status = %q, want canceled", tr.Status)
	}
	if tr.FiredAt == nil || tr.FiredAt.UTC().Format("2006-01-02T15:04:05Z") != "2026-11-12T10:01:00Z" {
		t.Errorf("fired_at = %v", tr.FiredAt)
	}
}

func TestToPlanInput_TrancheAmountIsNormalized(t *testing.T) {
	t.Parallel()
	dto := decodePlanInputFile(t, "testdata/plan_input.json")
	dto.Tranches.Tranches[0].AmountUSDPerHour = "010/3"
	in, err := dto.ToPlanInput()
	if err != nil {
		t.Fatalf("ToPlanInput: %v", err)
	}
	if got := in.Tranches.Tranches[0].AmountUSDPerHour; got != "10/3" {
		t.Errorf("amount = %q, want 10/3", got)
	}
}
