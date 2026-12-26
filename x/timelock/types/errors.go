package types

import errorsmod "cosmossdk.io/errors"

var (
	ErrInvalidAuthority = errorsmod.Register(ModuleName, 2, "invalid authority")
	ErrInvalidParams    = errorsmod.Register(ModuleName, 3, "invalid timelock params")
	// ErrNotImplemented marks an entry point whose rules are not part of this
	// binary yet. It fails closed.
	ErrNotImplemented = errorsmod.Register(ModuleName, 5, "not implemented")
)
