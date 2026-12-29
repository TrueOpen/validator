package types

import (
	"fmt"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// The pinned wire has parameters of rules that this version does not have. The params
// hash frames them as wire's vectors do, and a body that sets one is refused. The
// version that adds a rule takes its fields out of the refusal.

// timeoutFaultCanonicalFields frames fields 246-249 when one of them is set, led by
// 246.
func timeoutFaultCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.TimeoutFaultRule == 0 && v.MaterialPauseBlocks == 0 && v.MaterialPauseWindowBlocks == 0 && v.MaterialPauseMaxBlocks == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint32BE(246),
		shared.Uint32BE(v.TimeoutFaultRule),
		shared.Uint64BE(v.MaterialPauseBlocks),
		shared.Uint64BE(v.MaterialPauseWindowBlocks),
		shared.Uint64BE(v.MaterialPauseMaxBlocks),
	)
}

// refusedReceiptCanonicalFields frames field 251 when it is set, led by its number and
// last.
func refusedReceiptCanonicalFields(v VerificationParamsV1) []shared.CanonicalFieldV1 {
	if v.MaxRefusedReceiptRecordsPerPeriod == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(shared.Uint32BE(251), shared.Uint32BE(v.MaxRefusedReceiptRecordsPerPeriod))
}

// claimLimitCanonicalFields frames dispatch fields 33-35 when one of them is set.
func claimLimitCanonicalFields(p DispatchParamsV1) []shared.CanonicalFieldV1 {
	if p.UnbondingClaimExclusionHeight == 0 && p.WorkerClaimWindowBlocks == 0 && p.MaxWorkerClaimsPerWindow == 0 {
		return nil
	}
	return shared.RawCanonicalFieldsV1(
		shared.Uint64BE(p.UnbondingClaimExclusionHeight),
		shared.Uint64BE(p.WorkerClaimWindowBlocks),
		shared.Uint32BE(p.MaxWorkerClaimsPerWindow),
	)
}

// refuseReservedFields refuses the verification parameters of rules that this version
// does not have.
func (v VerificationParamsV1) refuseReservedFields() error {
	for _, group := range []struct {
		name string
		set  bool
	}{
		{"246-249", len(timeoutFaultCanonicalFields(v)) != 0},
		{"251", len(refusedReceiptCanonicalFields(v)) != 0},
	} {
		if group.set {
			return fmt.Errorf("verification fields %s are not supported by this version", group.name)
		}
	}
	return nil
}

// refuseReservedGenesis refuses the genesis rows of those rules.
func (gs GenesisState) refuseReservedGenesis() error {
	if len(gs.WorkerRefusedReceiptCounts)+len(gs.RefusedReceiptTaskIds) != 0 {
		return fmt.Errorf("worker_refused_receipt_counts and refused_receipt_task_ids are not supported by this version")
	}
	return nil
}
