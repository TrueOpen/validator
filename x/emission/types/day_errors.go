package types

import errorsmod "cosmossdk.io/errors"

// Codes 10-29 belong to the daily ledger.
var (
	ErrInvalidRequest  = errorsmod.Register(ModuleName, 10, "invalid request")
	ErrVersionMismatch = errorsmod.Register(ModuleName, 11, "params version mismatch")
	ErrParamsPending   = errorsmod.Register(ModuleName, 12, "a params update is already waiting")
	ErrVaultLimit      = errorsmod.Register(ModuleName, 13, "overflow vault limit")
	ErrNotPayee        = errorsmod.Register(ModuleName, 14, "not the builder payee")
	ErrDayNotOpen      = errorsmod.Register(ModuleName, 15, "the day is not open")
	ErrDayMatured      = errorsmod.Register(ModuleName, 16, "the day has matured")
	ErrDayNotFound     = errorsmod.Register(ModuleName, 17, "day not found")
)
