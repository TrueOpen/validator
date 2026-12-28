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
	// 18 was the release of an upgrade from its wait, which the emergency lane replaced.
	ErrNotPendingCanceller = errorsmod.Register(ModuleName, 19, "governance has not named the signer as the canceller")

	ErrEmergencyClosed   = errorsmod.Register(ModuleName, 30, "the emergency lane is closed on this chain")
	ErrEmergencySeat     = errorsmod.Register(ModuleName, 31, "the account has no such part in the emergency lane")
	ErrInvalidEmergency  = errorsmod.Register(ModuleName, 32, "invalid emergency upgrade")
	ErrEmergencyBusy     = errorsmod.Register(ModuleName, 33, "no new emergency upgrade yet")
	ErrEmergencyRefused  = errorsmod.Register(ModuleName, 34, "the canceller refused these binaries")
	ErrEmergencyNotOpen  = errorsmod.Register(ModuleName, 35, "the emergency upgrade is not open for this")
	ErrEmergencySigner   = errorsmod.Register(ModuleName, 36, "the signer cannot agree to this emergency upgrade")
	ErrEmergencyMismatch = errorsmod.Register(ModuleName, 37, "the content_hash is not that of the emergency upgrade")
)
