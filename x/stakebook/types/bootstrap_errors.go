package types

import errorsmod "cosmossdk.io/errors"

// 20-29: bootstrap funds.
var (
	ErrBootstrapOperator = errorsmod.Register(ModuleName, 20, "not the bootstrap operator")
	ErrBootstrapInput    = errorsmod.Register(ModuleName, 21, "invalid bootstrap request")
	ErrBootstrapCap      = errorsmod.Register(ModuleName, 22, "bootstrap limit exceeded")
	ErrBlacklisted       = errorsmod.Register(ModuleName, 23, "barred from bootstrap funds")
	ErrNotBlacklisted    = errorsmod.Register(ModuleName, 24, "not on the blacklist")
	ErrBootstrapSlot     = errorsmod.Register(ModuleName, 25, "the slot does not hold that amount")
	ErrBootstrapInUse    = errorsmod.Register(ModuleName, 26, "bootstrap funds back unfinished orders or checks")
	ErrBootstrapBook     = errorsmod.Register(ModuleName, 27, "bootstrap book does not add up")
)
