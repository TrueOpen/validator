package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// Limits of max_end_block_step_failure_seconds (HubParamsV2 field 19), the time a
// Hub EndBlock step may keep failing before the chain halts. Zero keeps the limit
// of 100 consecutive blocks. An hour is the least time in which anyone can react;
// thirty days is far longer than a fix may take.
const (
	MinEndBlockStepFailureSeconds = uint64(60 * 60)
	MaxEndBlockStepFailureSeconds = uint64(30 * 24 * 60 * 60)
	// RecommendedMaxEndBlockStepFailureSeconds is five days. The mainnet genesis
	// sets it; the default stays zero.
	RecommendedMaxEndBlockStepFailureSeconds = uint64(5 * 24 * 60 * 60)
)

func validateStepFailureLimit(p HubParamsV2) error {
	limit := p.MaxEndBlockStepFailureSeconds
	if limit == 0 {
		return nil
	}
	if p.SchemaVersion < HubParamsSchemaVersionV4 {
		return fmt.Errorf("max_end_block_step_failure_seconds requires Hub schema_version %d", HubParamsSchemaVersionV4)
	}
	if limit < MinEndBlockStepFailureSeconds || limit > MaxEndBlockStepFailureSeconds {
		return fmt.Errorf("max_end_block_step_failure_seconds must be 0 or between %d and %d", MinEndBlockStepFailureSeconds, MaxEndBlockStepFailureSeconds)
	}
	return nil
}

// stepFailureLimitCanonicalValues frames field 19 from schema version 4 on, zero
// included. Below it the body has no such field.
func stepFailureLimitCanonicalValues(p HubParamsV2) []canonicalHubParamsValue {
	if !p.EconomicsEnabled() {
		return nil
	}
	return []canonicalHubParamsValue{hubParamsScalar(shared.Uint64BE(p.MaxEndBlockStepFailureSeconds))}
}
