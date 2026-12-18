// Package laddertest embeds the ladder package's golden files so consumer
// modules can read them without filesystem paths. It must not import the
// ladder package.
package laddertest

import _ "embed"

//go:embed testdata/plan_summary_dto.golden.json
var PlanSummaryDTOGolden []byte
