package ladder

import (
	"encoding/json"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func TestBuildPlanDTO_Golden(t *testing.T) {
	t.Parallel()
	in := planFixture(t, halfRamp(), planNow)
	in.Baseline.LowWaterUSDPerHour = ptr(100.0)
	in.Result.Reshapes = []PlannedAction{{Action: ActionReshape, Layer: LayerConvertibleRI, Rationale: "buffer utilization below threshold", DataSources: []string{"cloudwatch"}}}
	in.Result.Holds = []PlannedAction{{Action: ActionHold, Layer: LayerEC2InstanceSP, Family: "m5", Rationale: "no rate", DataSources: []string{"pricing"}}}
	dto, err := BuildPlanDTO(mustBuildPlan(t, in))
	if err != nil {
		t.Fatalf("BuildPlanDTO: %v", err)
	}
	got, _ := json.Marshal(dto)
	want, err := os.ReadFile(filepath.Join("testdata", "plan_summary_dto.golden.json"))
	if err != nil || strings.TrimSpace(string(got)) != strings.TrimSpace(string(want)) {
		t.Fatalf("golden mismatch (err=%v):\ngot:  %s\nwant: %s", err, got, want)
	}
}

func TestBuildPlanDTO_ExactDecimalsAndValidation(t *testing.T) {
	t.Parallel()
	plan := &LadderPlan{
		Scope: Scope{Provider: common.ProviderAWS, AccountID: "acct-1"}, GeneratedAt: planNow, ExistingUSDPerHour: new(big.Rat),
		Baseline: UsageBaseline{LookbackDays: 30, Percentile: 5, Basis: BaselineBasisResidual},
		Actions:  []PlannedAction{{Action: ActionPurchase, Layer: LayerComputeSP, AmountUSDPerHour: big.NewRat(1, 3), Term: Term1Year, PaymentOption: PaymentNoUpfront, Rationale: "repeating"}},
		Tranches: []Tranche{{ID: "tr-1", RunID: "run-1", StepIndex: 0, Status: TrancheStatusScheduled, FireAfter: planNow, AmountUSDPerHour: "1/3", Layer: LayerComputeSP, Term: Term1Year, PaymentOption: PaymentNoUpfront, CommitmentRate: "7/10"}},
	}
	dto, err := BuildPlanDTO(plan)
	if err != nil || dto.TargetUSDPerHour != nil || dto.GapUSDPerHour != nil || *dto.ExistingUSDPerHour != "0" ||
		*dto.Actions[0].AmountUSDPerHour != "0.333333" || dto.Tranches[0].AmountUSDPerHour != "0.333333" || *dto.Tranches[0].CommitmentRate != "0.7" {
		t.Fatalf("unexpected DTO (err=%v): %+v", err, dto)
	}
	if raw, mErr := json.Marshal(dto); mErr != nil || strings.Contains(string(raw), "1/3") || strings.Contains(string(raw), "7/10") {
		t.Fatalf("DTO JSON contains fraction: %s (err=%v)", raw, mErr)
	}
	if _, err := BuildPlanDTO(nil); err == nil {
		t.Fatal("want error for nil plan")
	} else if _, err := BuildPlanDTO(&LadderPlan{Scope: Scope{Provider: "bad", AccountID: "1"}, GeneratedAt: planNow}); err == nil {
		t.Fatal("want error for invalid plan")
	}
	for _, pct := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		badPct := &LadderPlan{Scope: Scope{Provider: common.ProviderAWS, AccountID: "acct-1"}, GeneratedAt: planNow, Baseline: UsageBaseline{Percentile: pct}}
		if _, err := BuildPlanDTO(badPct); err == nil || !strings.Contains(err.Error(), "percentile") {
			t.Fatalf("Percentile=%g: err = %v, want percentile error", pct, err)
		}
	}
	mismatch := &LadderPlan{
		Scope: Scope{Provider: common.ProviderAWS, AccountID: "acct-1"}, GeneratedAt: planNow,
		Actions:  []PlannedAction{{Action: ActionPurchase, Layer: LayerComputeSP, AmountUSDPerHour: big.NewRat(5, 2), Term: Term1Year, PaymentOption: PaymentNoUpfront, Rationale: "buy"}},
		Tranches: []Tranche{{ID: "tr-1", RunID: "run-1", StepIndex: 0, Status: TrancheStatusScheduled, FireAfter: planNow.AddDate(0, 0, 30), AmountUSDPerHour: "5/2", Layer: LayerComputeSP, Term: Term1Year, PaymentOption: PaymentNoUpfront}},
	}
	if _, err := BuildPlanDTO(mismatch); err == nil || !strings.Contains(err.Error(), "does not match immediate tranches") {
		t.Fatalf("mismatch err = %v, want immediate-tranche mismatch", err)
	}
}
