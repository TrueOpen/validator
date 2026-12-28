package types

import (
	"fmt"

	shieldtypes "github.com/TrueOpen/node/x/shield/types"
)

const (
	// MainnetMinDelaySeconds is the shortest delay a chain with real value accepts.
	MainnetMinDelaySeconds = uint64(48 * 60 * 60)
	// RecommendedTestnetDelaySeconds is the delay the upgrade that adds the module
	// writes on a test network, where nobody needs two days to object.
	RecommendedTestnetDelaySeconds = uint64(10 * 60)
)

// ValidateForChain adds the minimum delay of a mainnet to Validate.
func (p TimelockParamsV1) ValidateForChain(chainID string) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if shieldtypes.RequiresMainnetSafeguards(chainID) && p.DelaySeconds < MainnetMinDelaySeconds {
		return fmt.Errorf("delay_seconds must be at least %d on chain %q", MainnetMinDelaySeconds, chainID)
	}
	return nil
}

// ValidateMainnetGenesis is for the check of a fresh mainnet genesis, which
// decides whether the chain is a mainnet and the genesis a fresh one. An export
// is exempt from the canceller rule, because a chain without real value may turn
// cancelling off.
func (gs GenesisState) ValidateMainnetGenesis() error {
	if gs.Params.DelaySeconds < MainnetMinDelaySeconds {
		return fmt.Errorf("timelock delay_seconds must be at least %d", MainnetMinDelaySeconds)
	}
	if gs.Params.CancellerAddress == "" {
		return fmt.Errorf("timelock canceller_address must be set")
	}
	if gs.PendingCancellerAddress != "" {
		return fmt.Errorf("a new chain has no change of the timelock canceller under way")
	}
	if gs.Emergency != nil {
		return fmt.Errorf("a new chain has no emergency upgrade")
	}
	return nil
}
