package types

import errorsmod "cosmossdk.io/errors"

var (
	ErrInvalidAuthority = errorsmod.Register(ModuleName, 2, "invalid authority")
	ErrInvalidParams    = errorsmod.Register(ModuleName, 3, "invalid timelock params")

	ErrInvalidOperation      = errorsmod.Register(ModuleName, 10, "invalid timelocked operation")
	ErrOperationNotFound     = errorsmod.Register(ModuleName, 11, "timelocked operation not found")
	ErrOperationNotQueued    = errorsmod.Register(ModuleName, 12, "timelocked operation is no longer queued")
	ErrOperationProtected    = errorsmod.Register(ModuleName, 13, "timelocked operation cannot be cancelled")
	ErrInvalidCanceller      = errorsmod.Register(ModuleName, 14, "signer is not the canceller")
	ErrInvalidReason         = errorsmod.Register(ModuleName, 15, "invalid cancel reason")
	ErrParamsVersionMismatch = errorsmod.Register(ModuleName, 16, "timelock params version mismatch")
	ErrInvariantBroken       = errorsmod.Register(ModuleName, 17, "timelock invariant broken")
	ErrNotExpeditable        = errorsmod.Register(ModuleName, 18, "timelocked operation cannot skip its wait")
	ErrNotPendingCanceller   = errorsmod.Register(ModuleName, 19, "governance has not named the signer as the canceller")
)
