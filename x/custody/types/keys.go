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

// Store prefixes. 5-9 hold indexes and queues, which genesis rebuilds. 10 and
// 11 are not exported: ExportGenesis closes what they stand for. 12-31 are free.
var (
	CustodiesPrefix   = collections.NewPrefix(0)
	ProposalsPrefix   = collections.NewPrefix(1)
	DayUsagesPrefix   = collections.NewPrefix(2)
	TotalsPrefix      = collections.NewPrefix(3)
	NextProposalIDKey = collections.NewPrefix(4)

	CustodyByAddressPrefix   = collections.NewPrefix(5)
	ProposalsByCustodyPrefix = collections.NewPrefix(6)
	ExecutionQueuePrefix     = collections.NewPrefix(7)
	ExpiryQueuePrefix        = collections.NewPrefix(8)
	ActiveProposalsPrefix    = collections.NewPrefix(9)

	LimitsFloorPrefix = collections.NewPrefix(10)
	ResumeFloorPrefix = collections.NewPrefix(11)
)

// CustodyAddress is the account of a custody id. It is a hash, so nobody holds
// a key for it.
func CustodyAddress(id uint64) sdk.AccAddress {
	return address.Module(ModuleName, binary.BigEndian.AppendUint64(nil, id))[:addressBytes]
}
