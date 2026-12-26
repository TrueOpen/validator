package types

import errorsmod "cosmossdk.io/errors"

// Codes 10-19 belong to the channel messages.
var (
	ErrInvalidAddress        = errorsmod.Register(ModuleName, 10, "invalid address")
	ErrInvalidStakeAmount    = errorsmod.Register(ModuleName, 11, "invalid stake amount")
	ErrInvalidStakeRole      = errorsmod.Register(ModuleName, 12, "invalid stake role")
	ErrInsufficientStake     = errorsmod.Register(ModuleName, 13, "insufficient real stake")
	ErrTooManyUnbondings     = errorsmod.Register(ModuleName, 14, "too many unbonding entries")
	ErrNoPayerOffer          = errorsmod.Register(ModuleName, 15, "the channel made no offer to the payer")
	ErrPayerNotBound         = errorsmod.Register(ModuleName, 16, "no binding or offer between the payer and the channel")
	ErrPayerUnauthorized     = errorsmod.Register(ModuleName, 17, "the signer is neither the payer nor the channel")
	ErrInvalidQuota          = errorsmod.Register(ModuleName, 18, "invalid channel quota operation")
	ErrParamsVersionMismatch = errorsmod.Register(ModuleName, 19, "stakebook params version mismatch")
)
