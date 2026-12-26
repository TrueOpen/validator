package types

import (
	"encoding/binary"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/address"
)

const (
	ModuleName = "custody"
	StoreKey   = ModuleName

	addressBytes = 20
)

// Store prefixes. 5-31 are reserved for the address and proposal indexes and
// the execution queue.
var (
	CustodiesPrefix   = collections.NewPrefix(0)
	ProposalsPrefix   = collections.NewPrefix(1)
	DayUsagesPrefix   = collections.NewPrefix(2)
	TotalsPrefix      = collections.NewPrefix(3)
	NextProposalIDKey = collections.NewPrefix(4)
)

// CustodyAddress is the account of a custody id. It is a hash, so nobody holds
// a key for it.
func CustodyAddress(id uint64) sdk.AccAddress {
	return address.Module(ModuleName, binary.BigEndian.AppendUint64(nil, id))[:addressBytes]
}
