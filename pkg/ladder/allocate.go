package ladder

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"
)

// minAllocatableGapNum and minAllocatableGapDen define the smallest gap that
// triggers a new allocation as the exact rational 1/100 ($0.01/hr
// on-demand-equivalent). Gaps below this value result in a Hold with a
// rationale explaining that the target is already met. Expressed as an exact
// numerator/denominator pair (not a float64 literal) so the threshold used in
// comparisons is exactly one cent with no binary-float representation error.
const (
	minAllocatableGapNum = 1
	minAllocatableGapDen = 100
)

// minAllocatableGap returns the exact minimum allocatable gap threshold
// ($0.01/hr) as a *big.Rat.
func minAllocatableGap() *big.Rat {
	return big.NewRat(minAllocatableGapNum, minAllocatableGapDen)
}

// AllocationInput carries everything Allocate needs. All provider data must be
// pre-fetched by the caller; Allocate performs no I/O.
//
// Contract on LayerStates: for every LayerSpec in Layers, LayerStates must
// contain an entry whose ExistingUSDPerHour and ExpiringUSDPerHour are both
// non-nil. Providers must supply an explicit zero rather than a nil pointer
// when a field is genuinely zero; a nil pointer is treated as missing data
// and causes Allocate to return an error (fail loud: incomplete provider data
// aborts the run).
//
// Units (go#349): Baseline, LayerStates and the gap are on-demand-equivalent
// (OD) USD/hr. InFlight and everything Allocate returns as GapUSDPerHour are
// commitment USD/hr (what is actually bought). CommitmentRates bridges them.
//
// InFlight is the commitment already in flight for this config's scope: its
// scheduled (not-yet-fired) ladder tranches ONLY, each with the rate stored
// when it was planned. Fired/completed tranches are deliberately excluded
// because they are executed purchases already reflected in each layer's
// ExistingUSDPerHour; counting them here as well would double-subtract and
// under-purchase. Allocate converts each tranche back to OD (commitment /
// rate) before netting, so an OD figure and a commitment figure are never
// mixed. It is required non-nil (fail loud): callers must always explicitly
// account for in-flight commitment; pass an empty non-nil slice for none.
// Subtracting in-flight from the gap prevents new runs from re-planning
// commitment that is already scheduled. For a residual baseline InFlight
// must also cover active commitment not yet reflected in the observed series
// (see BaselineBasis).
//
// CommitmentRates holds, per layer, the commitment dollars needed per OD
// dollar covered for a NEW purchase (in (0, 1]). It is required non-nil and
// may be partial: a layer that would receive an allocation but has no rate is
// held with an explanation (never bought 1:1, never re-routed to another
// layer). A present value outside (0, 1] or non-finite is an error.
//
// DataSources lists the data feeds (e.g. "cost-explorer", "cloudwatch") used
// to derive the inputs. The slice is propagated verbatim to every Allocation
// and PlannedAction produced by Allocate so that approval emails and audit
// logs identify the source of each decision.
//
// Now must be set by the caller; Allocate never calls time.Now internally.
type AllocationInput struct {
	Now             time.Time
	LayerStates     map[LayerType]LayerState
	CommitmentRates map[LayerType]float64
	Layers          []LayerSpec
	DataSources     []string
	InFlight        []InFlightTranche
	Baseline        UsageBaseline
	Config          LadderConfig
}

// Allocation is a per-layer sizing decision produced by Allocate.
// GapUSDPerHour is the positive hourly COMMITMENT delta this layer should grow
// by (what is bought and stored in tranches); it equals
// OnDemandEquivalentUSDPerHour * Rate, exactly. The purchase boundary must
// round it DOWN to the provider's commitment precision, never up. Ramp and
// tranche logic (BuildTranches) converts Allocations into time-indexed
// purchase tranches.
type Allocation struct {
	Layer LayerType
	// Family is the instance family a family-bound commitment is bought for
	// (EC2 Instance Savings Plan). Empty means the allocation is not family
	// bound, which is every layer other than LayerEC2InstanceSP.
	Family        string
	GapUSDPerHour *big.Rat
	// OnDemandEquivalentUSDPerHour is the on-demand-priced usage this
	// commitment covers; the unit of target/existing/gap in plan displays.
	OnDemandEquivalentUSDPerHour *big.Rat
	// Rate is the commitment rate applied (commitment per OD dollar), in (0, 1].
	Rate        *big.Rat
	Rationale   string
	DataSources []string
}

// AllocateResult is the output of Allocate.
//
// Allocations may be accompanied by informational Holds (e.g. "buffer
// utilization unknown; reshape not evaluated", or a sub-minimum split amount
// that was skipped) and by Reshapes for under-utilized buffer layers.
// Reshapes are detected independently of the purchase gap, so they can appear
// alongside an early-exit Hold (baseline unavailable, target met). A run is a
// no-op if and only if Allocations and Reshapes are both empty (see IsNoOp);
// in that case Holds carries the explanation (baseline unavailable, gap below
// the minimum threshold, or every split amount below the minimum).
//
// NetExistingUSDPerHour is the net existing commitment E that Allocate sized
// the gap against: the sum over layers of ExistingUSDPerHour minus
// ExpiringUSDPerHour, in the same on-demand-equivalent USD/hr unit as the
// inputs. It is set on every successful result, including the hold-only
// early exits, so callers report the figure the engine used instead of
// recomputing a gross one from the layer states.
type AllocateResult struct {
	NetExistingUSDPerHour *big.Rat
	Allocations           []Allocation
	Reshapes              []PlannedAction
	Holds                 []PlannedAction
}

// IsNoOp reports whether the result proposes no state-changing actions:
// no allocations to purchase and no buffer reshapes. Informational Holds do
// not affect no-op status.
func (r *AllocateResult) IsNoOp() bool {
	return len(r.Allocations) == 0 && len(r.Reshapes) == 0
}

// Allocate determines how much new commitment to place on each layer for one
// ladder scope run. All monetary values are computed in exact *big.Rat
// arithmetic; float64 inputs are converted at the boundary via ratFromFloat.
//
// Steps (see inline comments):
//  1. Validate config, layers (enums + topology), and layer states, then
//     compute net existing commitment (reported on every result as
//     NetExistingUSDPerHour; an inconsistent snapshot is an error even when
//     the baseline is unavailable).
//  2. Detect under-utilized buffer layers (reshape, or informational hold
//     when utilization is unknown on a non-empty buffer layer). This runs
//     INDEPENDENTLY of the purchase gap: an over-committed account is exactly
//     when reshaping matters, so the early no-purchase exits below must not
//     mask it. Reshape detection needs only valid layer states.
//  3. Nil baseline -> Hold (explainable no-op, not an error), plus any
//     buffer maintenance from step 2.
//  4. Compute net existing per layer; derive gap (existing is not subtracted
//     from a residual baseline, which already excludes it; see BaselineBasis).
//  5. Gap < minimum threshold -> Hold with numbers in rationale, plus any
//     buffer maintenance from step 2.
//     A residual baseline with a partial target and existing commitment is
//     held (the gap needs the covered usage the residual excludes).
//  6. Split the OD gap across base, flex, and buffer roles, then convert each
//     allocation to commitment dollars with its layer's rate (a layer without
//     a rate is held, never bought 1:1).
//  7. Apply per-run spend cap (proportional scaling, in commitment dollars),
//     then drop sub-minimum allocations with an informational hold each
//     (never silently lost).
//  8. Truncate to MaxActionsPerRun: sort purchases by GapUSDPerHour descending,
//     keep the largest, emit one ActionHold per dropped action for auditability
//     (reshapes are always retained first; no truncated money action is silently lost).
func Allocate(in *AllocationInput) (*AllocateResult, error) {
	if in == nil {
		return nil, fmt.Errorf("allocation input must not be nil")
	}
	if err := validateAllocateInput(in); err != nil {
		return nil, err
	}
	nets, existingTotal, err := computeNetExisting(in.Layers, in.LayerStates)
	if err != nil {
		return nil, err
	}
	result, err := allocate(in, nets, existingTotal)
	if err != nil {
		return nil, err
	}
	result.NetExistingUSDPerHour = new(big.Rat).Set(existingTotal)
	return result, nil
}

// allocate runs steps 2-8 of Allocate on validated input. nets and
// existingTotal are the per-layer and total net existing commitment from
// computeNetExisting, computed by Allocate before any early exit so every
// result can report the E the gap is sized against.
func allocate(in *AllocationInput, nets map[LayerType]*big.Rat, existingTotal *big.Rat) (*AllocateResult, error) {
	rates, err := parseCommitmentRates(in.CommitmentRates)
	if err != nil {
		return nil, err
	}
	inFlightByLayer, inFlight, err := inFlightToOD(in.Layers, in.InFlight)
	if err != nil {
		return nil, err
	}
	reshapes, maintHolds := detectReshapes(in.Layers, in.LayerStates, in.Config.BufferUtilizationThresholdPct, in.DataSources)
	if in.Baseline.LowWaterUSDPerHour == nil {
		return withMaintenance(baselineUnavailableHold(in), reshapes, maintHolds), nil
	}
	lowWater, target, err := computeBaselineAndTarget(in)
	if err != nil {
		return nil, err
	}
	// gap = min(target-E, lowWater-E) - inFlight, where E is zero for a
	// residual baseline: its series already excludes existing coverage, so
	// subtracting E again would under-buy and falsely report the target met
	// (go#282; see BaselineBasis).
	// The two-arm min is defensive: it guards against future target derivations
	// exceeding the observed floor (today target<=lowWater always holds because
	// TargetCoveragePct is validated to be <=100). Subtracting inFlight nets
	// out scheduled-only tranches that are already en route so repeated runs
	// on the same day do not re-plan commitment that is already in flight.
	// Only scheduled (not-yet-fired) tranches are netted here; fired tranches
	// are already reflected in existingTotal (E), so netting them too would
	// double-count and under-commit.
	gapExisting, gapNets := existingForBasis(in.Baseline.Basis, nets, existingTotal)
	preInflightGap := minRat(new(big.Rat).Sub(target, gapExisting), new(big.Rat).Sub(lowWater, gapExisting))
	gap := new(big.Rat).Sub(preInflightGap, inFlight)
	if gap.Cmp(minAllocatableGap()) < 0 {
		return withMaintenance(gapBelowMinHold(gap, lowWater, target, existingTotal, inFlight, in), reshapes, maintHolds), nil
	}
	if hold := residualPartialTargetHold(in, lowWater, gap); hold != nil {
		return withMaintenance(hold, reshapes, maintHolds), nil
	}
	return buildResult(in, lowWater, target, existingTotal, gap, gapNets, inFlightByLayer, rates, reshapes, maintHolds)
}

// withMaintenance merges independently detected buffer maintenance actions
// (reshapes and their informational holds) into an early-exit hold result so
// a no-purchase run never masks needed buffer reshaping.
func withMaintenance(result *AllocateResult, reshapes, maintHolds []PlannedAction) *AllocateResult {
	result.Reshapes = append(result.Reshapes, reshapes...)
	result.Holds = append(result.Holds, maintHolds...)
	return result
}

// ratFromFloat converts v to *big.Rat, rejecting NaN, Inf, and negative values.
// The name parameter is embedded in the error message so callers can identify
// which field triggered the rejection.
func ratFromFloat(name string, v float64) (*big.Rat, error) {
	if math.IsNaN(v) {
		return nil, fmt.Errorf("%s: NaN is not a valid monetary value", name)
	}
	if math.IsInf(v, 0) {
		return nil, fmt.Errorf("%s: Inf is not a valid monetary value", name)
	}
	if v < 0 {
		return nil, fmt.Errorf("%s: negative value %g is not allowed", name, v)
	}
	return new(big.Rat).SetFloat64(v), nil
}

// minRat returns the smaller of a and b without modifying either.
func minRat(a, b *big.Rat) *big.Rat {
	if a.Cmp(b) <= 0 {
		return a
	}
	return b
}

// fmtRatUSD renders r as a fixed-4-decimal USD/hr string for use in rationales.
// Using 4 decimal places rather than 2 to preserve meaningful precision for
// small gap values.
func fmtRatUSD(r *big.Rat) string {
	f, _ := r.Float64()
	return fmt.Sprintf("$%.4f/hr", f)
}

// validateAllocateInput validates the config, layer list, layer states, and
// the required in-flight commitment figure. Returns the first error encountered.
func validateAllocateInput(in *AllocationInput) error {
	if in.InFlight == nil {
		return fmt.Errorf("InFlight must not be nil: callers must always supply the in-flight commitment; pass an empty slice when there is none")
	}
	if in.CommitmentRates == nil {
		return fmt.Errorf("CommitmentRates must not be nil: callers must always supply commitment rates (a layer without one is held, never bought 1:1)")
	}
	if err := in.Config.Validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := in.Baseline.Basis.Validate(); err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	fs, err := parseFamilySplit(in.Baseline)
	if err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	if len(in.Layers) == 0 {
		return fmt.Errorf("layers must not be empty")
	}
	if err := validateLayers(in.Layers); err != nil {
		return fmt.Errorf("layers: %w", err)
	}
	if err := fs.validateTopology(in.Layers); err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	if err := validateLayerStates(in.Layers, in.LayerStates); err != nil {
		return fmt.Errorf("layer_states: %w", err)
	}
	return nil
}

// validateLayers checks the layer list for structural consistency:
//   - every layer type and role is a recognized enum value
//   - no duplicate layer types across specs
//   - exactly one RoleFlex layer
//   - at most one RoleBase layer and at most one RoleBuffer layer
//   - the only permitted multi-role layer is the base+buffer merge (Azure
//     reservation shape); RoleFlex must not share a layer with any other role
func validateLayers(layers []LayerSpec) error {
	if err := validateLayerUniqueness(layers); err != nil {
		return err
	}
	var flexCount, baseCount, bufferCount int
	for _, ls := range layers {
		if err := validateLayerEnums(ls); err != nil {
			return err
		}
		if err := validateLayerRoleCombo(ls); err != nil {
			return err
		}
		if slices.Contains(ls.Roles, RoleFlex) {
			flexCount++
		}
		if slices.Contains(ls.Roles, RoleBase) {
			baseCount++
		}
		if slices.Contains(ls.Roles, RoleBuffer) {
			bufferCount++
		}
	}
	return validateRoleCounts(flexCount, baseCount, bufferCount)
}

// validateLayerUniqueness rejects duplicate LayerTypes across specs: a layer
// appearing twice would double-count its state and produce ambiguous
// allocations.
func validateLayerUniqueness(layers []LayerSpec) error {
	seen := make(map[LayerType]bool, len(layers))
	for _, ls := range layers {
		if seen[ls.Type] {
			return fmt.Errorf("duplicate layer type %q", ls.Type)
		}
		seen[ls.Type] = true
	}
	return nil
}

// validateLayerEnums rejects unknown layer types and roles. A typo'd role
// would otherwise pass silently: the layer's commitments still count toward
// existing coverage but the layer could never receive an allocation, a
// silent degradation of the plan.
func validateLayerEnums(ls LayerSpec) error {
	if err := ls.Type.Validate(); err != nil {
		return fmt.Errorf("layer type: %w", err)
	}
	for _, r := range ls.Roles {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("layer %q: role: %w", ls.Type, err)
		}
	}
	return nil
}

// validateLayerRoleCombo permits single-role layers and the base+buffer merge
// only. RoleFlex combined with any other role (including all three roles on
// one layer) is rejected: no provider topology merges flex with base or
// buffer, so such a spec indicates a provider implementation bug.
func validateLayerRoleCombo(ls LayerSpec) error {
	if slices.Contains(ls.Roles, RoleFlex) &&
		(slices.Contains(ls.Roles, RoleBase) || slices.Contains(ls.Roles, RoleBuffer)) {
		return fmt.Errorf("layer %q: %s role must not be combined with other roles (only the %s+%s merge is allowed)",
			ls.Type, RoleFlex, RoleBase, RoleBuffer)
	}
	return nil
}

// validateRoleCounts enforces the per-role cardinality rules across the
// whole layer list.
func validateRoleCounts(flexCount, baseCount, bufferCount int) error {
	if flexCount != 1 {
		return fmt.Errorf("exactly one %s layer required, got %d", RoleFlex, flexCount)
	}
	if baseCount > 1 {
		return fmt.Errorf("at most one %s layer allowed, got %d", RoleBase, baseCount)
	}
	if bufferCount > 1 {
		return fmt.Errorf("at most one %s layer allowed, got %d", RoleBuffer, bufferCount)
	}
	return nil
}

// validateLayerStates requires every layer in layers to have an entry in states
// with non-nil ExistingUSDPerHour and ExpiringUSDPerHour. Nil pointers are
// treated as missing data (fail loud: providers must supply explicit zeros).
// A non-nil UtilizationPct must be finite and within [0, 100].
func validateLayerStates(layers []LayerSpec, states map[LayerType]LayerState) error {
	for _, ls := range layers {
		st, ok := states[ls.Type]
		if !ok {
			return fmt.Errorf("layer %q: missing state entry (provider data incomplete)", ls.Type)
		}
		if st.ExistingUSDPerHour == nil {
			return fmt.Errorf("layer %q: ExistingUSDPerHour is nil; provider must supply explicit zero if none", ls.Type)
		}
		if st.ExpiringUSDPerHour == nil {
			return fmt.Errorf("layer %q: ExpiringUSDPerHour is nil; provider must supply explicit zero if none", ls.Type)
		}
		if err := validateUtilizationPct(ls.Type, st.UtilizationPct); err != nil {
			return err
		}
	}
	return validateNoUnknownStateKeys(layers, states)
}

// validateNoUnknownStateKeys rejects LayerStates entries whose key is not in
// the supported layer list. Such entries would be silently excluded from
// existing-coverage accounting, understating E and OVERSTATING the purchase
// gap (a money-path bug, not a tolerable extra).
func validateNoUnknownStateKeys(layers []LayerSpec, states map[LayerType]LayerState) error {
	known := make(map[LayerType]bool, len(layers))
	for _, ls := range layers {
		known[ls.Type] = true
	}
	for key := range states {
		if !known[key] {
			return fmt.Errorf("layer_states contains unknown layer %q not present in the supported layers; its commitments would be excluded from coverage accounting", key)
		}
	}
	return nil
}

// validateUtilizationPct rejects non-finite (NaN/Inf) or out-of-range
// utilization percentages. A NaN would otherwise compare false against the
// reshape threshold and silently skip reshape detection; that is a data bug
// that must abort the run, not degrade it. nil means "not measured" and is
// valid (handled downstream with an informational hold).
func validateUtilizationPct(layer LayerType, pct *float64) error {
	if pct == nil {
		return nil
	}
	if math.IsNaN(*pct) || math.IsInf(*pct, 0) {
		return fmt.Errorf("layer %q: UtilizationPct must be finite, got %g", layer, *pct)
	}
	if *pct < 0 || *pct > 100 {
		return fmt.Errorf("layer %q: UtilizationPct %g must be in [0, 100]", layer, *pct)
	}
	return nil
}

// findLayerForRole returns the first LayerType that carries the given role.
func findLayerForRole(layers []LayerSpec, role LayerRole) (LayerType, bool) {
	for _, ls := range layers {
		if slices.Contains(ls.Roles, role) {
			return ls.Type, true
		}
	}
	return "", false
}

// computeNetExisting converts all layer states to exact *big.Rat values and
// returns each layer's net (existing - expiring) plus the grand total. A
// layer whose expiring amount exceeds its existing amount is an inconsistent
// provider snapshot (expiring is defined as a share of existing) and aborts
// the run with an explicit error rather than being silently clamped.
func computeNetExisting(layers []LayerSpec, states map[LayerType]LayerState) (map[LayerType]*big.Rat, *big.Rat, error) {
	total := new(big.Rat)
	nets := make(map[LayerType]*big.Rat, len(layers))
	for _, ls := range layers {
		st := states[ls.Type]
		existing, err := ratFromFloat(string(ls.Type)+".ExistingUSDPerHour", *st.ExistingUSDPerHour)
		if err != nil {
			return nil, nil, err
		}
		expiring, err := ratFromFloat(string(ls.Type)+".ExpiringUSDPerHour", *st.ExpiringUSDPerHour)
		if err != nil {
			return nil, nil, err
		}
		net := new(big.Rat).Sub(existing, expiring)
		if net.Sign() < 0 {
			return nil, nil, fmt.Errorf("%s: ExpiringUSDPerHour (%s) exceeds ExistingUSDPerHour (%s); inconsistent provider snapshot",
				ls.Type, fmtRatUSD(expiring), fmtRatUSD(existing))
		}
		nets[ls.Type] = net
		total.Add(total, net)
	}
	return nets, total, nil
}

// computeBaselineAndTarget derives the low-water baseline and the coverage
// target (low-water * TargetCoveragePct / 100) as exact *big.Rat values.
// Returns an error if the float64 inputs are invalid (NaN, Inf, or negative).
func computeBaselineAndTarget(in *AllocationInput) (lowWater, target *big.Rat, err error) {
	lowWater, err = ratFromFloat("low_water_usd_per_hour", *in.Baseline.LowWaterUSDPerHour)
	if err != nil {
		return nil, nil, err
	}
	pct, err := ratFromFloat("target_coverage_pct", in.Config.TargetCoveragePct)
	if err != nil {
		return nil, nil, err
	}
	hundred := new(big.Rat).SetInt64(100)
	target = new(big.Rat).Mul(lowWater, new(big.Rat).Quo(pct, hundred))
	return lowWater, target, nil
}

// baselineUnavailableHold returns a Hold result explaining that the baseline
// could not be computed. This is a designed in-band no-op, not a silent fallback.
func baselineUnavailableHold(in *AllocationInput) *AllocateResult {
	flexLayer, _ := findLayerForRole(in.Layers, RoleFlex)
	return &AllocateResult{
		Holds: []PlannedAction{
			{
				Action:      ActionHold,
				Layer:       flexLayer,
				Rationale:   "baseline unavailable: LowWaterUSDPerHour is nil; cannot compute allocation gap",
				DataSources: in.DataSources,
			},
		},
	}
}

// gapBelowMinHold returns a Hold result explaining that the target is already
// met (accounting for in-flight commitment). Concrete numbers (low-water,
// target %, existing, in-flight, gap) are embedded in the rationale so
// operators can distinguish "gap closed by prior commitment" from "truly met".
func gapBelowMinHold(gap, lowWater, target, existingTotal, inFlight *big.Rat, in *AllocationInput) *AllocateResult {
	flexLayer, _ := findLayerForRole(in.Layers, RoleFlex)
	rationale := fmt.Sprintf(
		"target already met: low_water=%s, target=%.2f%%, existing=%s, in_flight=%s, target_od=%s, gap=%s < min_allocatable=%s%s",
		fmtRatUSD(lowWater), in.Config.TargetCoveragePct, fmtRatUSD(existingTotal), fmtRatUSD(inFlight),
		fmtRatUSD(target), fmtRatUSD(gap), fmtRatUSD(minAllocatableGap()), basisNote(in.Baseline.Basis),
	)
	return &AllocateResult{
		Holds: []PlannedAction{
			{
				Action:      ActionHold,
				Layer:       flexLayer,
				Rationale:   rationale,
				DataSources: in.DataSources,
			},
		},
	}
}

// buildResult assembles the full AllocateResult after the gap has been
// confirmed to exceed the minimum threshold. Buffer maintenance actions
// (reshapes and their informational holds) are detected by the caller,
// independently of the gap, and merged here.
func buildResult(in *AllocationInput, lowWater, target, existingTotal, gap *big.Rat, nets, inFlight, rates map[LayerType]*big.Rat, reshapes, maintHolds []PlannedAction) (*AllocateResult, error) {
	allocs, err := splitGap(in, gap, nets, inFlight, lowWater, target, existingTotal)
	if err != nil {
		return nil, err
	}
	allocs, reshapeHolds := holdReshapedBufferAllocations(allocs, reshapes, in.Layers, in.DataSources)
	allocs, rateHolds := convertAllocations(allocs, rates, in.DataSources)
	allocs, capApplied, err := applyCapGuardrail(allocs, in.Config.MaxHourlyCommitPerRun)
	if err != nil {
		return nil, err
	}
	allocs, skipHolds := dropSubMinimumAllocations(allocs, in.DataSources, capApplied)
	allocs, reshapes, truncHolds := truncateToMaxActions(allocs, reshapes, in.Config.MaxActionsPerRun, in.LayerStates, in.DataSources)
	holds := make([]PlannedAction, 0, len(maintHolds)+len(reshapeHolds)+len(rateHolds)+len(skipHolds)+len(truncHolds))
	holds = append(holds, maintHolds...)
	holds = append(holds, reshapeHolds...)
	holds = append(holds, rateHolds...)
	holds = append(holds, skipHolds...)
	holds = append(holds, truncHolds...)
	return &AllocateResult{
		Allocations: allocs,
		Reshapes:    reshapes,
		Holds:       holds,
	}, nil
}

// holdReshapedBufferAllocations turns the purchase for a buffer layer into an
// informational Hold when the same run recommends reshaping that layer:
// buying more of an under-utilized layer contradicts the reshape. Only
// buffer-only layers are held; a layer that also carries the base role
// (the merged Azure reservation) keeps its allocation because it is not purely
// a buffer purchase. Must run before convertAllocations, while only
// OnDemandEquivalentUSDPerHour is populated.
func holdReshapedBufferAllocations(allocs []Allocation, reshapes []PlannedAction, layers []LayerSpec, dataSources []string) ([]Allocation, []PlannedAction) {
	if len(reshapes) == 0 {
		return allocs, nil
	}
	bufferOnly := make(map[LayerType]bool, len(layers))
	for _, ls := range layers {
		bufferOnly[ls.Type] = slices.Contains(ls.Roles, RoleBuffer) && !slices.Contains(ls.Roles, RoleBase)
	}
	reshaped := make(map[LayerType]bool, len(reshapes))
	for i := range reshapes {
		reshaped[reshapes[i].Layer] = bufferOnly[reshapes[i].Layer]
	}
	var kept []Allocation
	var holds []PlannedAction
	for _, a := range allocs {
		if !reshaped[a.Layer] {
			kept = append(kept, a)
			continue
		}
		holds = append(holds, PlannedAction{
			Action: ActionHold,
			Layer:  a.Layer,
			Rationale: fmt.Sprintf("buffer purchase of %s on layer %s withheld: the layer has a pending reshape recommendation, so buying more of an under-utilized layer is deferred",
				fmtRatUSD(a.OnDemandEquivalentUSDPerHour), a.Layer),
			DataSources: dataSources,
		})
	}
	return kept, holds
}

// dropSubMinimumAllocations removes allocations whose amount fell below the
// minimum allocatable threshold after splitting and cap scaling, emitting an
// informational Hold for each so the skipped amount is never silently lost.
// When capApplied is non-nil, the hold explicitly names max_hourly_commit_per_run.
// Amounts exactly at the threshold are kept.
func dropSubMinimumAllocations(allocs []Allocation, dataSources []string, capApplied *big.Rat) ([]Allocation, []PlannedAction) {
	minGap := minAllocatableGap()
	var kept []Allocation
	var holds []PlannedAction
	for _, a := range allocs {
		if a.GapUSDPerHour.Cmp(minGap) < 0 {
			holds = append(holds, PlannedAction{
				Action:      ActionHold,
				Layer:       a.Layer,
				Family:      a.Family,
				Rationale:   subMinimumHoldRationale(a, minGap, capApplied),
				DataSources: dataSources,
			})
			continue
		}
		kept = append(kept, a)
	}
	return kept, holds
}

func subMinimumHoldRationale(a Allocation, minGap, capApplied *big.Rat) string {
	if capApplied != nil {
		return fmt.Sprintf(
			"allocation of %s on %s is below minimum allocatable amount; skipped (minimum %s; capped by max_hourly_commit_per_run=%s)",
			fmtRatUSD(a.GapUSDPerHour), keyOf(a.Layer, a.Family), fmtRatUSD(minGap), fmtRatUSD(capApplied),
		)
	}
	return fmt.Sprintf(
		"allocation of %s on %s is below minimum allocatable amount; skipped (minimum %s)",
		fmtRatUSD(a.GapUSDPerHour), keyOf(a.Layer, a.Family), fmtRatUSD(minGap),
	)
}

// truncateToMaxActions deterministically reduces allocs and reshapes to at
// most max total actions. Reshapes are preferred over purchases (they are
// risk-reducing with no new spend). Among purchases, the largest GapUSDPerHour
// are kept; the smallest are dropped. Every dropped action is returned as an
// ActionHold so no money action is silently lost.
//
// Priority rules (per Q-TRUNC):
//  1. Reshapes are always retained first. If reshapes alone exceed max,
//     keep the most urgent (lowest utilization in layerStates; nil = treated
//     as 100 so it is deprioritized), hold the rest.
//  2. Remaining slots (max - len(reshapes)) go to purchases sorted by
//     GapUSDPerHour descending; ties broken by layer name for stable ordering.
func truncateToMaxActions(
	allocs []Allocation,
	reshapes []PlannedAction,
	maxActions int,
	layerStates map[LayerType]LayerState,
	dataSources []string,
) (allocsOut []Allocation, reshapesOut, holdsOut []PlannedAction) {
	if len(allocs)+len(reshapes) <= maxActions {
		return allocs, reshapes, nil
	}
	// Case: reshapes alone fill or exceed the cap. Every dropped purchase must
	// still leave an audit Hold (Q-TRUNC), so ALL allocations are converted to
	// holds here via purchaseCap 0; none is silently discarded.
	//
	// INVARIANT: this branch is currently unreachable in production.
	// validateRoleCounts caps buffer layers at 1 (so at most one reshape) and
	// MaxActionsPerRun is validated > 0, so len(reshapes) < maxActions always
	// holds. truncateReshapes' utilization sort and layerUtilPctOrMax's
	// nil->100 path are therefore defensive-only, kept for future multi-buffer
	// topologies.
	if len(reshapes) >= maxActions {
		keptReshapes, reshapeHolds := truncateReshapes(reshapes, maxActions, layerStates, dataSources)
		_, allocHolds := truncatePurchases(allocs, 0, maxActions, dataSources)
		return nil, keptReshapes, append(allocHolds, reshapeHolds...)
	}
	// Normal case: reshapes fit; truncate the lowest-gap purchases.
	purchaseCap := maxActions - len(reshapes)
	kept, holds := truncatePurchases(allocs, purchaseCap, maxActions, dataSources)
	return kept, reshapes, holds
}

// truncateReshapes keeps the most urgent (lowest utilization) reshapes up to
// maxActions, emitting an ActionHold for each dropped one. Split from
// truncateToMaxActions to keep cyclomatic complexity within the project limit.
func truncateReshapes(reshapes []PlannedAction, maxActions int, layerStates map[LayerType]LayerState, dataSources []string) (kept, holds []PlannedAction) {
	sorted := make([]PlannedAction, len(reshapes))
	copy(sorted, reshapes)
	slices.SortStableFunc(sorted, func(a, b PlannedAction) int {
		au := layerUtilPctOrMax(layerStates, a.Layer)
		bu := layerUtilPctOrMax(layerStates, b.Layer)
		if au < bu {
			return -1
		}
		if au > bu {
			return 1
		}
		if a.Layer < b.Layer {
			return -1
		}
		if a.Layer > b.Layer {
			return 1
		}
		return 0
	})
	holds = make([]PlannedAction, 0, len(sorted)-maxActions)
	for i := range sorted[maxActions:] {
		r := &sorted[maxActions+i]
		holds = append(holds, PlannedAction{
			Action:      ActionHold,
			Layer:       r.Layer,
			Rationale:   fmt.Sprintf("deferred to a later run: max_actions_per_run=%d reached (dropped reshape on %s)", maxActions, r.Layer),
			DataSources: dataSources,
		})
	}
	return sorted[:maxActions], holds
}

// truncatePurchases keeps the largest-GapUSDPerHour allocations up to
// purchaseCap, emitting an ActionHold for each dropped one. Split from
// truncateToMaxActions to keep cyclomatic complexity within the project limit.
func truncatePurchases(allocs []Allocation, purchaseCap, maxActions int, dataSources []string) ([]Allocation, []PlannedAction) {
	sorted := make([]Allocation, len(allocs))
	copy(sorted, allocs)
	slices.SortStableFunc(sorted, func(a, b Allocation) int {
		// Descending by GapUSDPerHour (largest first).
		cmp := b.GapUSDPerHour.Cmp(a.GapUSDPerHour)
		if cmp != 0 {
			return cmp
		}
		// Stable tie-break by layer name, then family.
		if a.Layer < b.Layer {
			return -1
		}
		if a.Layer > b.Layer {
			return 1
		}
		return strings.Compare(a.Family, b.Family)
	})
	holds := make([]PlannedAction, 0, len(sorted)-purchaseCap)
	for _, a := range sorted[purchaseCap:] {
		holds = append(holds, PlannedAction{
			Action: ActionHold,
			Layer:  a.Layer,
			Family: a.Family,
			Rationale: fmt.Sprintf(
				"deferred to a later run: max_actions_per_run=%d reached (dropped %s on %s)",
				maxActions, fmtRatUSD(a.GapUSDPerHour), keyOf(a.Layer, a.Family),
			),
			DataSources: dataSources,
		})
	}
	return sorted[:purchaseCap], holds
}

// layerUtilPctOrMax returns the UtilizationPct for the given layer from
// layerStates, or 100 when absent or nil. Treating unknown utilization as
// 100 (fully healthy) deprioritizes it when sorting reshapes by urgency,
// so confirmed low-utilization layers are retained over unmeasured ones.
func layerUtilPctOrMax(states map[LayerType]LayerState, layer LayerType) float64 {
	if st, ok := states[layer]; ok && st.UtilizationPct != nil {
		return *st.UtilizationPct
	}
	return 100
}

// splitGap distributes gap across the base, buffer, and flex roles. It handles
// the Azure merged-layer case where a single layer carries both RoleBase and
// RoleBuffer. When BufferFraction > 0 but no layer carries RoleBuffer, it
// returns an explicit error rather than emitting an allocation aimed at a
// nonexistent layer (fail loud: a purchase directive must always name a real
// layer). BufferFraction == 0 with no buffer layer is valid: the buffer gap is
// zero and nothing is allocated to it.
func splitGap(in *AllocationInput, gap *big.Rat, nets, inFlight map[LayerType]*big.Rat, lowWater, target, existingTotal *big.Rat) ([]Allocation, error) {
	bufferFracRat, err := ratFromFloat("buffer_fraction", in.Config.BufferFraction)
	if err != nil {
		return nil, err
	}
	bufferGap := new(big.Rat).Mul(gap, bufferFracRat)
	coreGap := new(big.Rat).Sub(gap, bufferGap)

	flexLayer, _ := findLayerForRole(in.Layers, RoleFlex)
	baseLayer, hasBase := findLayerForRole(in.Layers, RoleBase)
	bufferLayer, hasBuffer := findLayerForRole(in.Layers, RoleBuffer)
	if bufferGap.Sign() > 0 && !hasBuffer {
		return nil, fmt.Errorf("buffer_fraction %g > 0 but no buffer-role layer configured", in.Config.BufferFraction)
	}

	baseGap, baseNote, err := computeBaseGap(coreGap, hasBase, in.Baseline, baseLayer, nets, inFlight)
	if err != nil {
		return nil, err
	}
	family, baseGap, baseNote, err := applyFamilySplit(in, hasBase, baseLayer, nets, baseGap, baseNote)
	if err != nil {
		return nil, err
	}
	flexGap := new(big.Rat).Sub(coreGap, baseGap)

	ctx := allocationContext{
		family:      family,
		lowWater:    lowWater,
		target:      target,
		existing:    existingTotal,
		gap:         gap,
		baseNote:    baseNote,
		basisNote:   basisNote(in.Baseline.Basis),
		dataSources: in.DataSources,
		cfg:         in.Config,
	}
	return assembleAllocations(&ctx, baseGap, flexGap, bufferGap, baseLayer, flexLayer, bufferLayer, hasBase), nil
}

// allocationContext bundles shared values passed to assembleAllocations so the
// signature stays within a readable parameter count.
type allocationContext struct {
	// family is the per-family split of the stable base; nil when absent.
	family      *familySplit
	lowWater    *big.Rat
	target      *big.Rat
	existing    *big.Rat
	gap         *big.Rat
	baseNote    string
	basisNote   string
	dataSources []string
	cfg         LadderConfig
}

// computeBaseGap determines how much of the core gap should be directed to the
// base layer. When there is no base layer, or the stable baseline is unknown,
// the entire core gap routes to flex (explainable degradation: flex covers
// everything base covers, at a slightly lower discount). The two conditions
// produce distinct rationale notes so the approval email states the actual
// reason.
func computeBaseGap(coreGap *big.Rat, hasBase bool, baseline UsageBaseline, baseLayer LayerType, nets, inFlight map[LayerType]*big.Rat) (*big.Rat, string, error) {
	if !hasBase {
		return new(big.Rat), "no base layer configured; routing all core gap to flex", nil
	}
	if baseline.StableUSDPerHour == nil {
		return new(big.Rat), "stable usage unknown; routing all core gap to flex", nil
	}
	stableRat, err := ratFromFloat("stable_usd_per_hour", *baseline.StableUSDPerHour)
	if err != nil {
		return nil, "", err
	}
	existingBaseNet := nets[baseLayer]
	if existingBaseNet == nil {
		existingBaseNet = new(big.Rat)
	}
	// In-flight base tranches (OD) count toward the stable level too, or the
	// base layer could be allocated past stable while earlier tranches wait.
	stableLeft := new(big.Rat).Sub(stableRat, existingBaseNet)
	if f := inFlight[baseLayer]; f != nil {
		stableLeft.Sub(stableLeft, f)
	}
	if stableLeft.Sign() < 0 {
		stableLeft = new(big.Rat) // already at or above stable level
	}
	if coreGap.Cmp(stableLeft) <= 0 {
		return new(big.Rat).Set(coreGap), "", nil
	}
	return new(big.Rat).Set(stableLeft), "", nil
}

// assembleAllocations builds the Allocation slice, handling the Azure
// merged-layer case (same layer carries both RoleBase and RoleBuffer).
func assembleAllocations(ctx *allocationContext, baseGap, flexGap, bufferGap *big.Rat, baseLayer, flexLayer, bufferLayer LayerType, hasBase bool) []Allocation {
	var allocs []Allocation
	azureMerge := hasBase && bufferLayer == baseLayer

	if azureMerge {
		mergedGap := new(big.Rat).Add(baseGap, bufferGap)
		if mergedGap.Sign() > 0 {
			// The base routing note (e.g. "stable usage unknown") explains why
			// the BASE share is zero; it belongs on the flex allocation that
			// received the rerouted core gap, never on the merged base+buffer
			// allocation. When baseGap > 0 the note is empty anyway.
			allocs = append(allocs, mkAllocation(ctx, bufferLayer, mergedGap, "base+buffer", ""))
		}
	} else {
		if hasBase && baseGap.Sign() > 0 {
			allocs = append(allocs, baseAllocations(ctx, baseLayer, baseGap)...)
		}
		if bufferGap.Sign() > 0 {
			allocs = append(allocs, mkAllocation(ctx, bufferLayer, bufferGap, "buffer", ""))
		}
	}
	if flexGap.Sign() > 0 {
		allocs = append(allocs, mkAllocation(ctx, flexLayer, flexGap, "flex", flexRoutingNote(ctx.baseNote, hasBase, baseGap)))
	}
	return allocs
}

// flexRoutingNote propagates the base routing note to the flex allocation when
// the base gap is zero or no base layer exists (e.g. "stable usage unknown;
// routing all core gap to flex"). Returns "" when the note does not apply.
// Split out of assembleAllocations to keep its cyclomatic complexity within
// the pre-commit hook limit.
func flexRoutingNote(baseNote string, hasBase bool, baseGap *big.Rat) string {
	if baseNote != "" && (!hasBase || baseGap.Sign() == 0) {
		return baseNote
	}
	return ""
}

// mkAllocation constructs a single OD-sized Allocation (commitment amount and
// rate are set by convertAllocations) with a self-explanatory rationale that
// embeds the concrete numbers used in the decision.
func mkAllocation(ctx *allocationContext, layer LayerType, layerGap *big.Rat, role, extraNote string) Allocation {
	detail := ""
	if extraNote != "" {
		detail = "; " + extraNote
	}
	rationale := fmt.Sprintf(
		"%s layer: low_water=%s, target=%.2f%%, existing=%s, target_od=%s, total_gap=%s, %s_gap=%s, buffer_fraction=%.2f%s%s",
		role,
		fmtRatUSD(ctx.lowWater),
		ctx.cfg.TargetCoveragePct,
		fmtRatUSD(ctx.existing),
		fmtRatUSD(ctx.target),
		fmtRatUSD(ctx.gap),
		role,
		fmtRatUSD(layerGap),
		ctx.cfg.BufferFraction,
		detail,
		ctx.basisNote,
	)
	return Allocation{
		Layer:                        layer,
		OnDemandEquivalentUSDPerHour: layerGap,
		Rationale:                    rationale,
		DataSources:                  ctx.dataSources,
	}
}

// applyCapGuardrail scales all allocations proportionally when the total
// commitment exceeds Config.MaxHourlyCommitPerRun (commitment USD/hr). Returns
// the original slice and a nil cap when no cap is configured or the total is
// within the cap, or the scaled slice and the applied cap rational otherwise.
func applyCapGuardrail(allocs []Allocation, maxPerRun *float64) ([]Allocation, *big.Rat, error) {
	if maxPerRun == nil || len(allocs) == 0 {
		return allocs, nil, nil
	}
	capRat, err := ratFromFloat("max_hourly_commit_per_run", *maxPerRun)
	if err != nil {
		return nil, nil, err
	}
	total := new(big.Rat)
	for _, a := range allocs {
		total.Add(total, a.GapUSDPerHour)
	}
	if total.Sign() <= 0 || capRat.Cmp(total) >= 0 {
		return allocs, nil, nil
	}
	scale := new(big.Rat).Quo(capRat, total)
	scalePct, _ := new(big.Rat).Mul(new(big.Rat).Set(scale), new(big.Rat).SetInt64(100)).Float64()
	scaled := make([]Allocation, len(allocs))
	for i, a := range allocs {
		scaledGap := new(big.Rat).Mul(a.GapUSDPerHour, scale)
		scaled[i] = Allocation{
			Layer:                        a.Layer,
			Family:                       a.Family,
			GapUSDPerHour:                scaledGap,
			OnDemandEquivalentUSDPerHour: new(big.Rat).Mul(a.OnDemandEquivalentUSDPerHour, scale),
			Rate:                         a.Rate,
			Rationale: a.Rationale + fmt.Sprintf("; capped by max_hourly_commit_per_run: scaled to %s (%.2f%% of requested)",
				fmtRatUSD(scaledGap), scalePct),
			DataSources: a.DataSources,
		}
	}
	return scaled, capRat, nil
}

// detectReshapes examines every RoleBuffer layer that has existing
// commitments. When utilization is below the threshold, it emits an
// ActionReshape. When utilization is nil, it emits an informational
// ActionHold (explainable: no data, no decision). Buffer layers with zero
// existing commitments are skipped entirely: there is nothing to reshape,
// and a fresh account must not receive noise holds or nonsense reshape
// recommendations for empty layers.
func detectReshapes(layers []LayerSpec, states map[LayerType]LayerState, threshold float64, dataSources []string) (reshapes, holds []PlannedAction) {
	for _, ls := range layers {
		if !slices.Contains(ls.Roles, RoleBuffer) {
			continue
		}
		st := states[ls.Type]
		// ExistingUSDPerHour is guaranteed non-nil by validateLayerStates.
		if *st.ExistingUSDPerHour == 0 {
			continue // empty buffer layer: nothing to reshape, no noise
		}
		if st.UtilizationPct == nil {
			holds = append(holds, PlannedAction{
				Action:      ActionHold,
				Layer:       ls.Type,
				Rationale:   fmt.Sprintf("buffer layer %s: utilization unknown; reshape not evaluated", ls.Type),
				DataSources: dataSources,
			})
			continue
		}
		if *st.UtilizationPct < threshold {
			reshapes = append(reshapes, PlannedAction{
				Action: ActionReshape,
				Layer:  ls.Type,
				Rationale: fmt.Sprintf(
					"buffer layer %s: utilization %.1f%% is below threshold %.1f%%; reshape recommended",
					ls.Type, *st.UtilizationPct, threshold,
				),
				DataSources: dataSources,
			})
		}
	}
	return reshapes, holds
}
