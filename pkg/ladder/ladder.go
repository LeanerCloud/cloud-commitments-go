package ladder

import (
	"fmt"
	"math/big"
	"slices"
	"time"
)

// TrancheInput carries everything BuildTranches needs to turn a set of
// Allocations into immediate purchase actions and future ramp tranches. All
// time and ID generation is injected so BuildTranches is deterministic and
// free of hidden side effects.
type TrancheInput struct {
	// Config provides the ramp schedule and is re-validated by BuildTranches.
	Config *LadderConfig
	// RunID stamps every produced Tranche row for run linkage. Required.
	RunID string
	// Term is the commitment term (Term1Year or Term3Year) passed to each
	// buy-now purchase action and future tranche. The caller selects the
	// term; v1 uses a single term for all allocations. Must pass
	// Term.Validate.
	Term Term
	// PaymentOption is the payment structure (e.g. PaymentNoUpfront) passed
	// to each buy-now purchase action and future tranche. Must pass
	// PaymentOption.Validate.
	PaymentOption PaymentOption
	// NewID is called once per produced Tranche to assign a unique identifier.
	// Callers may inject a UUID function, a sequential counter, or any other
	// scheme. Must return a non-empty string on every call.
	NewID func() string
	// Now is the wall-clock time of the run. BuildTranches never calls
	// time.Now internally; callers inject the clock for testability and
	// audit-trail accuracy.
	Now time.Time
	// Allocations is the full set of per-layer sizing decisions from Allocate.
	// Each allocation is split across all ramp steps in the schedule.
	Allocations []Allocation
}

// TrancheResult is the output of BuildTranches.
//
// Each ramp step whose cumulative amount reaches the $0.01/hr minimum
// commitment becomes a Tranche, including the immediate (AfterDays == 0) step
// when it meets the minimum: its FireAfter equals TrancheInput.Now. Persisting
// the immediate step as a row is what lets in-flight netting see it; a
// buy-now amount that lives only in a plan would be neither netted nor
// executed. Steps below $0.01/hr are carried forward into later steps without
// accelerating spend, and any sub-minimum remainder after the final step is
// recorded in Holds rather than emitted as a sub-minimum tranche. A
// fully-delayed ramp simply has no tranche with FireAfter == Now.
type TrancheResult struct {
	// Tranches holds one scheduled row per executable ramp step (at or above
	// the minimum commitment threshold), in step order within each allocation.
	// Each row has status TrancheStatusScheduled and FireAfter = Now + AfterDays.
	Tranches []Tranche
	// Holds records informational ActionHold entries for any ramp step amount
	// or remainder that fell below the minimum commitment threshold and could
	// not be coalesced into a later step.
	Holds []PlannedAction
}

// BuildTranches turns each Allocation into scheduled Tranche rows staggered
// over the ramp schedule so commitment terms expire at different times instead
// of bunching. The AfterDays == 0 step fires at Now when it meets the minimum.
//
// Step amounts are computed in exact big.Rat arithmetic. Every step amount is
// clamped to the remaining unallocated gap and the last step receives the
// exact leftover, so the sum of all step amounts reconstructs the gap
// exactly -- no cent lost, duplicated, or over-allocated -- for every schedule
// that passes RampSchedule.Validate, despite the binary-float representation
// of step fractions. Zero-amount steps are skipped, sub-minimum step amounts
// (< $0.01/hr) are carried forward into later steps without accelerating spend,
// and any remaining sub-minimum tail after the last step is emitted in
// TrancheResult.Holds.
//
// BuildTranches performs no I/O and never calls time.Now.
func BuildTranches(in *TrancheInput) (*TrancheResult, error) {
	if err := validateTrancheInput(in); err != nil {
		return nil, err
	}
	return buildTrancheResult(in)
}

// validateTrancheInput checks all required fields on TrancheInput. Returns a
// descriptive error naming the offending field on any violation.
func validateTrancheInput(in *TrancheInput) error {
	if in == nil {
		return fmt.Errorf("tranche input must not be nil")
	}
	if in.Config == nil {
		return fmt.Errorf("config must not be nil")
	}
	if err := in.Config.Validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if in.RunID == "" {
		return fmt.Errorf("run_id is required")
	}
	if in.Now.IsZero() {
		return fmt.Errorf("now must not be zero (inject the run wall-clock time)")
	}
	if in.NewID == nil {
		return fmt.Errorf("new_id must not be nil (inject an ID generator)")
	}
	if err := in.Term.Validate(); err != nil {
		return fmt.Errorf("term: %w", err)
	}
	if err := in.PaymentOption.Validate(); err != nil {
		return fmt.Errorf("payment_option: %w", err)
	}
	return validateInputAllocations(in.Allocations)
}

// validateInputAllocations checks each allocation for a recognized layer, a
// positive gap, and a non-empty rationale. An empty allocation slice is valid
// (BuildTranches returns an empty result) but each element must be
// well-formed. Every Allocation produced by Allocate carries a rationale, so
// the rationale check only catches direct API misuse; it still fails loud
// because the rationale feeds money-path audit trails and approval emails.
func validateInputAllocations(allocs []Allocation) error {
	for i, a := range allocs {
		if err := a.Layer.Validate(); err != nil {
			return fmt.Errorf("allocation[%d]: layer: %w", i, err)
		}
		if a.GapUSDPerHour == nil || a.GapUSDPerHour.Sign() <= 0 {
			return fmt.Errorf("allocation[%d]: gap_usd_per_hour must be positive", i)
		}
		if a.Rationale == "" {
			return fmt.Errorf("allocation[%d]: rationale is required (money-path auditability)", i)
		}
		if a.Rate == nil || a.Rate.Sign() <= 0 || a.Rate.Cmp(big.NewRat(1, 1)) > 0 {
			return fmt.Errorf("allocation[%d]: rate must be in (0, 1] (an unconverted allocation must never be bought 1:1)", i)
		}
	}
	return nil
}

// buildTrancheResult iterates over all allocations and splits each one across
// the configured ramp schedule steps, then verifies that the injected NewID
// produced a unique, non-empty ID for every tranche of the run.
func buildTrancheResult(in *TrancheInput) (*TrancheResult, error) {
	steps := in.Config.Ramp.Steps
	result := &TrancheResult{}
	for _, alloc := range in.Allocations {
		if err := processAllocation(in, alloc, steps, result); err != nil {
			return nil, err
		}
	}
	if err := validateTrancheIDs(result.Tranches); err != nil {
		return nil, err
	}
	return result, nil
}

// validateTrancheIDs verifies that every produced tranche carries a unique,
// non-empty ID. SaveTranches upserts by tranche ID, so a duplicate or empty
// ID from a misbehaving injected NewID would silently collapse scheduled
// purchases at persistence time -- money-path data loss. Fail loud naming
// the offender instead. (An empty ID is already rejected earlier by
// Tranche.Validate inside buildTranche; the check here is kept so this
// function is a self-contained guarantee over the whole batch.)
func validateTrancheIDs(tranches []Tranche) error {
	seen := make(map[string]struct{}, len(tranches))
	for i := range tranches {
		tr := &tranches[i]
		if tr.ID == "" {
			return fmt.Errorf("tranche[%d] (%s, step %d): NewID returned an empty ID", i, keyOf(tr.Layer, tr.Family), tr.StepIndex)
		}
		if _, dup := seen[tr.ID]; dup {
			return fmt.Errorf(
				"tranche[%d] (%s, step %d): NewID returned duplicate ID %q; upsert-by-ID would silently drop a scheduled purchase",
				i, keyOf(tr.Layer, tr.Family), tr.StepIndex, tr.ID)
		}
		seen[tr.ID] = struct{}{}
	}
	return nil
}

// processAllocation splits one allocation across all ramp steps. Each step
// amount is clamped to the remaining unallocated gap (see computeStepAmount)
// and the last step receives the exact leftover, so the sum of all step
// amounts equals the allocation gap exactly for every Validate-passing
// schedule, regardless of binary-float rounding in the step fractions.
//
// Steps whose amount is below the minimum commitment ($0.01/hr) are carried
// forward into later steps without accelerating spend; once the carried total
// reaches the minimum, a Tranche is emitted at that step's FireAfter. Any
// sub-minimum remainder after the last step is emitted as an ActionHold in
// result.Holds so no money action is silently dropped or executed sub-minimum.
func processAllocation(in *TrancheInput, alloc Allocation, steps []RampStep, result *TrancheResult) error {
	nSteps := len(steps)
	minStep := minAllocatableGap()
	priorSum := new(big.Rat)
	carry := new(big.Rat)
	for i, step := range steps {
		isLast := i == nSteps-1
		amount := computeStepAmount(alloc.GapUSDPerHour, step.Fraction, isLast, priorSum)
		if !isLast {
			priorSum.Add(priorSum, amount)
		}
		if amount.Sign() == 0 {
			continue
		}
		carry.Add(carry, amount)
		if carry.Cmp(minStep) < 0 {
			continue
		}
		if err := appendStep(in, alloc, step, i, carry, result); err != nil {
			return err
		}
		carry = new(big.Rat)
	}
	if carry.Sign() > 0 {
		result.Holds = append(result.Holds, subMinimumStepHold(alloc, carry, minStep))
	}
	return nil
}

func subMinimumStepHold(alloc Allocation, amount, minStep *big.Rat) PlannedAction {
	return PlannedAction{
		Action: ActionHold,
		Layer:  alloc.Layer,
		Family: alloc.Family,
		Rationale: fmt.Sprintf(
			"ramp step amount of %s on %s is below minimum commitment %s; held",
			fmtRatUSD(amount), keyOf(alloc.Layer, alloc.Family), fmtRatUSD(minStep),
		),
		DataSources: slices.Clone(alloc.DataSources),
	}
}

// appendStep turns one non-zero step amount into a Tranche.
func appendStep(in *TrancheInput, alloc Allocation, step RampStep, stepIdx int, amount *big.Rat, result *TrancheResult) error {
	tr, err := buildTranche(in, alloc, step, stepIdx, amount)
	if err != nil {
		return err
	}
	result.Tranches = append(result.Tranches, tr)
	return nil
}

// computeStepAmount returns the exact big.Rat amount for one ramp step,
// clamped to the remaining unallocated gap.
//
// For all steps except the last: amount = min(gap * fraction, remaining),
// where remaining = max(gap - priorSum, 0) and fraction is converted to a
// rational via big.Rat.SetFloat64 at the boundary (same discipline as
// ratFromFloat in allocate.go). RampSchedule.Validate rejects NaN and bounds
// fractions to (0, 1], so NaN/Inf/negative cannot occur here.
//
// For the last step: amount = remaining (the exact leftover, floored at 0).
//
// The clamp matters because RampSchedule.Validate accepts fraction sets whose
// float64 sum is within rampSumEpsilon of 1.0 but whose exact rational sum
// slightly exceeds 1 (e.g. {0.5, 0.5000000008, 1e-10}). Without clamping, the
// last-step remainder would go negative and BuildTranches would reject a
// config its own validator accepted. With the clamp, the sum of all step
// amounts equals the allocation gap exactly for every Validate-passing
// schedule: no cent is ever lost, duplicated, or over-allocated.
func computeStepAmount(gap *big.Rat, fraction float64, isLast bool, priorSum *big.Rat) *big.Rat {
	remaining := new(big.Rat).Sub(gap, priorSum)
	if remaining.Sign() < 0 {
		remaining = new(big.Rat)
	}
	if isLast {
		return remaining
	}
	amount := new(big.Rat).Mul(gap, new(big.Rat).SetFloat64(fraction))
	if amount.Cmp(remaining) > 0 {
		return remaining
	}
	return amount
}

// buildTranche creates a validated Tranche for one ramp step. FireAfter is
// set to Now + AfterDays days (Now itself for the immediate step). The ID is assigned
// by calling in.NewID(). Layer, Term, and PaymentOption are stamped so the
// tranche is fully self-describing: the executor that fires it must be able
// to place the purchase without consulting the parent run's plan (two
// allocations with equal gaps on different layers stay distinguishable from
// the tranche row alone). Returns an error if the produced tranche fails its
// own Validate check.
func buildTranche(in *TrancheInput, alloc Allocation, step RampStep, stepIdx int, amount *big.Rat) (Tranche, error) {
	tr := Tranche{
		ID:               in.NewID(),
		RunID:            in.RunID,
		StepIndex:        stepIdx,
		Status:           TrancheStatusScheduled,
		FireAfter:        in.Now.AddDate(0, 0, step.AfterDays),
		AmountUSDPerHour: amount.RatString(),
		Layer:            alloc.Layer,
		Family:           alloc.Family,
		Term:             in.Term,
		PaymentOption:    in.PaymentOption,
		CommitmentRate:   alloc.Rate.RatString(),
	}
	if err := tr.Validate(); err != nil {
		return Tranche{}, fmt.Errorf("tranche (%s, step %d): %w", keyOf(alloc.Layer, alloc.Family), stepIdx, err)
	}
	return tr, nil
}
