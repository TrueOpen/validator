package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// UnbondingClaimExclusionOn reports whether a record refused at height because of
// its winner's own unbonding excludes the ticket from dispatch compensation.
func (p DispatchParamsV1) UnbondingClaimExclusionOn(height uint64) bool {
	return p.UnbondingClaimExclusionHeight != 0 && height >= p.UnbondingClaimExclusionHeight
}

// validateClaimLimits checks fields 33 to 35. The limit's window is no longer than
// the claim window, so a claim over the limit can be registered later.
func (p DispatchParamsV1) validateClaimLimits() error {
	if !shared.IsBlockHeightV1(p.UnbondingClaimExclusionHeight) {
		return fmt.Errorf("dispatch.unbonding_claim_exclusion_height is out of range")
	}
	if (p.WorkerClaimWindowBlocks == 0) != (p.MaxWorkerClaimsPerWindow == 0) {
		return fmt.Errorf("dispatch.worker_claim_window_blocks and max_worker_claims_per_window must be set together")
	}
	if p.WorkerClaimWindowBlocks > p.DispatchCompensationClaimWindowBlocks {
		return fmt.Errorf("dispatch.worker_claim_window_blocks exceeds dispatch_compensation_claim_window_blocks")
	}
	if p.MaxWorkerClaimsPerWindow > MaxWorkerClaimsPerWindowLimit {
		return fmt.Errorf("dispatch.max_worker_claims_per_window exceeds %d", MaxWorkerClaimsPerWindowLimit)
	}
	return nil
}

// MaxWorkerClaimsPerWindowLimit bounds the index rows one claim reads.
const MaxWorkerClaimsPerWindowLimit = uint32(1_000)

// claimLimitCanonicalFields frames fields 33 to 35 together, when one of them is
// set: a body recorded before they existed keeps its hash. No other optional group has
// their frame shape, so a body with the group never has the bytes of one without it.
func claimLimitCanonicalFields(p DispatchParamsV1) []shared.CanonicalFieldV1 {
	if p.UnbondingClaimExclusionHeight == 0 && p.WorkerClaimWindowBlocks == 0 && p.MaxWorkerClaimsPerWindow == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint64BE(p.UnbondingClaimExclusionHeight), shared.Uint64BE(p.WorkerClaimWindowBlocks), shared.Uint32BE(p.MaxWorkerClaimsPerWindow))
}

// MaxOmissionChargesPerOrderLimit is the highest limit of fields 36 and 37. A higher
// one would limit nothing in practice.
const MaxOmissionChargesPerOrderLimit = uint32(1_000)

func (p DispatchParamsV1) validateOmissionLimits() error {
	if p.MaxOmissionPenaltiesPerOrder > MaxOmissionChargesPerOrderLimit || p.MaxOmissionCompensationsPerOrder > MaxOmissionChargesPerOrderLimit {
		return fmt.Errorf("dispatch.max_omission_penalties_per_order and max_omission_compensations_per_order may not exceed %d", MaxOmissionChargesPerOrderLimit)
	}
	return nil
}

// omissionLimitCanonicalFields frames fields 36 and 37 together, when one of them is
// set, after every other field. No other optional group is two four-byte fields.
func omissionLimitCanonicalFields(p DispatchParamsV1) []shared.CanonicalFieldV1 {
	if p.MaxOmissionPenaltiesPerOrder == 0 && p.MaxOmissionCompensationsPerOrder == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint32BE(p.MaxOmissionPenaltiesPerOrder), shared.Uint32BE(p.MaxOmissionCompensationsPerOrder))
}
