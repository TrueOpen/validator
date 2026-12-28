package types

import errorsmod "cosmossdk.io/errors"

var (
	ErrInvalidAuthority = errorsmod.Register(ModuleName, 2, "invalid authority")
	// ErrDisabled is returned while the chain has no native token.
	ErrDisabled = errorsmod.Register(ModuleName, 4, "custody is disabled on a chain without a native token")
	// ErrNotImplemented marks an entry point whose rules are not part of this
	// binary yet. It fails closed.
	ErrNotImplemented = errorsmod.Register(ModuleName, 5, "not implemented")

	ErrNotFound           = errorsmod.Register(ModuleName, 10, "not found")
	ErrNotMember          = errorsmod.Register(ModuleName, 11, "signer is not a member of the custody account")
	ErrActionNotAllowed   = errorsmod.Register(ModuleName, 12, "the custody account may not take this action")
	ErrInvalidAction      = errorsmod.Register(ModuleName, 13, "invalid custody action")
	ErrActionMismatch     = errorsmod.Register(ModuleName, 14, "custody_id or action_hash is not that of the proposal")
	ErrProposalClosed     = errorsmod.Register(ModuleName, 15, "the proposal takes no more votes")
	ErrProposalExpired    = errorsmod.Register(ModuleName, 16, "the proposal has expired")
	ErrApprovalTooLate    = errorsmod.Register(ModuleName, 17, "the proposal would expire before its delay is over")
	ErrTooManyProposals   = errorsmod.Register(ModuleName, 18, "the member has too many open proposals")
	ErrNotHotOperator     = errorsmod.Register(ModuleName, 19, "signer is not the hot operator of the custody account")
	ErrHotDestination     = errorsmod.Register(ModuleName, 20, "not a registered hot withdrawal destination")
	ErrHotLimit           = errorsmod.Register(ModuleName, 21, "above what is left of the day's hot limit")
	ErrRecipientForbidden = errorsmod.Register(ModuleName, 22, "the address may not receive custody funds")
	ErrInvalidBlockTime   = errorsmod.Register(ModuleName, 23, "block time is before 1970")
	ErrActionRetired      = errorsmod.Register(ModuleName, 24, "custody accounts no longer take this action")
)
