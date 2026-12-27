package types

import "cosmossdk.io/collections"

const (
	ModuleName = "stakebook"
	StoreKey   = ModuleName

	// GovModuleName duplicates the gov module name to avoid an import cycle.
	GovModuleName = "gov"

	// The stakebook module account holds every real stake and unbonding amount
	// of channels, gateways, validators and delegators. The real stake of GPU
	// nodes stays in the hub's service bond account.

	// BootstrapPoolModuleName holds all bootstrap funds, allocated or not.
	BootstrapPoolModuleName = "bootstrap_pool"
)

// Store prefixes. Every number is assigned here once; a prefix marked
// "reserved" has no collection yet.
var (
	ParamsKey          = collections.NewPrefix(0)
	ParamsMetaKey      = collections.NewPrefix(1)
	NextUnbondingIDKey = collections.NewPrefix(2)

	// 16-31: channels (channel_store.go).
	ChannelStakesPrefix    = collections.NewPrefix(16)
	ChannelDayUsagesPrefix = collections.NewPrefix(17)
	PayerBindingsPrefix    = collections.NewPrefix(18)
	PayerProposalsPrefix   = collections.NewPrefix(19)
	// 20-31 reserved: payers by channel, usage pruning.

	// 32-47: bootstrap funds (bootstrap_store.go).
	BootstrapSlotsPrefix   = collections.NewPrefix(32)
	BootstrapPoolKey       = collections.NewPrefix(33)
	BootstrapHistoryPrefix = collections.NewPrefix(34)
	BlacklistPrefix        = collections.NewPrefix(35)
	NextAllocationIDKey    = collections.NewPrefix(36)
	NextHistorySequenceKey = collections.NewPrefix(37)
	// 38-47 reserved: slots by expiry day, blacklist by key fingerprint.

	// 48-63: gateways, validators, delegation (operator_store.go).
	GatewayStakesPrefix         = collections.NewPrefix(48)
	ValidatorStakesPrefix       = collections.NewPrefix(49)
	DelegationsPrefix           = collections.NewPrefix(50)
	DelegationUnbondingsPrefix  = collections.NewPrefix(51)
	AutoCompoundPrefix          = collections.NewPrefix(52)
	DelegationCheckpointsPrefix = collections.NewPrefix(53)
	RedelegationsPrefix         = collections.NewPrefix(54)
	// 55-63 reserved: delegations by validator, unbonding queue.

	// 64-79: voting power (voting_store.go).
	StakeVotingActiveKey         = collections.NewPrefix(64)
	VotingCheckpointsPrefix      = collections.NewPrefix(65)
	VotingTotalCheckpointsPrefix = collections.NewPrefix(66)
	ProposalVotesPrefix          = collections.NewPrefix(67)
	ProposalValidatorVotesPrefix = collections.NewPrefix(68)
	StakeVotingSinceTimeKey      = collections.NewPrefix(73)
	// 69-79 reserved.
)
