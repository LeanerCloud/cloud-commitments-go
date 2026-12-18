package ladder

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/LeanerCloud/cloud-commitments-go/pkg/ladder/laddertest"
)

func decodePlanInputFile(t *testing.T, name string) *PlanInputDTO {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	dec, dto := json.NewDecoder(bytes.NewReader(raw)), new(PlanInputDTO)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dto); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return dto
}

func TestPlanInputDTO_Golden(t *testing.T) {
	t.Parallel()
	in, err := decodePlanInputFile(t, "testdata/plan_input.json").ToPlanInput()
	if err != nil {
		t.Fatalf("ToPlanInput: %v", err)
	}
	dto, err := BuildPlanDTO(mustBuildPlan(t, in))
	if err != nil {
		t.Fatalf("BuildPlanDTO: %v", err)
	}
	got, _ := json.Marshal(dto)
	if strings.TrimSpace(string(got)) != strings.TrimSpace(string(laddertest.PlanSummaryDTOGolden)) {
		t.Fatalf("golden mismatch:\ngot:  %s\nwant: %s", got, laddertest.PlanSummaryDTOGolden)
	}
}
