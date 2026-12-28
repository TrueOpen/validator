package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// ServiceBondHub is what bootstrap funds need from the module that keeps the GPU
// nodes' own stake. Until x/hub implements it, a call that needs it fails and
// changes nothing.
type ServiceBondHub interface {
	// CreditServiceBond moves amount from the sourceModule account into holder's
	// active service bond. It fails when holder has no bond that can take it.
	CreditServiceBond(ctx context.Context, holder sdk.AccAddress, amount uint64, sourceModule string) error
	// HasOpenServiceDuties reports whether holder's bond still stands behind an
	// order, check, batch, audit or penalty that is not final. An address that is
	// not a node has none. It must fail, not answer false, when it cannot see
	// the task module.
	HasOpenServiceDuties(ctx context.Context, holder sdk.AccAddress) (bool, error)
	// OnBootstrapChanged brings what the hub derives from a bond in line after a
	// grant or a recall, and on the day an expired slot stops backing new work.
	OnBootstrapChanged(ctx context.Context, holder sdk.AccAddress) error
}

// ServiceBondCover is asked before HasOpenServiceDuties. Without it every open
// duty holds a slot.
type ServiceBondCover interface {
	// RealBondCoversDuties reports whether the holder can go on without bootstrap
	// funds: its real bond in force is at least the lowest bond on which it can
	// still be given work, and at least its reserved liability.
	RealBondCoversDuties(ctx context.Context, holder sdk.AccAddress) (bool, error)
}

// GatewayOrderView tells whether a gateway has an order that is not final and
// that it accepted before the given UNIX time.
type GatewayOrderView interface {
	HasOpenGatewayOrders(ctx context.Context, gateway sdk.AccAddress, acceptedBefore uint64) (bool, error)
}

// OperatorRegistry tells whether the hub knows an address as a gateway or as a GPU
// node. One whose service key is not active counts too.
type OperatorRegistry interface {
	IsGPUNode(ctx context.Context, address sdk.AccAddress) (bool, error)
	IsGateway(ctx context.Context, address sdk.AccAddress) (bool, error)
}

// AccountReader finds the public key of an account.
type AccountReader interface {
	GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI
}
