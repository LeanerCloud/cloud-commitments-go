// Package elasticache provides AWS ElastiCache Reserved Cache Nodes client
package elasticache

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/offeringprice"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/purchasecfg"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/purchaseguard"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/reservationexpiry"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/reservationstate"
	"github.com/LeanerCloud/cloud-commitments-go/providers/aws/internal/tagging"
)

// API defines the interface for ElastiCache operations (enables mocking).
type API interface {
	DescribeReservedCacheNodesOfferings(ctx context.Context, params *elasticache.DescribeReservedCacheNodesOfferingsInput, optFns ...func(*elasticache.Options)) (*elasticache.DescribeReservedCacheNodesOfferingsOutput, error)
	PurchaseReservedCacheNodesOffering(ctx context.Context, params *elasticache.PurchaseReservedCacheNodesOfferingInput, optFns ...func(*elasticache.Options)) (*elasticache.PurchaseReservedCacheNodesOfferingOutput, error)
	DescribeReservedCacheNodes(ctx context.Context, params *elasticache.DescribeReservedCacheNodesInput, optFns ...func(*elasticache.Options)) (*elasticache.DescribeReservedCacheNodesOutput, error)
}

// Client handles AWS ElastiCache Reserved Cache Nodes.
type Client struct {
	client API
	region string
}

// NewClient creates a new ElastiCache client with purchase-path retry/timeout
// settings. See purchasecfg for rationale.
func NewClient(cfg aws.Config) *Client {
	pcfg := purchasecfg.NewConfig(cfg)
	return &Client{
		client: elasticache.NewFromConfig(pcfg),
		region: cfg.Region,
	}
}

// SetElastiCacheAPI sets a custom ElastiCache API client (for testing).
func (c *Client) SetElastiCacheAPI(api API) {
	c.client = api
}

// GetServiceType returns the service type.
func (c *Client) GetServiceType() common.ServiceType {
	return common.ServiceCache
}

// GetRegion returns the region.
func (c *Client) GetRegion() string {
	return c.region
}

// GetRecommendations returns empty as ElastiCache uses centralized Cost Explorer recommendations.
func (c *Client) GetRecommendations(_ context.Context, _ *common.RecommendationParams) ([]common.Recommendation, error) {
	return []common.Recommendation{}, nil
}

// GetExistingCommitments retrieves existing ElastiCache Reserved Cache Nodes.
func (c *Client) GetExistingCommitments(ctx context.Context) ([]common.Commitment, error) {
	commitments := make([]common.Commitment, 0)
	var marker *string

	for page := 0; ; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if page >= maxListPages {
			return nil, fmt.Errorf("pagination cap reached after %d pages for ElastiCache reserved cache nodes (issue #561)", maxListPages)
		}
		input := &elasticache.DescribeReservedCacheNodesInput{
			Marker:     marker,
			MaxRecords: aws.Int32(100),
		}

		response, err := c.client.DescribeReservedCacheNodes(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("failed to describe reserved cache nodes: %w", err)
		}

		for i := range response.ReservedCacheNodes {
			node := &response.ReservedCacheNodes[i]
			state := common.CommitmentState(aws.ToString(node.State))
			if !reservationstate.IsOwned(state) {
				continue
			}

			if aws.ToString(node.ProductDescription) == "" {
				log.Printf("WARNING: ElastiCache reservation %s has no engine; matching any cache engine during duplicate checks", aws.ToString(node.ReservedCacheNodeId))
			}

			commitment := common.Commitment{
				Provider:       common.ProviderAWS,
				CommitmentID:   aws.ToString(node.ReservedCacheNodeId),
				CommitmentType: common.CommitmentReservedInstance,
				Service:        common.ServiceCache,
				Region:         c.region,
				ResourceType:   aws.ToString(node.CacheNodeType),
				Engine:         aws.ToString(node.ProductDescription),
				Count:          int(aws.ToInt32(node.CacheNodeCount)),
				State:          state,
				StartDate:      aws.ToTime(node.StartTime),
				EndDate:        reservationexpiry.EndDate(aws.ToTime(node.StartTime), aws.ToInt32(node.Duration)),
			}

			commitments = append(commitments, commitment)
		}

		if response.Marker == nil || aws.ToString(response.Marker) == "" {
			break
		}
		marker = response.Marker
	}

	return commitments, nil
}

// PurchaseCommitment purchases an ElastiCache Reserved Cache Node.
func (c *Client) PurchaseCommitment(ctx context.Context, rec common.Recommendation, opts common.PurchaseOptions) (common.PurchaseResult, error) {
	if err := offeringprice.RequireClientRegion(rec.Region, c.region); err != nil {
		return common.PurchaseResult{Recommendation: rec, Timestamp: time.Now(), Error: err}, err
	}
	// Refuse before any lookup or idempotency short-circuit so a bad count
	// never reaches AWS and a re-drive cannot mask it.
	count, err := offeringprice.PurchaseCount(rec.Count)
	if err != nil {
		err = fmt.Errorf("%w: %w", common.ErrRefusedBeforePurchase, err)
		return common.PurchaseResult{Recommendation: rec, Timestamp: time.Now(), Error: err}, err
	}
	return c.purchase(ctx, rec, count, opts)
}

func (c *Client) purchase(ctx context.Context, rec common.Recommendation, count int32, opts common.PurchaseOptions) (common.PurchaseResult, error) {
	result := common.PurchaseResult{
		Recommendation: rec,
		DryRun:         false,
		Success:        false,
		Timestamp:      time.Now(),
	}

	offeringID, err := c.findOfferingID(ctx, rec, opts.ExecutionID)
	if err != nil {
		result.Error = fmt.Errorf("failed to find offering: %w", err)
		return result, result.Error
	}

	// When an idempotency token is supplied (issue #641) the reservation ID is
	// derived deterministically from it, so a re-drive sends the identical
	// ReservedCacheNodeId and ElastiCache rejects the duplicate server-side
	// (ReservedCacheNodeAlreadyExistsFault). On the no-token CLI path
	// (issue #687) compose a rich, self-describing identifier matching the
	// Azure DisplayName format so operators can identify the reservation in
	// the AWS console without cross-referencing CUDly's purchase audit log.
	reservationID := deriveReservationID(rec, opts.IdempotencyToken)

	// Idempotency dedupe guard (issue #641): short-circuit if a reservation
	// already exists under the derived ID; fail loud on lookup error.
	if existingID, shortCircuit, guardErr := c.idempotencyGuard(ctx, opts.IdempotencyToken, reservationID); guardErr != nil {
		result.Error = guardErr
		return result, result.Error
	} else if shortCircuit {
		result.Success = true
		result.ExistingCommitment = true
		result.CommitmentID = existingID
		return result, nil
	}

	// After the dedupe: a re-drive that already bought must not be refused for a
	// later price rise (memorydb/client.go does the same).
	if err = c.checkApprovedUpfront(ctx, rec, count, offeringID); err != nil {
		result.Error = fmt.Errorf("%w: %w", common.ErrRefusedBeforePurchase, err)
		return result, result.Error
	}

	input := &elasticache.PurchaseReservedCacheNodesOfferingInput{
		ReservedCacheNodesOfferingId: aws.String(offeringID),
		CacheNodeCount:               aws.Int32(count),
		ReservedCacheNodeId:          aws.String(reservationID),
		Tags:                         c.createPurchaseTags(rec, opts.Source),
	}

	// With no token the API cannot dedupe, so an SDK retry after a lost response
	// could re-send the purchase: send once and report a lost response as
	// unknown (precedent: ec2/client.go).
	response, err := c.client.PurchaseReservedCacheNodesOffering(ctx, input, purchasecfg.SingleAttemptIf(opts.IdempotencyToken, func(o *elasticache.Options) { o.RetryMaxAttempts = 1 })...)
	if err != nil {
		if existingID, recovered := c.recoverAlreadyExists(ctx, opts.IdempotencyToken, reservationID, err); recovered {
			result.Success = true
			result.ExistingCommitment = true
			result.CommitmentID = existingID
			return result, nil
		}
		err = purchasecfg.ClassifyUnlessToken(opts.IdempotencyToken, err)
		result.Error = fmt.Errorf("failed to purchase Reserved Cache Node: %w", err)
		return result, result.Error
	}

	if response.ReservedCacheNode != nil {
		result.Success = true
		result.CommitmentID = aws.ToString(response.ReservedCacheNode.ReservedCacheNodeId)
		// FixedPrice is per node; the reservation total is FixedPrice x count.
		if rn := response.ReservedCacheNode; rn.FixedPrice != nil && rn.CacheNodeCount != nil {
			total := *rn.FixedPrice * float64(*rn.CacheNodeCount)
			result.Cost = &total
		}
	} else {
		result.Error = purchasecfg.UnknownUnlessToken(opts.IdempotencyToken, fmt.Errorf("purchase response was empty"))
		return result, result.Error
	}

	return result, nil
}

// deriveReservationID returns the token-derived ID, or on the no-token CLI path
// a self-describing one (see the comment at the call site).
func deriveReservationID(rec common.Recommendation, token string) string {
	if id := common.IdempotentReservationID("elasticache-id-", token); id != "" {
		return id
	}
	return common.BuildReservationName(common.ReservationNameFields{
		Service:      "cache",
		Region:       rec.Region,
		ResourceType: rec.ResourceType,
		Count:        rec.Count,
		Term:         string(rec.Term),
		Payment:      string(rec.PaymentOption),
		Now:          time.Now(),
	}, "elasticache-reserved-")
}

// checkApprovedUpfront refuses an offering whose total upfront (FixedPrice, per
// node, x count) exceeds the approved recommendation's upfront by more than
// offeringprice.UpfrontTolerance, or whose price cannot be compared with it.
// Mirrors memorydb.checkApprovedUpfront (same semantics; keep them in step).
// The shared comparison is offeringprice.CheckUpfront. ElastiCache has no
// server-side price cap, so this is the only guard. The offering is read back
// by ID, and only when an upfront was approved: CommitmentCost 0 means no
// upfront or no figure, so there is nothing to compare. The offering carries no
// currency field, so only the recommendation's currency can be checked.
func (c *Client) checkApprovedUpfront(ctx context.Context, rec common.Recommendation, count int32, offeringID string) error {
	approved := rec.CommitmentCost
	if offeringprice.NoUpfrontApproved(approved) {
		return nil
	}
	if cur := rec.CommitmentCurrency; cur != "" && !strings.EqualFold(cur, "USD") {
		return fmt.Errorf("ElastiCache recommendation upfront is in %s; the approved upfront check supports USD only", cur)
	}
	out, err := c.client.DescribeReservedCacheNodesOfferings(ctx, &elasticache.DescribeReservedCacheNodesOfferingsInput{
		ReservedCacheNodesOfferingId: aws.String(offeringID),
	})
	if err != nil {
		return fmt.Errorf("failed to read ElastiCache offering %s for the approved upfront check: %w", offeringID, err)
	}
	if len(out.ReservedCacheNodesOfferings) != 1 {
		return fmt.Errorf("ElastiCache offering %s: expected 1 offering for the approved upfront check, got %d", offeringID, len(out.ReservedCacheNodesOfferings))
	}
	off := out.ReservedCacheNodesOfferings[0]
	// A No Upfront offering has no price (or currency) to check; the total still
	// goes through CheckUpfront so a corrupt approved figure is refused.
	if aws.ToString(off.OfferingType) != "No Upfront" {
		if off.FixedPrice == nil {
			return fmt.Errorf("ElastiCache offering %s has no FixedPrice; cannot compare it with the approved upfront %.2f", offeringID, approved)
		}
		if _, err := offeringprice.AssumedUSD("ElastiCache", c.region); err != nil {
			return fmt.Errorf("ElastiCache offering %s: %w", offeringID, err)
		}
	}
	if err := offeringprice.CheckUpfront("ElastiCache", aws.ToFloat64(off.FixedPrice)*float64(count), approved); err != nil {
		return fmt.Errorf("ElastiCache offering %s: %w", offeringID, err)
	}
	return nil
}

// findReservationByID looks for a nonterminal reserved cache node
// with the given ReservedCacheNodeId (issue #641), so a re-driven purchase can
// short-circuit instead of buying a second node. Retired/expired nodes are
// excluded (same state filter as GetExistingCommitments).
func (c *Client) findReservationByID(ctx context.Context, reservationID string) (reservedID string, found bool, err error) {
	response, err := c.client.DescribeReservedCacheNodes(ctx, &elasticache.DescribeReservedCacheNodesInput{
		ReservedCacheNodeId: aws.String(reservationID),
	})
	if err != nil {
		// ElastiCache returns ReservedCacheNodeNotFound for an unknown reservation
		// ID; treat that as "not found" (a first-time purchase), not a lookup
		// failure. Any other error is a genuine failure.
		var notFound *types.ReservedCacheNodeNotFoundFault
		if errors.As(err, &notFound) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("failed to describe reserved cache nodes for idempotency check: %w", err)
	}
	for i := range response.ReservedCacheNodes {
		node := &response.ReservedCacheNodes[i]
		state := common.CommitmentState(aws.ToString(node.State))
		if !reservationstate.IsOwned(state) {
			continue
		}
		if node.ReservedCacheNodeId != nil {
			return aws.ToString(node.ReservedCacheNodeId), true, nil
		}
	}
	return "", false, nil
}

// idempotencyGuard short-circuits a re-drive (issue #641); see purchaseguard.Guard.
func (c *Client) idempotencyGuard(ctx context.Context, token, reservationID string) (existingID string, found bool, err error) {
	return purchaseguard.Guard(ctx, token, "ElastiCache reservation", func(ctx context.Context) (string, bool, error) {
		return c.findReservationByID(ctx, reservationID)
	})
}

// recoverAlreadyExists adopts the existing reservation when AWS rejects a
// duplicate ID (issue #641); see purchaseguard.Recover.
func (c *Client) recoverAlreadyExists(ctx context.Context, token, reservationID string, purchaseErr error) (string, bool) {
	return purchaseguard.Recover[*types.ReservedCacheNodeAlreadyExistsFault](ctx, token, "ElastiCache reservation", purchaseErr, func(ctx context.Context) (string, bool, error) {
		return c.findReservationByID(ctx, reservationID)
	})
}

// maxOfferingPages is the maximum number of DescribeReservedCacheNodesOfferings
// pages to walk before giving up. At MaxRecords=100 per page this caps the
// search at 500 offerings. Exceeding the cap returns a diagnostic error instead
// of timing out the Lambda budget (issue #688).
const maxOfferingPages = 5

// maxListPages bounds the full-list scans (existing commitments and the
// valid-resource-types sweep). At 100 per page this is far above any real
// account; hitting it means a token cycle or runaway API, so the scan fails
// loud instead of looping or returning a partial list (issue #561).
const maxListPages = 50

// findOfferingID finds the appropriate Reserved Cache Node offering ID.
// execID is the purchase execution UUID for log correlation; pass "" when
// calling outside of a purchase flow (GetOfferingDetails).
func (c *Client) findOfferingID(ctx context.Context, rec common.Recommendation, execID string) (string, error) {
	details, ok := rec.Details.(*common.CacheDetails)
	if !ok || details == nil {
		return "", fmt.Errorf("invalid service details for ElastiCache")
	}
	offeringType, err := c.convertPaymentOption(rec.PaymentOption)
	if err != nil {
		return "", err
	}
	engine := strings.ToLower(strings.TrimSpace(details.Engine))
	if engine == "" {
		return "", fmt.Errorf("ElastiCache recommendation for %s has no engine (Cost Explorer omitted ProductDescription); refusing to guess between redis, valkey and memcached", rec.ResourceType)
	}
	return c.paginateElastiCacheOfferings(ctx, rec, engine, offeringType, execID)
}

// paginateElastiCacheOfferings walks DescribeReservedCacheNodesOfferings pages and returns
// the first matching offering ID. It caps at maxOfferingPages to prevent Lambda
// timeout exhaustion (issue #688).
func (c *Client) paginateElastiCacheOfferings(ctx context.Context, rec common.Recommendation, engine, offeringType, execID string) (string, error) {
	duration, wantSeconds, err := c.getDurationSeconds(rec.Term)
	if err != nil {
		return "", err
	}
	tag := purchasecfg.ResolveTag(execID)
	t0 := time.Now()
	log.Printf("purchase[%s]: ElastiCache findOfferingID starting (nodeType=%s engine=%s duration=%s payment=%s)",
		tag, rec.ResourceType, engine, duration, offeringType)

	var marker *string
	page := 0
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		page++
		if page > maxOfferingPages {
			return "", fmt.Errorf("pagination cap reached after %d pages for ElastiCache %s %s %s (issue #688)",
				maxOfferingPages, rec.ResourceType, engine, rec.PaymentOption)
		}
		input := &elasticache.DescribeReservedCacheNodesOfferingsInput{
			CacheNodeType:      aws.String(rec.ResourceType),
			ProductDescription: aws.String(engine),
			Duration:           aws.String(duration),
			OfferingType:       aws.String(offeringType),
			MaxRecords:         aws.Int32(100),
			Marker:             marker,
		}
		pageStart := time.Now()
		result, err := c.client.DescribeReservedCacheNodesOfferings(ctx, input)
		if err != nil {
			log.Printf("purchase[%s]: ElastiCache findOfferingID page %d failed after %s (total %s): %v",
				tag, page, time.Since(pageStart), time.Since(t0), err)
			return "", fmt.Errorf("failed to describe offerings: %w", err)
		}
		log.Printf("purchase[%s]: ElastiCache findOfferingID page %d: %d offerings in %s",
			tag, page, len(result.ReservedCacheNodesOfferings), time.Since(pageStart))
		if id, scanErr := scanElastiCacheOfferingPage(result.ReservedCacheNodesOfferings, rec, offeringType, engine, wantSeconds); scanErr != nil {
			return "", scanErr
		} else if id != "" {
			log.Printf("purchase[%s]: ElastiCache findOfferingID found match on page %d after %s total",
				tag, page, time.Since(t0))
			return id, nil
		}
		if result.Marker == nil || aws.ToString(result.Marker) == "" {
			break
		}
		marker = result.Marker
	}
	log.Printf("purchase[%s]: ElastiCache findOfferingID exhausted %d page(s) in %s -- no match",
		tag, page, time.Since(t0))
	return "", fmt.Errorf("no offerings found for ElastiCache %s %s %s after %d page(s) (issue #688)",
		rec.ResourceType, engine, rec.PaymentOption, page)
}

// scanElastiCacheOfferingPage finds a matching offering in a single page of results.
// Returns ("", nil) when no match is found on the page so the caller can continue paginating.
func scanElastiCacheOfferingPage(offerings []types.ReservedCacheNodesOffering, rec common.Recommendation, wantType, wantEngine string, wantSeconds int32) (string, error) {
	if len(offerings) == 0 {
		return "", nil
	}
	// The DescribeReservedCacheNodesOfferings call already filters server-side
	// by node type, engine, duration and offering type, so only the first
	// result is examined; a mismatch on any of them indicates an AWS API-side
	// anomaly worth a hard error, not a scan target.
	o := &offerings[0]
	id := aws.ToString(o.ReservedCacheNodesOfferingId)
	got := aws.ToString(o.OfferingType)
	if got != wantType {
		return "", fmt.Errorf("ElastiCache offering %s has payment option %q, want %q (rec: %s %s) -- API filter mismatch",
			id, got, wantType, rec.ResourceType, rec.PaymentOption)
	}
	if gotNode := aws.ToString(o.CacheNodeType); gotNode != rec.ResourceType {
		return "", fmt.Errorf("ElastiCache offering %s has node type %q, want %q -- API filter mismatch", id, gotNode, rec.ResourceType)
	}
	if gotSeconds := aws.ToInt32(o.Duration); gotSeconds != wantSeconds {
		return "", fmt.Errorf("ElastiCache offering %s has duration %ds, want %ds -- API filter mismatch", id, gotSeconds, wantSeconds)
	}
	if gotEngine := aws.ToString(o.ProductDescription); !strings.EqualFold(gotEngine, wantEngine) {
		return "", fmt.Errorf("ElastiCache offering %s has engine %q, want %q -- API filter mismatch", id, gotEngine, wantEngine)
	}
	return id, nil
}

// GetOfferingDetails retrieves offering details.
// All prices are per ONE reservation (callers multiply by rec.Count): UpfrontCost is
// FixedPrice, RecurringCost the hourly rate, TotalCost upfront plus hourly over the
// offering duration.
func (c *Client) GetOfferingDetails(ctx context.Context, rec common.Recommendation) (*common.OfferingDetails, error) {
	offeringID, err := c.findOfferingID(ctx, rec, "")
	if err != nil {
		return nil, err
	}

	input := &elasticache.DescribeReservedCacheNodesOfferingsInput{
		ReservedCacheNodesOfferingId: aws.String(offeringID),
	}

	result, err := c.client.DescribeReservedCacheNodesOfferings(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("failed to get offering details: %w", err)
	}

	if len(result.ReservedCacheNodesOfferings) == 0 {
		return nil, fmt.Errorf("offering not found: %s", offeringID)
	}

	offering := result.ReservedCacheNodesOfferings[0]

	// The SDK offering type has no currency field.
	currency, err := offeringprice.AssumedUSD("ElastiCache", c.region)
	if err != nil {
		return nil, err
	}
	charges := make([]offeringprice.Charge, 0, len(offering.RecurringCharges))
	for _, rc := range offering.RecurringCharges {
		charges = append(charges, offeringprice.Charge{Amount: aws.ToFloat64(rc.RecurringChargeAmount), Frequency: aws.ToString(rc.RecurringChargeFrequency)})
	}
	priced, err := offeringprice.Price(offeringprice.Input{
		Service: "ElastiCache", Term: rec.Term, FixedPrice: aws.ToFloat64(offering.FixedPrice), UsagePrice: aws.ToFloat64(offering.UsagePrice),
		Charges: charges, DurationSeconds: int64(aws.ToInt32(offering.Duration)),
	})
	if err != nil {
		return nil, fmt.Errorf("ElastiCache offering %s: %w", offeringID, err)
	}

	details := &common.OfferingDetails{
		OfferingID:          aws.ToString(offering.ReservedCacheNodesOfferingId),
		ResourceType:        aws.ToString(offering.CacheNodeType),
		Term:                fmt.Sprintf("%d", aws.ToInt32(offering.Duration)),
		PaymentOption:       aws.ToString(offering.OfferingType),
		UpfrontCost:         priced.Upfront,
		RecurringCost:       priced.Hourly,
		TotalCost:           priced.Total,
		EffectiveHourlyRate: priced.EffectiveHourly,
		Currency:            currency,
	}

	return details, nil
}

// Duration constants for RI term calculations. Aliased from purchasecfg so
// the exported names stay available to downstream consumers of this module.
const (
	OneYearSeconds   = purchasecfg.OneYearSeconds   // 365 days in seconds
	ThreeYearSeconds = purchasecfg.ThreeYearSeconds // 3 * 365 days in seconds
)

// getDurationString converts a term string to the duration string the
// ElastiCache API expects, failing loud on any unrecognized or empty input.
// The parsing logic lives in purchasecfg; this wrapper only supplies the
// service name for the error message.
func (c *Client) getDurationString(term string) (string, error) {
	return purchasecfg.DurationSecondsString(common.Term(term), "ElastiCache")
}

// getDurationSeconds returns the request's duration string and the same value
// as the int32 an offering reports.
func (c *Client) getDurationSeconds(term common.Term) (duration string, seconds int32, err error) {
	duration, err = c.getDurationString(string(term))
	if err != nil {
		return "", 0, err
	}
	parsed, err := strconv.ParseInt(duration, 10, 32)
	if err != nil {
		return "", 0, fmt.Errorf("ElastiCache duration %q is not a number of seconds: %w", duration, err)
	}
	return duration, int32(parsed), nil
}

// convertPaymentOption converts payment option to AWS string.
// Returns an error on unknown values so unsupported payment options surface
// at the API boundary instead of being silently coerced to "Partial Upfront"
// and committing the buyer to the wrong payment terms.
func (c *Client) convertPaymentOption(option common.PaymentOption) (string, error) {
	switch option {
	case "all-upfront":
		return "All Upfront", nil
	case "partial-upfront":
		return "Partial Upfront", nil
	case "no-upfront":
		return "No Upfront", nil
	default:
		return "", fmt.Errorf("unsupported ElastiCache payment option %q (want all-upfront, partial-upfront, or no-upfront)", option)
	}
}

// createPurchaseTags creates standard tags for the purchase. The tag shape
// is shared across RDS/ElastiCache/MemoryDB via tagging.PurchasePairs; the
// only per-service customizations are the Purpose string and the AWS
// convention for the instance-type tag key.
func (c *Client) createPurchaseTags(rec common.Recommendation, source string) []types.Tag {
	pairs := tagging.PurchasePairs(rec, "Reserved Cache Node Purchase", "NodeType", source)
	out := make([]types.Tag, len(pairs))
	for i, p := range pairs {
		out[i] = types.Tag{Key: aws.String(p.Key), Value: aws.String(p.Value)}
	}
	return out
}
