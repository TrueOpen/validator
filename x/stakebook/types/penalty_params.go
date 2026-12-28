package types

import "fmt"

// validatePenalties refuses the fields that no rule of this version reads.
func (p StakebookParamsV1) validatePenalties() error {
	if p.GatewayFaultDoubleDispatchHeight != 0 || p.GatewayFaultDrawHeight != 0 || p.GatewayFaultInputMismatchHeight != 0 ||
		p.GatewayFaultSlashTier1Bps != 0 || p.GatewayFaultSlashTier2Bps != 0 || p.GatewayFaultDelayBlocks != 0 ||
		p.GatewayFaultPayMultipleBps != 0 || p.GatewayFaultHoldMaxBlocks != 0 {
		return fmt.Errorf("the gateway_fault parameters are not supported")
	}
	if p.ValidatorSlashOwnStakeOnly {
		return fmt.Errorf("validator_slash_own_stake_only is not supported")
	}
	return nil
}
