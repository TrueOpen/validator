package types

import "cosmossdk.io/collections"

const (
	ModuleName = "timelock"
	StoreKey   = ModuleName

	// GovModuleName duplicates the gov module name to avoid an import cycle.
	GovModuleName = "gov"
)

// Store prefixes. 5-15 are reserved for the execution queue.
var (
	ParamsKey          = collections.NewPrefix(0)
	ParamsMetaKey      = collections.NewPrefix(1)
	OperationsPrefix   = collections.NewPrefix(2)
	NextOperationIDKey = collections.NewPrefix(3)
)
