package types

import errorsmod "cosmossdk.io/errors"

var (
	ErrGrantNotFound  = errorsmod.Register(ModuleName, 30, "vesting grant not found")
	ErrNotBeneficiary = errorsmod.Register(ModuleName, 31, "signer is not the beneficiary of the vesting grant")
	// ErrNotPendingBeneficiary covers a grant without a pending change and one
	// whose pending change names another address.
	ErrNotPendingBeneficiary = errorsmod.Register(ModuleName, 32, "signer is not the proposed beneficiary of the vesting grant")
	ErrInvalidBeneficiary    = errorsmod.Register(ModuleName, 33, "invalid beneficiary address")
	// ErrBeneficiaryChangeWaiting and ErrBeneficiaryChangeExpired bound the time
	// in which a proposed beneficiary may accept.
	ErrBeneficiaryChangeWaiting = errorsmod.Register(ModuleName, 34, "the waiting period of the beneficiary change has not passed")
	ErrBeneficiaryChangeExpired = errorsmod.Register(ModuleName, 35, "the beneficiary change has expired")
)
