package types

import "cosmossdk.io/collections"

const (
	ModuleName = "timelock"
	StoreKey   = ModuleName

	// GovModuleName duplicates the gov module name to avoid an import cycle.
	GovModuleName = "gov"
)

// Store prefixes. 4 is unused and 8-15 are reserved for this module.
var (
	ParamsKey          = collections.NewPrefix(0)
	ParamsMetaKey      = collections.NewPrefix(1)
	OperationsPrefix   = collections.NewPrefix(2)
	NextOperationIDKey = collections.NewPrefix(3)
	// QueuePrefix indexes the queued operations by (executable_time, id). It is
	// not exported: genesis rebuilds it from the operations.
	QueuePrefix = collections.NewPrefix(5)
	// PendingCancellerKey holds the canceller that governance named and that has not
	// accepted. It is absent when there is none.
	PendingCancellerKey = collections.NewPrefix(6)
	// EmergencyKey holds the EmergencyLaneState. It is absent before the first proposal.
	EmergencyKey = collections.NewPrefix(7)
)
