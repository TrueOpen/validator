package types

import "fmt"

// validatePenalties refuses fields 29-36: this version has no rule that reads them.
func (p StakebookParamsV1) validatePenalties() error {
	if p.GatewayFaultDoubleDispatchHeight != 0 || p.GatewayFaultDrawHeight != 0 || p.GatewayFaultInputMismatchHeight != 0 ||
		p.GatewayFaultSlashTier1Bps != 0 || p.GatewayFaultSlashTier2Bps != 0 || p.GatewayFaultDelayBlocks != 0 ||
		p.GatewayFaultPayMultipleBps != 0 || p.GatewayFaultHoldMaxBlocks != 0 {
		return fmt.Errorf("the gateway_fault parameters are not supported")
	}
	return nil
}
