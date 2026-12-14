// Package common provides cloud-agnostic types and interfaces for multi-cloud cost optimization
package common //nolint:revive // pkg/common is the module's core domain package (Recommendation, ProviderType, ...), imported by name (common.X) throughout this repo and by consumer-mcp; renaming would break every consumer import

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

// ErrCommitmentPurchaseNotSupported is returned by ServiceClient.PurchaseCommitment
// implementations for services that have no programmatic committed-use / commitment
// purchase API. Their recommendations are advisory only: callers must surface them
// for human action rather than auto-purchasing. Returning this sentinel (instead of
// silently provisioning a billable resource) guarantees a "purchase" never creates
// infrastructure. Callers can detect it with errors.Is(err, ErrCommitmentPurchaseNotSupported).
var ErrCommitmentPurchaseNotSupported = errors.New("commitment purchase not supported for this service")

// ErrCurrencyNotAccepted marks an operation refused because the billing
// currency is missing or differs from the currency the caller asked for, as
// distinct from an API failure. On its own it means the refusal came before
// anything was purchased or exchanged. A refusal on a retry that follows a
// purchase attempt which may have committed (Azure reservations, attempt 2 or
// later) also carries ErrOutcomeUnknown: then the earlier purchase may exist,
// so keep the money counted and reconcile. Check ErrOutcomeUnknown before
// treating it as "nothing was bought". Detect it with
// errors.Is(err, ErrCurrencyNotAccepted).
var ErrCurrencyNotAccepted = errors.New("currency not accepted")

// ErrOutcomeUnknown marks a purchase whose request may have reached the cloud
// provider but whose result is not known: the commitment may already exist.
// Services whose purchase API has no idempotency token or caller-chosen ID
// (AWS EC2, Redshift) must not be re-sent automatically after such an error;
// reconcile against the provider first (see provider.PurchaseReconciler). Detect it with
// errors.Is(err, ErrOutcomeUnknown). Consumers such as the platform persist
// errors as strings, so the text "purchase outcome unknown" is effectively a
// contract until the platform persists a typed flag (platform #778).
var ErrOutcomeUnknown = errors.New("purchase outcome unknown")

// ErrRefusedBeforePurchase wraps an error from a check that refused the
// purchase before the purchase request was built or sent. It says nothing
// about why: the cause may be an offering upfront above the approved amount
// (or one that cannot be compared with it), a count bound, a service-ownership
// rule, or a duplicate-purchase guard, and retrying or asking for approval may
// not help. Some producers wrap only the sentinel and carry the cause in the
// message, so callers cannot rely on unwrapping to tell the causes apart. Its
// presence is sufficient to know that this call sent no purchase request, but
// its absence proves nothing: other refusals do not carry it. It describes only
// the call that returned it and says nothing about earlier calls with the same
// idempotency token. A wrapper that combines several purchase calls must not
// propagate it unless none of them sent a request. Detect it with
// errors.Is(err, ErrRefusedBeforePurchase).
var ErrRefusedBeforePurchase = errors.New("refused before purchase")

// ProviderType identifies the cloud provider.
type ProviderType string

const (
	ProviderAWS   ProviderType = "aws"
	ProviderAzure ProviderType = "azure"
	ProviderGCP   ProviderType = "gcp"
)

// ExchangeOrigin identifies the task that created an RI exchange record so that
// pending-cancellation can be scoped by origin (standalone vs ladder) through a
// typed value rather than a bare bool. It lives in pkg/common because both
// pkg/exchange (the caller) and internal/config (the store implementation) need
// it, and pkg/common carries no heavy provider-SDK dependencies.
type ExchangeOrigin string

const (
	// ExchangeOriginStandalone is the standalone ri_exchange_reshape scheduled
	// task. Its pending records have ladder_run_id IS NULL in the database.
	ExchangeOriginStandalone ExchangeOrigin = "standalone-ri-exchange"
	// ExchangeOriginLadder is the cudly-ladder engine (ladder run reshape
	// phase). Its pending records have ladder_run_id IS NOT NULL.
	ExchangeOriginLadder ExchangeOrigin = "cudly-ladder"
)

// Validate returns an error when the origin is not a known value. Callers on
// the money path (pending cancellation) must fail loud on an unexpected origin
// rather than silently defaulting to the wrong partition.
func (o ExchangeOrigin) Validate() error {
	switch o {
	case ExchangeOriginStandalone, ExchangeOriginLadder:
		return nil
	default:
		return fmt.Errorf("unknown exchange origin %q (allowed: %s, %s)",
			o, ExchangeOriginStandalone, ExchangeOriginLadder)
	}
}

// String returns the string representation of the exchange origin.
func (o ExchangeOrigin) String() string {
	return string(o)
}

// String returns the string representation of the provider type.
func (p ProviderType) String() string {
	return string(p)
}

// ServiceType identifies the service type across clouds.
type ServiceType string

const (
	// Compute.
	ServiceCompute ServiceType = "compute" // EC2, VM, Compute Engine

	// Database.
	ServiceRelationalDB ServiceType = "relational-db" // RDS, Azure SQL, Cloud SQL
	ServiceNoSQL        ServiceType = "nosql"         // DynamoDB, CosmosDB, Firestore

	// Cache.
	ServiceCache ServiceType = "cache" // ElastiCache, Azure Cache, Memorystore

	// Search.
	ServiceSearch ServiceType = "search" // OpenSearch, Azure Search

	// Data Warehouse.
	ServiceDataWarehouse ServiceType = "data-warehouse" // Redshift, Synapse, BigQuery

	// Storage.
	ServiceStorage ServiceType = "storage" // S3, Blob Storage, Cloud Storage

	// Savings/Commitments
	//
	// ServiceSavingsPlansAll is the umbrella sentinel for all AWS Savings Plans.
	// Its string value "savingsplans" (no hyphen) matches the frontend identifier
	// and the value persisted in service_configs.service / purchase_history.service
	// so that direct comparisons work without a normaliser. See issue #85 for the
	// rationale (frontend chosen as canonical to avoid a SQL data migration).
	//
	// This is NOT a per-plan-type slug. The four granular forms are:
	//   ServiceSavingsPlansCompute, ServiceSavingsPlansEC2Instance,
	//   ServiceSavingsPlansSageMaker, ServiceSavingsPlansDatabase.
	// Use SavingsPlansPlanTypes() to iterate over them in canonical order.
	//
	// Code that needs to recognize pre-#85 persisted "savings-plans" rows
	// (e.g. purchase_executions JSONB blobs) goes through the mapper in
	// internal/purchase/execution.go.
	ServiceSavingsPlansAll ServiceType = "savingsplans" // umbrella sentinel for "any SP"

	// Per-plan-type Savings Plans slugs. Each maps 1:1 to an AWS
	// types.SupportedSavingsPlansType so users can configure term/payment
	// defaults independently per plan type. These were introduced after the
	// umbrella was normalised; the dash-form slugs intentionally differ from
	// the umbrella's "savingsplans" so a generic-vs-specific comparison is
	// unambiguous (use IsSavingsPlan to recognize the family).
	ServiceSavingsPlansCompute     ServiceType = "savings-plans-compute"     // ComputeSp: EC2, Fargate, Lambda
	ServiceSavingsPlansEC2Instance ServiceType = "savings-plans-ec2instance" // Ec2InstanceSp: specific EC2 families
	ServiceSavingsPlansSageMaker   ServiceType = "savings-plans-sagemaker"   // SagemakerSp
	ServiceSavingsPlansDatabase    ServiceType = "savings-plans-database"    // DatabaseSp: RDS
	ServiceCommitments             ServiceType = "commitments"               // Generic commitments

	// Other.
	ServiceOther ServiceType = "other" // Catch-all for unclassified services

	// Legacy AWS service types (for backward compatibility).
	ServiceEC2         ServiceType = "ec2"
	ServiceRDS         ServiceType = "rds"
	ServiceElastiCache ServiceType = "elasticache"
	ServiceOpenSearch  ServiceType = "opensearch"
	// ServiceElasticsearch is a typed alias of ServiceOpenSearch — a future
	// const declared with the same string value but different intent will
	// now produce a compile error rather than silently equal.
	ServiceElasticsearch             = ServiceOpenSearch
	ServiceRedshift      ServiceType = "redshift"
	ServiceMemoryDB      ServiceType = "memorydb"
)

// String returns the string representation of the service type.
func (s ServiceType) String() string {
	return string(s)
}

// legacySavingsPlansSlugs maps retired Savings Plans spellings to their
// canonical slug: the pre-#85 hyphenated umbrella and dash-free per-type forms.
var legacySavingsPlansSlugs = map[ServiceType]ServiceType{
	"savings-plans":            ServiceSavingsPlansAll,
	"savingsplans-compute":     ServiceSavingsPlansCompute,
	"savingsplans-ec2instance": ServiceSavingsPlansEC2Instance,
	"savingsplans-sagemaker":   ServiceSavingsPlansSageMaker,
	"savingsplans-database":    ServiceSavingsPlansDatabase,
}

// NormalizeSavingsPlansServiceType maps s to its canonical Savings Plans slug.
// Canonical slugs return themselves; known legacy spellings return the
// canonical slug they stand for. Anything else, including non-Savings-Plans
// services and differently cased input, returns ("", false) so callers fail
// loudly instead of defaulting.
func NormalizeSavingsPlansServiceType(s ServiceType) (ServiceType, bool) {
	switch s {
	case ServiceSavingsPlansAll,
		ServiceSavingsPlansCompute,
		ServiceSavingsPlansEC2Instance,
		ServiceSavingsPlansSageMaker,
		ServiceSavingsPlansDatabase:
		return s, true
	}
	canonical, ok := legacySavingsPlansSlugs[s]
	return canonical, ok
}

// IsSavingsPlan reports whether s is a canonical Savings Plans service slug:
// the umbrella sentinel (ServiceSavingsPlansAll) or one of the four per-plan-type
// constants. Legacy spellings are deliberately rejected so existing callers keep
// their behavior; pass them through NormalizeSavingsPlansServiceType first.
func IsSavingsPlan(s ServiceType) bool {
	canonical, ok := NormalizeSavingsPlansServiceType(s)
	return ok && canonical == s
}

// SavingsPlansPlanTypes returns the four per-plan-type SP slugs in canonical
// iteration order (Compute -> EC2Instance -> SageMaker -> Database). Use this
// for any fan-out over "all SP plan types"; it makes the 4-way expansion
// visible at the call site instead of relying on the umbrella sentinel
// (ServiceSavingsPlansAll) to expand implicitly inside the rec collector.
func SavingsPlansPlanTypes() []ServiceType {
	return []ServiceType{
		ServiceSavingsPlansCompute,
		ServiceSavingsPlansEC2Instance,
		ServiceSavingsPlansSageMaker,
		ServiceSavingsPlansDatabase,
	}
}

// CommitmentType represents different commitment types across clouds.
type CommitmentType string

const (
	CommitmentReservedInstance CommitmentType = "reserved-instance" // AWS RI, Azure RI
	CommitmentSavingsPlan      CommitmentType = "savings-plan"      // AWS Savings Plans
	CommitmentCUD              CommitmentType = "committed-use"     // GCP CUD
	CommitmentReservedCapacity CommitmentType = "reserved-capacity" // Azure/GCP storage
)

// String returns the string representation of the commitment type.
func (c CommitmentType) String() string {
	return string(c)
}

// CrossAttribution is the count of one other service's resources whose
// underlying compute a resource-based Compute Engine CUD also discounts.
type CrossAttribution struct {
	Service ServiceType `json:"service"`
	Count   int         `json:"count"`
}

// Recommendation represents a commitment purchase recommendation across any cloud provider.
type Recommendation struct {
	// Metadata
	Timestamp time.Time `json:"timestamp,omitempty" csv:"Timestamp"`

	// Service-specific details (polymorphic)
	Details ServiceDetails `json:"details,omitempty" csv:"-"`

	// RecurringMonthlyCost is the recurring monthly charge for this commitment
	// (i.e. the part the user pays every month after any upfront payment).
	// nil means the provider API did not return a monthly breakdown — the
	// frontend renders nil as "—" rather than "$0" to avoid misleading users.
	// Populated by cloud parsers when the API exposes it; left nil otherwise.
	RecurringMonthlyCost *float64 `json:"recurring_monthly_cost,omitempty" csv:"RecurringMonthlyCost"`

	// ExistingCoveragePercentExact preserves expiry arithmetic until in-process sizing.
	// Treat it as immutable; clear it when replacing coverage, even with the same percentage.
	// Serialization drops this state and its exact-arithmetic guarantee.
	ExistingCoveragePercentExact *big.Rat `json:"-" csv:"-"`

	// Provider identification
	Provider    ProviderType `json:"provider" csv:"Provider"`
	Account     string       `json:"account" csv:"Account"`
	AccountName string       `json:"account_name" csv:"AccountName"`

	// Service identification
	Service ServiceType `json:"service" csv:"Service"`
	Region  string      `json:"region" csv:"Region"`

	// Resource details
	ResourceType string `json:"resource_type" csv:"ResourceType"` // Instance type, node type, VM size, etc.

	// Commitment details
	CommitmentType CommitmentType `json:"commitment_type" csv:"CommitmentType"` // RI, SP, CUD, etc.
	Term           Term           `json:"term" csv:"Term"`                      // 1yr, 3yr
	PaymentOption  PaymentOption  `json:"payment_option" csv:"PaymentOption"`   // all-upfront, partial, no-upfront, monthly

	// CommitmentCurrency covers CommitmentCost and RecurringMonthlyCost, not savings or baseline.
	// Empty means unknown; presence requires source-proven amounts and currency for every required payment leg.
	CommitmentCurrency string `json:"commitment_currency,omitempty" csv:"CommitmentCurrency"`

	// Metadata
	SourceRecommendation string `json:"source_recommendation,omitempty" csv:"SourceRecommendation"`

	// RawRecommendation holds the original cloud API response bytes for audit/debugging.
	// omitempty ensures nil is absent from JSON (not written as null).
	RawRecommendation json.RawMessage `json:"raw_recommendation,omitempty" csv:"-"`

	// UsageHistory is an ordered slice of daily coverage/utilization
	// percentages (0-100) for the last N days of the lookback window
	// (oldest-to-newest). Populated by cloud collectors that can source the
	// signal from the provider API; nil when not yet wired or when the
	// provider returned no data (frontend renders "—" in that case).
	// Not written to CSV (no column heading — enrichment-only field).
	UsageHistory []float64 `json:"usage_history,omitempty" csv:"-"`

	// CrossAttributions lists the other services whose compute this commitment
	// also covers; Count is instances for Cloud SQL and Memorystore. Empty when none.
	CrossAttributions []CrossAttribution `json:"cross_attributions,omitempty" csv:"-"`

	// Resource details
	Count int `json:"count" csv:"Count"`

	// Cost information. OnDemandCost, EstimatedSavings and SavingsPercentage are
	// USD: providers skip a recommendation whose source reports an explicit
	// non-USD currency; an AWS Cost Explorer detail with no CurrencyCode is
	// accepted as is. CommitmentCurrency covers only the commitment legs.
	//
	// Zero is the default for all four cost fields: a zero is either a known
	// zero (for example a no-upfront CommitmentCost or a 0% saving) or a figure
	// the provider did not return, and the fields alone cannot tell them apart.
	// Priced (below) marks OnDemandCost and EstimatedSavings only; CommitmentCost
	// and SavingsPercentage have no marker. No pointer was adopted because it
	// would break every caller and the JSON/CSV output.
	OnDemandCost      float64 `json:"on_demand_cost" csv:"OnDemandCost"`
	CommitmentCost    float64 `json:"commitment_cost" csv:"CommitmentCost"`
	EstimatedSavings  float64 `json:"estimated_savings" csv:"EstimatedSavings"`
	SavingsPercentage float64 `json:"savings_percentage" csv:"SavingsPercentage"`

	// CoveredOnDemandCost is the monthly USD at on-demand rates of the usage this
	// recommendation's quantity would cover (commitment cost plus estimated
	// savings), the figure a consumer nets overlapping recommendations against.
	// Zero means the parser had no usable inputs, not zero usage. It scales with
	// the other money fields (ScaleRecommendationCosts).
	CoveredOnDemandCost float64 `json:"covered_on_demand_cost,omitempty" csv:"-"`

	// Break-even in months (populated by cloud parsers where available; used by scorer filter)
	BreakEvenMonths float64 `json:"break_even_months,omitempty" csv:"BreakEvenMonths"`

	// Utilization signals — populated by cloud parsers when the API exposes them.
	// Used by --target-coverage sizing (see cmd/helpers.go: ApplyTargetCoverage).
	// AverageInstancesUsedPerHour is RI-only (zero for SPs and other commitment types).
	// RecommendedUtilization is "what AWS projects for the full recommendation"
	// (%). ProjectedUtilization / ProjectedCoverage are populated by the sizing
	// step after we pick our own quantity.
	// RecommendedCount is AWS's pre-sizing count (mirrors Count before
	// ApplyCoverage / ApplyTargetCoverage mutates Count); zero for SPs since
	// the SP commitment is dollar-denominated rather than count-denominated.
	// ExistingCoveragePct is the share of demand already covered by existing
	// commitments in the same pool (from CE GetReservationCoverage /
	// GetSavingsPlansCoverage). Only meaningful when ExistingCoverageKnown is
	// true; zero with Known=false means CE returned nothing for this pool (or
	// the fetch step wasn't run), and RI target-coverage sizing drops such
	// recs. See cmd/helpers.go.
	AverageInstancesUsedPerHour float64 `json:"average_instances_used_per_hour,omitempty" csv:"AverageInstancesUsedPerHour"`
	RecommendedUtilization      float64 `json:"recommended_utilization,omitempty" csv:"RecommendedUtilization"`
	RecommendedCount            int     `json:"recommended_count,omitempty" csv:"RecommendedCount"`
	ExistingCoveragePct         float64 `json:"existing_coverage_pct,omitempty" csv:"ExistingCoveragePct"`

	ProjectedUtilization float64 `json:"projected_utilization,omitempty" csv:"ProjectedUtilization"`
	ProjectedCoverage    float64 `json:"projected_coverage,omitempty" csv:"ProjectedCoverage"`

	// ExistingCoverageKnown distinguishes "CE returned a value for this
	// pool" (Known=true, Pct possibly 0.0 meaning the pool has running
	// instances but no RI coverage yet) from "CE has no data for this
	// pool" (Known=false, Pct=0.0 by default). Set by
	// ApplyCoverageMapToRecommendations whenever a pool lookup hits, and
	// by family-NU sizing when a family-level existing% lands on the rec.
	// CSV writers use this to render "n/a" for unknown vs "0.0" for
	// genuine zero-coverage pools. RI --target-coverage sizing drops recs
	// with Known=false and positive average demand (target-coverage-unknown).
	ExistingCoverageKnown bool `json:"existing_coverage_known,omitempty" csv:"-"`

	// Priced is true only when the parser got OnDemandCost and EstimatedSavings
	// from the provider source, so a reported 0 is distinguishable from an
	// absent figure (go#326). False means unknown, not zero; parsers that have
	// not been audited leave it unset.
	Priced bool `json:"priced,omitempty" csv:"-"`
}

// ServiceDetails is an interface for service-specific details.
type ServiceDetails interface {
	GetServiceType() ServiceType
	GetDetailDescription() string
}

// ScaleRecommendationCosts multiplies every extensive (whole-row) money field
// of rec by ratio and returns the result. Used by sizing paths (ApplyCoverage,
// ApplyTargetCoverage, ApplyInstanceLimit, family-NU) to keep Count and cost in
// sync when a recommendation is sized down (or up) from AWS's proposal.
// Without this helper the same scaling pattern was duplicated at every sizing
// site, and #1830 was a sizing site that forgot it entirely.
//
// Extensive MONEY fields scale here; intensive ones deliberately do not.
// SavingsPercentage and BreakEvenMonths are ratios of two figures that scale
// together, so they are invariant. RecommendedCount is a frozen record of the
// provider's pre-sizing proposal. AverageInstancesUsedPerHour and UsageHistory
// describe observed demand, which does not change with what we choose to buy.
//
// Two count-linear NON-money fields are deliberately out of scope here and are
// the caller's problem: ProjectedCoverage / ProjectedUtilization (recomputed
// from the chosen quantity by the target-coverage callers, which is why
// scaling them here would be wrong) and DataWarehouseDetails.NumberOfNodes
// (a Redshift count mirror set at parse time). Neither is re-derived by
// ApplyInstanceLimit, so a capped run can still report a projection sized for
// the pre-cap count. Tracked by #1845; purchases read Count, not these.
//
// Pointer and pointed-to state is copied rather than mutated: callers hold the
// pre-sizing slice (the reporter diffs against it), so writing through a
// shared pointer would corrupt their copy.
//
//   - RecurringMonthlyCost is allocated as a new pointer when present. A nil
//     stays nil: nil means "the provider returned no monthly breakdown" and
//     renders as "—", which is not the same claim as $0.
//   - SavingsPlanDetails.HourlyCommitment is the SP's own money quantity (an
//     SP commitment is dollar-denominated, not count-denominated), so it
//     scales with the rest. Details is replaced with a scaled copy. A rec
//     whose Details is any other type is left alone.
func ScaleRecommendationCosts(rec Recommendation, ratio float64) Recommendation {
	rec.CommitmentCost *= ratio
	rec.OnDemandCost *= ratio
	rec.EstimatedSavings *= ratio
	rec.CoveredOnDemandCost *= ratio
	if rec.RecurringMonthlyCost != nil {
		scaled := *rec.RecurringMonthlyCost * ratio
		rec.RecurringMonthlyCost = &scaled
	}
	// The nil check is not redundant with the comma-ok: an interface holding a
	// typed nil (*SavingsPlanDetails)(nil) satisfies the assertion with
	// ok == true, so copying without it dereferences nil. A malformed rec is
	// left exactly as it was rather than gaining a fabricated zero-value
	// commitment.
	if details, ok := rec.Details.(*SavingsPlanDetails); ok && details != nil {
		scaled := *details
		scaled.HourlyCommitment *= ratio
		rec.Details = &scaled
	}
	return rec
}

// PurchaseResult represents the outcome of a commitment purchase.
type PurchaseResult struct {
	Timestamp time.Time `json:"timestamp"`
	Error     error     `json:"error,omitempty"`

	// Cost is the total upfront charge for the whole purchase (unit price x count).
	// Nil means unknown; a non-nil zero means no upfront charge. On an adopted
	// re-drive (ExistingCommitment) the original purchase's charge is not known:
	// the AWS RI services (EC2, RDS, ElastiCache, MemoryDB, OpenSearch, Redshift)
	// return nil. GCP Compute Engine reports 0 today and returns nil after a
	// follow-up change for #211. Azure reports 0 for a monthly billing plan and
	// nil for an upfront one, as on a fresh purchase.
	Cost *float64 `json:"cost"`

	CommitmentID string `json:"commitment_id,omitempty"`

	// OfferingClass is, on an adopted re-drive, the offering class AWS reports
	// for the existing commitment; empty otherwise. The EC2 provider sets it in
	// a follow-up change for #211.
	OfferingClass string `json:"offering_class,omitempty"`

	Recommendation Recommendation `json:"recommendation"`
	Success        bool           `json:"success"`
	DryRun         bool           `json:"dry_run"`

	// ExistingCommitment is true when the provider adopted a commitment that
	// already existed for the same idempotency token (a re-drive of an earlier
	// attempt) instead of creating a new one. Success stays true and
	// CommitmentID names the adopted commitment. See Cost for its value on
	// adoption. False on a fresh purchase.
	ExistingCommitment bool `json:"existing_commitment,omitempty"`

	// IdempotencyTagMissing is true when the purchase succeeded but the
	// post-purchase write of its idempotency-token tag failed (EC2, which has
	// no client token). A re-drive with the same token cannot find this
	// commitment and would buy again, so the caller must not repeat the call.
	// Success stays true. False on every other path.
	IdempotencyTagMissing bool `json:"idempotency_tag_missing,omitempty"`
}

// Source values for PurchaseOptions.Source. Kept lowercase so they can be used
// directly as GCP label values (GCP labels must be lowercase) and match AWS
// tag / Azure reservation tag conventions.
const (
	PurchaseSourceCLI = "cudly-cli"
	PurchaseSourceWeb = "cudly-web"
	PurchaseSourceMCP = "cudly-mcp"
)

// PurchaseTagKey is the tag/label key every CUDly-purchased commitment carries
// so customers and CUDly itself can attribute commitments back to the tool.
const PurchaseTagKey = "purchase-automation"

// IdempotencyTagKey is the tag key under which the deterministic per-rec
// idempotency token (see DeriveIdempotencyToken) is stamped on commitments that
// the cloud API cannot dedupe natively. EC2 Reserved Instances have no
// ClientToken on PurchaseReservedInstancesOffering, so the EC2 client checks for
// an already-tagged RI before purchasing and tags the freshly-bought RI with
// this key afterwards, making a re-driven purchase idempotent (issue #636).
const IdempotencyTagKey = "cudly-idempotency-token"

// PurchaseOptions carries per-execution metadata threaded through
// ServiceClient.PurchaseCommitment. Source is the CUDly surface that triggered
// the purchase (CLI vs web); every provider stamps it onto the commitment it
// creates (as a tag, label, or — where the cloud API permits nothing else —
// encoded in the commitment description).
type PurchaseOptions struct {
	// RequestedAt is the first-dispatch time of this purchase lineage, stable
	// across re-drives of the same IdempotencyToken. Providers use it to bound
	// idempotency lookups for services that have no client token (Redshift
	// reserved nodes). A zero value means unknown; a provider that requires it
	// must refuse the purchase rather than guess.
	RequestedAt time.Time

	Source string

	// ReservationID, when set, is used as the provider-side commitment
	// identifier (e.g. RDS ReservedDBInstanceId) so purchased commitments
	// carry a descriptive, account/engine/region-aware name instead of a
	// generic auto-generated one. Providers sanitize it to their ID rules.
	ReservationID string

	// IdempotencyToken, when non-empty, is a deterministic token (see
	// DeriveIdempotencyToken) that makes commitment creation idempotent across
	// re-drives of the same execution (issue #636). Savings Plans pass it as
	// the native CreateSavingsPlan ClientToken; EC2 RIs (which have no native
	// token) check for an existing RI tagged with it before purchasing and tag
	// the new RI with it afterwards. Empty means no idempotency guard (the CLI
	// purchase path, which has no owning execution, leaves it empty and keeps
	// its prior non-idempotent behavior).
	IdempotencyToken string

	// ExecutionID, when non-empty, is the purchase_executions row UUID that
	// owns this purchase attempt. Carried so the purchase-execution flow can
	// emit log lines tagged with the execution ID for correlation with the
	// CloudWatch / DB execution row (issue #667). The CLI purchase path has
	// no owning execution and leaves it empty.
	ExecutionID string

	// AttemptJournal, when non-nil, durably records purchase attempts per
	// IdempotencyToken (go#107). Nil means no journal (today's behavior).
	// Only Redshift reads it, honored by providers/aws from the follow-up
	// change onward; other providers ignore it. Used only with a non-empty
	// IdempotencyToken; see AttemptJournal for the caller contract.
	// A journal that also implements the optional ClaimReader lets Redshift
	// skip nodes another purchase recorded, from the follow-up change to
	// providers/aws onward (go#700).
	AttemptJournal AttemptJournal

	// OfferingClass is the EC2 Reserved Instance offering class for this
	// purchase: "convertible" (exchangeable) or "standard" (locked, ~5%
	// cheaper). Empty means the caller has not set one; the EC2 client
	// defaults to "convertible" to preserve pre-694 behavior.
	// Only meaningful for EC2 RI purchases; ignored by other providers.
	OfferingClass string
}

// NormalizeSource lowercases s and returns it when it matches an allowed
// source. Returns an error on anything else so cloud tags cannot be polluted
// with arbitrary caller-supplied strings (which would be impossible to
// retroactively remove from committed resources).
func NormalizeSource(s string) (string, error) {
	lower := strings.ToLower(strings.TrimSpace(s))
	switch lower {
	case PurchaseSourceCLI, PurchaseSourceWeb, PurchaseSourceMCP:
		return lower, nil
	case "":
		return "", fmt.Errorf("purchase source is required")
	default:
		return "", fmt.Errorf("invalid purchase source %q (allowed: %s, %s, %s)", s, PurchaseSourceCLI, PurchaseSourceWeb, PurchaseSourceMCP)
	}
}

// CommitmentState is the provider-neutral lifecycle state of a Commitment.
// Providers map their native states onto these values; a native state with
// no mapping passes through verbatim, and duplicate detection counts it as
// owned (fail closed).
type CommitmentState string

// Owned states: the commitment covers, or will cover, usage, so duplicate
// detection counts it. They match the AWS RI and Savings Plans state enums;
// queued is a scheduled future purchase and must count, or it gets bought a
// second time.
const (
	CommitmentStateActive         CommitmentState = "active"
	CommitmentStatePaymentPending CommitmentState = "payment-pending"
	CommitmentStateQueued         CommitmentState = "queued"
)

// Ended states: the commitment no longer covers usage, or is being returned,
// so duplicate detection ignores it.
const (
	CommitmentStateRetired       CommitmentState = "retired"
	CommitmentStatePendingReturn CommitmentState = "pending-return"
	CommitmentStateExpired       CommitmentState = "expired"
	CommitmentStateCanceled      CommitmentState = "canceled"
	CommitmentStateFailed        CommitmentState = "failed"
)

// Commitment represents an existing commitment (RI/SP/CUD/etc).
//
// Deployment is set for AWS RDS and Azure SQL Database and stays empty for
// services without a deployment dimension (EC2, ElastiCache, etc). When
// populated, it carries the same vocabulary as DatabaseDetails.AZConfig on
// Recommendation ("single-az" / "multi-az" on AWS, "zoneRedundant" / "none"
// on Azure) so pool-key matching can collapse both sides via
// normaliseDeployment in the recommendations package. Without this field, RDS expiry
// adjustments would silently miss because Recommendation lookup keys
// are deployment-aware while commitment keys defaulted to empty.
type Commitment struct {
	StartDate      time.Time       `json:"start_date"`
	EndDate        time.Time       `json:"end_date"`
	Provider       ProviderType    `json:"provider"`
	Account        string          `json:"account"`
	CommitmentID   string          `json:"commitment_id"`
	CommitmentType CommitmentType  `json:"commitment_type"`
	Service        ServiceType     `json:"service"`
	Region         string          `json:"region"`
	ResourceType   string          `json:"resource_type"`
	Engine         string          `json:"engine,omitempty"`     // Database engine for RDS/ElastiCache (e.g., "mysql", "aurora-postgresql")
	Deployment     string          `json:"deployment,omitempty"` // RDS Multi-AZ vs Single-AZ, Azure SQL zone redundancy; empty otherwise
	State          CommitmentState `json:"state"`

	// EC2 reserved-instance dimensions. Empty means unknown or a wildcard.
	// Filled by the EC2 commitment listing from the reserved instance's
	// product description, tenancy, scope and availability zone.
	Platform         string `json:"platform,omitempty"`
	Tenancy          string `json:"tenancy,omitempty"`
	Scope            string `json:"scope,omitempty"`
	AvailabilityZone string `json:"availability_zone,omitempty"`

	// CostCurrency is the ISO 4217 code Cost is denominated in, when the
	// provider reports one; empty means not reported.
	CostCurrency string `json:"cost_currency,omitempty"`

	Count int     `json:"count"`
	Cost  float64 `json:"cost"`
	// CostKnown reports whether Cost holds a price the provider reported. The zero
	// value means unknown, so a Cost of 0 on a commitment that did not set
	// CostKnown must not be read as free. Set it true only where the amount was
	// read from the provider (a real 0 included).
	CostKnown bool `json:"cost_known"`

	// StartDateIsDay marks StartDate as a UTC calendar date. The zero value
	// means StartDate is a precise timestamp; true means the real instant
	// lies in [StartDate, StartDate+24h).
	StartDateIsDay bool `json:"start_date_is_day,omitempty"`
}

// OfferingDetails represents cloud provider offering details.
//
// All amounts are per ONE reservation or commitment unit, in Currency; callers
// multiply by the purchase count. AWS providers fill every field:
// RecurringCost is per HOUR, TotalCost is UpfrontCost plus RecurringCost times
// the term's hours, and EffectiveHourlyRate is TotalCost divided by those hours.
// Other providers may use a different RecurringCost period (GCP Compute Engine
// reports it per month), so compare offerings on TotalCost, which does not
// depend on the recurring period.
type OfferingDetails struct {
	OfferingID          string  `json:"offering_id"`
	ResourceType        string  `json:"resource_type"`
	Term                string  `json:"term"`
	PaymentOption       string  `json:"payment_option"`
	Currency            string  `json:"currency"`
	UpfrontCost         float64 `json:"upfront_cost"`
	RecurringCost       float64 `json:"recurring_cost"`
	TotalCost           float64 `json:"total_cost"`
	EffectiveHourlyRate float64 `json:"effective_hourly_rate"`
}

// RecommendationParams represents parameters for fetching recommendations.
type RecommendationParams struct {
	Service        ServiceType
	Region         string
	LookbackPeriod string // 7d, 30d, 60d
	Term           string // 1yr, 3yr
	PaymentOption  string

	// SPAccountScope selects the Cost Explorer account scope for Savings Plans
	// recommendations: "linked" or "payer" (case-insensitive). Empty means
	// linked. Payer scope only applies to a management account.
	SPAccountScope string

	// RIAccountScope selects the Cost Explorer account scope for Reserved
	// Instance recommendations, with the same values as SPAccountScope:
	// "linked" or "payer" (case-insensitive). Empty means linked.
	RIAccountScope string

	AccountFilter  []string
	IncludeRegions []string
	ExcludeRegions []string

	// Savings Plans specific filters
	IncludeSPTypes []string // Compute, EC2Instance, SageMaker, Database
	ExcludeSPTypes []string

	// ExperimentalGCPPlanTerm (GCP Compute Engine only, ignored elsewhere)
	// takes the CUD term from the recommendation's root Commitment plan
	// instead of Term. EXPERIMENTAL: the payload shape is unverified against a
	// live Recommender. Default false keeps Term, defaulting to "1yr".
	ExperimentalGCPPlanTerm bool
}

// Account represents a cloud account/subscription/project.
type Account struct {
	Provider    ProviderType `json:"provider"`
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	DisplayName string       `json:"display_name"`
	IsDefault   bool         `json:"is_default"`
}

// Region represents a cloud region/location.
type Region struct {
	Provider    ProviderType `json:"provider"`
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	DisplayName string       `json:"display_name"`
}

// ComputeDetails represents compute-specific details (EC2, VM, Compute Engine).
//
// VCPU + MemoryGB are populated by per-provider catalog lookups when
// available (Azure: armcompute.ResourceSKU.Capabilities; AWS:
// ec2:DescribeInstanceTypes; GCP: machine-type catalog). They are
// optional — converters that don't yet wire a catalog leave them at the
// zero value, and the JSON tag uses omitempty so unknown values don't
// pollute the API payload.
type ComputeDetails struct {
	InstanceType      string  `json:"instance_type"`
	Platform          string  `json:"platform"`                    // linux, windows
	Tenancy           string  `json:"tenancy"`                     // default, dedicated, host
	Scope             string  `json:"scope"`                       // regional, zonal
	AvailabilityZone  string  `json:"availability_zone,omitempty"` // required for zonal EC2 scope, empty for regional
	GCPCommitmentType string  `json:"gcp_commitment_type,omitempty"`
	VCPU              int     `json:"vcpu,omitempty"`      // 0 = unknown
	MemoryGB          float64 `json:"memory_gb,omitempty"` // 0 = unknown
}

func (d ComputeDetails) GetServiceType() ServiceType {
	return ServiceCompute
}

// GetDetailDescription returns a short human description of the compute
// recommendation. The base form is "<platform>/<tenancy>"; when both VCPU
// and MemoryGB are populated (>0) the size is appended as
// " (<vcpu> vCPU / <memory> GB)" to give the UI a one-line summary
// without forcing the caller to inspect the struct.
func (d ComputeDetails) GetDetailDescription() string {
	base := d.Platform + "/" + d.Tenancy
	if d.VCPU > 0 && d.MemoryGB > 0 {
		// %g trims trailing zeros (16 GB, not 16.000000 GB) but keeps
		// fractional sizes (e.g. 0.5 GB for the smallest Azure SKUs).
		return fmt.Sprintf("%s (%d vCPU / %g GB)", base, d.VCPU, d.MemoryGB)
	}
	return base
}

// DatabaseDetails represents database-specific details (RDS, Azure SQL, Cloud SQL).
type DatabaseDetails struct {
	Engine        string `json:"engine"` // mysql, postgres, sqlserver, etc.
	EngineVersion string `json:"engine_version,omitempty"`
	AZConfig      string `json:"az_config"` // single-az, multi-az
	InstanceClass string `json:"instance_class"`
	Deployment    string `json:"deployment,omitempty"` // Azure: single, pool
}

func (d DatabaseDetails) GetServiceType() ServiceType {
	return ServiceRelationalDB
}

func (d DatabaseDetails) GetDetailDescription() string {
	return d.Engine + "/" + d.AZConfig
}

// CacheDetails represents cache-specific details (ElastiCache, Azure Cache, Memorystore).
type CacheDetails struct {
	Engine   string `json:"engine"` // redis, memcached
	NodeType string `json:"node_type"`
	Shards   int    `json:"shards,omitempty"`
}

func (d CacheDetails) GetServiceType() ServiceType {
	return ServiceCache
}

func (d CacheDetails) GetDetailDescription() string {
	return d.Engine + "/" + d.NodeType
}

// SearchDetails represents search-specific details (OpenSearch, Azure Search).
type SearchDetails struct {
	InstanceType    string `json:"instance_type"`
	MasterNodeType  string `json:"master_node_type,omitempty"`
	MasterNodeCount int    `json:"master_node_count,omitempty"`
}

func (d SearchDetails) GetServiceType() ServiceType {
	return ServiceSearch
}

func (d SearchDetails) GetDetailDescription() string {
	return d.InstanceType
}

// DataWarehouseDetails represents data warehouse-specific details (Redshift, Synapse, BigQuery).
type DataWarehouseDetails struct {
	NodeType      string `json:"node_type"`
	ClusterType   string `json:"cluster_type,omitempty"` // single-node, multi-node
	NumberOfNodes int    `json:"number_of_nodes"`
}

func (d DataWarehouseDetails) GetServiceType() ServiceType {
	return ServiceDataWarehouse
}

func (d DataWarehouseDetails) GetDetailDescription() string {
	return d.NodeType
}

// NoSQLDetails represents NoSQL-specific details (Cosmos DB, DynamoDB,
// Firestore). Engine is the provider-level family ("cosmos", "dynamodb",
// "firestore"); APIType is the cosmos-specific sub-API (sql, mongodb,
// cassandra, gremlin, table) and stays empty for non-cosmos engines.
// ThroughputUnits is the reserved-throughput unit (RU/s for cosmos).
// Zero-value fields indicate the source payload didn't supply the data
// (e.g. SKU string lacks a throughput tier or API-type hint) — do NOT
// treat zero as "definitely zero", only as "unknown".
type NoSQLDetails struct {
	Engine          string `json:"engine"`
	APIType         string `json:"api_type,omitempty"`
	ThroughputUnits int    `json:"throughput_units,omitempty"`
}

func (d NoSQLDetails) GetServiceType() ServiceType {
	return ServiceNoSQL
}

func (d NoSQLDetails) GetDetailDescription() string {
	if d.APIType == "" {
		return d.Engine
	}
	return d.Engine + "/" + d.APIType
}

// SavingsPlanDetails represents AWS Savings Plans specific details.
type SavingsPlanDetails struct {
	PlanType string `json:"plan_type"` // Compute, EC2Instance, SageMaker

	// Currency is the ISO 4217 code HourlyCommitment is denominated in. Azure
	// requires it to match the billing account currency and fails closed when
	// it is empty or malformed; empty is never treated as USD.
	Currency string `json:"currency,omitempty"`

	// Deprecated: never populated; it once held the savings percentage, which is
	// Recommendation.SavingsPercentage. Kept so stored rows still decode.
	Coverage string `json:"coverage,omitempty"`

	// InstanceFamily is the EC2 instance family recommended by Cost Explorer
	// (e.g. "m5"). Only populated for EC2Instance Savings Plans; empty for
	// Compute, SageMaker and Database plans which are family-agnostic. Used at
	// purchase time to add an instanceFamily filter to DescribeSavingsPlansOfferings
	// so the offering resolves to the correct family rather than the
	// lexicographically-smallest across all families in the region.
	InstanceFamily string `json:"instance_family,omitempty"`

	// Region is the AWS region recommended by Cost Explorer for this EC2Instance
	// Savings Plan (e.g. "us-east-1"). Only populated for EC2Instance plans;
	// Compute, SageMaker and Database plans are global and carry no region.
	// Used at purchase time as the region filter for DescribeSavingsPlansOfferings
	// instead of the client's configured region, which may differ.
	Region string `json:"region,omitempty"`

	// OfferingID is the exact Savings Plans offering ID returned by Cost Explorer
	// in SavingsPlansDetails.OfferingId. When non-empty the purchase path uses it
	// directly and skips DescribeSavingsPlansOfferings entirely, which is the
	// safest possible resolution. Only populated when CE provides it.
	OfferingID string `json:"offering_id,omitempty"`

	HourlyCommitment float64 `json:"hourly_commitment"`
}

func (d SavingsPlanDetails) GetServiceType() ServiceType {
	return ServiceSavingsPlansAll
}

func (d SavingsPlanDetails) GetDetailDescription() string {
	return d.PlanType
}

// RIUtilization holds utilization data for a single Reserved Instance over a
// lookback period. The struct is defined here (rather than in a provider
// package) so both AWS and Azure can return the same type and callers can
// treat either provider's results uniformly without a cross-provider import.
//
// AWS field mapping (Cost Explorer GetReservationUtilization):
//
//	ReservedInstanceID  <- dimension key (SUBSCRIPTION_ID group value)
//	PurchasedHours      <- UtilizationsByTime[].Groups[].Utilization.PurchasedHours
//	TotalActualHours    <- UtilizationsByTime[].Groups[].Utilization.TotalActualHours
//	UnusedHours         <- UtilizationsByTime[].Groups[].Utilization.UnusedHours
//	UtilizationPercent  <- derived: (TotalActualHours / PurchasedHours) * 100
//
// Azure field mapping (Consumption ReservationsSummaries, monthly grain):
//
//	ReservedInstanceID  <- Properties.ReservationID
//	PurchasedHours      <- Properties.ReservedHours  (sum across periods)
//	TotalActualHours    <- Properties.UsedHours       (sum across periods)
//	UnusedHours         <- PurchasedHours - TotalActualHours
//	UtilizationPercent  <- derived: (TotalActualHours / PurchasedHours) * 100
//	SKUName             <- Properties.SKUName (Azure-only; empty string for AWS)
type RIUtilization struct {
	ReservedInstanceID string `json:"reserved_instance_id"`

	// SKUName is the Azure reservation SKU (e.g. "Standard_D2s_v3"). It is
	// empty for AWS RIs because Cost Explorer does not return the instance
	// type on the utilization response. Consumers that need it for Azure
	// can populate downstream display from this field; AWS consumers can
	// join on ReservedInstanceID via the EC2 DescribeReservedInstances API.
	SKUName string `json:"sku_name,omitempty"`

	UtilizationPercent float64 `json:"utilization_percent"`
	PurchasedHours     float64 `json:"purchased_hours"`
	TotalActualHours   float64 `json:"total_actual_hours"`
	UnusedHours        float64 `json:"unused_hours"`
}

// AuditRecord is one line in the JSON-lines audit log.
// Status values: "success", "error", "skipped" (dry-run), "skipped_covered" (idempotency).
type AuditRecord struct {
	Timestamp time.Time `json:"timestamp"`

	// RecurringMonthlyCost is the recurring charge in USD per month (the part
	// paid every month after any upfront payment), copied from
	// Recommendation.RecurringMonthlyCost. nil (omitted) means the provider did
	// not report it, which is not the same as a known 0 (all-upfront).
	RecurringMonthlyCost *float64 `json:"recurring_monthly_cost,omitempty"`

	RunID           string         `json:"run_id"`
	Provider        ProviderType   `json:"provider"`
	AccountID       string         `json:"account_id"`
	AccountName     string         `json:"account_name"`
	CredentialScope string         `json:"credential_scope,omitempty"` // Routing identifier, not a verified account ID.
	Region          string         `json:"region"`
	Service         string         `json:"service"`
	ResourceType    string         `json:"resource_type"`
	CommitmentType  CommitmentType `json:"commitment_type"`
	CommitmentID    string         `json:"commitment_id"`
	Status          string         `json:"status"`
	ErrorMessage    string         `json:"error_message"`

	// Source identifies the CUDly surface (cudly-cli / cudly-web) that
	// triggered the purchase. Mirrors the value stamped on the commitment
	// itself via purchase-automation tag/label.
	Source string `json:"source,omitempty"`

	RawRecommendation json.RawMessage `json:"raw_recommendation,omitempty"`
	Term              int             `json:"term_months"`
	Count             int             `json:"count"`
	EstimatedCost     float64         `json:"estimated_cost"` // Upfront payment (Recommendation.CommitmentCost); 0 for no-upfront commitments.
	EstimatedSavings  float64         `json:"estimated_savings"`
	DryRun            bool            `json:"dry_run"`
}
