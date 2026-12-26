package types

import errorsmod "cosmossdk.io/errors"

var (
	ErrInvalidAuthority = errorsmod.Register(ModuleName, 2, "invalid authority")
	ErrInvalidParams    = errorsmod.Register(ModuleName, 3, "invalid stakebook params")
	// ErrDisabled is returned while the chain has no native token.
	ErrDisabled = errorsmod.Register(ModuleName, 4, "stakebook is disabled on a chain without a native token")
	// ErrNotImplemented marks an entry point whose rules are not part of this
	// binary yet. It fails closed.
	ErrNotImplemented = errorsmod.Register(ModuleName, 5, "not implemented")
)
