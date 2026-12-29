package types

import errorsmod "cosmossdk.io/errors"

// x/custody writes the code of an error into the state of a proposal that failed, so a
// code keeps its meaning.
var (
	ErrInvalidParams  = errorsmod.Register(ModuleName, 2, "invalid issuance params")
	ErrInvalidMint    = errorsmod.Register(ModuleName, 3, "invalid mint")
	ErrInvalidBurn    = errorsmod.Register(ModuleName, 4, "invalid burn")
	ErrPaused         = errorsmod.Register(ModuleName, 5, "mints are stopped")
	ErrNotPaused      = errorsmod.Register(ModuleName, 6, "mints are not stopped")
	ErrDepositMinted  = errorsmod.Register(ModuleName, 7, "the deposit was minted already")
	ErrMintLimit      = errorsmod.Register(ModuleName, 8, "above the limit of one mint")
	ErrRecipient      = errorsmod.Register(ModuleName, 9, "the address may not receive minted coins")
	ErrNotFound       = errorsmod.Register(ModuleName, 10, "not found")
	ErrBurnReminted   = errorsmod.Register(ModuleName, 11, "the burn was reminted already")
	ErrWithdrawalUsed = errorsmod.Register(ModuleName, 12, "the address used this withdrawal_reference already")
	ErrBridge         = errorsmod.Register(ModuleName, 13, "a chain with a bridge route neither mints nor burns here")
	ErrParamsVersion  = errorsmod.Register(ModuleName, 14, "issuance params version mismatch")
	ErrSupply         = errorsmod.Register(ModuleName, 15, "the supply is not what the records say")
	ErrOverflow       = errorsmod.Register(ModuleName, 16, "a total is above what 64 bits hold")
	ErrBlockTime      = errorsmod.Register(ModuleName, 17, "block time is before 1970")
	ErrDailyLimit     = errorsmod.Register(ModuleName, 18, "above the limit of the day")
)
