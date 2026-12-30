package types

import "cosmossdk.io/collections"

const (
	ModuleName = "issuance"
	StoreKey   = ModuleName

	// SecondsPerDay turns UNIX seconds into the UTC days of the limits and the records.
	SecondsPerDay = uint64(24 * 60 * 60)
)

// Store prefixes. 7-10 hold indexes, which genesis rebuilds from the records.
var (
	ParamsKey     = collections.NewPrefix(0)
	ParamsMetaKey = collections.NewPrefix(1)
	PauseKey      = collections.NewPrefix(2)
	TotalsKey     = collections.NewPrefix(3)
	DayUsageKey   = collections.NewPrefix(4)
	MintsPrefix   = collections.NewPrefix(5)
	BurnsPrefix   = collections.NewPrefix(6)

	MintByDepositPrefix    = collections.NewPrefix(7)
	BurnsByAddressPrefix   = collections.NewPrefix(8)
	BurnsByDayPrefix       = collections.NewPrefix(9)
	BurnByWithdrawalPrefix = collections.NewPrefix(10)
)
