package computeengine

import (
	"errors"
	"fmt"
	"strings"

	"cloud.google.com/go/compute/apiv1/computepb"
	"cloud.google.com/go/recommender/apiv1/recommenderpb"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/common"
)

func concreteCommitmentType(kind string) (computepb.Commitment_Type, error) {
	value, ok := computepb.Commitment_Type_value[kind]
	typed := computepb.Commitment_Type(value)
	if !ok || typed == computepb.Commitment_UNDEFINED_TYPE || typed == computepb.Commitment_TYPE_UNSPECIFIED {
		return computepb.Commitment_UNDEFINED_TYPE, fmt.Errorf("unknown or non-concrete commitment type %q", kind)
	}
	if strings.HasPrefix(kind, "ACCELERATOR_OPTIMIZED") || strings.HasPrefix(kind, "GRAPHICS_OPTIMIZED") || strings.HasPrefix(kind, "STORAGE_OPTIMIZED") {
		return computepb.Commitment_UNDEFINED_TYPE, fmt.Errorf("%w: commitment type %q is unsupported by this VCPU+MEMORY client", errUnsupportedShape, kind)
	}
	return typed, nil
}

func commitmentTypeForRecommendation(rec common.Recommendation) (computepb.Commitment_Type, error) {
	var kind string
	switch details := rec.Details.(type) {
	case common.ComputeDetails:
		kind = details.GCPCommitmentType
	case *common.ComputeDetails:
		if details != nil {
			kind = details.GCPCommitmentType
		}
	}
	if kind != "" {
		return concreteCommitmentType(kind)
	}
	return commitmentTypeForMachineType(rec.ResourceType)
}

func selectRootCommitment(content *recommenderpb.RecommendationContent) (*recommenderpb.Operation, error) {
	var root *recommenderpb.Operation
	mutations := 0
	for _, group := range content.GetOperationGroups() {
		for _, op := range group.GetOperations() {
			if op.GetResourceType() != "compute.googleapis.com/Commitment" || strings.EqualFold(op.GetAction(), "test") {
				continue
			}
			mutations++
			if op.GetPath() == "/" && (strings.EqualFold(op.GetAction(), "add") || strings.EqualFold(op.GetAction(), "replace")) {
				root = op
			}
		}
	}
	if root == nil {
		return nil, nil
	}
	if mutations != 1 {
		return nil, fmt.Errorf("%w: compound Commitment mutations", errUnsupportedShape)
	}
	return root, nil
}

func rootResourceAmount(resource *structpb.Value) (kind string, amount int64, err error) {
	entry := resource.GetStructValue()
	if entry == nil {
		return "", 0, fmt.Errorf("root Commitment resource must be an object")
	}
	typeValue, isString := entry.Fields["type"].GetKind().(*structpb.Value_StringValue)
	if !isString {
		return "", 0, fmt.Errorf("root Commitment resource type must be a string")
	}
	kind = typeValue.StringValue
	switch kind {
	case computepb.ResourceCommitment_VCPU.String(), computepb.ResourceCommitment_MEMORY.String():
	case computepb.ResourceCommitment_ACCELERATOR.String(), computepb.ResourceCommitment_LOCAL_SSD.String():
		return kind, 0, fmt.Errorf("%w: root Commitment resource %q is unsupported by this VCPU+MEMORY client", errUnsupportedShape, kind)
	default:
		return "", 0, fmt.Errorf("unknown root Commitment resource type %q", kind)
	}
	if kind == computepb.ResourceCommitment_VCPU.String() {
		count, parseErr := recommendationVCPUAmount(entry.Fields["amount"])
		return kind, int64(count), parseErr
	}
	amount, err = recommendationAmount(entry.Fields["amount"], kind)
	return kind, amount, err
}

func rootCommitmentResources(resources []*structpb.Value) (count int, memory int64, err error) {
	seen := make(map[string]bool)
	var unsupported error
	for _, resource := range resources {
		kind, amount, parseErr := rootResourceAmount(resource)
		if errors.Is(parseErr, errUnsupportedShape) {
			// Reported after the loop so a corrupt entry later in the list still
			// aborts, whatever the order.
			unsupported = parseErr
			continue
		}
		if parseErr != nil {
			return 0, 0, parseErr
		}
		if seen[kind] {
			return 0, 0, fmt.Errorf("duplicate root Commitment resource %q", kind)
		}
		seen[kind] = true
		if kind == computepb.ResourceCommitment_VCPU.String() {
			count = int(amount)
		} else {
			memory = amount
		}
	}
	if unsupported != nil {
		return 0, 0, unsupported
	}
	if count == 0 || memory == 0 {
		return 0, 0, fmt.Errorf("%w: root Commitment needs both VCPU and MEMORY", errUnsupportedShape)
	}
	return count, memory, nil
}

func rootCommitmentDetails(content *recommenderpb.RecommendationContent) (int, *common.ComputeDetails, error) {
	root, err := selectRootCommitment(content)
	if err != nil {
		return 0, nil, err
	}
	if root == nil {
		return 0, nil, nil
	}
	object := root.GetValue().GetStructValue()
	if object == nil {
		return 0, nil, fmt.Errorf("root Commitment value must be an object")
	}
	details := &common.ComputeDetails{}
	if value, present := object.Fields["type"]; present {
		kind, ok := value.GetKind().(*structpb.Value_StringValue)
		if !ok {
			return 0, nil, fmt.Errorf("root Commitment type must be a string")
		}
		typed, typeErr := concreteCommitmentType(kind.StringValue)
		if typeErr != nil {
			return 0, nil, typeErr
		}
		details.GCPCommitmentType = typed.String()
	}
	resources := object.Fields["resources"].GetListValue()
	if resources == nil {
		return 0, nil, fmt.Errorf("root Commitment resources must be an array")
	}
	count, memory, err := rootCommitmentResources(resources.Values)
	if err != nil {
		return 0, nil, err
	}
	details.MemoryGB = float64(memory) / 1024
	return count, details, nil
}

func populateRecommendationResources(gcpRec *recommenderpb.Recommendation, rec *common.Recommendation) error {
	count, details, err := rootCommitmentDetails(gcpRec.GetContent())
	if err != nil {
		return err
	}
	if details != nil {
		rec.Count, rec.Details = count, *details
		return nil
	}
	if resourceErr := requireSingleAmountResource(gcpRec.GetContent()); resourceErr != nil {
		return resourceErr
	}
	count, err = vcpuCountFromOperationGroups(gcpRec.GetContent())
	if err != nil {
		return err
	}
	rec.Count = count
	return extractMemoryMBFromRecommendation(gcpRec, rec)
}

// errUnsupportedShape marks a recommendation naming a shape this VCPU+MEMORY
// client recognizes but cannot buy (memory-only, ACCELERATOR or LOCAL_SSD
// resources, accelerator, graphics or storage-optimized types, compound
// mutations, no derivable commitment type). Unknown, empty or non-string
// values are corrupt payloads and stay errors. The recommendation is
// skipped and counted; it must not fail the region.
var errUnsupportedShape = errors.New("unsupported recommendation shape")

// errBadPlan (EXPERIMENTAL plan-term path, see resolveRecTerm) marks a recommendation whose commitment plan is malformed,
// missing where required, or in conflict with the caller's term. The
// recommendation is skipped rather than purchased with a guessed term.
var errBadPlan = errors.New("bad recommendation plan")

// rootCommitmentTerm (EXPERIMENTAL, unverified payload shape) reads the root Commitment's plan and returns the
// canonical term ("1yr" or "3yr"). found is false when the root has no plan
// key. A present but malformed plan returns an error wrapping errBadPlan.
func rootCommitmentTerm(content *recommenderpb.RecommendationContent) (term string, found bool, err error) {
	root, err := selectRootCommitment(content)
	if err != nil {
		return "", false, err
	}
	return rootPlanTerm(root)
}

func rootPlanTerm(root *recommenderpb.Operation) (term string, found bool, err error) {
	if root == nil {
		return "", false, nil
	}
	object := root.GetValue().GetStructValue()
	if object == nil {
		return "", false, fmt.Errorf("%w: root Commitment value must be an object", errBadPlan)
	}
	value, present := object.Fields["plan"]
	if !present {
		return "", false, nil
	}
	name, ok := value.GetKind().(*structpb.Value_StringValue)
	if !ok {
		return "", false, fmt.Errorf("%w: root Commitment plan must be a string", errBadPlan)
	}
	switch name.StringValue {
	case computepb.Commitment_TWELVE_MONTH.String():
		return string(common.Term1Year), true, nil
	case computepb.Commitment_THIRTY_SIX_MONTH.String():
		return string(common.Term3Year), true, nil
	default:
		return "", false, fmt.Errorf("%w: unsupported root Commitment plan %q", errBadPlan, name.StringValue)
	}
}

// canonicalTerm maps any accepted term spelling to "1yr" or "3yr". An
// unrecognized term is returned unchanged so the caller skips it, as before.
func canonicalTerm(term string) string {
	plan, err := termPlan(common.Term(term))
	if err != nil {
		return term
	}
	if plan == computepb.Commitment_THIRTY_SIX_MONTH.String() {
		return string(common.Term3Year)
	}
	return string(common.Term1Year)
}

// resolveRecTerm picks the canonical term ("1yr"/"3yr") for a recommendation.
// A root Commitment plan is authoritative: an explicit params.Term must agree
// with it. A root Commitment without a plan needs an explicit params.Term. A
// payload with no root Commitment has no plan to read, so the term is not
// derived and the recommendation is skipped (issue #304).
//
// EXPERIMENTAL: the plan path runs only when params.ExperimentalGCPPlanTerm is
// set. The root-plan payload shape is unverified against a live Recommender.
// When unset, the pre-#291 behavior applies: params.Term, default "1yr".
func resolveRecTerm(gcpRec *recommenderpb.Recommendation, params common.RecommendationParams) (string, error) {
	if !params.ExperimentalGCPPlanTerm {
		if params.Term == "" {
			return string(common.Term1Year), nil
		}
		return params.Term, nil
	}
	root, err := selectRootCommitment(gcpRec.GetContent())
	if err != nil {
		return "", err
	}
	if root == nil {
		return "", fmt.Errorf("%w: payload has no root Commitment to read the term from", errBadPlan)
	}
	planTerm, found, err := rootPlanTerm(root)
	if err != nil {
		return "", err
	}
	if !found {
		return termWithoutPlan(params.Term)
	}
	return reconcilePlanTerm(planTerm, params.Term)
}

// reconcilePlanTerm checks an explicit params term against the root plan term.
func reconcilePlanTerm(planTerm, paramTerm string) (string, error) {
	if paramTerm == "" {
		return planTerm, nil
	}
	if want := canonicalTerm(paramTerm); want != string(common.Term1Year) && want != string(common.Term3Year) {
		return want, nil
	} else if want != planTerm {
		return "", fmt.Errorf("%w: params term %q conflicts with recommendation plan term %s", errBadPlan, paramTerm, planTerm)
	}
	return planTerm, nil
}

// termWithoutPlan resolves the term when the root Commitment carries no plan.
func termWithoutPlan(paramTerm string) (string, error) {
	if paramTerm != "" {
		return canonicalTerm(paramTerm), nil
	}
	return "", fmt.Errorf("%w: root Commitment has no plan and no explicit term was given", errBadPlan)
}
