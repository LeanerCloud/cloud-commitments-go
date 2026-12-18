package ladder

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

// PlanInputDTO is the shared JSON form of a PlanInput, decoded by the CLI
// (`ladder plan`) and the MCP ladder plan tool. Monetary values are exact
// decimal or integer-fraction strings; ToPlanInput validates them.
type PlanInputDTO struct {
	TargetUSDPerHour *string            `json:"target_usd_per_hour,omitempty" jsonschema:"optional OD-equivalent USD/hr target decimal string"`
	Result           *AllocateResultDTO `json:"result" jsonschema:"Allocate output"`
	Tranches         *TrancheResultDTO  `json:"tranches" jsonschema:"BuildTranches output"`
	Scope            ScopeDTO           `json:"scope" jsonschema:"cloud provider and account identifier"`
	Now              string             `json:"now" jsonschema:"run wall-clock time as RFC3339 timestamp"`
	Baseline         BaselineInputDTO   `json:"baseline" jsonschema:"usage baseline summary"`
}

// BaselineInputDTO is the input form of a UsageBaseline. Unlike
// BaselineSummaryDTO every field is optional.
type BaselineInputDTO struct {
	LowWaterUSDPerHour       *string           `json:"low_water_usd_per_hour,omitempty" jsonschema:"low-water hourly on-demand usage floor decimal string"`
	StableUSDPerHour         *string           `json:"stable_usd_per_hour,omitempty" jsonschema:"estimated stable hourly usage after buffer fraction decimal string"`
	StableUSDPerHourByFamily map[string]string `json:"stable_usd_per_hour_by_family,omitempty" jsonschema:"stable hourly usage split by EC2 instance family, decimal strings"`
	Basis                    string            `json:"basis,omitempty" jsonschema:"total (default) or residual"`
	Percentile               float64           `json:"percentile,omitempty" jsonschema:"usage percentile used for low_water_usd_per_hour"`
	LookbackDays             int               `json:"lookback_days,omitempty" jsonschema:"historical lookback window in days"`
}

// AllocateResultDTO is the input form of an AllocateResult.
type AllocateResultDTO struct {
	NetExistingUSDPerHour string             `json:"net_existing_usd_per_hour" jsonschema:"net existing OD-equivalent commitment USD/hr decimal string"`
	Allocations           []AllocationDTO    `json:"allocations,omitempty" jsonschema:"per-layer sizing decisions"`
	Reshapes              []PlannedActionDTO `json:"reshapes,omitempty" jsonschema:"proposed buffer reshape actions"`
	Holds                 []PlannedActionDTO `json:"holds,omitempty" jsonschema:"informational hold actions"`
}

// AllocationDTO is the input form of an Allocation.
type AllocationDTO struct {
	OnDemandEquivalentUSDPerHour *string  `json:"on_demand_equivalent_usd_per_hour,omitempty" jsonschema:"optional OD-equivalent USD/hr decimal string"`
	Rate                         *string  `json:"rate,omitempty" jsonschema:"optional commitment rate (0, 1] decimal string"`
	Layer                        string   `json:"layer" jsonschema:"commitment layer (ec2-instance-sp, compute-sp, convertible-ri, azure-reservation, azure-savings-plan)"`
	Family                       string   `json:"family,omitempty" jsonschema:"instance family for ec2-instance-sp"`
	GapUSDPerHour                string   `json:"gap_usd_per_hour" jsonschema:"positive commitment USD/hr gap as exact decimal or rational string"`
	Rationale                    string   `json:"rationale" jsonschema:"non-empty audit rationale"`
	DataSources                  []string `json:"data_sources,omitempty" jsonschema:"data sources backing this allocation"`
}

// TrancheResultDTO is the input form of a TrancheResult.
type TrancheResultDTO struct {
	Tranches []TrancheDTO       `json:"tranches,omitempty" jsonschema:"scheduled tranches for this run"`
	Holds    []PlannedActionDTO `json:"holds,omitempty" jsonschema:"sub-minimum step holds"`
}

// ToPlanInput validates d and converts it to a PlanInput. It returns the
// first error found, with a path relative to the DTO root. Checks run in the
// order: now, target, baseline, result, tranches.
func (d *PlanInputDTO) ToPlanInput() (*PlanInput, error) {
	now, err := parseRFC3339("now", d.Now)
	if err != nil {
		return nil, err
	}
	target, err := parseBoundedRat("target_usd_per_hour", d.TargetUSDPerHour, ratNonNeg)
	if err != nil {
		return nil, err
	}
	baseline, err := d.Baseline.toUsageBaseline()
	if err != nil {
		return nil, err
	}
	if d.Result == nil {
		return nil, errors.New("result is required")
	}
	result, err := d.Result.toAllocateResult()
	if err != nil {
		return nil, err
	}
	if d.Tranches == nil {
		return nil, errors.New("tranches is required")
	}
	tranches, err := d.Tranches.toTrancheResult()
	if err != nil {
		return nil, err
	}
	return &PlanInput{
		Target:   target,
		Result:   result,
		Tranches: tranches,
		Scope:    Scope{Provider: common.ProviderType(d.Scope.Provider), AccountID: d.Scope.AccountID},
		Now:      now,
		Baseline: baseline,
	}, nil
}

func (b *BaselineInputDTO) toUsageBaseline() (UsageBaseline, error) {
	if b.LookbackDays < 0 {
		return UsageBaseline{}, fmt.Errorf("baseline.lookback_days %d must be >= 0", b.LookbackDays)
	}
	if math.IsNaN(b.Percentile) || math.IsInf(b.Percentile, 0) || b.Percentile < 0 || b.Percentile > 100 {
		return UsageBaseline{}, fmt.Errorf("baseline.percentile %g must be finite and in [0, 100]", b.Percentile)
	}
	lowWater, err := parseNonNegFloat("baseline.low_water_usd_per_hour", b.LowWaterUSDPerHour)
	if err != nil {
		return UsageBaseline{}, err
	}
	stable, err := parseNonNegFloat("baseline.stable_usd_per_hour", b.StableUSDPerHour)
	if err != nil {
		return UsageBaseline{}, err
	}
	byFamily, err := parseFamilyShares(b.StableUSDPerHourByFamily)
	if err != nil {
		return UsageBaseline{}, err
	}
	return UsageBaseline{
		LowWaterUSDPerHour:       lowWater,
		StableUSDPerHour:         stable,
		StableUSDPerHourByFamily: byFamily,
		Basis:                    BaselineBasis(b.Basis),
		LookbackDays:             b.LookbackDays,
		Percentile:               b.Percentile,
	}, nil
}

func parseFamilyShares(src map[string]string) (map[string]float64, error) {
	if len(src) == 0 {
		return nil, nil
	}
	out := make(map[string]float64, len(src))
	for _, family := range slices.Sorted(maps.Keys(src)) {
		if strings.TrimSpace(family) == "" {
			return nil, errors.New("baseline.stable_usd_per_hour_by_family contains empty family key")
		}
		v := src[family]
		f, err := parseNonNegFloat("baseline.stable_usd_per_hour_by_family["+family+"]", &v)
		if err != nil {
			return nil, err
		}
		out[family] = *f
	}
	return out, nil
}

func (r *AllocateResultDTO) toAllocateResult() (*AllocateResult, error) {
	if r.NetExistingUSDPerHour == "" {
		return nil, errors.New("result.net_existing_usd_per_hour is required")
	}
	net, err := parseBoundedRat("result.net_existing_usd_per_hour", &r.NetExistingUSDPerHour, ratNonNeg)
	if err != nil {
		return nil, err
	}
	allocs, err := toAllocations(r.Allocations)
	if err != nil {
		return nil, err
	}
	reshapes, err := toPlannedActions("result.reshapes", r.Reshapes)
	if err != nil {
		return nil, err
	}
	holds, err := toPlannedActions("result.holds", r.Holds)
	if err != nil {
		return nil, err
	}
	return &AllocateResult{NetExistingUSDPerHour: net, Allocations: allocs, Reshapes: reshapes, Holds: holds}, nil
}

func toAllocations(src []AllocationDTO) ([]Allocation, error) {
	var out []Allocation
	for i := range src {
		a := &src[i]
		path := fmt.Sprintf("result.allocations[%d]", i)
		if a.GapUSDPerHour == "" {
			return nil, fmt.Errorf("%s.gap_usd_per_hour is required", path)
		}
		gap, err := parseBoundedRat(path+".gap_usd_per_hour", &a.GapUSDPerHour, ratPositive)
		if err != nil {
			return nil, err
		}
		od, err := parseBoundedRat(path+".on_demand_equivalent_usd_per_hour", a.OnDemandEquivalentUSDPerHour, ratNonNeg)
		if err != nil {
			return nil, err
		}
		rate, err := parseBoundedRat(path+".rate", a.Rate, ratRate)
		if err != nil {
			return nil, err
		}
		out = append(out, Allocation{
			Layer: LayerType(a.Layer), Family: a.Family, GapUSDPerHour: gap,
			OnDemandEquivalentUSDPerHour: od, Rate: rate, Rationale: a.Rationale, DataSources: a.DataSources,
		})
	}
	return out, nil
}

func toPlannedActions(path string, src []PlannedActionDTO) ([]PlannedAction, error) {
	var out []PlannedAction
	for i := range src {
		a := &src[i]
		amount, err := parseBoundedRat(fmt.Sprintf("%s[%d].amount_usd_per_hour", path, i), a.AmountUSDPerHour, ratAny)
		if err != nil {
			return nil, err
		}
		out = append(out, PlannedAction{
			Action: ActionType(a.Action), Layer: LayerType(a.Layer), Family: a.Family, AmountUSDPerHour: amount,
			Term: Term(a.Term), PaymentOption: PaymentOption(a.PaymentOption), Rationale: a.Rationale, DataSources: a.DataSources,
		})
	}
	return out, nil
}

func (t *TrancheResultDTO) toTrancheResult() (*TrancheResult, error) {
	var tranches []Tranche
	for i := range t.Tranches {
		tr, err := toTranche(i, &t.Tranches[i])
		if err != nil {
			return nil, err
		}
		tranches = append(tranches, tr)
	}
	holds, err := toPlannedActions("tranches.holds", t.Holds)
	if err != nil {
		return nil, err
	}
	return &TrancheResult{Tranches: tranches, Holds: holds}, nil
}

// toTranche stores amount and rate as RatString: downstream code re-parses
// them with big.Rat.SetString, which reads "010/3" as 8/3.
func toTranche(i int, d *TrancheDTO) (Tranche, error) {
	path := fmt.Sprintf("tranches.tranches[%d]", i)
	fireAfter, err := parseRFC3339(path+".fire_after", d.FireAfter)
	if err != nil {
		return Tranche{}, err
	}
	var firedAt *time.Time
	if d.FiredAt != nil {
		ts, tsErr := parseRFC3339(path+".fired_at", *d.FiredAt)
		if tsErr != nil {
			return Tranche{}, tsErr
		}
		firedAt = &ts
	}
	status, err := ParseTrancheStatus(d.Status)
	if err != nil {
		return Tranche{}, fmt.Errorf("%s.status: %w", path, err)
	}
	if d.AmountUSDPerHour == "" {
		return Tranche{}, fmt.Errorf("%s.amount_usd_per_hour is required", path)
	}
	amount, err := parseRat(path+".amount_usd_per_hour", d.AmountUSDPerHour)
	if err != nil {
		return Tranche{}, err
	}
	rate, err := parseBoundedRat(path+".commitment_rate", d.CommitmentRate, ratAny)
	if err != nil {
		return Tranche{}, err
	}
	tr := Tranche{
		ID: d.ID, RunID: d.RunID, StepIndex: d.StepIndex, Status: status, FireAfter: fireAfter, FiredAt: firedAt,
		AmountUSDPerHour: amount.RatString(), Layer: LayerType(d.Layer), Family: d.Family,
		Term: Term(d.Term), PaymentOption: PaymentOption(d.PaymentOption),
	}
	if rate != nil {
		tr.CommitmentRate = rate.RatString()
	}
	return tr, nil
}

func parseRFC3339(path, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("%s is required", path)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be RFC3339: %w", path, err)
	}
	return t, nil
}

// ratBound is a named range check for a parsed rational.
type ratBound struct {
	ok   func(*big.Rat) bool
	want string
}

var (
	ratAny      = ratBound{func(*big.Rat) bool { return true }, ""}
	ratNonNeg   = ratBound{func(r *big.Rat) bool { return r.Sign() >= 0 }, ">= 0"}
	ratPositive = ratBound{func(r *big.Rat) bool { return r.Sign() > 0 }, "> 0"}
	ratRate     = ratBound{func(r *big.Rat) bool { return r.Sign() > 0 && r.Cmp(big.NewRat(1, 1)) <= 0 }, "in (0, 1]"}
)

// parseBoundedRat parses an optional string (nil gives nil) and applies bound.
func parseBoundedRat(path string, s *string, bound ratBound) (*big.Rat, error) {
	if s == nil {
		return nil, nil
	}
	r, err := parseRat(path, *s)
	if err != nil {
		return nil, err
	}
	if !bound.ok(r) {
		return nil, fmt.Errorf("%s must be %s, got %s", path, bound.want, *s)
	}
	return r, nil
}

// parseNonNegFloat parses an optional decimal into a finite float64 >= 0.
func parseNonNegFloat(path string, s *string) (*float64, error) {
	if s == nil {
		return nil, nil
	}
	r, err := parseRat(path, *s)
	if err != nil {
		return nil, err
	}
	f, _ := r.Float64()
	if r.Sign() < 0 || math.IsInf(f, 0) {
		return nil, fmt.Errorf("%s must be a finite number >= 0, got %s", path, *s)
	}
	return &f, nil
}
