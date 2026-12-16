package ladder

import (
	"cmp"
	"fmt"
	"math"
	"math/big"
	"slices"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// PlanSummaryDTO is the canonical JSON summary of a LadderPlan shared across
// Platform, CLI, and MCP. Monetary values are decimal strings (never fractions).
type PlanSummaryDTO struct {
	Scope                       ScopeDTO           `json:"scope"`
	GeneratedAt                 string             `json:"generated_at"`
	TargetUSDPerHour            *string            `json:"target_usd_per_hour"`
	ExistingUSDPerHour          *string            `json:"existing_usd_per_hour"`
	GapUSDPerHour               *string            `json:"gap_usd_per_hour"`
	ImmediatePurchaseUSDPerHour string             `json:"immediate_purchase_usd_per_hour"`
	TotalPlannedUSDPerHour      string             `json:"total_planned_usd_per_hour"`
	Actions                     []PlannedActionDTO `json:"actions"`
	Tranches                    []TrancheDTO       `json:"tranches"`
	Holds                       []PlannedActionDTO `json:"holds"`
	LayerSummaries              []LayerSummaryDTO  `json:"layer_summaries"`
	Baseline                    BaselineSummaryDTO `json:"baseline"`
	Provenance                  PlanProvenanceDTO  `json:"provenance"`
	IsNoOp                      bool               `json:"is_no_op"`
}

// ScopeDTO identifies the provider and account of a plan.
type ScopeDTO struct {
	Provider  string `json:"provider"`
	AccountID string `json:"account_id"`
}

// BaselineSummaryDTO captures baseline inputs as decimal strings.
type BaselineSummaryDTO struct {
	LowWaterUSDPerHour       *string           `json:"low_water_usd_per_hour"`
	StableUSDPerHour         *string           `json:"stable_usd_per_hour"`
	StableUSDPerHourByFamily map[string]string `json:"stable_usd_per_hour_by_family,omitempty"`
	Basis                    string            `json:"basis"`
	Percentile               float64           `json:"percentile"`
	LookbackDays             int               `json:"lookback_days"`
}

// PlannedActionDTO is the JSON form of a PlannedAction.
type PlannedActionDTO struct {
	AmountUSDPerHour *string  `json:"amount_usd_per_hour,omitempty"`
	Action           string   `json:"action"`
	Layer            string   `json:"layer"`
	Family           string   `json:"family,omitempty"`
	Term             string   `json:"term,omitempty"`
	PaymentOption    string   `json:"payment_option,omitempty"`
	Rationale        string   `json:"rationale"`
	DataSources      []string `json:"data_sources,omitempty"`
}

// TrancheDTO is the JSON form of a scheduled Tranche.
type TrancheDTO struct {
	FiredAt          *string `json:"fired_at,omitempty"`
	CommitmentRate   *string `json:"commitment_rate,omitempty"`
	ID               string  `json:"id"`
	RunID            string  `json:"run_id"`
	Status           string  `json:"status"`
	FireAfter        string  `json:"fire_after"`
	AmountUSDPerHour string  `json:"amount_usd_per_hour"`
	Layer            string  `json:"layer"`
	Family           string  `json:"family,omitempty"`
	Term             string  `json:"term"`
	PaymentOption    string  `json:"payment_option"`
	StepIndex        int     `json:"step_index"`
}

// LayerSummaryDTO aggregates immediate purchases, scheduled tranches, reshapes, and holds.
type LayerSummaryDTO struct {
	Layer                       string   `json:"layer"`
	Family                      string   `json:"family,omitempty"`
	ImmediatePurchaseUSDPerHour string   `json:"immediate_purchase_usd_per_hour"`
	ScheduledTranchesUSDPerHour string   `json:"scheduled_tranches_usd_per_hour"`
	TotalPlannedUSDPerHour      string   `json:"total_planned_usd_per_hour"`
	HoldReasons                 []string `json:"hold_reasons,omitempty"`
	TrancheCount                int      `json:"tranche_count"`
	HoldCount                   int      `json:"hold_count"`
	ReshapeRecommended          bool     `json:"reshape_recommended"`
}

// PlanProvenanceDTO captures audit counts and data lineage for the plan.
type PlanProvenanceDTO struct {
	BaselineBasis string   `json:"baseline_basis"`
	DataSources   []string `json:"data_sources"`
	ActionCount   int      `json:"action_count"`
	PurchaseCount int      `json:"purchase_count"`
	ReshapeCount  int      `json:"reshape_count"`
	HoldCount     int      `json:"hold_count"`
	TrancheCount  int      `json:"tranche_count"`
}

// BuildPlanDTO converts a validated LadderPlan into the canonical PlanSummaryDTO.
func BuildPlanDTO(plan *LadderPlan) (*PlanSummaryDTO, error) {
	if plan == nil {
		return nil, fmt.Errorf("plan must not be nil")
	}
	if err := cmp.Or(plan.Validate(), plan.Baseline.Basis.Validate()); err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	baseline, err := buildBaselineDTO(plan.Baseline)
	if err != nil {
		return nil, err
	}
	accByKey := make(map[allocKey]*layerAcc)
	actions, holds, immediateSum, counts := buildActionDTOs(plan.Actions, len(plan.Tranches) == 0, accByKey)
	tranches, totalPlanned, err := buildTrancheDTOs(plan.Tranches, plan.GeneratedAt, accByKey)
	if err != nil {
		return nil, err
	}
	if len(tranches) == 0 {
		totalPlanned = immediateSum
	} else {
		immediateSum = sumImmediateAcc(accByKey)
	}
	sources := collectDataSources(plan.Actions)
	if sources == nil {
		sources = []string{}
	}
	return &PlanSummaryDTO{
		Scope: ScopeDTO{Provider: string(plan.Scope.Provider), AccountID: plan.Scope.AccountID}, GeneratedAt: plan.GeneratedAt.UTC().Format(time.RFC3339),
		IsNoOp: len(tranches) == 0 && counts[0] == 0 && counts[1] == 0, TargetUSDPerHour: common.DecimalStringPtr(plan.TargetUSDPerHour),
		ExistingUSDPerHour: common.DecimalStringPtr(plan.ExistingUSDPerHour), GapUSDPerHour: common.DecimalStringPtr(plan.GapUSDPerHour),
		ImmediatePurchaseUSDPerHour: common.DecimalString(immediateSum), TotalPlannedUSDPerHour: common.DecimalString(totalPlanned),
		Baseline: baseline, Actions: actions, Tranches: tranches, Holds: holds, LayerSummaries: finalizeLayerSummaries(accByKey),
		Provenance: PlanProvenanceDTO{BaselineBasis: baseline.Basis, DataSources: sources, ActionCount: len(actions), PurchaseCount: counts[0], ReshapeCount: counts[1], HoldCount: counts[2], TrancheCount: len(tranches)},
	}, nil
}

func buildBaselineDTO(b UsageBaseline) (BaselineSummaryDTO, error) {
	if math.IsNaN(b.Percentile) || math.IsInf(b.Percentile, 0) {
		return BaselineSummaryDTO{}, fmt.Errorf("percentile must be finite, got %g", b.Percentile)
	}
	lw, err := floatDec("low_water_usd_per_hour", b.LowWaterUSDPerHour)
	if err != nil {
		return BaselineSummaryDTO{}, err
	}
	stable, err := floatDec("stable_usd_per_hour", b.StableUSDPerHour)
	if err != nil {
		return BaselineSummaryDTO{}, err
	}
	var byFamily map[string]string
	if len(b.StableUSDPerHourByFamily) > 0 {
		byFamily = make(map[string]string, len(b.StableUSDPerHourByFamily))
		for k, v := range b.StableUSDPerHourByFamily {
			s, err := floatDec("stable_usd_per_hour_by_family["+k+"]", &v)
			if err != nil {
				return BaselineSummaryDTO{}, err
			}
			byFamily[k] = *s
		}
	}
	return BaselineSummaryDTO{Basis: cmp.Or(string(b.Basis), string(BaselineBasisTotal)), LookbackDays: b.LookbackDays, Percentile: b.Percentile, LowWaterUSDPerHour: lw, StableUSDPerHour: stable, StableUSDPerHourByFamily: byFamily}, nil
}

func floatDec(name string, v *float64) (*string, error) {
	if v == nil {
		return nil, nil
	}
	r, err := ratFromFloat(name, *v)
	if err != nil {
		return nil, err
	}
	return common.DecimalStringPtr(r), nil
}

type layerAcc struct {
	key                  allocKey
	immediate, scheduled *big.Rat
	holdReason           []string
	tranches             int
	reshape              bool
}

func getLayerAcc(m map[allocKey]*layerAcc, k allocKey) *layerAcc {
	acc := m[k]
	if acc == nil {
		acc = &layerAcc{key: k, immediate: new(big.Rat), scheduled: new(big.Rat)}
		m[k] = acc
	}
	return acc
}

func buildActionDTOs(src []PlannedAction, countPurchases bool, accByKey map[allocKey]*layerAcc) (all, holds []PlannedActionDTO, immediateSum *big.Rat, counts [3]int) {
	all, holds, immediateSum = make([]PlannedActionDTO, 0, len(src)), []PlannedActionDTO{}, new(big.Rat)
	for i := range src {
		a := &src[i]
		dto := PlannedActionDTO{Action: string(a.Action), Layer: string(a.Layer), Family: a.Family, AmountUSDPerHour: common.DecimalStringPtr(a.AmountUSDPerHour), Term: string(a.Term), PaymentOption: string(a.PaymentOption), Rationale: a.Rationale, DataSources: slices.Clone(a.DataSources)}
		all = append(all, dto)
		acc := getLayerAcc(accByKey, keyOf(a.Layer, a.Family))
		switch a.Action {
		case ActionPurchase:
			counts[0]++
			immediateSum.Add(immediateSum, a.AmountUSDPerHour)
			if countPurchases {
				acc.immediate.Add(acc.immediate, a.AmountUSDPerHour)
			}
		case ActionReshape:
			counts[1]++
			acc.reshape = true
		case ActionHold:
			counts[2]++
			holds = append(holds, dto)
			acc.holdReason = append(acc.holdReason, a.Rationale)
		}
	}
	return all, holds, immediateSum, counts
}

func buildTrancheDTOs(src []Tranche, now time.Time, accByKey map[allocKey]*layerAcc) ([]TrancheDTO, *big.Rat, error) {
	out, total := make([]TrancheDTO, 0, len(src)), new(big.Rat)
	for i := range src {
		tr := &src[i]
		amt, ok := new(big.Rat).SetString(tr.AmountUSDPerHour)
		if !ok || amt.Sign() <= 0 {
			return nil, nil, fmt.Errorf("tranche[%d]: invalid amount %q", i, tr.AmountUSDPerHour)
		}
		var ratePtr, firedAt *string
		if tr.CommitmentRate != "" {
			r, rOK := new(big.Rat).SetString(tr.CommitmentRate)
			if !rOK {
				return nil, nil, fmt.Errorf("tranche[%d]: invalid rational %q", i, tr.CommitmentRate)
			}
			ratePtr = common.DecimalStringPtr(r)
		}
		if tr.FiredAt != nil {
			s := tr.FiredAt.UTC().Format(time.RFC3339)
			firedAt = &s
		}
		acc := getLayerAcc(accByKey, keyOf(tr.Layer, tr.Family))
		acc.tranches++
		target := acc.immediate
		if tr.FireAfter.After(now) {
			target = acc.scheduled
		}
		target.Add(target, amt)
		total.Add(total, amt)
		out = append(out, TrancheDTO{ID: tr.ID, RunID: tr.RunID, StepIndex: tr.StepIndex, Status: string(tr.Status), FireAfter: tr.FireAfter.UTC().Format(time.RFC3339), FiredAt: firedAt, AmountUSDPerHour: common.DecimalString(amt), Layer: string(tr.Layer), Family: tr.Family, Term: string(tr.Term), PaymentOption: string(tr.PaymentOption), CommitmentRate: ratePtr})
	}
	return out, total, nil
}

func sumImmediateAcc(accByKey map[allocKey]*layerAcc) *big.Rat {
	sum := new(big.Rat)
	for _, acc := range accByKey {
		sum.Add(sum, acc.immediate)
	}
	return sum
}

func finalizeLayerSummaries(accByKey map[allocKey]*layerAcc) []LayerSummaryDTO {
	out := make([]LayerSummaryDTO, 0, len(accByKey))
	for _, acc := range accByKey {
		out = append(out, LayerSummaryDTO{
			Layer: string(acc.key.Layer), Family: acc.key.Family,
			ImmediatePurchaseUSDPerHour: common.DecimalString(acc.immediate), ScheduledTranchesUSDPerHour: common.DecimalString(acc.scheduled),
			TotalPlannedUSDPerHour: common.DecimalString(new(big.Rat).Add(acc.immediate, acc.scheduled)),
			TrancheCount:           acc.tranches, ReshapeRecommended: acc.reshape, HoldCount: len(acc.holdReason), HoldReasons: slices.Clone(acc.holdReason),
		})
	}
	slices.SortFunc(out, func(a, b LayerSummaryDTO) int {
		return cmp.Or(cmp.Compare(a.Layer, b.Layer), cmp.Compare(a.Family, b.Family))
	})
	return out
}
