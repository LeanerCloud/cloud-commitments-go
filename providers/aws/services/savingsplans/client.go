// Package savingsplans provides AWS Savings Plans purchase client
package savingsplans

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/savingsplans"
	"github.com/aws/aws-sdk-go-v2/service/savingsplans/types"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/offeringprice"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/purchasecfg"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/spcommitment"
)

// ErrUnsupportedPartition is returned for Savings Plans offering lookups and
// purchases in a partition the USD-only purchase path cannot price (aws-cn
// bills in CNY).
var ErrUnsupportedPartition = errors.New("savings plans are not supported in the aws-cn partition: the purchase path is USD-only")

// API defines the interface for Savings Plans operations (enables mocking).
type API interface {
	CreateSavingsPlan(ctx context.Context, params *savingsplans.CreateSavingsPlanInput, optFns ...func(*savingsplans.Options)) (*savingsplans.CreateSavingsPlanOutput, error)
	DescribeSavingsPlans(ctx context.Context, params *savingsplans.DescribeSavingsPlansInput, optFns ...func(*savingsplans.Options)) (*savingsplans.DescribeSavingsPlansOutput, error)
	DescribeSavingsPlansOfferings(ctx context.Context, params *savingsplans.DescribeSavingsPlansOfferingsInput, optFns ...func(*savingsplans.Options)) (*savingsplans.DescribeSavingsPlansOfferingsOutput, error)
	DescribeSavingsPlansOfferingRates(ctx context.Context, params *savingsplans.DescribeSavingsPlansOfferingRatesInput, optFns ...func(*savingsplans.Options)) (*savingsplans.DescribeSavingsPlansOfferingRatesOutput, error)
}

// Client handles AWS Savings Plans, scoped to one plan type. Each plan type
// (Compute, EC2Instance, SageMaker, Database) has its own term/payment defaults
// in ServiceConfig, so the client is constructed once per plan type and tags
// the recommendations and existing commitments it returns with the matching
// per-plan-type ServiceType slug.
type Client struct {
	client   API
	region   string
	planType types.SavingsPlanType
}

// NewClient creates a new Savings Plans client scoped to one plan type with
// purchase-path retry/timeout settings. The plan type determines which slug
// GetServiceType returns and which commitments GetExistingCommitments includes.
// See purchasecfg for retry rationale.
func NewClient(cfg aws.Config, planType types.SavingsPlanType) *Client {
	pcfg := purchasecfg.NewConfig(cfg)
	return &Client{
		client:   savingsplans.NewFromConfig(pcfg),
		region:   cfg.Region,
		planType: planType,
	}
}

// SetSavingsPlansAPI sets a custom Savings Plans API client (for testing).
func (c *Client) SetSavingsPlansAPI(api API) {
	c.client = api
}

// GetServiceType returns the per-plan-type service slug (e.g.
// ServiceSavingsPlansCompute for a client constructed with
// SavingsPlanTypeCompute). Falls back to the legacy umbrella constant if the
// plan type is unrecognized — that branch should be unreachable in practice.
func (c *Client) GetServiceType() common.ServiceType {
	return ServiceTypeForPlanType(c.planType)
}

// ServiceTypeForPlanType maps an AWS Savings Plans API plan type to the
// matching common.ServiceType slug. Exported so the AWS provider's
// GetServiceClient dispatch can derive the slug for each registered service.
func ServiceTypeForPlanType(pt types.SavingsPlanType) common.ServiceType {
	switch pt {
	case types.SavingsPlanTypeCompute:
		return common.ServiceSavingsPlansCompute
	case types.SavingsPlanTypeEc2Instance:
		return common.ServiceSavingsPlansEC2Instance
	case types.SavingsPlanTypeSagemaker:
		return common.ServiceSavingsPlansSageMaker
	case types.SavingsPlanTypeDatabase:
		return common.ServiceSavingsPlansDatabase
	}
	return common.ServiceSavingsPlansAll
}

// PlanTypeForServiceType is the inverse mapping: a common.ServiceType slug to
// the AWS Savings Plans API plan type. Returns false for slugs that aren't
// per-plan-type SP services.
func PlanTypeForServiceType(s common.ServiceType) (types.SavingsPlanType, bool) {
	switch s {
	case common.ServiceSavingsPlansCompute:
		return types.SavingsPlanTypeCompute, true
	case common.ServiceSavingsPlansEC2Instance:
		return types.SavingsPlanTypeEc2Instance, true
	case common.ServiceSavingsPlansSageMaker:
		return types.SavingsPlanTypeSagemaker, true
	case common.ServiceSavingsPlansDatabase:
		return types.SavingsPlanTypeDatabase, true
	}
	return "", false
}

// GetRegion returns the region.
func (c *Client) GetRegion() string {
	return c.region
}

// GetRecommendations returns empty as Savings Plans uses centralized Cost Explorer recommendations.
func (c *Client) GetRecommendations(_ context.Context, _ *common.RecommendationParams) ([]common.Recommendation, error) {
	return []common.Recommendation{}, nil
}

// GetExistingCommitments retrieves existing Savings Plans across all pages.
// DescribeSavingsPlans is paginated (NextToken on both input and output); the
// original single-call implementation silently truncated to the first page,
// causing CUDly to under-report existing SPs and recommend redundant purchases
// (issue #1019). The loop mirrors the NextToken accumulator used in the
// MemoryDB and OpenSearch commitment fetches.
func (c *Client) GetExistingCommitments(ctx context.Context) ([]common.Commitment, error) {
	// Each client is scoped to one plan type, so partition the API result by
	// SavingsPlanType and only return commitments matching this client's type.
	// The provider registers four SP services and calls GetExistingCommitments
	// on each; without filtering, every SP commitment would surface four times.
	//
	// An empty planType signals umbrella sentinel mode (the
	// `case common.ServiceSavingsPlansAll` branch in provider.go's
	// GetServiceClient): in that mode, return every commitment unfiltered
	// to match pre-split behavior. Per-plan-type clients still partition.
	commitments := make([]common.Commitment, 0)
	service := c.GetServiceType()
	page := 0
	var nextToken *string

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		page++
		if page > maxCommitmentPages {
			return nil, fmt.Errorf("pagination cap reached after %d pages for Savings Plans commitments (issue #561)", maxCommitmentPages)
		}

		input := &savingsplans.DescribeSavingsPlansInput{
			States: []types.SavingsPlanState{
				types.SavingsPlanStateActive,
				types.SavingsPlanStatePaymentPending,
				types.SavingsPlanStatePendingReturn,
				types.SavingsPlanStateQueued,
			},
			NextToken:  nextToken,
			MaxResults: aws.Int32(100),
		}

		result, err := c.client.DescribeSavingsPlans(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("failed to describe Savings Plans: %w", err)
		}

		for i := range result.SavingsPlans {
			commitment, ok, err := c.toCommitment(result.SavingsPlans[i], service)
			if err != nil {
				return nil, err
			}
			if ok {
				commitments = append(commitments, commitment)
			}
		}

		if result.NextToken == nil || aws.ToString(result.NextToken) == "" {
			break
		}
		nextToken = result.NextToken
	}

	return commitments, nil
}

// spRegion returns the plan's region for EC2 Instance plans only. Compute,
// SageMaker and Database plans apply account-wide, and the recommendation side
// carries no region for them, so a region here would keep the duplicate check
// from ever matching.
func spRegion(sp types.SavingsPlan) string {
	if sp.SavingsPlanType != types.SavingsPlanTypeEc2Instance {
		return ""
	}
	return aws.ToString(sp.Region)
}

// spResourceType is the plan type, with the instance family appended for EC2
// Instance plans, as the duplicate check keys on it. Mirrors the recommendation
// parser (recommendations.spResourceType).
func spResourceType(sp types.SavingsPlan) string {
	if family := aws.ToString(sp.Ec2InstanceFamily); family != "" {
		return string(sp.SavingsPlanType) + ":" + family
	}
	return string(sp.SavingsPlanType)
}

// toCommitment converts a single DescribeSavingsPlans entry into a
// common.Commitment, returning ok=false for entries that should be skipped
// (missing ID, or a plan type that does not match this client's scope). It is
// split out of GetExistingCommitments to keep that function under the
// cyclomatic limit. A start or end date that is missing or not RFC3339 is an
// error naming the plan ID (and the bad value); a zero StartDate would never
// count as recent in the purchase dedupe.
func (c *Client) toCommitment(sp types.SavingsPlan, service common.ServiceType) (common.Commitment, bool, error) {
	if sp.SavingsPlanId == nil {
		return common.Commitment{}, false, nil
	}
	if c.planType != "" && sp.SavingsPlanType != c.planType {
		return common.Commitment{}, false, nil
	}

	commitment := common.Commitment{
		Provider:       common.ProviderAWS,
		CommitmentID:   *sp.SavingsPlanId,
		CommitmentType: common.CommitmentSavingsPlan,
		Service:        service,
		Region:         spRegion(sp),
		ResourceType:   spResourceType(sp),
		Count:          1, // Savings Plans don't have a count
		State:          common.CommitmentState(sp.State),
	}

	if sp.Start == nil {
		return common.Commitment{}, false, fmt.Errorf("savings plan %s: missing start date", *sp.SavingsPlanId)
	}
	startTime, err := time.Parse(time.RFC3339, *sp.Start)
	if err != nil {
		return common.Commitment{}, false, fmt.Errorf("savings plan %s: invalid start date %q: %w", *sp.SavingsPlanId, *sp.Start, err)
	}
	commitment.StartDate = startTime
	if sp.End == nil {
		return common.Commitment{}, false, fmt.Errorf("savings plan %s: missing end date", *sp.SavingsPlanId)
	}
	endTime, err := time.Parse(time.RFC3339, *sp.End)
	if err != nil {
		return common.Commitment{}, false, fmt.Errorf("savings plan %s: invalid end date %q: %w", *sp.SavingsPlanId, *sp.End, err)
	}
	commitment.EndDate = endTime

	return commitment, true, nil
}

// PurchaseCommitment purchases a Savings Plan.
func (c *Client) PurchaseCommitment(ctx context.Context, rec common.Recommendation, opts common.PurchaseOptions) (common.PurchaseResult, error) {
	result := common.PurchaseResult{
		Recommendation: rec,
		DryRun:         false,
		Success:        false,
		Timestamp:      time.Now(),
	}

	commitment, err := spcommitment.Normalize(&rec)
	if err != nil {
		result.Error = err
		return result, result.Error
	}
	result.Recommendation = rec

	offeringID, err := c.findOfferingID(ctx, rec, opts.ExecutionID)
	if err != nil {
		result.Error = fmt.Errorf("failed to find Savings Plans offering: %w", err)
		return result, result.Error
	}

	input := &savingsplans.CreateSavingsPlanInput{
		SavingsPlanOfferingId: aws.String(offeringID),
		Commitment:            aws.String(commitment),
		UpfrontPaymentAmount:  nil, // AWS calculates this based on payment option
		PurchaseTime:          aws.Time(time.Now()),
		Tags:                  buildSavingsPlanTags(opts.Source),
	}

	// Native server-side idempotency (issue #636): a repeated CreateSavingsPlan
	// with the same ClientToken returns the original Savings Plan instead of
	// creating a second one, so re-driving a stranded execution can never
	// double-purchase. The token is deterministic across re-drives (derived from
	// execution_id + rec index). Left unset for the CLI path, which carries no
	// owning execution: it sends once and reports a lost response as unknown.
	if opts.IdempotencyToken != "" {
		input.ClientToken = aws.String(opts.IdempotencyToken)
	}

	response, err := c.client.CreateSavingsPlan(ctx, input, purchasecfg.SingleAttemptIf(opts.IdempotencyToken, func(o *savingsplans.Options) { o.RetryMaxAttempts = 1 })...)
	if err != nil {
		err = purchasecfg.ClassifyUnlessToken(opts.IdempotencyToken, err)
		result.Error = fmt.Errorf("failed to purchase Savings Plan: %w", err)
		return result, result.Error
	}

	if response.SavingsPlanId != nil {
		result.Success = true
		result.CommitmentID = *response.SavingsPlanId
	} else {
		result.Error = purchasecfg.UnknownUnlessToken(opts.IdempotencyToken, fmt.Errorf("purchase response was empty"))
		return result, result.Error
	}

	result.Cost = c.upfrontPaymentAmount(ctx, result.CommitmentID)

	return result, nil
}

// upfrontPaymentAmount reads the upfront charge AWS assigned to a just-created
// Savings Plan. CreateSavingsPlan returns only the ID and AWS derives the
// partial-upfront amount itself, so DescribeSavingsPlans is the only
// authoritative source. Returns nil when it cannot be read: the plan is
// already bought, so a lookup failure must not fail the purchase.
func (c *Client) upfrontPaymentAmount(ctx context.Context, savingsPlanID string) *float64 {
	out, err := c.client.DescribeSavingsPlans(ctx, &savingsplans.DescribeSavingsPlansInput{
		SavingsPlanIds: []string{savingsPlanID},
	})
	if err != nil {
		log.Printf("WARNING: failed to read upfront cost of Savings Plan %s after purchase (plan is bought; cost unrecorded): %v", savingsPlanID, err)
		return nil
	}
	for i := range out.SavingsPlans {
		sp := &out.SavingsPlans[i]
		if aws.ToString(sp.SavingsPlanId) != savingsPlanID {
			continue
		}
		if aws.ToString(sp.UpfrontPaymentAmount) == "" && sp.PaymentOption == types.SavingsPlanPaymentOptionNoUpfront {
			zero := 0.0
			return &zero
		}
		amount, err := strconv.ParseFloat(aws.ToString(sp.UpfrontPaymentAmount), 64)
		if err != nil {
			log.Printf("WARNING: Savings Plan %s has unparseable upfront amount %q (cost unrecorded): %v", savingsPlanID, aws.ToString(sp.UpfrontPaymentAmount), err)
			return nil
		}
		if math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 {
			log.Printf("WARNING: Savings Plan %s has invalid upfront amount %q (cost unrecorded)", savingsPlanID, aws.ToString(sp.UpfrontPaymentAmount))
			return nil
		}
		return &amount
	}
	log.Printf("WARNING: Savings Plan %s not returned by DescribeSavingsPlans after purchase (cost unrecorded)", savingsPlanID)
	return nil
}

// resolveSPPlanType resolves the effective plan type for an offering lookup.
// When the client is scoped to a specific plan type (post-split), it validates
// that the recommendation matches and returns c.planType. Umbrella/legacy
// clients (c.planType == "") fall back to spDetails.PlanType.
func (c *Client) resolveSPPlanType(spPlanType string) (types.SavingsPlanType, error) {
	planType, convErr := convertPlanType(spPlanType)
	if c.planType == "" {
		// Legacy umbrella client: accept any convertible plan type.
		return planType, convErr
	}
	// Scoped client: reject mismatches to prevent buying the wrong product.
	if convErr != nil {
		return "", convErr
	}
	if planType != c.planType {
		return "", fmt.Errorf(
			"recommendation plan type %q does not match client scope %q",
			spPlanType, c.planType,
		)
	}
	return c.planType, nil
}

// buildSPOfferingsInput constructs the DescribeSavingsPlansOfferings request.
// For EC2Instance plans it adds region and instanceFamily filters using the
// recommendation's own region/family (from CE SavingsPlansDetails). recRegion
// and instanceFamily are ignored for Compute, SageMaker, and Database plans
// which are global and carry no region or family property.
//
// Supported filter attributes for DescribeSavingsPlansOfferings:
//   - SavingsPlanOfferingFilterAttributeRegion       ("region")
//   - SavingsPlanOfferingFilterAttributeInstanceFamily ("instanceFamily")
func (c *Client) buildSPOfferingsInput(planType types.SavingsPlanType, termSeconds int64, paymentOption types.SavingsPlanPaymentOption, instanceFamily, recRegion string) *savingsplans.DescribeSavingsPlansOfferingsInput {
	input := &savingsplans.DescribeSavingsPlansOfferingsInput{
		PlanTypes:      []types.SavingsPlanType{planType},
		Durations:      []int64{termSeconds},
		PaymentOptions: []types.SavingsPlanPaymentOption{paymentOption},
		// Pin to USD so non-USD currency offerings are excluded server-side.
		Currencies: []types.CurrencyCode{types.CurrencyCodeUsd},
	}
	// EC2Instance SPs are region-scoped and family-scoped. Apply both filters
	// using the recommendation's own values from CE (recRegion, instanceFamily),
	// never the client's configured region. Compute, SageMaker, and Database SPs are global
	// and do not carry region or family properties.
	if planType == types.SavingsPlanTypeEc2Instance {
		// findOfferingID refuses an EC2Instance plan with no region before
		// getting here, so recRegion is always set.
		filters := []types.SavingsPlanOfferingFilterElement{{
			Name:   types.SavingsPlanOfferingFilterAttributeRegion,
			Values: []string{recRegion},
		}}
		if instanceFamily != "" {
			filters = append(filters, types.SavingsPlanOfferingFilterElement{
				Name:   types.SavingsPlanOfferingFilterAttributeInstanceFamily,
				Values: []string{instanceFamily},
			})
		}
		input.Filters = filters
	}
	return input
}

// spOffering holds the offering ID and the Properties-extracted instance family
// and region for a single DescribeSavingsPlansOfferings result. Used by the
// EC2Instance strict lookup to validate that the surviving offerings are
// unambiguous before committing to one.
type spOffering struct {
	id             string
	instanceFamily string
	region         string
	planType       types.SavingsPlanType
	paymentOption  types.SavingsPlanPaymentOption
	durationSecs   int64
}

// decodeOfferingProps converts a DescribeSavingsPlansOfferings result entry
// into an spOffering by extracting the OfferingId and reading the Properties
// slice for the instance-family and region values. Extracted to keep
// collectSPOfferings under the gocyclo-10 threshold.
func decodeOfferingProps(o types.SavingsPlanOffering) (spOffering, bool) {
	if o.OfferingId == nil {
		return spOffering{}, false
	}
	off := spOffering{id: *o.OfferingId, planType: o.PlanType, durationSecs: o.DurationSeconds, paymentOption: o.PaymentOption}
	for _, p := range o.Properties {
		switch p.Name {
		case types.SavingsPlanOfferingPropertyKeyInstanceFamily:
			off.instanceFamily = aws.ToString(p.Value)
		case types.SavingsPlanOfferingPropertyKeyRegion:
			off.region = aws.ToString(p.Value)
		}
	}
	return off, true
}

// collectSPOfferings paginates DescribeSavingsPlansOfferings and returns every
// result as an spOffering (with Properties decoded). The caller validates the
// result set's consistency and picks the appropriate offering ID.
func (c *Client) collectSPOfferings(ctx context.Context, input *savingsplans.DescribeSavingsPlansOfferingsInput) ([]spOffering, error) {
	t0 := time.Now()
	page := 0
	var offerings []spOffering
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page++
		if page > maxOfferingPages {
			return nil, fmt.Errorf("pagination cap reached after %d pages for Savings Plans offering lookup (issue #688)", maxOfferingPages)
		}
		result, err := c.client.DescribeSavingsPlansOfferings(ctx, input)
		if err != nil {
			log.Printf("purchase[SavingsPlans]: DescribeSavingsPlansOfferings page %d failed after %s: %v", page, time.Since(t0), err)
			return nil, fmt.Errorf("failed to describe Savings Plans offerings: %w", err)
		}
		log.Printf("purchase[SavingsPlans]: DescribeSavingsPlansOfferings page %d returned %d results in %s",
			page, len(result.SearchResults), time.Since(t0))
		for i := range result.SearchResults {
			if off, ok := decodeOfferingProps(result.SearchResults[i]); ok {
				offerings = append(offerings, off)
			}
		}
		if result.NextToken == nil || aws.ToString(result.NextToken) == "" {
			break
		}
		input.NextToken = result.NextToken
	}
	return offerings, nil
}

// checkedPlanType fails closed on unsupported partitions before any AWS call
// (the pinned USD currency filter and USD OfferingDetails are wrong for
// CNY-billed partitions), then resolves the plan type.
func (c *Client) checkedPlanType(rec common.Recommendation, spDetails *common.SavingsPlanDetails) (types.SavingsPlanType, error) {
	// Every region the request can carry: the client's, the recommendation's
	// and the plan details' (which feeds the EC2Instance region filter).
	for _, r := range []string{c.region, rec.Region, spDetails.Region} {
		if offeringprice.IsChinaRegion(r) {
			return "", fmt.Errorf("%w (region %q)", ErrUnsupportedPartition, r)
		}
	}
	planType, err := c.resolveSPPlanType(spDetails.PlanType)
	if err != nil {
		return "", err
	}
	// An EC2 Instance plan is region-scoped: buying in the client's region when
	// the recommendation names none could commit money where nobody chose.
	if planType == types.SavingsPlanTypeEc2Instance && spDetails.Region == "" {
		return "", fmt.Errorf("%w: EC2 Instance Savings Plan recommendation has no region", common.ErrRefusedBeforePurchase)
	}
	return planType, nil
}

// findOfferingID finds the appropriate Savings Plans offering ID.
// execID is the purchase execution UUID for log correlation; pass "" when
// calling outside of a purchase flow.
func (c *Client) findOfferingID(ctx context.Context, rec common.Recommendation, execID string) (string, error) {
	spDetails, ok := rec.Details.(*common.SavingsPlanDetails)
	if !ok || spDetails == nil {
		return "", fmt.Errorf("invalid service details for Savings Plans")
	}

	tag := execID
	if tag == "" {
		tag = "no-exec"
	}

	// Validate before trusting a CE-supplied offering ID so an invalid plan
	// type, term or payment option fails loud instead of reaching the purchase.
	planType, err := c.checkedPlanType(rec, spDetails)
	if err != nil {
		return "", err
	}
	termSeconds, err := convertTermToSeconds(rec.Term)
	if err != nil {
		return "", err
	}
	paymentOption, err := convertPaymentOption(rec.PaymentOption)
	if err != nil {
		return "", err
	}

	input := c.buildSPOfferingsInput(planType, termSeconds, paymentOption, spDetails.InstanceFamily, spDetails.Region)

	// A stored offering ID can be stale or belong to a different term or
	// payment option, so confirm it still matches the requested parameters.
	if spDetails.OfferingID != "" {
		return c.confirmStoredOfferingID(ctx, input, spDetails.OfferingID, tag)
	}

	t0 := time.Now()
	log.Printf("purchase[%s]: SavingsPlans findOfferingID starting (planType=%s term=%s payment=%s)",
		tag, planType, rec.Term, rec.PaymentOption)

	var offeringID string
	if planType == types.SavingsPlanTypeEc2Instance {
		offeringID, err = c.lookupEC2OfferingIDStrict(ctx, input, spDetails.InstanceFamily, spDetails.Region)
	} else {
		offeringID, err = c.lookupOfferingID(ctx, input)
	}
	if err != nil {
		log.Printf("purchase[%s]: SavingsPlans findOfferingID failed after %s: %v", tag, time.Since(t0), err)
	} else {
		log.Printf("purchase[%s]: SavingsPlans findOfferingID found offering in %s", tag, time.Since(t0))
	}
	return offeringID, err
}

// confirmStoredOfferingID fails closed unless the offerings query filtered to
// storedID returns that offering and its plan type, duration, payment option
// and (when the response carries them) instance family and region equal the
// requested values in input. Family and region are optional in the response, so
// AWS's own filter stays the source when they are absent.
func (c *Client) confirmStoredOfferingID(ctx context.Context, input *savingsplans.DescribeSavingsPlansOfferingsInput, storedID, tag string) (string, error) {
	input.OfferingIds = []string{storedID}
	offerings, err := c.collectSPOfferings(ctx, input)
	if err != nil {
		return "", err
	}
	for _, o := range offerings {
		if o.id == storedID && offeringMatchesInput(o, input) {
			log.Printf("purchase[%s]: SavingsPlans findOfferingID: confirmed stored OfferingID %s", tag, storedID)
			return storedID, nil
		}
	}
	return "", fmt.Errorf("stored Savings Plans offering %s does not match the requested plan type, term or payment option", storedID)
}

func offeringMatchesInput(o spOffering, input *savingsplans.DescribeSavingsPlansOfferingsInput) bool {
	if o.planType != input.PlanTypes[0] || o.durationSecs != input.Durations[0] || o.paymentOption != input.PaymentOptions[0] {
		return false
	}
	for _, f := range input.Filters {
		got := o.region
		if f.Name == types.SavingsPlanOfferingFilterAttributeInstanceFamily {
			got = o.instanceFamily
		}
		if got != "" && !slices.Contains(f.Values, got) {
			return false
		}
	}
	return true
}

// offeringMismatch names the first field of o that differs from the request, or
// returns "" when all match. Unlike offeringMatchesInput, a missing family or
// region property is a mismatch.
func offeringMismatch(o spOffering, input *savingsplans.DescribeSavingsPlansOfferingsInput, family, region string) string {
	switch {
	case o.planType != input.PlanTypes[0]:
		return "plan type"
	case o.durationSecs != input.Durations[0]:
		return "term"
	case o.paymentOption != input.PaymentOptions[0]:
		return "payment option"
	case o.region != region:
		return "region"
	case family != "" && o.instanceFamily != family:
		return "instance family"
	}
	return ""
}

func requireOfferingsMatch(offerings []spOffering, input *savingsplans.DescribeSavingsPlansOfferingsInput, family, region string) error {
	for _, o := range offerings {
		if field := offeringMismatch(o, input, family, region); field != "" {
			return fmt.Errorf("%w: EC2Instance SP offering %s does not match the request (%s)", common.ErrRefusedBeforePurchase, o.id, field)
		}
	}
	return nil
}

// lookupEC2OfferingIDStrict resolves the offering ID for an EC2Instance Savings
// Plan and validates that the surviving offerings are unambiguous: all must
// belong to the same instance family and the same region. If the result set
// spans multiple families or multiple regions, or is empty, the function
// returns an error rather than silently committing to the wrong workload.
//
// expectedFamily and expectedRegion are the values from the CE recommendation;
// they are included in the error message when the result set is ambiguous so
// operators can diagnose mismatches quickly.
func (c *Client) lookupEC2OfferingIDStrict(ctx context.Context, input *savingsplans.DescribeSavingsPlansOfferingsInput, expectedFamily, expectedRegion string) (string, error) {
	offerings, err := c.collectSPOfferings(ctx, input)
	if err != nil {
		return "", err
	}
	if len(offerings) == 0 {
		return "", fmt.Errorf("no EC2Instance Savings Plans offerings found (expected family=%q region=%q) — cannot purchase", expectedFamily, expectedRegion)
	}

	// Validate that all surviving offerings share a single instance family and
	// a single region. Multiple distinct values mean the filters did not narrow
	// the result set enough to identify the correct workload unambiguously.
	families := make(map[string]struct{})
	regions := make(map[string]struct{})
	for _, o := range offerings {
		if o.instanceFamily != "" {
			families[o.instanceFamily] = struct{}{}
		}
		if o.region != "" {
			regions[o.region] = struct{}{}
		}
	}

	if len(families) > 1 {
		return "", fmt.Errorf(
			"EC2Instance SP offering lookup returned %d distinct instance families %v (expected %q region=%q): ambiguous — refusing to purchase to avoid committing to the wrong workload",
			len(families), mapKeys(families), expectedFamily, expectedRegion,
		)
	}
	if len(regions) > 1 {
		return "", fmt.Errorf(
			"EC2Instance SP offering lookup returned %d distinct regions %v (expected family=%q region=%q): ambiguous — refusing to purchase",
			len(regions), mapKeys(regions), expectedFamily, expectedRegion,
		)
	}

	// The server-side filter is not trusted: every surviving offering must
	// state the requested plan type, term, payment option, family and region.
	if err := requireOfferingsMatch(offerings, input, expectedFamily, expectedRegion); err != nil {
		return "", err
	}

	// Sort IDs for a stable, deterministic result.
	ids := make([]string, 0, len(offerings))
	for _, o := range offerings {
		ids = append(ids, o.id)
	}
	sort.Strings(ids)
	return ids[0], nil
}

// convertPlanType converts a plan type string to AWS SDK type.
func convertPlanType(planType string) (types.SavingsPlanType, error) {
	switch planType {
	case "Compute":
		return types.SavingsPlanTypeCompute, nil
	case "EC2Instance":
		return types.SavingsPlanTypeEc2Instance, nil
	case "SageMaker", "Sagemaker":
		return types.SavingsPlanTypeSagemaker, nil
	case "Database":
		return types.SavingsPlanTypeDatabase, nil
	default:
		return "", fmt.Errorf("unsupported Savings Plan type: %s", planType)
	}
}

// convertTermToSeconds converts a term string to seconds for the AWS Savings
// Plans API. Returns an error on any unrecognized or empty input so callers
// fail loud rather than silently buying the wrong commitment length.
func convertTermToSeconds(term common.Term) (int64, error) {
	t, ok := common.ParseTermSpelling(term, common.SpellCanonical|common.SpellBareYears)
	if !ok {
		return 0, fmt.Errorf("unsupported Savings Plans term %q: must be one of 1yr, 1, 3yr, 3", term)
	}
	return int64(t.Years()) * 365 * 86400, nil
}

// convertPaymentOption converts a payment option string to the AWS SDK type.
// Returns an error on any unrecognized or empty input so callers fail loud
// rather than silently buying the wrong (and potentially most expensive)
// payment option.
func convertPaymentOption(paymentOption common.PaymentOption) (types.SavingsPlanPaymentOption, error) {
	switch paymentOption {
	case "All Upfront", common.PaymentAllUpfront:
		return types.SavingsPlanPaymentOptionAllUpfront, nil
	case "Partial Upfront", common.PaymentPartialUpfront:
		return types.SavingsPlanPaymentOptionPartialUpfront, nil
	case "No Upfront", common.PaymentNoUpfront:
		return types.SavingsPlanPaymentOptionNoUpfront, nil
	default:
		return "", fmt.Errorf("unsupported Savings Plans payment option %q: must be one of All Upfront, all-upfront, Partial Upfront, partial-upfront, No Upfront, no-upfront", paymentOption)
	}
}

// maxOfferingPages is the maximum number of DescribeSavingsPlansOfferings
// pages to walk before giving up. Exceeding the cap returns a diagnostic error
// instead of timing out the Lambda budget (issue #688).
const maxOfferingPages = 5

// maxCommitmentPages is the maximum number of DescribeSavingsPlans pages to
// walk when listing existing commitments. 100 pages * 100 items/page = 10,000
// SPs, which is a realistic upper bound for even large enterprise accounts.
// Exceeding the cap returns an error rather than a partial list: these results
// feed the duplicate-purchase guards, so a truncated list must fail loud
// (issue #561).
const maxCommitmentPages = 100

// lookupOfferingID resolves the offering ID for non-EC2Instance Savings Plans
// (Compute, SageMaker, Database). These plan types are global and family-agnostic
// so no family/region ambiguity check is needed; a stable sort provides a
// deterministic tie-break when multiple offerings survive the server-side filters.
// EC2Instance SPs use lookupEC2OfferingIDStrict instead.
func (c *Client) lookupOfferingID(ctx context.Context, input *savingsplans.DescribeSavingsPlansOfferingsInput) (string, error) {
	offerings, err := c.collectSPOfferings(ctx, input)
	if err != nil {
		return "", err
	}
	if len(offerings) == 0 {
		return "", fmt.Errorf("no Savings Plans offerings found (issue #688)")
	}
	ids := make([]string, 0, len(offerings))
	for _, o := range offerings {
		ids = append(ids, o.id)
	}
	// Sort for a stable, deterministic tie-break when multiple offerings
	// survive the server-side filters. The first ID after sorting is returned.
	sort.Strings(ids)
	return ids[0], nil
}

// mapKeys extracts the keys from a string set (map[string]struct{}) as a
// sorted slice for deterministic error messages.
func mapKeys(m map[string]struct{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// buildSavingsPlanTags returns the tag map to stamp onto a newly-created
// Savings Plan. The Tags map on CreateSavingsPlanInput accepts tags at
// purchase time, so no follow-up call is needed. When source is empty the
// purchase-automation tag is skipped rather than writing an empty value.
func buildSavingsPlanTags(source string) map[string]string {
	tags := map[string]string{
		"Tool":         "CUDly",
		"PurchaseDate": time.Now().Format("2006-01-02"),
	}
	if source != "" {
		tags[common.PurchaseTagKey] = source
	}
	return tags
}
