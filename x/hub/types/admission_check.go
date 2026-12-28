package types

import (
	"fmt"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
)

// AdmissionCheckRuleV1 gives a GPU node no order of a model before one order that is
// always verified has passed.
const AdmissionCheckRuleV1 = uint32(1)

// maxAdmissionCheckBlocks bounds the two times of the rule, so that no height built
// from them overflows.
const maxAdmissionCheckBlocks = uint64(100_000_000)

// MaxAdmissionCheckExpiriesPerBlock bounds the checks one block ends for being late.
const MaxAdmissionCheckExpiriesPerBlock = uint32(64)

type (
	AdmissionCheckKey      = collections.Pair[string, shared.Hash32Key]
	AdmissionCheckIndexKey = collections.Triple[uint64, string, shared.Hash32Key]
)

func NewAdmissionCheckKey(operator string, modelID []byte) AdmissionCheckKey {
	return collections.Join(operator, shared.Hash32Key(modelID))
}

// AdmissionCheckRuleOn tells whether a node has to pass a check first.
func (p HubParamsV2) AdmissionCheckRuleOn() bool {
	return p.NoBond.GetAdmissionCheckRule() == AdmissionCheckRuleV1
}

func validateAdmissionCheckParams(n NoBondParamsV1) error {
	switch n.AdmissionCheckRule {
	case 0:
		if n.AdmissionCheckDeadlineBlocks != 0 || n.AdmissionCheckRetryBlocks != 0 {
			return fmt.Errorf("no_bond.admission_check_deadline_blocks and admission_check_retry_blocks need admission_check_rule %d", AdmissionCheckRuleV1)
		}
		return nil
	case AdmissionCheckRuleV1:
	default:
		return fmt.Errorf("no_bond.admission_check_rule %d is unknown", n.AdmissionCheckRule)
	}
	for _, field := range []struct {
		name  string
		value uint64
	}{{"deadline", n.AdmissionCheckDeadlineBlocks}, {"retry", n.AdmissionCheckRetryBlocks}} {
		if field.value == 0 || field.value > maxAdmissionCheckBlocks {
			return fmt.Errorf("no_bond.admission_check_%s_blocks must be within 1..%d", field.name, maxAdmissionCheckBlocks)
		}
	}
	return nil
}

// ValidateAdmissionCheck checks one row by itself.
func ValidateAdmissionCheck(row AdmissionCheckState) error {
	if _, err := requireCanonicalNonEmpty("admission check operator_address", row.OperatorAddress); err != nil {
		return err
	}
	if len(row.ModelId) != shared.Hash32KeySize {
		return fmt.Errorf("admission check model_id must be Hash32")
	}
	if !ValidEnvClassIDV1(row.EnvClassId) {
		return fmt.Errorf("admission check env_class_id is invalid")
	}
	if _, known := AdmissionCheckReason_name[int32(row.Reason)]; !known {
		return fmt.Errorf("admission check reason is unknown")
	}
	if len(row.ProbeTaskId) != 0 && len(row.ProbeTaskId) != shared.Hash32KeySize {
		return fmt.Errorf("admission check probe_task_id must be Hash32")
	}
	testing := row.Status == AdmissionCheckStatus_ADMISSION_CHECK_STATUS_TESTING
	failed := row.Status == AdmissionCheckStatus_ADMISSION_CHECK_STATUS_FAILED
	switch {
	case !testing && !failed && row.Status != AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PENDING && row.Status != AdmissionCheckStatus_ADMISSION_CHECK_STATUS_PASSED:
		return fmt.Errorf("admission check status is not storable")
	case testing != (row.DeadlineHeight != 0):
		return fmt.Errorf("admission check deadline_height belongs to a check that is running")
	case testing && len(row.ProbeTaskId) == 0:
		return fmt.Errorf("a running admission check needs its probe_task_id")
	case failed != (row.RetryHeight != 0):
		return fmt.Errorf("admission check retry_height belongs to a check that is not passed")
	}
	return nil
}

func validateAdmissionCheckGenesis(gs GenesisState) error {
	if len(gs.AdmissionChecks) == 0 {
		return nil
	}
	serving := make(map[string]bool, len(gs.ServiceBonds))
	for _, bond := range gs.ServiceBonds {
		serving[bond.OperatorAddress] = IsCandidateEligibleBondStatus(bond.Status)
	}
	type pair struct{ operator, model string }
	seen := make(map[pair]bool, len(gs.AdmissionChecks))
	for _, row := range gs.AdmissionChecks {
		if err := ValidateAdmissionCheck(row); err != nil {
			return err
		}
		key := pair{row.OperatorAddress, string(row.ModelId)}
		if seen[key] {
			return fmt.Errorf("duplicate admission check of %s", row.OperatorAddress)
		}
		seen[key] = true
		if !serving[row.OperatorAddress] {
			return fmt.Errorf("admission check of %s, which is not in service", row.OperatorAddress)
		}
	}
	return nil
}
