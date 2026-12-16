package ladder

import (
	"fmt"
	"math/big"
	"strings"
	"time"
	"unicode"
)

// PlannedAction is a single commitment action proposed by the ladder engine.
//
// Every action must carry a non-empty Rationale for audit and approval-email
// readability -- automated money-path decisions must be explained so the
// human approver (or the audit log) can understand why each action was chosen.
type PlannedAction struct {
	Action ActionType
	Layer  LayerType
	// Family is the instance family a purchase is bound to; set only for
	// LayerEC2InstanceSP, empty otherwise.
	Family string
	// AmountUSDPerHour is the hourly commitment delta in commitment USD/hr
	// (not on-demand-equivalent). It must be non-nil and
	// positive for ActionPurchase, and must be nil for ActionHold and
	// ActionReshape (whose financial impact is implicit in the underlying
	// exchange operation).
	AmountUSDPerHour *big.Rat
	// Term is the commitment term. Must be a valid Term for purchase
	// actions; empty for hold and reshape.
	Term Term
	// PaymentOption is the payment structure. Must be a valid PaymentOption
	// for purchase actions; empty for hold and reshape.
	PaymentOption PaymentOption
	// Rationale is a human-readable explanation of why this action was chosen.
	// Must be non-empty for all action types.
	Rationale string
	// DataSources lists the data feeds (Cost Explorer, CloudWatch, etc.) used
	// to derive this action. Aids auditability.
	DataSources []string
}

// Validate checks that the action is self-consistent:
//   - action type and layer type must be recognized
//   - rationale must be non-empty
//   - purchase actions require a positive AmountUSDPerHour and valid Term
//     and PaymentOption enum values (money-shaping fields must be present)
//   - hold and reshape actions require a nil AmountUSDPerHour and empty
//     Term and PaymentOption
func (a *PlannedAction) Validate() error {
	if err := a.Action.Validate(); err != nil {
		return fmt.Errorf("action: %w", err)
	}
	if err := a.Layer.Validate(); err != nil {
		return fmt.Errorf("layer: %w", err)
	}
	if err := validateFamilyForLayer(a.Family, a.Layer); err != nil {
		return err
	}
	if a.Rationale == "" {
		return fmt.Errorf("rationale is required (money-path auditability)")
	}
	switch a.Action {
	case ActionPurchase:
		return a.validatePurchaseFields()
	case ActionHold, ActionReshape:
		if a.AmountUSDPerHour != nil {
			return fmt.Errorf("%s action requires nil AmountUSDPerHour, got %s",
				a.Action, a.AmountUSDPerHour.RatString())
		}
		if a.Term != "" || a.PaymentOption != "" {
			return fmt.Errorf("%s action requires empty Term and PaymentOption", a.Action)
		}
	}
	return nil
}

// validatePurchaseFields checks the money-shaping fields required for a
// purchase action. Split out of Validate to keep each function's cyclomatic
// complexity within the repo limit.
func (a *PlannedAction) validatePurchaseFields() error {
	if a.AmountUSDPerHour == nil {
		return fmt.Errorf("purchase action requires a non-nil AmountUSDPerHour")
	}
	if a.AmountUSDPerHour.Sign() <= 0 {
		return fmt.Errorf("purchase action requires a positive AmountUSDPerHour, got %s",
			a.AmountUSDPerHour.RatString())
	}
	// Term and PaymentOption shape the money committed; a purchase with
	// either missing or unrecognized would silently default at the provider
	// boundary. Validate against the typed enums.
	if err := a.Term.Validate(); err != nil {
		return fmt.Errorf("purchase action term: %w", err)
	}
	if err := a.PaymentOption.Validate(); err != nil {
		return fmt.Errorf("purchase action payment option: %w", err)
	}
	return nil
}

// LadderPlan is a complete, validated commitment plan for one scope and run.
// It captures the baseline, the monetary gap, and the ordered list of actions
// the engine proposes to close that gap.
//
//nolint:revive // Ladder* prefix is the spec-mandated public name (issue #1334); matches pkg/exchange's Exchange* convention.
type LadderPlan struct {
	Scope       Scope
	GeneratedAt time.Time
	// TargetUSDPerHour is the on-demand-equivalent USD/hr target derived from
	// Baseline * TargetCoveragePct. nil means it could not be computed.
	TargetUSDPerHour *big.Rat
	// ExistingUSDPerHour is the sum of on-demand-equivalent USD/hr across all
	// active commitment layers. nil means it could not be measured.
	ExistingUSDPerHour *big.Rat
	// GapUSDPerHour is TargetUSDPerHour - ExistingUSDPerHour. nil when either
	// input is nil. All three summary fields are on-demand-equivalent USD/hr.
	GapUSDPerHour *big.Rat
	Actions       []PlannedAction
	// Tranches holds the full ramp schedule produced by BuildTranches for this
	// run (both immediate and future steps). Optional for direct callers.
	Tranches []Tranche
	Baseline UsageBaseline
}

// Validate checks that the plan is self-consistent: a valid scope, a set
// generation timestamp, valid PlannedActions and Tranches, and (when Tranches
// are attached) consistency between ActionPurchase entries and immediate
// tranches (FireAfter <= GeneratedAt).
func (p *LadderPlan) Validate() error {
	if err := p.Scope.Validate(); err != nil {
		return fmt.Errorf("scope: %w", err)
	}
	// A zero GeneratedAt would corrupt approval-expiry and audit ordering
	// downstream; fail loud like Tranche.FireAfter.
	if p.GeneratedAt.IsZero() {
		return fmt.Errorf("generated_at must be set")
	}
	for i := range p.Actions {
		if err := p.Actions[i].Validate(); err != nil {
			return fmt.Errorf("action[%d]: %w", i, err)
		}
	}
	for i := range p.Tranches {
		if err := p.Tranches[i].Validate(); err != nil {
			return fmt.Errorf("tranche[%d]: %w", i, err)
		}
	}
	return p.validatePurchaseTrancheSync()
}

func (p *LadderPlan) validatePurchaseTrancheSync() error {
	if len(p.Tranches) == 0 {
		return nil
	}
	actionsByKey := make(map[allocKey]*big.Rat)
	for i := range p.Actions {
		if a := &p.Actions[i]; a.Action == ActionPurchase {
			addRatByKey(actionsByKey, keyOf(a.Layer, a.Family), a.AmountUSDPerHour)
		}
	}
	tranchesByKey := make(map[allocKey]*big.Rat)
	for i := range p.Tranches {
		if tr := &p.Tranches[i]; !tr.FireAfter.After(p.GeneratedAt) {
			amt, _ := new(big.Rat).SetString(tr.AmountUSDPerHour)
			addRatByKey(tranchesByKey, keyOf(tr.Layer, tr.Family), amt)
		}
	}
	return compareRatMaps(actionsByKey, tranchesByKey)
}

func addRatByKey(m map[allocKey]*big.Rat, k allocKey, v *big.Rat) {
	if cur := m[k]; cur != nil {
		cur.Add(cur, v)
		return
	}
	m[k] = new(big.Rat).Set(v)
}

func compareRatMaps(actionsByKey, tranchesByKey map[allocKey]*big.Rat) error {
	for k, aSum := range actionsByKey {
		if tSum := tranchesByKey[k]; tSum == nil || aSum.Cmp(tSum) != 0 {
			return fmt.Errorf("%s purchase action total %s does not match immediate tranches %v", k, aSum.RatString(), tSum)
		}
	}
	for k, tSum := range tranchesByKey {
		if actionsByKey[k] == nil {
			return fmt.Errorf("%s has immediate tranches %s without matching purchase action", k, tSum.RatString())
		}
	}
	return nil
}

// sanitizeLine strips control characters (including \n and \r) from a value
// interpolated into a single Explain line. Without this, a crafted field
// (e.g. a Rationale containing "\n  2. fake action") could spoof extra lines
// in the approval email body.
func sanitizeLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// formatUSDPerHour renders a *big.Rat as a fixed 2-decimal USD/hr string.
// nil is rendered as "unknown" -- never as "$0.00" -- to unambiguously
// distinguish absent data from a genuine zero commitment (project rule:
// absent numbers are nil, not zero).
//
// FloatString(2) formats the exact rational with half-away-from-zero
// rounding, avoiding the float64 conversion step (e.g. 199/200 renders as
// $1.00/hr, not $0.99/hr).
func formatUSDPerHour(v *big.Rat) string {
	if v == nil {
		return "unknown"
	}
	return fmt.Sprintf("$%s/hr", v.FloatString(2))
}

// Explain returns a deterministic, human-readable multi-line summary of the
// plan. The output is suitable for use as an approval email body and is
// designed to be read by a non-technical budget owner.
//
// Layout:
//  1. Scope header and generation timestamp
//  2. Baseline parameters (lookback window, percentile)
//  3. Target / existing / gap hourly rates
//  4. Numbered action list (or "none")
//  5. "Data sources:" line aggregating the actions' DataSources (omitted
//     when no action carries any)
//
// Every interpolated free-form field is passed through sanitizeLine so a
// crafted value cannot spoof additional lines in the email body.
func (p *LadderPlan) Explain() string {
	var b strings.Builder

	fmt.Fprintf(&b, "Scope: provider=%s account=%s\n", p.Scope.Provider, sanitizeLine(p.Scope.AccountID))
	fmt.Fprintf(&b, "Generated: %s\n", p.GeneratedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "Baseline: lookback=%dd percentile=%g\n",
		p.Baseline.LookbackDays, p.Baseline.Percentile)
	fmt.Fprintf(&b, "Target:   %s\n", formatUSDPerHour(p.TargetUSDPerHour))
	fmt.Fprintf(&b, "Existing: %s\n", formatUSDPerHour(p.ExistingUSDPerHour))
	fmt.Fprintf(&b, "Gap:      %s\n", formatUSDPerHour(p.GapUSDPerHour))

	if len(p.Actions) == 0 {
		fmt.Fprintf(&b, "Actions: none\n")
		return b.String()
	}

	fmt.Fprintf(&b, "Actions (%d):\n", len(p.Actions))
	for i := range p.Actions {
		a := &p.Actions[i]
		switch a.Action {
		case ActionPurchase:
			fmt.Fprintf(&b, "  %d. %s %s %s term=%s payment=%s -- %s\n",
				i+1, a.Action, a.layerLabel(), formatUSDPerHour(a.AmountUSDPerHour),
				sanitizeLine(string(a.Term)), sanitizeLine(string(a.PaymentOption)),
				sanitizeLine(a.Rationale))
		default:
			fmt.Fprintf(&b, "  %d. %s %s -- %s\n",
				i+1, a.Action, a.layerLabel(), sanitizeLine(a.Rationale))
		}
	}
	if sources := collectDataSources(p.Actions); len(sources) > 0 {
		fmt.Fprintf(&b, "Data sources: %s\n", strings.Join(sources, ", "))
	}
	return b.String()
}

// layerLabel is the layer, suffixed with the instance family for a
// family-bound action, so two family rows on one layer render differently.
func (a *PlannedAction) layerLabel() string {
	if a.Family == "" {
		return string(a.Layer)
	}
	return string(a.Layer) + "/" + sanitizeLine(a.Family)
}

// collectDataSources aggregates the DataSources of all actions, sanitized
// and deduplicated, preserving first-seen stored order so the output stays
// deterministic for a given plan.
func collectDataSources(actions []PlannedAction) []string {
	var sources []string
	seen := make(map[string]bool)
	for i := range actions {
		for _, s := range actions[i].DataSources {
			s = sanitizeLine(s)
			if seen[s] {
				continue
			}
			seen[s] = true
			sources = append(sources, s)
		}
	}
	return sources
}
